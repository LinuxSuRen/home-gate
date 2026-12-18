package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/linuxsuren/home-gate/internal/model"
)

const (
	faceMaxImage   = 5 << 20
	faceMaxSamples = 3
)

// faceConfig 是 face-recognition-server 对外 API 的接入配置。
// 人脸登录关闭时，登录页完全不展示入口。
type faceConfig struct {
	URL       string
	Token     string
	Threshold float64
	Margin    float64
	Enabled   bool
}

func settingFloat(s *Server, key string, def float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s.db.GetSetting(key)), 64)
	if err != nil || v <= 0 || v > 1 {
		return def
	}
	return v
}

func (s *Server) faceConfig() faceConfig {
	rawURL := strings.TrimSpace(s.db.GetSetting("face_server_url"))
	cfg := faceConfig{
		URL:       strings.TrimRight(rawURL, "/"),
		Token:     s.db.GetSetting("face_api_token"),
		Threshold: settingFloat(s, "face_threshold", 0.45),
		Margin:    settingFloat(s, "face_margin", 0.05),
	}
	cfg.Enabled = s.db.GetSetting("face_login_enabled") == "true" && cfg.URL != "" && cfg.Token != ""
	return cfg
}

func normalizeFaceURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("人脸服务地址格式不正确，应形如 http://192.168.1.10:8090")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("人脸服务地址仅支持 http/https")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("人脸服务地址不能包含查询参数")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// ---- 公开探测 / 登录 ----

func (s *Server) handleFaceEnabled(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"enabled": s.faceConfig().Enabled,
	}})
}

func (s *Server) handleFaceLogin(w http.ResponseWriter, r *http.Request) {
	cfg := s.faceConfig()
	if !cfg.Enabled {
		apiError(w, http.StatusNotImplemented, "face_disabled", "人脸登录未启用")
		return
	}
	if !s.faceLimit.allow(clientIP(r)) {
		apiError(w, http.StatusTooManyRequests, "face_rate_limited", "尝试次数过多，请稍后再试")
		return
	}
	image, contentType, err := readFaceImage(w, r)
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_image", err.Error())
		return
	}
	matches, err := s.faceIdentify(r.Context(), cfg, image, contentType)
	if err != nil {
		s.db.Audit("face", "login_failed", "识别服务不可用", clientIP(r))
		apiError(w, http.StatusBadGateway, "face_unavailable", "人脸服务暂不可用，请使用密码登录")
		return
	}
	if len(matches) == 0 {
		s.db.Audit("face", "login_failed", "未识别到人脸", clientIP(r))
		apiError(w, http.StatusUnauthorized, "face_no_match", "未识别到人脸，请重试")
		return
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].Similarity > matches[j].Similarity })
	top := matches[0]
	if top.Similarity < cfg.Threshold {
		s.db.Audit("face", "login_failed", "相似度不足", clientIP(r))
		apiError(w, http.StatusUnauthorized, "face_below_threshold", "人脸未匹配，请重试")
		return
	}
	if len(matches) > 1 && top.Similarity-matches[1].Similarity < cfg.Margin {
		s.db.Audit("face", "login_failed", "匹配结果不唯一", clientIP(r))
		apiError(w, http.StatusUnauthorized, "face_ambiguous", "无法唯一确认身份，请调整姿势后重试")
		return
	}

	uid, err := faceUserID(top.EmployeeNo)
	if err != nil {
		s.db.Audit("face", "login_failed", "subject 无法映射", clientIP(r))
		apiError(w, http.StatusUnauthorized, "face_no_match", "人脸未匹配，请重试")
		return
	}
	u, err := s.db.FindUserByID(uid)
	if err != nil || !u.Active {
		s.db.Audit("face", "login_failed", "账号不存在或已禁用", clientIP(r))
		apiError(w, http.StatusForbidden, "account_disabled", "账号不存在或已禁用")
		return
	}
	if u.HasGroup("admin") {
		s.db.Audit(u.Username, "login_failed", "管理员禁止人脸登录", clientIP(r))
		apiError(w, http.StatusForbidden, "face_admin_forbidden", "管理员账号不允许人脸登录，请使用密码登录")
		return
	}
	if u.MustChangePasswd {
		apiError(w, http.StatusForbidden, "password_change_required", "请先登录并修改初始密码后再使用人脸登录")
		return
	}
	ttl := s.sessionTTL()
	sess, err := s.db.CreateSession(u.ID, clientIP(r), ttl)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "创建会话失败")
		return
	}
	s.db.Audit(u.Username, "login", "人脸登录", clientIP(r))
	s.setSessionCookie(w, r, sess.ID, ttl)
	writeJSON(w, http.StatusOK, map[string]any{"data": briefForRequest(r, u)})
}

// ---- 登录后的人脸录入 / 状态 ----

func (s *Server) handleFaceStatus(w http.ResponseWriter, r *http.Request, u *model.User) {
	cfg := s.faceConfig()
	if !cfg.Enabled {
		writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"enabled": false}})
		return
	}
	if u.HasGroup("admin") {
		writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
			"enabled": true, "allowed": false, "reason": "admin_forbidden",
		}})
		return
	}
	status, err := s.faceSubjectStatus(r.Context(), cfg, faceSubject(u))
	if err != nil {
		apiError(w, http.StatusBadGateway, "face_unavailable", "人脸服务暂不可用，请稍后重试")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"enabled": true, "allowed": true,
		"enrolled": status.Enrolled, "sample_count": status.SampleCount, "name": status.Name,
	}})
}

func (s *Server) handleFaceEnroll(w http.ResponseWriter, r *http.Request, u *model.User) {
	cfg := s.faceConfig()
	if !cfg.Enabled {
		apiError(w, http.StatusNotImplemented, "face_disabled", "人脸登录未启用")
		return
	}
	if u.HasGroup("admin") {
		apiError(w, http.StatusForbidden, "face_admin_forbidden", "管理员账号不允许录入人脸")
		return
	}
	if err := r.ParseMultipartForm(faceMaxImage * faceMaxSamples); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request", "请提交人脸图片")
		return
	}
	defer r.MultipartForm.RemoveAll()
	files := r.MultipartForm.File["image"]
	if len(files) == 0 {
		apiError(w, http.StatusBadRequest, "invalid_request", "缺少人脸图片")
		return
	}
	if len(files) > faceMaxSamples {
		files = files[:faceMaxSamples]
	}
	name := strings.TrimSpace(u.Name)
	if name == "" {
		name = u.Username
	}
	subject := faceSubject(u)
	for _, header := range files {
		file, err := header.Open()
		if err != nil {
			apiError(w, http.StatusBadRequest, "invalid_image", "无法读取人脸图片")
			return
		}
		image, contentType, err := readFaceImageFile(file)
		file.Close()
		if err != nil {
			apiError(w, http.StatusBadRequest, "invalid_image", err.Error())
			return
		}
		if err := s.faceEnroll(r.Context(), cfg, subject, name, image, contentType); err != nil {
			apiError(w, http.StatusBadGateway, "face_enroll_failed", "人脸录入失败，请重试")
			return
		}
	}
	s.db.Audit(u.Username, "face_enroll", fmt.Sprintf("录入 %d 张人脸", len(files)), clientIP(r))
	status, _ := s.faceSubjectStatus(r.Context(), cfg, subject)
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"enrolled": status.Enrolled, "sample_count": status.SampleCount,
	}})
}

func (s *Server) handleFaceDelete(w http.ResponseWriter, r *http.Request, u *model.User) {
	cfg := s.faceConfig()
	if !cfg.Enabled {
		apiError(w, http.StatusNotImplemented, "face_disabled", "人脸登录未启用")
		return
	}
	if u.HasGroup("admin") {
		apiError(w, http.StatusForbidden, "face_admin_forbidden", "管理员账号不允许操作人脸")
		return
	}
	if err := s.faceDeleteSubject(r.Context(), cfg, faceSubject(u)); err != nil {
		apiError(w, http.StatusBadGateway, "face_delete_failed", "移除人脸失败，请稍后重试")
		return
	}
	s.db.Audit(u.Username, "face_delete", "移除人脸", clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"data": "ok"})
}

// ---- 图片与 face-recognition-server 调用 ----

func readFaceImage(w http.ResponseWriter, r *http.Request) ([]byte, string, error) {
	r.Body = http.MaxBytesReader(w, r.Body, faceMaxImage+1<<20)
	if err := r.ParseMultipartForm(faceMaxImage); err != nil {
		return nil, "", fmt.Errorf("请提交人脸图片")
	}
	file, header, err := r.FormFile("image")
	if err != nil {
		return nil, "", fmt.Errorf("缺少人脸图片")
	}
	defer file.Close()
	_ = header
	image, contentType, err := readFaceImageFile(file)
	if err != nil {
		return nil, "", err
	}
	if r.MultipartForm != nil {
		_ = r.MultipartForm.RemoveAll()
	}
	return image, contentType, nil
}

func readFaceImageFile(file multipart.File) ([]byte, string, error) {
	data, err := io.ReadAll(io.LimitReader(file, faceMaxImage+1))
	if err != nil || len(data) == 0 {
		return nil, "", fmt.Errorf("无法读取人脸图片")
	}
	if len(data) > faceMaxImage {
		return nil, "", fmt.Errorf("人脸图片不能超过 5MB")
	}
	contentType := http.DetectContentType(data)
	if contentType != "image/jpeg" && contentType != "image/png" {
		return nil, "", fmt.Errorf("仅支持 JPEG/PNG 图片")
	}
	return data, contentType, nil
}

func faceSubject(u *model.User) string { return fmt.Sprintf("hg-%d", u.ID) }

func faceUserID(subject string) (uint, error) {
	if !strings.HasPrefix(subject, "hg-") {
		return 0, fmt.Errorf("invalid subject")
	}
	id, err := strconv.ParseUint(strings.TrimPrefix(subject, "hg-"), 10, 32)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("invalid subject")
	}
	return uint(id), nil
}

type faceMatch struct {
	EmployeeID int64   `json:"employee_id"`
	EmployeeNo string  `json:"employee_no"`
	Name       string  `json:"name"`
	Similarity float64 `json:"similarity"`
}

type faceSubjectStatus = struct {
	Subject     string `json:"subject"`
	Enrolled    bool   `json:"enrolled"`
	SampleCount int    `json:"sample_count"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
}

func (s *Server) faceIdentify(ctx context.Context, cfg faceConfig, image []byte, contentType string) ([]faceMatch, error) {
	var out struct {
		FaceCount int         `json:"face_count"`
		Matches   []faceMatch `json:"matches"`
	}
	if err := s.facePostImage(ctx, cfg, "/api/v1/identify", image, contentType, nil, &out); err != nil {
		return nil, err
	}
	return out.Matches, nil
}

func (s *Server) faceEnroll(ctx context.Context, cfg faceConfig, subject, name string, image []byte, contentType string) error {
	var out map[string]any
	return s.facePostImage(ctx, cfg, "/api/v1/enroll", image, contentType, map[string]string{
		"subject": subject, "name": name,
	}, &out)
}

func (s *Server) faceSubjectStatus(ctx context.Context, cfg faceConfig, subject string) (faceSubjectStatus, error) {
	var out faceSubjectStatus
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		cfg.URL+"/api/v1/subjects/"+url.PathEscape(subject), nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Accept", "application/json")
	resp, err := directHTTPClient().Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("face status: %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return out, err
	}
	return out, nil
}

func (s *Server) faceDeleteSubject(ctx context.Context, cfg faceConfig, subject string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete,
		cfg.URL+"/api/v1/subjects/"+url.PathEscape(subject), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := directHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("face delete: %d", resp.StatusCode)
	}
	return nil
}

func (s *Server) facePostImage(ctx context.Context, cfg faceConfig, path string, image []byte, contentType string, fields map[string]string, out any) error {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range fields {
		_ = writer.WriteField(key, value)
	}
	part, err := writer.CreateFormFile("image", "face.jpg")
	if err != nil {
		return err
	}
	if _, err := part.Write(image); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL+path, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := directHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("face api %s: %d", path, resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
			return err
		}
	}
	return nil
}

// directHTTPClient 不走 home-gate 的 GitHub 代理：人脸服务是局域网内部服务。
func directHTTPClient() *http.Client {
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
}

// faceLimiter 限制同一来源的人脸登录尝试次数，降低 1:N 撞脸和暴力尝试风险。
type faceLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
}

const (
	faceRateWindow = time.Minute
	faceRateLimit  = 10
)

func newFaceLimiter() *faceLimiter {
	return &faceLimiter{attempts: map[string][]time.Time{}}
}

func (l *faceLimiter) allow(ip string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	entries := l.attempts[ip]
	kept := entries[:0]
	for _, at := range entries {
		if now.Sub(at) < faceRateWindow {
			kept = append(kept, at)
		}
	}
	if len(kept) >= faceRateLimit {
		l.attempts[ip] = kept
		return false
	}
	l.attempts[ip] = append(kept, now)
	return true
}
