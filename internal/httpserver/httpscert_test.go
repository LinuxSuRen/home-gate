package httpserver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureSelfSignedCert(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	certFile, keyFile, err := EnsureSelfSignedCert(dir, "https://gate.example.test:8443")
	if err != nil {
		t.Fatalf("ensure cert: %v", err)
	}
	if _, err := os.Stat(certFile); err != nil {
		t.Fatalf("cert file: %v", err)
	}
	if _, err := os.Stat(keyFile); err != nil {
		t.Fatalf("key file: %v", err)
	}
	cert, err := loadLeaf(certFile)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	for _, name := range []string{"localhost", "gate.example.test", "127.0.0.1"} {
		if err := cert.VerifyHostname(name); err != nil {
			t.Errorf("cert must cover %s: %v", name, err)
		}
	}
	firstSerial := cert.SerialNumber.String()
	if certFile2, _, err := EnsureSelfSignedCert(dir, "https://gate.example.test:8443"); err != nil || certFile2 != certFile {
		t.Fatalf("reuse cert: %v %q", err, certFile2)
	}
	cert2, _ := loadLeaf(certFile)
	if cert2.SerialNumber.String() != firstSerial {
		t.Fatal("valid cert should be reused")
	}
}

func TestHTTPSRedirectHandler(t *testing.T) {
	handler := HTTPSRedirectHandler(8443)
	req := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:8080/login?next=%2Fapps", nil)
	req.Host = "192.168.1.10:8080"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "https://192.168.1.10:8443/login?next=%2Fapps" {
		t.Fatalf("location = %q", got)
	}

	req = httptest.NewRequest(http.MethodPost, "http://gate.local:8080/api/auth/login", nil)
	req.Host = "gate.local:8080"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusPermanentRedirect {
		t.Fatalf("POST status = %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "https://gate.local:8443/api/auth/login" {
		t.Fatalf("POST location = %q", got)
	}
}
