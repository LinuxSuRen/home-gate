package relay

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"path"
	"strings"
	"time"
)

// Server 是公网侧的网关：终止 TLS（可选）、按 Host 把请求送入对应隧道。
// 它不访问用户数据库，重启后由 agent 自动重连并重新注册路由。
type Server struct {
	reg            *Registry
	requestTimeout time.Duration
	maxBody        int64
	log            *log.Logger
}

func NewServer(token string, allowedHosts []string) *Server {
	return &Server{
		reg:            NewRegistry(token, allowedHosts),
		requestTimeout: 60 * time.Second,
		maxBody:        32 << 20, // 32 MiB，足够表单/API；大文件走后续流式增强
		log:            log.Default(),
	}
}

func (s *Server) Registry() *Registry { return s.reg }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`+"\n")
	})
	mux.HandleFunc("GET /_gate/tunnel", s.handleTunnel)
	// 公网首页是只读的代理路由卡片页，不再把 root 直接代理到门户。
	mux.HandleFunc("GET /{$}", s.handleDashboard)
	mux.HandleFunc("GET /_gate/dashboard", s.handleDashboard)
	mux.HandleFunc("/", s.handleBrowser)
	return mux
}

// dashboardTmpl 是 relay 自带的零依赖只读页面：只展示对外地址与备注，不暴露内网上游。
var dashboardTmpl = template.Must(template.New("dashboard").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>代理路由</title>
<style>
:root { color-scheme: light dark; }
body { margin:0; font-family: system-ui, -apple-system, "Segoe UI", sans-serif; background:#f5f6f8; color:#1f2329; }
@media (prefers-color-scheme: dark) { body { background:#16181d; color:#e8eaed; } }
header { max-width:1080px; margin:0 auto; padding:40px 20px 12px; }
h1 { font-size:26px; margin:0 0 6px; }
p.sub { margin:0; opacity:.65; font-size:14px; }
main { max-width:1080px; margin:0 auto; padding:12px 20px 48px; display:grid; grid-template-columns:repeat(auto-fill,minmax(260px,1fr)); gap:16px; }
a.card { display:block; padding:20px; border-radius:14px; background:#fff; color:inherit; text-decoration:none; box-shadow:0 2px 10px rgba(0,0,0,.06); border:1px solid transparent; transition:transform .15s, border-color .15s; }
@media (prefers-color-scheme: dark) { a.card { background:#22252b; } }
a.card:hover { transform:translateY(-2px); border-color:#409eff; }
.card h2 { font-size:17px; margin:0 0 8px; }
.card code { font-size:12px; opacity:.7; word-break:break-all; }
.empty { opacity:.6; padding:24px; }
</style>
</head>
<body>
<header><h1>代理路由</h1><p class="sub">点击卡片访问已发布的内网服务</p></header>
<main>
{{if .Cards}}
{{range .Cards}}
<a class="card" href="{{.URL}}">
  <h2>{{.Name}}</h2>
  <code>{{.Display}}</code>
</a>
{{end}}
{{else}}
<p class="empty">当前没有已发布的代理路由。</p>
{{end}}
</main>
</body>
</html>`))

type dashboardCard struct {
	Name    string
	URL     string
	Display string
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	cards := []dashboardCard{}
	for _, route := range s.reg.Snapshot() {
		if route.Path == "" {
			continue // 根路径是 catch-all，不作为卡片展示，避免点回本页
		}
		name := route.Remark
		if name == "" {
			name = path.Base(route.Path)
		}
		if name == "" || name == "/" || name == "." {
			name = route.Host
		}
		cards = append(cards, dashboardCard{
			Name:    name,
			URL:     scheme + "://" + route.Host + route.Path + "/",
			Display: route.Host + route.Path,
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = dashboardTmpl.Execute(w, struct{ Cards []dashboardCard }{Cards: cards})
}

// isAdminPath 判断请求是否指向门户管理端。relay 上无论从哪个路径前缀进入，
// 都不允许访问管理 UI 或管理 API；OIDC/登录等用户流程不受影响。
func isAdminPath(p string) bool {
	if p == "" {
		return false
	}
	clean := path.Clean("/" + strings.TrimPrefix(p, "/"))
	return clean == "/api/admin" || strings.HasPrefix(clean, "/api/admin/") || strings.Contains(clean, "/api/admin/")
}

// stripRoutePrefix 把命中的路由前缀从请求 URI（含 query）中去掉。
func stripRoutePrefix(uri, prefix string) string {
	if prefix == "" {
		return uri
	}
	if uri == prefix {
		return "/"
	}
	if strings.HasPrefix(uri, prefix+"/") {
		return uri[len(prefix):]
	}
	if strings.HasPrefix(uri, prefix+"?") {
		return "/" + uri[len(prefix):]
	}
	return uri
}

// ListenAndServe 在多个地址上启动同一个网关（不同端口可映射到不同服务）；
// 同时提供 cert/key 时所有监听地址共用该证书。
func (s *Server) ListenAndServe(addrs []string, certFile, keyFile string) error {
	handler := s.Handler()
	errCh := make(chan error, len(addrs))
	for _, addr := range addrs {
		srv := &http.Server{
			Addr:              addr,
			Handler:           handler,
			ReadHeaderTimeout: 15 * time.Second,
		}
		go func(addr string) {
			var err error
			if certFile != "" && keyFile != "" {
				err = srv.ListenAndServeTLS(certFile, keyFile)
			} else {
				err = srv.ListenAndServe()
			}
			errCh <- fmt.Errorf("listen %s: %w", addr, err)
		}(addr)
	}
	return <-errCh
}

func (s *Server) handleTunnel(w http.ResponseWriter, r *http.Request) {
	conn, err := Upgrade(w, r)
	if err != nil {
		http.Error(w, "websocket upgrade failed", http.StatusBadRequest)
		return
	}
	defer conn.Close()

	// 首帧必须是注册帧。
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var first Frame
	if err := conn.ReadJSON(&first); err != nil || first.Type != FrameRegister {
		_ = conn.WriteJSON(&Frame{Type: FrameError, Message: "register frame required"})
		return
	}
	id, err := s.reg.Register(conn, first.AgentID, first.Token, first.Routes)
	if err != nil {
		_ = conn.WriteJSON(&Frame{Type: FrameError, Message: err.Error()})
		return
	}
	sess, ok := s.reg.GetSession(id)
	if !ok {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	s.log.Printf("relay: agent %s connected with %d routes: %v", id, len(first.Routes), sess.hosts)
	defer func() {
		s.reg.Unregister(conn)
		s.log.Printf("relay: agent %s disconnected", id)
	}()

	_ = conn.WriteJSON(&Frame{Type: FrameRegistered, AgentID: id})

	for {
		// agent 每 25s 重发一次 register（兼心跳），超时则断开。
		_ = conn.SetDeadline(time.Now().Add(70 * time.Second))
		var f Frame
		if err := conn.ReadJSON(&f); err != nil {
			return
		}
		switch f.Type {
		case FrameResponse:
			sess.deliver(&f)
		case FrameRegister:
			newID, err := s.reg.Register(conn, f.AgentID, f.Token, f.Routes)
			if err != nil {
				s.log.Printf("relay: agent %s re-register failed: %v", id, err)
				continue
			}
			if newID != id {
				s.log.Printf("relay: agent id changed from %s to %s", id, newID)
				return
			}
			_ = conn.WriteJSON(&Frame{Type: FrameRegistered, AgentID: id})
		case FramePing:
			_ = conn.WriteJSON(&Frame{Type: FramePong})
		default:
			// 未知类型忽略，保持兼容。
		}
	}
}

func (s *Server) handleBrowser(w http.ResponseWriter, r *http.Request) {
	host := NormalizeRouteKey(r.Host)
	if host == "" {
		http.Error(w, "invalid Host", http.StatusBadRequest)
		return
	}
	match, ok := s.reg.Lookup(host, r.URL.Path)
	if !ok {
		http.Error(w, "no active backend for host "+host, http.StatusBadGateway)
		return
	}
	upstreamPath := stripRoutePrefix(r.URL.RequestURI(), match.Path)
	// 管理端对公网一律不可见：检查原始路径与剥离前缀后的路径，防止 /gate/api/admin/... 绕过。
	if isAdminPath(r.URL.Path) || isAdminPath(strings.SplitN(upstreamPath, "?", 2)[0]) {
		http.Error(w, "admin interface is not available via public relay", http.StatusForbidden)
		return
	}
	if r.ContentLength > s.maxBody {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, s.maxBody+1))
	if err != nil {
		http.Error(w, "read request failed", http.StatusBadRequest)
		return
	}
	if int64(len(body)) > s.maxBody {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}

	id := randomID()
	headers := forwardHeaders(r)
	f := &Frame{
		Type: FrameRequest, ID: id, Host: host, RoutePath: match.Path,
		Method: r.Method, Path: upstreamPath,
		Headers: headers, Body: body,
	}
	ch := make(chan *Frame, 1)
	match.Session.addPending(id, ch)
	defer match.Session.removePending(id)

	if err := match.Session.WriteJSON(f); err != nil {
		http.Error(w, "tunnel write failed", http.StatusBadGateway)
		return
	}

	select {
	case resp := <-ch:
		writeTunnelResponse(w, resp)
	case <-r.Context().Done():
		return
	case <-time.After(s.requestTimeout):
		http.Error(w, "upstream timeout", http.StatusGatewayTimeout)
	}
}

// forwardHeaders 清洗逐跳头与客户端伪造的转发头，再由 relay 自己注入可信值。
func forwardHeaders(r *http.Request) http.Header {
	h := http.Header{}
	for k, vals := range r.Header {
		lk := strings.ToLower(k)
		if hopByHop[lk] || strings.HasPrefix(lk, "x-forwarded-") || lk == "x-gate-public-relay" {
			continue
		}
		for _, v := range vals {
			h.Add(k, v)
		}
	}
	clientIP, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		clientIP = r.RemoteAddr
	}
	h.Set("X-Forwarded-For", clientIP)
	if r.TLS != nil {
		h.Set("X-Forwarded-Proto", "https")
	} else {
		h.Set("X-Forwarded-Proto", "http")
	}
	h.Set("X-Forwarded-Host", r.Host)
	// 可信标识：让门户前端隐藏管理入口；浏览器无法伪造（上面已剔除同名入站头）。
	h.Set("X-Gate-Public-Relay", "1")
	return h
}

func writeTunnelResponse(w http.ResponseWriter, f *Frame) {
	if f == nil || f.Status < 100 || f.Status > 599 {
		f = &Frame{Status: http.StatusBadGateway, Body: []byte("invalid upstream response")}
	}
	for k, vals := range f.Headers {
		lk := strings.ToLower(k)
		if hopByHop[lk] {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(f.Status)
	if len(f.Body) > 0 {
		_, _ = w.Write(f.Body)
	}
}

var hopByHop = map[string]bool{
	"connection": true, "proxy-connection": true, "keep-alive": true,
	"proxy-authenticate": true, "proxy-authorization": true,
	"te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
}

func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
