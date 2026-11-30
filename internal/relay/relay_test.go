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
	if _, ok := r.Lookup("gate.example.com:443"); !ok {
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
		if _, ok := relaySrv.Registry().Lookup("media.example.com"); ok {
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
	if code, _ := get("unknown.example.com", "/"); code != http.StatusBadGateway {
		t.Errorf("unknown host: got %d", code)
	}
}
