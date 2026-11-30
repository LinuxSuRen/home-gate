package relay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type staticProvider []RouteDecl

func (p staticProvider) Routes() []RouteDecl { return []RouteDecl(p) }

func TestNormalizeHost(t *testing.T) {
	cases := map[string]string{
		"GATE.Example.COM:8080": "gate.example.com",
		" media.example.com. ":  "media.example.com",
		"https://bad.example":   "",
		"":                      "",
	}
	for in, want := range cases {
		if got := NormalizeHost(in); got != want {
			t.Errorf("NormalizeHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeRouteKey(t *testing.T) {
	cases := map[string]string{
		"115.190.122.223:7991": "115.190.122.223:7991",
		"GATE.Example.COM":     "gate.example.com",
		"gate.example.com:80":  "gate.example.com:80",
		"https://bad.example":  "",
		"host:abc":             "",
	}
	for in, want := range cases {
		if got := NormalizeRouteKey(in); got != want {
			t.Errorf("NormalizeRouteKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeTarget(t *testing.T) {
	if got, err := NormalizeTarget(""); err != nil || got != "self" {
		t.Fatalf("empty target: %q %v", got, err)
	}
	if got, err := NormalizeTarget("http://127.0.0.1:8096/"); err != nil || got != "http://127.0.0.1:8096" {
		t.Fatalf("http target: %q %v", got, err)
	}
	if _, err := NormalizeTarget("ftp://127.0.0.1"); err == nil {
		t.Fatal("ftp target should be rejected")
	}
	if _, err := NormalizeTarget("http://user@127.0.0.1"); err == nil {
		t.Fatal("userinfo should be rejected")
	}
}

func TestRegistryTokenAndHostRestriction(t *testing.T) {
	r := NewRegistry("secret", []string{"gate.example.com"})
	if _, err := r.Register(nil, "agent", "wrong", []RouteDecl{{Host: "gate.example.com", Target: "self"}}); err == nil {
		t.Fatal("wrong token should be rejected")
	}
	if _, err := r.Register(nil, "agent", "secret", []RouteDecl{{Host: "other.example.com", Target: "self"}}); err == nil {
		t.Fatal("host outside allowlist should be rejected")
	}
	if id, err := r.Register(nil, "home", "secret", []RouteDecl{{Host: "gate.example.com", Target: "self"}}); err != nil || id != "home" {
		t.Fatalf("register: %q %v", id, err)
	}
	if _, ok := r.Lookup("gate.example.com:443", "/"); !ok {
		t.Fatal("registered host should be routable with port stripped")
	}
}

func TestEndToEndTunnel(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "upstream:%s:%s", r.URL.RequestURI(), r.Host)
	}))
	defer upstream.Close()

	portal := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "portal:%s:%s", r.URL.RequestURI(), r.Host)
	})
	provider := staticProvider{
		{Host: "gate.example.com", Target: "self"},
		{Host: "media.example.com", Target: upstream.URL},
		{Host: "media.example.com:9443", Target: upstream.URL},
		{Host: "media.example.com", Path: "/tv", Target: upstream.URL},
		{Host: "media.example.com", Path: "/tv/api", Target: upstream.URL},
	}

	relaySrv := NewServer("secret", nil)
	ts := httptest.NewServer(relaySrv.Handler())
	defer ts.Close()
	relayURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/_gate/tunnel"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agent := NewAgent(relayURL, "secret", "home-gate", portal, provider)
	go func() { _ = agent.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := relaySrv.Registry().Lookup("media.example.com", "/"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("agent did not register routes in time")
		}
		time.Sleep(20 * time.Millisecond)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	get := func(host, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequest("GET", ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if code, body := get("gate.example.com", "/hello?x=1"); code != 200 || body != "portal:/hello?x=1:gate.example.com" {
		t.Errorf("self route: %d %q", code, body)
	}
	if code, body := get("media.example.com", "/video?id=7"); code != 200 || !strings.Contains(body, "upstream:/video?id=7:media.example.com") {
		t.Errorf("upstream route: %d %q", code, body)
	}
	if code, body := get("media.example.com:9443", "/port?id=9"); code != 200 || !strings.Contains(body, "upstream:/port?id=9:media.example.com:9443") {
		t.Errorf("port-specific route: %d %q", code, body)
	}
	if code, body := get("gate.example.com:7990", "/fallback"); code != 200 || body != "portal:/fallback:gate.example.com:7990" {
		t.Errorf("host-only fallback route: %d %q", code, body)
	}
	if code, body := get("media.example.com", "/tv/show?id=1"); code != 200 || !strings.Contains(body, "upstream:/show?id=1:media.example.com") {
		t.Errorf("path route should strip prefix: %d %q", code, body)
	}
	if code, body := get("media.example.com", "/tv/api/v1?x=2"); code != 200 || !strings.Contains(body, "upstream:/v1?x=2:media.example.com") {
		t.Errorf("longest path prefix should win: %d %q", code, body)
	}
	if code, _ := get("gate.example.com", "/api/admin/users"); code != http.StatusForbidden {
		t.Errorf("admin API via relay should be blocked: got %d", code)
	}
	if code, _ := get("gate.example.com", "/gate/api/admin/users"); code != http.StatusForbidden {
		t.Errorf("admin API behind path prefix should be blocked: got %d", code)
	}
	if code, _ := get("unknown.example.com", "/foo"); code != http.StatusBadGateway {
		t.Errorf("unknown host: got %d", code)
	}

	// 公网首页是只读卡片页，不代理到门户。
	resp, err := client.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	page, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(page), "代理路由") || strings.Contains(string(page), "127.0.0.1:") {
		t.Errorf("dashboard should be read-only and hide upstreams: %d %q", resp.StatusCode, page)
	}
	if !strings.Contains(string(page), "/tv/api") {
		t.Errorf("dashboard should list path routes: %q", page)
	}
}

func TestNormalizeRoutePath(t *testing.T) {
	cases := map[string]string{
		"":        "",
		"/":       "",
		"/media":  "/media",
		"/media/": "/media",
		"/a/b/":   "/a/b",
		"media":   "!error",
		"/x?q=1":  "!error",
		"/x#frag": "!error",
		"/x/*":    "!error",
	}
	for in, want := range cases {
		got, err := NormalizeRoutePath(in)
		if want == "!error" {
			if err == nil {
				t.Errorf("NormalizeRoutePath(%q) should fail, got %q", in, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("NormalizeRoutePath(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
}

func TestRewriteSubpath(t *testing.T) {
	cases := []struct {
		name, contentType, in, prefix, want string
	}{
		{
			name: "html", contentType: "text/html; charset=utf-8", prefix: "/pi",
			in:   `<script src="/assets/index.js"></script><link href='/logo.svg'>`,
			want: `<script src="/pi/assets/index.js"></script><link href='/pi/logo.svg'>`,
		},
		{
			name: "html already prefixed", contentType: "text/html", prefix: "/pi",
			in:   `<script src="/pi/assets/index.js"></script>`,
			want: `<script src="/pi/assets/index.js"></script>`,
		},
		{
			name: "js", contentType: "application/javascript", prefix: "/pi",
			in:   "fetch(`/api/login`);location.assign(`/oauth/logout`);imgsrc=`/logo.svg`;p=`/boot/firmware/config.txt`",
			want: "fetch(`/pi/api/login`);location.assign(`/pi/oauth/logout`);imgsrc=`/pi/logo.svg`;p=`/boot/firmware/config.txt`",
		},
		{
			name: "css", contentType: "text/css", prefix: "/pi",
			in:   `body{background:url(/bg.svg)}`,
			want: `body{background:url(/pi/bg.svg)}`,
		},
		{
			name: "json untouched", contentType: "application/json", prefix: "/pi",
			in:   `{"url":"/api/login"}`,
			want: `{"url":"/api/login"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(rewriteSubpath([]byte(tc.in), tc.contentType, tc.prefix)); got != tc.want {
				t.Errorf("rewriteSubpath() = %q, want %q", got, tc.want)
			}
		})
	}
}
