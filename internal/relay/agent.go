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
	"strconv"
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
	routes map[string]string // host\x00path -> target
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
		start := time.Now()
		err := a.runOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		// 稳定连接后重置退避，避免偶发断线也要等上一轮累积的 30 秒。
		if time.Since(start) >= 30*time.Second {
			backoff = time.Second
		} else if backoff < 30*time.Second {
			backoff *= 2
		}
		a.log.Printf("relay agent: 连接断开（%v），%s 后重连", err, backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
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
		p, pathErr := NormalizeRoutePath(d.Path)
		target, targetErr := NormalizeTarget(d.Target)
		if host == "" || pathErr != nil || targetErr != nil {
			a.log.Printf("relay agent: 跳过非法路由 %q%s -> %q: %v %v", d.Host, d.Path, d.Target, pathErr, targetErr)
			continue
		}
		out[routeKey(host, p)] = target
	}
	a.mu.Lock()
	a.routes = out
	a.mu.Unlock()
}

func (a *Agent) lookup(host, routePath string) (string, bool) {
	full := NormalizeRouteKey(host)
	bare := NormalizeHost(host)

	a.mu.RLock()
	defer a.mu.RUnlock()
	if target, ok := a.routes[routeKey(full, routePath)]; ok {
		return target, true
	}
	// 兼容未传 route_path 的旧 relay：回退到该 host 的根路由。
	if routePath != "" {
		if target, ok := a.routes[routeKey(full, "")]; ok {
			return target, true
		}
	}
	if target, ok := a.routes[routeKey(bare, routePath)]; ok {
		return target, true
	}
	target, ok := a.routes[routeKey(bare, "")]
	return target, ok
}

func (a *Agent) serve(conn *WSConn, f *Frame) {
	resp := &Frame{Type: FrameResponse, ID: f.ID, Status: http.StatusOK}
	host := NormalizeRouteKey(f.Host)
	target, ok := a.lookup(host, f.RoutePath)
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
	req.Header.Del("X-Gate-Public-Relay") // 仅供门户前端识别公网来源，不下发给内网应用

	// 挂在路径前缀下的上游应用（典型是 SPA）通常把资源写成根路径 /assets/...、/api/...，
	// 浏览器会绕过前缀直接请求域名根目录，落到别的路由上。这里把响应里的绝对 URL
	// 补上前缀，使后续请求继续命中同一条路由。target=self 的门户不需要改写。
	prefix := f.RoutePath
	if !strings.HasPrefix(prefix, "/") || strings.HasPrefix(prefix, "//") {
		prefix = ""
	}
	rewrite := prefix != "" && target != "self"
	if rewrite {
		req.Header.Set("Accept-Encoding", "identity") // 压缩后无法安全改写正文
	}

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
	if rewrite {
		body = rewriteSubpath(body, res.Header.Get("Content-Type"), prefix)
		if loc := resp.Headers.Get("Location"); strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, prefix+"/") {
			resp.Headers.Set("Location", prefix+loc)
		}
		resp.Headers.Set("Content-Length", strconv.Itoa(len(body)))
		resp.Headers.Del("Content-Encoding")
		resp.Headers.Del("Etag") // 正文已改写，原校验值不再可信
	}
	resp.Body = body
}

// rewriteSubpath 给挂在前缀下的上游响应补 URL 前缀。只处理 HTML/JS/CSS 文本，
// 避免误伤 JSON、图片等非文本资源。只替换已知的应用根路径，不碰 /sys/、/boot/ 等
// 系统文件路径。
func rewriteSubpath(body []byte, contentType, prefix string) []byte {
	if prefix == "" || len(body) == 0 {
		return body
	}
	mt := strings.ToLower(strings.SplitN(contentType, ";", 2)[0])
	text := string(body)
	switch {
	case strings.Contains(mt, "html"):
		for _, attr := range []string{"src=", "href=", "action="} {
			for _, q := range []string{`"`, `'`} {
				old, newVal := attr+q+"/", attr+q+prefix+"/"
				text = strings.ReplaceAll(text, old, newVal)
				text = strings.ReplaceAll(text, attr+q+prefix+prefix+"/", newVal) // 避免重复加前缀
			}
		}
	case strings.Contains(mt, "javascript") || strings.Contains(mt, "ecmascript"):
		for _, p := range []string{"/api/", "/assets/", "/oauth/", "/logo.svg"} {
			for _, q := range []string{"`", `"`, `'`} {
				text = strings.ReplaceAll(text, q+p, q+prefix+p)
				text = strings.ReplaceAll(text, q+prefix+prefix+p, q+prefix+p)
			}
		}
	case strings.Contains(mt, "css"):
		text = strings.ReplaceAll(text, "url(/", "url("+prefix+"/")
		text = strings.ReplaceAll(text, "url("+prefix+prefix+"/", "url("+prefix+"/")
	default:
		return body
	}
	return []byte(text)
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
