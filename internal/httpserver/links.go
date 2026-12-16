package httpserver

import (
	"net/http"

	"github.com/linuxsuren/home-gate/internal/model"
)

// ---- 链接管理（纯链接应用入口，无 SSO） ----

// linkCard 门户卡片上的链接；管理端与公开接口共用同一形状。
type linkCard struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	LogoURL     string `json:"logo_url"`
	URL         string `json:"url"`
}

func toLinkCards(rows []model.AppLink) []linkCard {
	out := make([]linkCard, 0, len(rows))
	for _, l := range rows {
		out = append(out, linkCard{
			Name: l.Name, Description: l.Description, LogoURL: l.LogoURL, URL: l.URL,
		})
	}
	return out
}

// handlePublicLinks 匿名访客可见的公开链接（无需登录）。
func (s *Server) handlePublicLinks(w http.ResponseWriter, r *http.Request) {
	var rows []model.AppLink
	if err := s.db.Where("active = ? AND public = ?", true, true).
		Order("sort").Order("id").Find(&rows).Error; err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "加载公开链接失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"links": toLinkCards(rows),
	}})
}

func (s *Server) handleAdminListLinks(w http.ResponseWriter, r *http.Request, admin *model.User) {
	var links []model.AppLink
	if err := s.db.Order("sort").Order("id").Find(&links).Error; err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "加载链接失败")
		return
	}
	if links == nil {
		links = []model.AppLink{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": links})
}

func (s *Server) handleAdminCreateLink(w http.ResponseWriter, r *http.Request, admin *model.User) {
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		LogoURL     string `json:"logo_url"`
		URL         string `json:"url"`
		Sort        int    `json:"sort"`
		Active      *bool  `json:"active"`
		Public      *bool  `json:"public"`
	}
	if err := readJSONBody(r, &req); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request", "请求体不是合法 JSON")
		return
	}
	if req.Name == "" || req.URL == "" {
		apiError(w, http.StatusBadRequest, "invalid_request", "名称与地址必填")
		return
	}
	active := true
	if req.Active != nil {
		active = *req.Active
	}
	public := false
	if req.Public != nil {
		public = *req.Public
	}
	link := &model.AppLink{
		Name: req.Name, Description: req.Description, LogoURL: req.LogoURL,
		URL: req.URL, Sort: req.Sort, Active: active, Public: public,
	}
	if err := s.db.Create(link).Error; err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "创建链接失败")
		return
	}
	s.db.Audit(admin.Username, "link_create", "name="+req.Name, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"data": link})
}

func (s *Server) handleAdminUpdateLink(w http.ResponseWriter, r *http.Request, admin *model.User) {
	id, ok := parseID(r)
	if !ok {
		apiError(w, http.StatusBadRequest, "invalid_request", "无效的 id")
		return
	}
	var link model.AppLink
	if err := s.db.First(&link, id).Error; err != nil {
		apiError(w, http.StatusNotFound, "not_found", "链接不存在")
		return
	}
	var req struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		LogoURL     *string `json:"logo_url"`
		URL         *string `json:"url"`
		Sort        *int    `json:"sort"`
		Active      *bool   `json:"active"`
		Public      *bool   `json:"public"`
	}
	if err := readJSONBody(r, &req); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request", "请求体不是合法 JSON")
		return
	}
	updates := map[string]any{}
	if req.Name != nil {
		if *req.Name == "" {
			apiError(w, http.StatusBadRequest, "invalid_request", "名称不能为空")
			return
		}
		updates["name"] = *req.Name
	}
	if req.URL != nil {
		if *req.URL == "" {
			apiError(w, http.StatusBadRequest, "invalid_request", "地址不能为空")
			return
		}
		updates["url"] = *req.URL
	}
	if req.Description != nil {
		updates["description"] = *req.Description
	}
	if req.LogoURL != nil {
		updates["logo_url"] = *req.LogoURL
	}
	if req.Sort != nil {
		updates["sort"] = *req.Sort
	}
	if req.Active != nil {
		updates["active"] = *req.Active
	}
	if req.Public != nil {
		updates["public"] = *req.Public
	}
	if len(updates) > 0 {
		if err := s.db.Model(&link).Updates(updates).Error; err != nil {
			apiError(w, http.StatusInternalServerError, "server_error", "更新链接失败")
			return
		}
	}
	s.db.Audit(admin.Username, "link_update", "name="+link.Name, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"data": "ok"})
}

func (s *Server) handleAdminDeleteLink(w http.ResponseWriter, r *http.Request, admin *model.User) {
	id, ok := parseID(r)
	if !ok {
		apiError(w, http.StatusBadRequest, "invalid_request", "无效的 id")
		return
	}
	var link model.AppLink
	if err := s.db.First(&link, id).Error; err != nil {
		apiError(w, http.StatusNotFound, "not_found", "链接不存在")
		return
	}
	if err := s.db.Delete(&link).Error; err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "删除链接失败")
		return
	}
	s.db.Audit(admin.Username, "link_delete", "name="+link.Name, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"data": "ok"})
}
