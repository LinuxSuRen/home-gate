package httpserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	selfSignedCertFile = "selfsigned.crt"
	selfSignedKeyFile  = "selfsigned.key"
	selfSignedValidity = 365 * 24 * time.Hour
)

// EnsureSelfSignedCert 生成（或复用）home-gate 自用的自签名证书。
// 证书会包含 localhost、主机名、本机所有网卡 IP，以及 extra 中出现的
// 主机名（例如 -issuer 的域名）。登录页的摄像头需要 HTTPS，开启 HTTPS
// 后即可直接使用，无需用户自己准备证书。
func EnsureSelfSignedCert(dir string, extra ...string) (certFile, keyFile string, err error) {
	certFile = filepath.Join(dir, selfSignedCertFile)
	keyFile = filepath.Join(dir, selfSignedKeyFile)
	dnsNames, ips := certIdentities(extra...)

	if cert, loadErr := loadLeaf(certFile); loadErr == nil {
		if _, keyErr := os.Stat(keyFile); keyErr == nil &&
			certCovers(cert, dnsNames, ips) && time.Until(cert.NotAfter) > 7*24*time.Hour {
			return certFile, keyFile, nil
		}
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return "", "", err
	}
	commonName := "home-gate"
	if len(dnsNames) > 0 {
		commonName = dnsNames[0]
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName, Organization: []string{"home-gate"}},
		NotBefore:             time.Now().Add(-5 * time.Minute),
		NotAfter:              time.Now().Add(selfSignedValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return "", "", err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", "", err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		return "", "", err
	}
	return certFile, keyFile, nil
}

func certIdentities(extra ...string) ([]string, []net.IP) {
	dns := map[string]bool{"localhost": true}
	ips := map[string]net.IP{"127.0.0.1": net.ParseIP("127.0.0.1"), "::1": net.ParseIP("::1")}
	if hostname, err := os.Hostname(); err == nil && strings.TrimSpace(hostname) != "" {
		dns[strings.TrimSpace(hostname)] = true
	}
	for _, item := range extra {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if strings.Contains(item, "://") {
			if u, err := url.Parse(item); err == nil {
				item = u.Hostname()
			}
		}
		item = strings.Trim(item, "[]")
		if ip := net.ParseIP(item); ip != nil {
			ips[ip.String()] = ip
		} else if item != "" {
			dns[item] = true
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP
			if ip == nil || ip.IsUnspecified() {
				continue
			}
			ips[ip.String()] = ip
		}
	}
	dnsList := make([]string, 0, len(dns))
	for name := range dns {
		dnsList = append(dnsList, name)
	}
	ipList := make([]net.IP, 0, len(ips))
	for _, ip := range ips {
		ipList = append(ipList, ip)
	}
	return dnsList, ipList
}

func loadLeaf(path string) (*x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("invalid certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}

func certCovers(cert *x509.Certificate, dnsNames []string, ips []net.IP) bool {
	for _, name := range dnsNames {
		if err := cert.VerifyHostname(name); err != nil {
			return false
		}
	}
	for _, ip := range ips {
		if err := cert.VerifyHostname(ip.String()); err != nil {
			return false
		}
	}
	return true
}

// HTTPSRedirectHandler 把所有 HTTP 请求重定向到 HTTPS。
func HTTPSRedirectHandler(httpsPort int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := requestHost(r.Host)
		authority := host
		if ip := net.ParseIP(host); ip != nil && strings.Contains(host, ":") {
			authority = "[" + host + "]"
		}
		if httpsPort != 443 {
			authority = net.JoinHostPort(host, strconv.Itoa(httpsPort))
		}
		target := "https://" + authority + r.URL.RequestURI()
		code := http.StatusMovedPermanently
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			code = http.StatusPermanentRedirect
		}
		http.Redirect(w, r, target, code)
	})
}

func requestHost(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return strings.Trim(hostport, "[]")
}
