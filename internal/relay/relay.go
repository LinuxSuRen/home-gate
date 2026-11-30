package relay

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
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
	mux.HandleFunc("/", s.handleBrowser)
	return mux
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
	sess, ok := s.reg.Lookup(host)
	if !ok {
		http.Error(w, "no active backend for host "+host, http.StatusBadGateway)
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
		Type: FrameRequest, ID: id, Host: host,
		Method: r.Method, Path: r.URL.RequestURI(),
		Headers: headers, Body: body,
	}
	ch := make(chan *Frame, 1)
	sess.addPending(id, ch)
	defer sess.removePending(id)

	if err := sess.WriteJSON(f); err != nil {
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
		if hopByHop[lk] || strings.HasPrefix(lk, "x-forwarded-") {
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
