package httpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPProxySettings(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	adminHdr := loginAdmin(t, h)

	w, _ := doJSON(t, h, "PUT", "/api/admin/settings",
		`{"http_proxy_url":"192.168.1.10:7890","http_proxy_username":"proxyuser","http_proxy_password":"proxypass"}`, adminHdr)
	if w.Code != http.StatusOK {
		t.Fatalf("save proxy: %d %s", w.Code, w.Body.String())
	}
	w, out := doJSON(t, h, "GET", "/api/admin/settings", "", adminHdr)
	data := out["data"].(map[string]any)
	if data["http_proxy_url"] != "http://192.168.1.10:7890" {
		t.Fatalf("proxy url = %v", data["http_proxy_url"])
	}
	if data["http_proxy_username"] != "proxyuser" || data["http_proxy_enabled"] != true || data["http_proxy_password_set"] != true {
		t.Fatalf("proxy settings = %v", data)
	}
	if strings.Contains(w.Body.String(), "proxypass") {
		t.Fatal("proxy password must not be returned")
	}

	proxy, err := s.httpProxy()
	if err != nil || proxy == nil {
		t.Fatalf("httpProxy: %v %v", proxy, err)
	}
	if proxy.Scheme != "http" || proxy.Host != "192.168.1.10:7890" {
		t.Fatalf("proxy = %v", proxy)
	}
	if proxy.User == nil || proxy.User.Username() != "proxyuser" {
		t.Fatalf("proxy user = %v", proxy.User)
	}
	if pass, _ := proxy.User.Password(); pass != "proxypass" {
		t.Fatalf("proxy password mismatch")
	}

	// 非法地址被拒绝
	if w, _ := doJSON(t, h, "PUT", "/api/admin/settings",
		`{"http_proxy_url":"ftp://192.168.1.10:21"}`, adminHdr); w.Code != http.StatusBadRequest {
		t.Fatalf("ftp proxy should 400, got %d", w.Code)
	}
	if w, _ := doJSON(t, h, "PUT", "/api/admin/settings",
		`{"http_proxy_url":"http://user:pass@192.168.1.10:7890"}`, adminHdr); w.Code != http.StatusBadRequest {
		t.Fatalf("proxy with userinfo should 400, got %d", w.Code)
	}

	// 留空停用并清理凭据
	if w, _ := doJSON(t, h, "PUT", "/api/admin/settings", `{"http_proxy_url":""}`, adminHdr); w.Code != http.StatusOK {
		t.Fatalf("clear proxy: %d", w.Code)
	}
	proxy, err = s.httpProxy()
	if err != nil || proxy != nil {
		t.Fatalf("proxy after clear = %v %v", proxy, err)
	}
	_, out = doJSON(t, h, "GET", "/api/admin/settings", "", adminHdr)
	data = out["data"].(map[string]any)
	if data["http_proxy_enabled"] != false || data["http_proxy_password_set"] != false {
		t.Fatalf("proxy after clear = %v", data)
	}
}

func TestOutboundClientUsesHTTPProxy(t *testing.T) {
	s := newTestServer(t)
	var hit bool
	var gotHost string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		gotHost = r.Host
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer proxy.Close()
	if err := s.db.SetSetting("http_proxy_url", proxy.URL); err != nil {
		t.Fatal(err)
	}

	client := s.newOutboundClient(5 * time.Second)
	resp, err := client.Get("http://example.invalid/health")
	if err != nil {
		t.Fatalf("request via proxy: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if !hit || gotHost != "example.invalid" {
		t.Fatalf("proxy not used: hit=%v host=%q", hit, gotHost)
	}
}
