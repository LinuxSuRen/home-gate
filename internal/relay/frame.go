// Package relay 实现形态 A 的公网网关（relay）与家庭侧隧道 agent。
// 一条出站 WebSocket 长连接承载多个对外域名，按 Host 把浏览器请求送回家中上游。
package relay

import "net/http"

const (
	FrameRegister   = "register"
	FrameRegistered = "registered"
	FrameRequest    = "request"
	FrameResponse   = "response"
	FramePing       = "ping"
	FramePong       = "pong"
	FrameError      = "error"
)

// RouteDecl 一条域名路由声明。Target 为 "self" 表示交给门户自身处理，
// 否则为家庭内网可达的 http(s) 上游地址。
// Path 为对外路径前缀（可为空，表示匹配该 host 的全部路径）；Remark 仅用于公网只读卡片展示。
type RouteDecl struct {
	Host   string `json:"host"`
	Path   string `json:"path,omitempty"`
	Target string `json:"target"`
	Remark string `json:"remark,omitempty"`
}

// Frame 隧道上的消息。请求/响应体用 []byte，encoding/json 自动 base64 编码。
type Frame struct {
	Type      string      `json:"type"`
	ID        string      `json:"id,omitempty"`
	AgentID   string      `json:"agent_id,omitempty"`
	Token     string      `json:"token,omitempty"`
	Routes    []RouteDecl `json:"routes,omitempty"`
	Method    string      `json:"method,omitempty"`
	Host      string      `json:"host,omitempty"`
	Path      string      `json:"path,omitempty"`       // 转发给上游的路径（已去掉路由前缀），含 query
	RoutePath string      `json:"route_path,omitempty"` // 命中的路由前缀，agent 据此选中具体路由
	Headers   http.Header `json:"headers,omitempty"`
	Body      []byte      `json:"body,omitempty"`
	Status    int         `json:"status,omitempty"`
	Message   string      `json:"message,omitempty"`
}
