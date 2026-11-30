package relay

import (
	"crypto/subtle"
	"fmt"
	"net"
	"net/url"
	"sort"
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

// NormalizeRoutePath 把对外路径规整为前缀：空表示匹配该 host 的全部路径。
// 路径前缀不含 query，也不含尾部斜杠（根路径 "/" 规整为空）。
func NormalizeRoutePath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "/" {
		return "", nil
	}
	if !strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("路由路径必须以 / 开头: %q", raw)
	}
	if strings.ContainsAny(raw, "?#*") || strings.ContainsAny(raw, "\x00\r\n\t ") {
		return "", fmt.Errorf("路由路径不能包含 ?、#、通配符或空白: %q", raw)
	}
	return strings.TrimRight(raw, "/"), nil
}

// routeKey 把 host 与路径前缀合成注册表键；\x00 不会出现在两者中。
func routeKey(host, path string) string { return NormalizeRouteKey(host) + "\x00" + path }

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

// Session 是一条隧道连接及其占用的域名/路径。
type Session struct {
	ID   string
	Conn *WSConn

	mu      sync.Mutex
	hosts   map[string]bool // 复合键 host\x00path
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

// RouteInfo 是公网只读卡片页需要的最小路由信息，不暴露内网上游地址。
type RouteInfo struct {
	Host    string `json:"host"`
	Path    string `json:"path"`
	Remark  string `json:"remark"`
	AgentID string `json:"agent_id"`
}

type routeEntry struct {
	host   string
	path   string
	target string
	remark string
	sess   *Session
}

// RouteMatch 是一次请求命中的路由及其前缀，供 relay 剥离前缀并传给 agent。
type RouteMatch struct {
	Session *Session
	Host    string
	Path    string
	Target  string
	Remark  string
}

// Registry 保存 host+path -> 隧道会话 的路由表。
type Registry struct {
	mu       sync.RWMutex
	token    string
	allowed  map[string]bool // 空表示不限制（仍要求注册令牌）
	sessions map[string]*Session
	routes   map[string]*routeEntry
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
		sessions: map[string]*Session{}, routes: map[string]*routeEntry{},
	}
}

type registeredRoute struct {
	key    string
	host   string
	path   string
	target string
	remark string
}

// Register 校验令牌并（重新）注册域名/路径路由。相同 agentID 再次注册会替换旧连接。
func (r *Registry) Register(conn *WSConn, agentID, token string, decls []RouteDecl) (string, error) {
	if subtle.ConstantTimeCompare([]byte(token), []byte(r.token)) != 1 {
		return "", fmt.Errorf("invalid registration token")
	}

	agentID = sanitizeAgentID(agentID)
	routes := make([]registeredRoute, 0, len(decls))
	seen := map[string]bool{}
	for _, d := range decls {
		host := NormalizeRouteKey(d.Host)
		if host == "" {
			return "", fmt.Errorf("invalid host: %q", d.Host)
		}
		path, err := NormalizeRoutePath(d.Path)
		if err != nil {
			return "", fmt.Errorf("host %s: %w", host, err)
		}
		target, err := NormalizeTarget(d.Target)
		if err != nil {
			return "", fmt.Errorf("host %s: %w", host, err)
		}
		if len(r.allowed) > 0 && !r.allowed[host] && !r.allowed[NormalizeHost(host)] {
			return "", fmt.Errorf("host %s is not allowed", host)
		}
		key := routeKey(host, path)
		if !seen[key] {
			seen[key] = true
			routes = append(routes, registeredRoute{key: key, host: host, path: path, target: target, remark: d.Remark})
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
	for _, rt := range routes {
		if owner, ok := r.routes[rt.key]; ok && (!exists || owner.sess != s) {
			return "", fmt.Errorf("route %s%s is already owned by agent %s", rt.host, rt.path, owner.sess.ID)
		}
	}
	if exists {
		for k := range s.hosts {
			if r.routes[k].sess == s {
				delete(r.routes, k)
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
	for _, rt := range routes {
		s.hosts[rt.key] = true
		r.routes[rt.key] = &routeEntry{
			host: rt.host, path: rt.path, target: rt.target, remark: rt.remark, sess: s,
		}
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
		for k := range s.hosts {
			if e := r.routes[k]; e != nil && e.sess == s {
				delete(r.routes, k)
			}
		}
		delete(r.sessions, id)
		s.failPending()
	}
}

// pathPrefixMatch 判断请求路径是否落在路由前缀下；空前缀匹配全部路径。
func pathPrefixMatch(prefix, reqPath string) bool {
	if reqPath == "" {
		reqPath = "/"
	}
	if prefix == "" {
		return true
	}
	return reqPath == prefix || strings.HasPrefix(reqPath, prefix+"/")
}

// Lookup 先按精确 host:port 匹配，再回退到不含端口的主机名；
// 同一 host 下取最长路径前缀，便于用 IP+端口+path 区分多个内网服务。
func (r *Registry) Lookup(host, reqPath string) (*RouteMatch, bool) {
	full := NormalizeRouteKey(host)
	bare := NormalizeHost(host)

	r.mu.RLock()
	defer r.mu.RUnlock()

	var best *routeEntry
	bestPriority := 2 // 0=精确 host:port，1=不带端口回退
	for _, e := range r.routes {
		priority := 2
		switch {
		case e.host == full:
			priority = 0
		case full != bare && e.host == bare:
			priority = 1
		default:
			continue
		}
		if !pathPrefixMatch(e.path, reqPath) {
			continue
		}
		if best == nil || priority < bestPriority || (priority == bestPriority && len(e.path) > len(best.path)) {
			best, bestPriority = e, priority
		}
	}
	if best == nil {
		return nil, false
	}
	return &RouteMatch{
		Session: best.sess, Host: best.host, Path: best.path,
		Target: best.target, Remark: best.remark,
	}, true
}

// GetSession 按 agentID 查找会话。
func (r *Registry) GetSession(id string) (*Session, bool) {
	r.mu.RLock()
	s, ok := r.sessions[id]
	r.mu.RUnlock()
	return s, ok
}

// Snapshot 返回公网卡片页需要的最小路由信息（不含内网上游地址）。
func (r *Registry) Snapshot() []RouteInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]RouteInfo, 0, len(r.routes))
	for _, e := range r.routes {
		out = append(out, RouteInfo{Host: e.host, Path: e.path, Remark: e.remark, AgentID: e.sess.ID})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Path < out[j].Path
	})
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
