package httpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/linuxsuren/home-gate/internal/model"
	"github.com/linuxsuren/home-gate/internal/store"
)

const (
	githubScope       = "read:user user:email"
	githubStateTTL    = 10 * time.Minute
	githubDeviceTTL   = 15 * time.Minute
	githubMinInterval = 5
)

// githubConfig GitHub 上游登录配置。
// device 模式（设备码）不需要公网回调地址，适合局域网部署；oauth 模式需要公网可达的回调。
type githubConfig struct {
	ClientID     string
	ClientSecret string
	Mode         string // device / oauth
}

func (c githubConfig) enabled() bool {
	return c.ClientID != "" && (c.Mode != "oauth" || c.ClientSecret != "")
}

func (s *Server) githubConfig() githubConfig {
	mode := strings.TrimSpace(s.db.GetSetting("github_mode"))
	if mode != "oauth" {
		mode = "device"
	}
	return githubConfig{
		ClientID:     strings.TrimSpace(s.db.GetSetting("github_client_id")),
		ClientSecret: s.db.GetSetting("github_client_secret"),
		Mode:         mode,
	}
}

// handleGithubEnabled 公开探测 GitHub 登录是否已配置，以及当前登录模式。
func (s *Server) handleGithubEnabled(w http.ResponseWriter, r *http.Request) {
	cfg := s.githubConfig()
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"enabled": cfg.enabled(), "mode": cfg.Mode,
	}})
}

// handleGithubStart 授权码模式：跳转 GitHub 授权页。
func (s *Server) handleGithubStart(w http.ResponseWriter, r *http.Request) {
	cfg := s.githubConfig()
	if !cfg.enabled() {
		apiError(w, http.StatusNotImplemented, "github_disabled", "GitHub 登录未配置")
		return
	}
	if cfg.Mode != "oauth" {
		apiError(w, http.StatusBadRequest, "github_mode_mismatch", "当前为设备码登录模式，请从登录页发起登录")
		return
	}
	state := store.RandomToken(24)
	if err := s.db.Create(&model.GithubState{
		State: state, ReturnTo: safeReturnTo(r.URL.Query().Get("next")),
		ExpiresAt: time.Now().Add(githubStateTTL),
	}).Error; err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "创建登录状态失败")
		return
	}
	q := url.Values{
		"client_id":    {cfg.ClientID},
		"redirect_uri": {s.baseURL(r) + "/api/auth/github/callback"},
		"scope":        {githubScope},
		"state":        {state},
	}
	http.Redirect(w, r, strings.TrimRight(s.githubOAuth, "/")+"/login/oauth/authorize?"+q.Encode(), http.StatusFound)
}

// handleGithubCallback 授权码模式回调：校验 state、换取 token、建立门户会话。
func (s *Server) handleGithubCallback(w http.ResponseWriter, r *http.Request) {
	cfg := s.githubConfig()
	if !cfg.enabled() || cfg.Mode != "oauth" {
		s.githubLoginFailed(w, r, "callback_invalid_mode")
		return
	}
	var st model.GithubState
	state := r.URL.Query().Get("state")
	if err := s.db.Where("state = ?", state).First(&st).Error; err != nil || time.Now().After(st.ExpiresAt) {
		s.githubLoginFailed(w, r, "invalid_state")
		return
	}
	s.db.Delete(&st)

	code := r.URL.Query().Get("code")
	if code == "" {
		s.githubLoginFailed(w, r, "missing_code")
		return
	}
	tok, err := s.githubExchangeCode(cfg, code, s.baseURL(r)+"/api/auth/github/callback")
	if err != nil {
		log.Printf("github oauth token: %v", err)
		s.githubLoginFailed(w, r, "token_exchange_failed")
		return
	}
	u, err := s.githubUserFromToken(r, tok.AccessToken)
	if err != nil {
		log.Printf("github userinfo: %v", err)
		s.githubLoginFailed(w, r, "userinfo_failed")
		return
	}
	if err := s.githubCreateSession(w, r, u, "GitHub 登录"); err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "创建会话失败")
		return
	}
	http.Redirect(w, r, st.ReturnTo, http.StatusFound)
}

// handleGithubDeviceStart 设备码模式：向 GitHub 申请 device_code，返回用户码给浏览器展示。
// device_code 不返回给前端，仅由服务端保管并用于轮询。
func (s *Server) handleGithubDeviceStart(w http.ResponseWriter, r *http.Request) {
	cfg := s.githubConfig()
	if !cfg.enabled() {
		apiError(w, http.StatusNotImplemented, "github_disabled", "GitHub 登录未配置")
		return
	}
	if cfg.Mode != "device" {
		apiError(w, http.StatusBadRequest, "github_mode_mismatch", "当前为 OAuth 回调模式")
		return
	}
	var dc struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	if err := s.githubPostForm(s.githubOAuth, "/login/device/code", url.Values{
		"client_id": {cfg.ClientID},
		"scope":     {githubScope},
	}, &dc); err != nil || dc.DeviceCode == "" || dc.UserCode == "" {
		log.Printf("github device code: %v", err)
		apiError(w, http.StatusBadGateway, "github_error", "无法连接 GitHub，请稍后重试")
		return
	}
	interval := dc.Interval
	if interval < githubMinInterval {
		interval = githubMinInterval
	}
	ttl := time.Duration(dc.ExpiresIn) * time.Second
	if ttl <= 0 || ttl > 30*time.Minute {
		ttl = githubDeviceTTL
	}
	flow := &model.GithubDeviceFlow{
		ID: store.RandomToken(24), DeviceCode: dc.DeviceCode,
		Interval: interval, ExpiresAt: time.Now().Add(ttl), CreatedAt: time.Now(),
	}
	if err := s.db.Create(flow).Error; err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "创建登录会话失败")
		return
	}
	verification := dc.VerificationURI
	if verification == "" {
		verification = "https://github.com/login/device"
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"id": flow.ID, "user_code": dc.UserCode, "verification_uri": verification,
		"expires_in": int(ttl.Seconds()), "interval": interval,
	}})
}

// handleGithubDevicePoll 设备码模式：浏览器轮询授权结果，成功后建立门户会话。
func (s *Server) handleGithubDevicePoll(w http.ResponseWriter, r *http.Request) {
	cfg := s.githubConfig()
	if !cfg.enabled() {
		apiError(w, http.StatusNotImplemented, "github_disabled", "GitHub 登录未配置")
		return
	}
	if cfg.Mode != "device" {
		apiError(w, http.StatusBadRequest, "github_mode_mismatch", "当前为 OAuth 回调模式")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := readJSONBody(r, &req); err != nil || req.ID == "" {
		apiError(w, http.StatusBadRequest, "invalid_request", "登录会话无效")
		return
	}
	var flow model.GithubDeviceFlow
	if err := s.db.First(&flow, "id = ?", req.ID).Error; err != nil {
		apiError(w, http.StatusBadRequest, "flow_not_found", "登录会话不存在或已过期，请重新发起")
		return
	}
	if time.Now().After(flow.ExpiresAt) {
		s.db.Delete(&flow)
		apiError(w, http.StatusBadRequest, "expired_token", "登录代码已过期，请重新发起")
		return
	}

	var tok githubTokenResp
	if err := s.githubPostForm(s.githubOAuth, "/login/oauth/access_token", url.Values{
		"client_id":   {cfg.ClientID},
		"device_code": {flow.DeviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}, &tok); err != nil {
		log.Printf("github device token: %v", err)
		apiError(w, http.StatusBadGateway, "github_error", "GitHub 登录失败，请稍后重试")
		return
	}
	switch tok.Error {
	case "authorization_pending":
		writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
			"status": "pending", "interval": flow.Interval,
		}})
		return
	case "slow_down":
		flow.Interval += 5
		s.db.Model(&flow).Update("interval", flow.Interval)
		writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
			"status": "slow_down", "interval": flow.Interval,
		}})
		return
	case "access_denied":
		s.db.Delete(&flow)
		apiError(w, http.StatusForbidden, "access_denied", "已取消 GitHub 授权")
		return
	case "expired_token":
		s.db.Delete(&flow)
		apiError(w, http.StatusBadRequest, "expired_token", "登录代码已过期，请重新发起")
		return
	case "device_flow_disabled":
		s.db.Delete(&flow)
		apiError(w, http.StatusBadRequest, "device_flow_disabled", "GitHub OAuth App 未启用 Device Flow，请在应用设置中开启")
		return
	case "":
		// 继续走登录
	default:
		log.Printf("github device token error: %s", tok.Error)
		apiError(w, http.StatusBadGateway, "github_error", "GitHub 登录失败，请稍后重试")
		return
	}
	if tok.AccessToken == "" {
		apiError(w, http.StatusBadGateway, "github_error", "GitHub 登录失败，请稍后重试")
		return
	}
	u, err := s.githubUserFromToken(r, tok.AccessToken)
	if err != nil {
		log.Printf("github userinfo: %v", err)
		apiError(w, http.StatusBadGateway, "github_error", "GitHub 登录失败，请稍后重试")
		return
	}
	if err := s.githubCreateSession(w, r, u, "GitHub 登录"); err != nil {
		apiError(w, http.StatusInternalServerError, "server_error", "创建会话失败")
		return
	}
	s.db.Delete(&flow)
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"status": "ok", "user": briefForRequest(r, u),
	}})
}

type githubTokenResp struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	Scope            string `json:"scope"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

func (s *Server) githubExchangeCode(cfg githubConfig, code, redirectURI string) (*githubTokenResp, error) {
	var tok githubTokenResp
	if err := s.githubPostForm(s.githubOAuth, "/login/oauth/access_token", url.Values{
		"client_id":     {cfg.ClientID},
		"client_secret": {cfg.ClientSecret},
		"code":          {code},
		"redirect_uri":  {redirectURI},
	}, &tok); err != nil {
		return nil, err
	}
	if tok.Error != "" || tok.AccessToken == "" {
		return nil, fmt.Errorf("github token: %s", tok.Error)
	}
	return &tok, nil
}

func (s *Server) githubPostForm(base, path string, form url.Values, v any) error {
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(base, "/")+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "home-gate")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("github http %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

func (s *Server) githubGetJSON(token, path string, v any) error {
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(s.githubAPI, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "home-gate")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("github api %s: %d", path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

type githubUserProfile struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

// githubUserFromToken 取 GitHub 用户并完成门户侧开户/匹配。
func (s *Server) githubUserFromToken(r *http.Request, token string) (*model.User, error) {
	var p githubUserProfile
	if err := s.githubGetJSON(token, "/user", &p); err != nil {
		return nil, err
	}
	if p.ID == 0 || p.Login == "" {
		return nil, fmt.Errorf("github user invalid")
	}
	if p.Email == "" {
		var emails []struct {
			Email    string `json:"email"`
			Primary  bool   `json:"primary"`
			Verified bool   `json:"verified"`
		}
		if err := s.githubGetJSON(token, "/user/emails", &emails); err == nil {
			for _, e := range emails {
				if e.Primary && e.Verified {
					p.Email = e.Email
					break
				}
			}
			if p.Email == "" {
				for _, e := range emails {
					if e.Verified {
						p.Email = e.Email
						break
					}
				}
			}
		}
	}
	return s.provisionGithubUser(r, p)
}

func (s *Server) provisionGithubUser(r *http.Request, p githubUserProfile) (*model.User, error) {
	externalID := strconv.FormatInt(p.ID, 10)
	if u, err := s.db.FindUserByGithub(externalID); err == nil {
		if !u.Active {
			return nil, fmt.Errorf("账号已禁用")
		}
		return u, nil
	}
	var viewGroup model.Group
	if err := s.db.Where("name = ?", "view").First(&viewGroup).Error; err != nil {
		return nil, err
	}
	username := sanitizeGithubUsername(p.Login)
	if username == "" {
		username = "github-" + externalID
	}
	base := username
	for i := 1; ; i++ {
		if _, err := s.db.FindUserByUsername(username); err != nil {
			break
		}
		username = fmt.Sprintf("%s%d", base, i)
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		name = p.Login
	}
	u := &model.User{
		Username: username, Name: name, Email: p.Email,
		GithubID: externalID, Active: true,
		Groups: []model.Group{viewGroup},
	}
	if err := s.db.Create(u).Error; err != nil {
		return nil, err
	}
	s.db.Audit(username, "auto_provision", "GitHub 首次登录自动开户", clientIP(r))
	return u, nil
}

func (s *Server) githubCreateSession(w http.ResponseWriter, r *http.Request, u *model.User, detail string) error {
	ttl := s.sessionTTL()
	sess, err := s.db.CreateSession(u.ID, clientIP(r), ttl)
	if err != nil {
		return err
	}
	s.db.Audit(u.Username, "login", detail, clientIP(r))
	s.setSessionCookie(w, r, sess.ID, ttl)
	return nil
}

func (s *Server) githubLoginFailed(w http.ResponseWriter, r *http.Request, detail string) {
	s.db.Audit("github", "login_failed", detail, clientIP(r))
	http.Redirect(w, r, "/login?github_error=1", http.StatusFound)
}

// sanitizeGithubUsername 保留 GitHub 登录名中的合法字符，避免污染本地用户名。
func sanitizeGithubUsername(login string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(login) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-.")
}
