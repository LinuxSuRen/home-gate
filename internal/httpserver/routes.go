package httpserver

import (
	"net/http"
	"strings"

	"github.com/linuxsuren/home-gate/internal/model"
	"github.com/linuxsuren/home-gate/internal/relay"
)

// ---- 代理路由管理（形态 A：单隧道 Hub 模式） ----

func (s *Server) handleAdminListRoutes(w http.ResponseWriter, r *http.Request, admin *model.User) {
	routes, err := s.db.ListProxyRoutes()
	if err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "加载代理路由失败")
		return
	}
	if routes == nil {
		routes = []model.ProxyRoute{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": routes})
}

func validateRouteHost(raw string) (string, error) {
	host := relay.NormalizeRouteKey(raw)
	if host == "" || strings.Contains(host, "*") {
		return "", errInvalidRouteHost
	}
	return host, nil
}

// validateRoutePath 校验并规整对外路径前缀；空或 "/" 表示根路径。
func validateRoutePath(raw string) (string, error) {
	p, err := relay.NormalizeRoutePath(raw)
	if err != nil {
		return "", errInvalidRoutePath
	}
	return p, nil
}

var (
	errInvalidRouteHost   = &routeError{"域名不合法：请填写 IP/域名，可带数字端口且不含协议与通配符，如 115.190.122.223:7990"}
	errInvalidRoutePath   = &routeError{"路径不合法：请填写以 / 开头且不含 ?、#、通配符的路径前缀，如 /media；留空表示根路径"}
	errInvalidRouteTarget = &routeError{"上游地址不合法：填写 self 或 http(s)://内网地址:端口"}
)

type routeError struct{ msg string }

func (e *routeError) Error() string { return e.msg }

func (s *Server) checkRouteClientID(clientID string) bool {
	if clientID == "" {
		return true
	}
	_, err := s.db.FindClient(clientID)
	return err == nil
}

func (s *Server) handleAdminCreateRoute(w http.ResponseWriter, r *http.Request, admin *model.User) {
	var req struct {
		Host     string `json:"host"`
		Path     string `json:"path"`
		Target   string `json:"target"`
		ClientID string `json:"client_id"`
		Remark   string `json:"remark"`
		Active   *bool  `json:"active"`
	}
	if err := readJSONBody(r, &req); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request", "请求体不是合法 JSON")
		return
	}
	host, err := validateRouteHost(req.Host)
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_host", err.Error())
		return
	}
	routePath, err := validateRoutePath(req.Path)
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	target, err := relay.NormalizeTarget(req.Target)
	if err != nil || strings.TrimSpace(req.Target) == "" {
		apiError(w, http.StatusBadRequest, "invalid_target", errInvalidRouteTarget.Error())
		return
	}
	if req.ClientID != "" && !s.checkRouteClientID(req.ClientID) {
		apiError(w, http.StatusBadRequest, "invalid_client", "关联的客户端不存在")
		return
	}
	if _, err := s.db.FindProxyRoute(host, routePath); err == nil {
		apiError(w, http.StatusBadRequest, "host_taken", "该域名+路径组合已被注册")
		return
	}
	active := true
	if req.Active != nil {
		active = *req.Active
	}
	route := &model.ProxyRoute{
		Host: host, Path: routePath, Target: target, ClientID: req.ClientID,
		Remark: req.Remark, Active: active,
	}
	if err := s.db.Create(route).Error; err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "创建代理路由失败")
		return
	}
	s.db.Audit(admin.Username, "route_create", "host="+host+" path="+routePath+" target="+target, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"data": route})
}

func (s *Server) handleAdminUpdateRoute(w http.ResponseWriter, r *http.Request, admin *model.User) {
	id, ok := parseID(r)
	if !ok {
		apiError(w, http.StatusBadRequest, "invalid_request", "无效的 id")
		return
	}
	route, err := s.db.FindProxyRouteByID(id)
	if err != nil {
		apiError(w, http.StatusNotFound, "not_found", "代理路由不存在")
		return
	}
	var req struct {
		Host     *string `json:"host"`
		Path     *string `json:"path"`
		Target   *string `json:"target"`
		ClientID *string `json:"client_id"`
		Remark   *string `json:"remark"`
		Active   *bool   `json:"active"`
	}
	if err := readJSONBody(r, &req); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request", "请求体不是合法 JSON")
		return
	}
	updates := map[string]any{}
	newHost, newPath := route.Host, route.Path
	if req.Host != nil {
		host, err := validateRouteHost(*req.Host)
		if err != nil {
			apiError(w, http.StatusBadRequest, "invalid_host", err.Error())
			return
		}
		newHost = host
		updates["host"] = host
	}
	if req.Path != nil {
		routePath, err := validateRoutePath(*req.Path)
		if err != nil {
			apiError(w, http.StatusBadRequest, "invalid_path", err.Error())
			return
		}
		newPath = routePath
		updates["path"] = routePath
	}
	if req.Host != nil || req.Path != nil {
		if other, err := s.db.FindProxyRoute(newHost, newPath); err == nil && other.ID != id {
			apiError(w, http.StatusBadRequest, "host_taken", "该域名+路径组合已被注册")
			return
		}
	}
	if req.Target != nil {
		if strings.TrimSpace(*req.Target) == "" {
			apiError(w, http.StatusBadRequest, "invalid_target", errInvalidRouteTarget.Error())
			return
		}
		target, err := relay.NormalizeTarget(*req.Target)
		if err != nil {
			apiError(w, http.StatusBadRequest, "invalid_target", errInvalidRouteTarget.Error())
			return
		}
		updates["target"] = target
	}
	if req.ClientID != nil {
		if !s.checkRouteClientID(*req.ClientID) {
			apiError(w, http.StatusBadRequest, "invalid_client", "关联的客户端不存在")
			return
		}
		updates["client_id"] = *req.ClientID
	}
	if req.Remark != nil {
		updates["remark"] = *req.Remark
	}
	if req.Active != nil {
		updates["active"] = *req.Active
	}
	if len(updates) > 0 {
		if err := s.db.Model(route).Updates(updates).Error; err != nil {
			apiError(w, http.StatusInternalServerError, "server_error", "更新代理路由失败")
			return
		}
	}
	s.db.Audit(admin.Username, "route_update", "host="+route.Host+" path="+route.Path, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"data": "ok"})
}

func (s *Server) handleAdminDeleteRoute(w http.ResponseWriter, r *http.Request, admin *model.User) {
	id, ok := parseID(r)
	if !ok {
		apiError(w, http.StatusBadRequest, "invalid_request", "无效的 id")
		return
	}
	route, err := s.db.FindProxyRouteByID(id)
	if err != nil {
		apiError(w, http.StatusNotFound, "not_found", "代理路由不存在")
		return
	}
	if err := s.db.Delete(route).Error; err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "删除代理路由失败")
		return
	}
	s.db.Audit(admin.Username, "route_delete", "host="+route.Host, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"data": "ok"})
}
