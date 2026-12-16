package httpserver

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// normalizeProxyURL 校验并规整管理端填写的代理地址。
// 仅支持 http/https 代理；账号密码独立存储，不允许写在 URL 里。
func normalizeProxyURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("代理地址格式不正确，应形如 http://192.168.1.10:7890")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("代理仅支持 http/https")
	}
	if u.User != nil {
		return "", fmt.Errorf("代理地址不要包含用户名密码，请分别填写")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("代理地址不能包含路径或参数")
	}
	return u.Scheme + "://" + u.Host, nil
}

// httpProxy 返回当前配置的代理地址；未配置或配置无效时返回 nil。
func (s *Server) httpProxy() (*url.URL, error) {
	raw, err := normalizeProxyURL(s.db.GetSetting("http_proxy_url"))
	if err != nil || raw == "" {
		return nil, err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	user := strings.TrimSpace(s.db.GetSetting("http_proxy_user"))
	pass := s.db.GetSetting("http_proxy_pass")
	if user != "" {
		if pass != "" {
			u.User = url.UserPassword(user, pass)
		} else {
			u.User = url.User(user)
		}
	}
	return u, nil
}

// newOutboundClient 创建访问第三方服务（GitHub / 飞书 / 自更新）的 HTTP 客户端。
// 管理端配置了代理时优先使用；否则沿用系统环境变量里的 HTTP(S)_PROXY。
func (s *Server) newOutboundClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxy, err := s.httpProxy(); err == nil && proxy != nil {
		transport.Proxy = http.ProxyURL(proxy)
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}
