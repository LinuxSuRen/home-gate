package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/linuxsuren/home-gate/internal/model"
)

// mockGithub 模拟 GitHub 的 OAuth / Device Flow / 用户接口。
type mockGithub struct {
	mu    sync.Mutex
	polls int
}

func newMockGithub(t *testing.T) (*httptest.Server, *mockGithub) {
	t.Helper()
	m := &mockGithub{}
	mux := http.NewServeMux()

	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}

	mux.HandleFunc("/login/device/code", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("device code method = %s", r.Method)
		}
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "test-client" {
			t.Errorf("device code client_id = %q", r.Form.Get("client_id"))
		}
		writeJSON(w, map[string]any{
			"device_code": "device-secret", "user_code": "ABCD-1234",
			"verification_uri": "https://github.com/login/device",
			"expires_in":       900, "interval": 5,
		})
	})

	mux.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("grant_type") == "urn:ietf:params:oauth:grant-type:device_code" {
			if r.Form.Get("client_id") != "test-client" || r.Form.Get("device_code") != "device-secret" {
				t.Errorf("device token params = %v", r.Form)
			}
			m.mu.Lock()
			m.polls++
			n := m.polls
			m.mu.Unlock()
			if n == 1 {
				writeJSON(w, map[string]string{"error": "authorization_pending"})
				return
			}
			writeJSON(w, map[string]string{"access_token": "gho_test", "token_type": "bearer"})
			return
		}
		if r.Form.Get("code") == "good-code" && r.Form.Get("client_secret") == "test-secret" {
			writeJSON(w, map[string]string{"access_token": "gho_test", "token_type": "bearer"})
			return
		}
		writeJSON(w, map[string]string{"error": "bad_verification_code"})
	})

	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gho_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{
			"id": 424242, "login": "octocat", "name": "Octo Cat", "email": nil,
		})
	})

	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gho_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeJSON(w, []map[string]any{
			{"email": "octo@example.com", "primary": true, "verified": true},
		})
	})

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, m
}

func enableTestGithub(t *testing.T, s *Server, mode string) {
	t.Helper()
	if err := s.db.SetSetting("github_client_id", "test-client"); err != nil {
		t.Fatal(err)
	}
	if err := s.db.SetSetting("github_client_secret", "test-secret"); err != nil {
		t.Fatal(err)
	}
	if err := s.db.SetSetting("github_mode", mode); err != nil {
		t.Fatal(err)
	}
}

func TestGithubDisabled(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()

	w, out := doJSON(t, h, "GET", "/api/auth/github/enabled", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("github enabled: %d", w.Code)
	}
	data := out["data"].(map[string]any)
	if data["enabled"] != false || data["mode"] != "device" {
		t.Fatalf("disabled probe = %v", data)
	}
	for _, path := range []string{"/api/auth/github/start", "/api/auth/github/device/start"} {
		method := "GET"
		if strings.Contains(path, "device") {
			method = "POST"
		}
		if w, _ := doJSON(t, h, method, path, "", nil); w.Code != http.StatusNotImplemented {
			t.Fatalf("%s should 501, got %d", path, w.Code)
		}
	}
}

func TestGithubDeviceLogin(t *testing.T) {
	s := newTestServer(t)
	gh, _ := newMockGithub(t)
	s.githubOAuth, s.githubAPI = gh.URL, gh.URL
	enableTestGithub(t, s, "device")
	h := s.Handler()

	_, out := doJSON(t, h, "GET", "/api/auth/github/enabled", "", nil)
	data := out["data"].(map[string]any)
	if data["enabled"] != true || data["mode"] != "device" {
		t.Fatalf("probe = %v", data)
	}

	w, out := doJSON(t, h, "POST", "/api/auth/github/device/start", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("device start: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "device-secret") {
		t.Fatalf("device_code leaked to client: %s", w.Body.String())
	}
	start := out["data"].(map[string]any)
	flowID, _ := start["id"].(string)
	if flowID == "" || start["user_code"] != "ABCD-1234" {
		t.Fatalf("device start data = %v", start)
	}
	if start["verification_uri"] != "https://github.com/login/device" {
		t.Fatalf("verification_uri = %v", start["verification_uri"])
	}

	w, out = doJSON(t, h, "POST", "/api/auth/github/device/poll", `{"id":"`+flowID+`"}`, nil)
	if w.Code != http.StatusOK || out["data"].(map[string]any)["status"] != "pending" {
		t.Fatalf("first poll: %d %s", w.Code, w.Body.String())
	}

	w, out = doJSON(t, h, "POST", "/api/auth/github/device/poll", `{"id":"`+flowID+`"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("second poll: %d %s", w.Code, w.Body.String())
	}
	done := out["data"].(map[string]any)
	if done["status"] != "ok" {
		t.Fatalf("second poll status = %v", done["status"])
	}
	user := done["user"].(map[string]any)
	if user["username"] != "octocat" || user["github"] != true {
		t.Fatalf("user = %v", user)
	}
	groupNames := user["groups"].([]any)
	if len(groupNames) != 1 || groupNames[0] != "view" {
		t.Fatalf("groups = %v", groupNames)
	}
	cookie := strings.Split(w.Header().Get("Set-Cookie"), ";")[0]
	if !strings.HasPrefix(cookie, sessionCookie+"=") {
		t.Fatalf("missing session cookie: %q", cookie)
	}

	// 会话可用
	_, me := doJSON(t, h, "GET", "/api/auth/me", "", map[string]string{"Cookie": cookie})
	meUser := me["data"].(map[string]any)
	if meUser["username"] != "octocat" || meUser["github"] != true {
		t.Fatalf("me = %v", meUser)
	}
	if meUser["email"] != "octo@example.com" {
		t.Fatalf("email = %v", meUser["email"])
	}

	// 再次登录复用同一账号（按 GitHub ID 匹配）
	var count int64
	s.db.Model(&model.User{}).Where("github_id = ?", "424242").Count(&count)
	if count != 1 {
		t.Fatalf("github users = %d, want 1", count)
	}
	_, out = doJSON(t, h, "POST", "/api/auth/github/device/start", "", nil)
	flowID = out["data"].(map[string]any)["id"].(string)
	if w, _ := doJSON(t, h, "POST", "/api/auth/github/device/poll", `{"id":"`+flowID+`"}`, nil); w.Code != http.StatusOK {
		t.Fatalf("relogin poll: %d %s", w.Code, w.Body.String())
	}
	s.db.Model(&model.User{}).Where("github_id = ?", "424242").Count(&count)
	if count != 1 {
		t.Fatalf("github users after relogin = %d, want 1", count)
	}
}

func TestGithubOAuthCallback(t *testing.T) {
	s := newTestServer(t)
	gh, _ := newMockGithub(t)
	s.githubOAuth, s.githubAPI = gh.URL, gh.URL
	enableTestGithub(t, s, "oauth")
	h := s.Handler()

	req := httptest.NewRequest("GET", "/api/auth/github/start?next=/apps", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(loc.String(), gh.URL+"/login/oauth/authorize?") {
		t.Fatalf("authorize location = %s", loc)
	}
	q := loc.Query()
	if q.Get("client_id") != "test-client" || q.Get("state") == "" {
		t.Fatalf("authorize query = %v", q)
	}
	if q.Get("redirect_uri") != testIssuer+"/api/auth/github/callback" {
		t.Fatalf("redirect_uri = %q", q.Get("redirect_uri"))
	}

	// state 不合法 → 回登录页并提示
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/auth/github/callback?code=good-code&state=bad", nil))
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/login?github_error=1") {
		t.Fatalf("bad state callback: %d %s", rec.Code, rec.Header().Get("Location"))
	}

	// 正常回调
	cb := "/api/auth/github/callback?code=good-code&state=" + url.QueryEscape(q.Get("state"))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", cb, nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/apps" {
		t.Fatalf("callback: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	cookie := strings.Split(rec.Header().Get("Set-Cookie"), ";")[0]
	_, me := doJSON(t, h, "GET", "/api/auth/me", "", map[string]string{"Cookie": cookie})
	if me["data"].(map[string]any)["username"] != "octocat" {
		t.Fatalf("me after oauth = %v", me)
	}

	// 回调模式分支：设备码接口不可用
	if w, _ := doJSON(t, h, "POST", "/api/auth/github/device/start", "", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("device start in oauth mode: %d", w.Code)
	}
}

func TestGithubSettings(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	adminHdr := loginAdmin(t, h)

	w, _ := doJSON(t, h, "PUT", "/api/admin/settings",
		`{"github_client_id":"Iv1.test","github_client_secret":"secret","github_mode":"device"}`, adminHdr)
	if w.Code != http.StatusOK {
		t.Fatalf("save github settings: %d %s", w.Code, w.Body.String())
	}
	w, out := doJSON(t, h, "GET", "/api/admin/settings", "", adminHdr)
	if w.Code != http.StatusOK {
		t.Fatalf("get settings: %d", w.Code)
	}
	data := out["data"].(map[string]any)
	if data["github_client_id"] != "Iv1.test" || data["github_mode"] != "device" || data["github_enabled"] != true {
		t.Fatalf("settings = %v", data)
	}
	if _, ok := data["github_client_secret"]; ok {
		t.Fatal("client secret must not be returned")
	}
	if w.Body.Len() > 0 && strings.Contains(w.Body.String(), "secret") {
		t.Fatal("settings response leaks secret")
	}

	// 已保存 secret 时，切到 OAuth 模式仍然启用
	_, _ = doJSON(t, h, "PUT", "/api/admin/settings",
		`{"github_client_id":"Iv1.test","github_mode":"oauth"}`, adminHdr)
	w, out = doJSON(t, h, "GET", "/api/auth/github/enabled", "", nil)
	if data := out["data"].(map[string]any); data["enabled"] != true {
		t.Fatalf("oauth with stored secret should be enabled: %v", data)
	}
}

func TestGithubOAuthRequiresSecret(t *testing.T) {
	s := newTestServer(t)
	_ = s.db.SetSetting("github_client_id", "Iv1.test")
	_ = s.db.SetSetting("github_mode", "oauth")
	_, out := doJSON(t, s.Handler(), "GET", "/api/auth/github/enabled", "", nil)
	data := out["data"].(map[string]any)
	if data["enabled"] != false || data["mode"] != "oauth" {
		t.Fatalf("oauth without secret = %v", data)
	}
}
