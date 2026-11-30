package relay

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"
)

// RouteProvider 由门户侧实现：返回当前启用的域名路由（通常来自 SQLite）。
type RouteProvider interface {
	Routes() []RouteDecl
}

// Agent 是家庭侧的出站隧道客户端。它主动连接 relay，注册多条域名路由，
// 并把请求分发给门户自身（target=self）或家庭内网上游服务。
type Agent struct {
	url      string
	token    string
	id       string
	handler  http.Handler // target 为 self 时直接调用，避免本地 HTTP 回环
	provider RouteProvider
	client   *http.Client
	log      *log.Logger

	mu     sync.RWMutex
	routes map[string]string // host -> target
}

func NewAgent(relayURL, token, id string, handler http.Handler, provider RouteProvider) *Agent {
	return &Agent{
		url: relayURL, token: token, id: id, handler: handler, provider: provider,
		log: log.Default(), routes: map[string]string{},
		client: &http.Client{
			Timeout: 60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse // 302/303 必须原样回给浏览器（OAuth 流程依赖）
			},
			Transport: &http.Transport{
				DisableCompression: true,
				MaxIdleConns:       100,
				IdleConnTimeout:    90 * time.Second,
			},
		},
	}
}

// Run 保持长连接；断开后指数退避重连，直到 ctx 取消。
func (a *Agent) Run(ctx context.Context) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		err := a.runOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		a.log.Printf("relay agent: 连接断开（%v），%s 后重连", err, backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (a *Agent) runOnce(ctx context.Context) error {
	conn, err := Dial(ctx, a.url, a.token)
	if err != nil {
		return err
	}
	defer conn.Close()

	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	register := func() error {
		decls := a.provider.Routes()
		a.setRoutes(decls)
		return conn.WriteJSON(&Frame{
			Type: FrameRegister, AgentID: a.id, Token: a.token, Routes: decls,
		})
	}
	if err := register(); err != nil {
		return err
	}

	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var ack Frame
	if err := conn.ReadJSON(&ack); err != nil {
		return err
	}
	if ack.Type == FrameError {
		return fmt.Errorf("relay rejected registration: %s", ack.Message)
	}
	if ack.Type != FrameRegistered {
		return fmt.Errorf("unexpected registration response: %s", ack.Type)
	}
	a.log.Printf("relay agent: 已注册 %d 条路由（id=%s）", len(a.routes), ack.AgentID)
	_ = conn.SetDeadline(time.Time{})

	// 心跳兼路由同步：每 25s 重发完整路由表，管理台改路由后最多 25s 生效。
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-sessionCtx.Done():
				return
			case <-ticker.C:
				if err := register(); err != nil {
					a.log.Printf("relay agent: 心跳失败: %v", err)
					_ = conn.Close()
					return
				}
			}
		}
	}()

	for {
		_ = conn.SetDeadline(time.Now().Add(70 * time.Second))
		var f Frame
		if err := conn.ReadJSON(&f); err != nil {
			return err
		}
		switch f.Type {
		case FrameRequest:
			go a.serve(conn, &f)
		case FrameError:
			return fmt.Errorf("relay error: %s", f.Message)
		case FrameRegistered, FramePong, FramePing:
			// 忽略
		default:
			a.log.Printf("relay agent: 忽略未知帧类型 %q", f.Type)
		}
	}
}

func (a *Agent) setRoutes(decls []RouteDecl) {
	out := map[string]string{}
	for _, d := range decls {
		host := NormalizeRouteKey(d.Host)
		target, err := NormalizeTarget(d.Target)
		if host == "" || err != nil {
			a.log.Printf("relay agent: 跳过非法路由 %q -> %q: %v", d.Host, d.Target, err)
			continue
		}
		out[host] = target
	}
	a.mu.Lock()
	a.routes = out
	a.mu.Unlock()
}

func (a *Agent) lookup(host string) (string, bool) {
	a.mu.RLock()
	target, ok := a.routes[NormalizeRouteKey(host)]
	if !ok {
		target, ok = a.routes[NormalizeHost(host)]
	}
	a.mu.RUnlock()
	return target, ok
}

func (a *Agent) serve(conn *WSConn, f *Frame) {
	resp := &Frame{Type: FrameResponse, ID: f.ID, Status: http.StatusOK}
	host := NormalizeRouteKey(f.Host)
	target, ok := a.lookup(host)
	switch {
	case !ok:
		resp.Status = http.StatusNotFound
		resp.Body = []byte("unknown host: " + host)
	case target == "self":
		a.serveSelf(host, f, resp)
	default:
		a.serveUpstream(host, target, f, resp)
	}
	if err := conn.WriteJSON(resp); err != nil {
		a.log.Printf("relay agent: 写响应失败: %v", err)
	}
}

func (a *Agent) serveSelf(host string, f *Frame, resp *Frame) {
	if a.handler == nil {
		resp.Status = http.StatusNotFound
		resp.Body = []byte("no local handler")
		return
	}
	path := f.Path
	if path == "" {
		path = "/"
	}
	u, err := url.Parse("http://" + host + path)
	if err != nil {
		resp.Status = http.StatusBadRequest
		resp.Body = []byte("invalid request path")
		return
	}
	remote := XFF(f.Headers)
	if remote == "" {
		remote = "127.0.0.1"
	}
	req := &http.Request{
		Method: f.Method, URL: u, Host: host,
		Header:        cloneHeader(f.Headers),
		Body:          io.NopCloser(bytes.NewReader(f.Body)),
		ContentLength: int64(len(f.Body)),
		RequestURI:    path,
		RemoteAddr:    net.JoinHostPort(remote, "0"),
	}
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	resp.Status = res.StatusCode
	resp.Headers = cleanResponseHeaders(res.Header)
	resp.Body = body
}

func (a *Agent) serveUpstream(host, target string, f *Frame, resp *Frame) {
	path := f.Path
	if path == "" {
		path = "/"
	}
	targetURL := strings.TrimRight(target, "/") + path
	req, err := http.NewRequestWithContext(context.Background(), f.Method, targetURL, bytes.NewReader(f.Body))
	if err != nil {
		resp.Status = http.StatusBadRequest
		resp.Body = []byte("invalid upstream request")
		return
	}
	req.Host = host // 保留浏览器看到的域名，便于上游生成正确的绝对地址
	req.Header = cloneHeader(f.Headers)

	res, err := a.client.Do(req)
	if err != nil {
		resp.Status = http.StatusBadGateway
		resp.Body = []byte("upstream error: " + err.Error())
		return
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	resp.Status = res.StatusCode
	resp.Headers = cleanResponseHeaders(res.Header)
	resp.Body = body
}

// XFF 取 X-Forwarded-For 的第一个地址（relay 注入的浏览器 IP）。
func XFF(h http.Header) string {
	v := h.Get("X-Forwarded-For")
	if v == "" {
		return ""
	}
	return strings.TrimSpace(strings.Split(v, ",")[0])
}

func cloneHeader(src http.Header) http.Header {
	out := http.Header{}
	for k, vals := range src {
		lk := strings.ToLower(k)
		if hopByHop[lk] {
			continue
		}
		for _, v := range vals {
			out.Add(k, v)
		}
	}
	return out
}

func cleanResponseHeaders(src http.Header) http.Header {
	out := http.Header{}
	for k, vals := range src {
		lk := strings.ToLower(k)
		if hopByHop[lk] {
			continue
		}
		for _, v := range vals {
			out.Add(k, v)
		}
	}
	return out
}
