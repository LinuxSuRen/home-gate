package relay

import (
	"crypto/subtle"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
)

// NormalizeRouteKey 把 host[:port] 规整为路由键：显式带端口时保留端口，否则只保留主机名。
// 这样同一个 IP 可以用不同端口区分不同服务，不同 IP 也可用同一端口。
func NormalizeRouteKey(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" || strings.ContainsAny(raw, "/@ \t\r\n") {
		return ""
	}
	port := ""
	if strings.Contains(raw, ":") {
		h, p, err := net.SplitHostPort(raw)
		if err != nil || p == "" {
			return "" // 形如 [::1] 的无端口 IPv6 不支持作为路由键
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return ""
			}
		}
		raw, port = h, p
	}
	raw = strings.TrimSuffix(raw, ".")
	if raw == "" || strings.ContainsAny(raw, "/@ \t\r\n") {
		return ""
	}
	if port != "" {
		return raw + ":" + port
	}
	return raw
}

// NormalizeHost 忽略端口，只保留主机名/IP；用于"未显式注册端口"的回退匹配。
func NormalizeHost(host string) string {
	key := NormalizeRouteKey(host)
	if i := strings.LastIndex(key, ":"); i >= 0 {
		return key[:i]
	}
	return key
}

// NormalizeTarget 校验并规整上游地址；"self" 表示门户自身。
func NormalizeTarget(target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" || strings.EqualFold(target, "self") {
		return "self", nil
	}
	u, err := url.Parse(target)
	if err != nil {
		return "", fmt.Errorf("非法上游地址: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("上游地址只支持 http/https")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("上游地址不能包含认证信息、query 或 fragment")
	}
	return strings.TrimSuffix(u.String(), "/"), nil
}

// Session 是一条隧道连接及其占用的域名。
type Session struct {
	ID   string
	Conn *WSConn

	mu      sync.Mutex
	hosts   map[string]bool
	pending map[string]chan *Frame
}

func newSession(id string, conn *WSConn) *Session {
	return &Session{ID: id, Conn: conn, hosts: map[string]bool{}, pending: map[string]chan *Frame{}}
}

func (s *Session) addPending(id string, ch chan *Frame) {
	s.mu.Lock()
	s.pending[id] = ch
	s.mu.Unlock()
}

func (s *Session) removePending(id string) {
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}

// deliver 把响应帧投递给等待中的浏览器请求；返回 false 表示请求已超时/取消。
func (s *Session) deliver(f *Frame) bool {
	s.mu.Lock()
	ch, ok := s.pending[f.ID]
	s.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case ch <- f:
		return true
	default:
		return false
	}
}

// WriteJSON 安全地向会话当前连接写帧（重连会替换 Conn）。
func (s *Session) WriteJSON(v any) error {
	s.mu.Lock()
	conn := s.Conn
	s.mu.Unlock()
	return conn.WriteJSON(v)
}

// failPending 在隧道断开时给所有等待中的请求返回 502，避免浏览器一直挂起。
func (s *Session) failPending() {
	s.mu.Lock()
	pending := s.pending
	s.pending = map[string]chan *Frame{}
	s.mu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- &Frame{Type: FrameResponse, Status: 502, Body: []byte("tunnel disconnected")}:
		default:
		}
	}
}

// Registry 保存 host -> 隧道会话 的路由表。
type Registry struct {
	mu       sync.RWMutex
	token    string
	allowed  map[string]bool // 空表示不限制（仍要求注册令牌）
	sessions map[string]*Session
	routes   map[string]*Session
	seq      uint64
}

func NewRegistry(token string, allowedHosts []string) *Registry {
	allowed := map[string]bool{}
	for _, h := range allowedHosts {
		if k := NormalizeRouteKey(h); k != "" {
			allowed[k] = true
			allowed[NormalizeHost(k)] = true // 允许白名单写纯主机名，匹配带端口的请求
		}
	}
	return &Registry{
		token: token, allowed: allowed,
		sessions: map[string]*Session{}, routes: map[string]*Session{},
	}
}

// Register 校验令牌并（重新）注册域名路由。相同 agentID 再次注册会替换旧连接。
func (r *Registry) Register(conn *WSConn, agentID, token string, decls []RouteDecl) (string, error) {
	if subtle.ConstantTimeCompare([]byte(token), []byte(r.token)) != 1 {
		return "", fmt.Errorf("invalid registration token")
	}

	agentID = sanitizeAgentID(agentID)
	routes := make([]string, 0, len(decls))
	seen := map[string]bool{}
	for _, d := range decls {
		host := NormalizeRouteKey(d.Host)
		if host == "" {
			return "", fmt.Errorf("invalid host: %q", d.Host)
		}
		if _, err := NormalizeTarget(d.Target); err != nil {
			return "", fmt.Errorf("host %s: %w", host, err)
		}
		if len(r.allowed) > 0 && !r.allowed[host] && !r.allowed[NormalizeHost(host)] {
			return "", fmt.Errorf("host %s is not allowed", host)
		}
		if !seen[host] {
			seen[host] = true
			routes = append(routes, host)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	// 同名 agent 重注册/重连：复用同一个 Session 对象，避免隧道读循环持有过期引用。
	if agentID == "" {
		r.seq++
		agentID = fmt.Sprintf("agent-%d", r.seq)
	}
	s, exists := r.sessions[agentID]
	// 先校验冲突再改动现有路由，避免注册失败时把旧路由清掉。
	for _, h := range routes {
		if owner, ok := r.routes[h]; ok && (!exists || owner != s) {
			return "", fmt.Errorf("host %s is already owned by agent %s", h, owner.ID)
		}
	}
	if exists {
		for h := range s.hosts {
			if r.routes[h] == s {
				delete(r.routes, h)
			}
		}
		if s.Conn != conn {
			s.failPending() // 旧连接上的在途请求立即失败，不等待超时
			s.Conn = conn
		}
		s.hosts = map[string]bool{}
	} else {
		s = newSession(agentID, conn)
	}
	for _, h := range routes {
		s.hosts[h] = true
		r.routes[h] = s
	}
	r.sessions[agentID] = s
	return agentID, nil
}

// Unregister 移除该连接对应的全部会话与路由。
func (r *Registry) Unregister(conn *WSConn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, s := range r.sessions {
		if s.Conn != conn {
			continue
		}
		for h := range s.hosts {
			if r.routes[h] == s {
				delete(r.routes, h)
			}
		}
		delete(r.sessions, id)
		s.failPending()
	}
}

// Lookup 先按 host:port 精确匹配，再回退到不含端口的主机名/IP。
func (r *Registry) Lookup(host string) (*Session, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if s, ok := r.routes[NormalizeRouteKey(host)]; ok {
		return s, true
	}
	s, ok := r.routes[NormalizeHost(host)]
	return s, ok
}

// GetSession 按 agentID 查找会话。
func (r *Registry) GetSession(id string) (*Session, bool) {
	r.mu.RLock()
	s, ok := r.sessions[id]
	r.mu.RUnlock()
	return s, ok
}

// Snapshot 返回当前域名 -> agentID（供健康检查/管理接口使用）。
func (r *Registry) Snapshot() map[string]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(r.routes))
	for h, s := range r.routes {
		out[h] = s.ID
	}
	return out
}

func sanitizeAgentID(id string) string {
	id = strings.TrimSpace(id)
	var b strings.Builder
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}
