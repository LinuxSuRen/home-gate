package httpserver

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/linuxsuren/home-gate/internal/model"
)

func tinyFacePNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func faceMultipart(t *testing.T, path string, image []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, _ := writer.CreateFormFile("image", "face.png")
	_, _ = part.Write(image)
	_ = writer.Close()
	req := httptest.NewRequest(http.MethodPost, path, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func createFaceUser(t *testing.T, s *Server, h http.Handler, adminHdr map[string]string) uint {
	t.Helper()
	w, out := doJSON(t, h, "POST", "/api/admin/users",
		`{"username":"alice","password":"alice12345","name":"Alice","groups":["view"]}`, adminHdr)
	if w.Code != http.StatusOK {
		t.Fatalf("create user: %d %s", w.Code, w.Body.String())
	}
	id := uint(out["data"].(map[string]any)["id"].(float64))
	if err := s.db.Model(&model.User{}).Where("id = ?", id).Update("must_change_passwd", false).Error; err != nil {
		t.Fatal(err)
	}
	return id
}

func newFaceMock(t *testing.T, employeeNo string, similarity float64) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/identify", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer face_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		matches := []map[string]any{{"employee_id": 1, "employee_no": employeeNo, "name": "Alice", "similarity": similarity}}
		if employeeNo == "hg-many" {
			matches = append(matches, map[string]any{"employee_id": 2, "employee_no": "hg-99", "similarity": similarity - 0.01})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"face_count": 1, "matches": matches})
	})
	mux.HandleFunc("/api/v1/enroll", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer face_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = r.ParseMultipartForm(1 << 20)
		if r.FormValue("subject") == "" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sample_count":1}`))
	})
	mux.HandleFunc("/api/v1/subjects/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer face_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(`{"subject":"hg-2","enrolled":true,"sample_count":2,"name":"Alice","enabled":true}`))
	})
	return httptest.NewServer(mux)
}

func enableFace(t *testing.T, h http.Handler, adminHdr map[string]string, faceURL string) {
	t.Helper()
	body := `{"face_login_enabled":true,"face_server_url":"` + faceURL + `","face_api_token":"face_test","face_threshold":0.45,"face_margin":0.05}`
	w, _ := doJSON(t, h, "PUT", "/api/admin/settings", body, adminHdr)
	if w.Code != http.StatusOK {
		t.Fatalf("enable face: %d %s", w.Code, w.Body.String())
	}
}

func TestFaceLogin(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	adminHdr := loginAdmin(t, h)
	uid := createFaceUser(t, s, h, adminHdr)
	mock := newFaceMock(t, "hg-"+itoa(uid), 0.91)
	defer mock.Close()
	enableFace(t, h, adminHdr, mock.URL)

	w, out := doJSON(t, h, "GET", "/api/auth/face/enabled", "", nil)
	if w.Code != http.StatusOK || out["data"].(map[string]any)["enabled"] != true {
		t.Fatalf("face enabled probe = %v", out)
	}

	req := faceMultipart(t, "/api/auth/face/login", tinyFacePNG(t))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("face login: %d %s", rec.Code, rec.Body.String())
	}
	cookie := strings.Split(rec.Header().Get("Set-Cookie"), ";")[0]
	_, me := doJSON(t, h, "GET", "/api/auth/me", "", map[string]string{"Cookie": cookie})
	if me["data"].(map[string]any)["username"] != "alice" {
		t.Fatalf("me after face login = %v", me)
	}

	// 管理员即使被识别也不允许人脸登录
	mockAdmin := newFaceMock(t, "hg-1", 0.99)
	defer mockAdmin.Close()
	enableFace(t, h, adminHdr, mockAdmin.URL)
	req = faceMultipart(t, "/api/auth/face/login", tinyFacePNG(t))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("admin face login = %d %s", rec.Code, rec.Body.String())
	}

	// 低相似度拒绝
	mockLow := newFaceMock(t, "hg-"+itoa(uid), 0.3)
	defer mockLow.Close()
	enableFace(t, h, adminHdr, mockLow.URL)
	req = faceMultipart(t, "/api/auth/face/login", tinyFacePNG(t))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("low similarity = %d %s", rec.Code, rec.Body.String())
	}
}

func TestFaceEnrollment(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	adminHdr := loginAdmin(t, h)
	_ = createFaceUser(t, s, h, adminHdr)
	mock := newFaceMock(t, "hg-2", 0.9)
	defer mock.Close()
	enableFace(t, h, adminHdr, mock.URL)

	// 普通用户登录
	w, _ := doJSON(t, h, "POST", "/api/auth/login", `{"username":"alice","password":"alice12345"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("alice login: %d %s", w.Code, w.Body.String())
	}
	userCookie := strings.Split(w.Header().Get("Set-Cookie"), ";")[0]

	req := faceMultipart(t, "/api/auth/face/enroll", tinyFacePNG(t))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: strings.TrimPrefix(userCookie, sessionCookie+"=")})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("face enroll: %d %s", rec.Code, rec.Body.String())
	}

	w, out := doJSON(t, h, "GET", "/api/auth/face/status", "", map[string]string{"Cookie": userCookie})
	if w.Code != http.StatusOK {
		t.Fatalf("face status: %d %s", w.Code, w.Body.String())
	}
	data := out["data"].(map[string]any)
	if data["enrolled"] != true || data["allowed"] != true {
		t.Fatalf("face status = %v", data)
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/auth/face/enroll", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: strings.TrimPrefix(userCookie, sessionCookie+"=")})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("face delete: %d %s", rec.Code, rec.Body.String())
	}
}

func TestFaceDisabled(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	_, out := doJSON(t, h, "GET", "/api/auth/face/enabled", "", nil)
	if out["data"].(map[string]any)["enabled"] != false {
		t.Fatalf("face should be disabled by default: %v", out)
	}
	req := faceMultipart(t, "/api/auth/face/login", tinyFacePNG(t))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("disabled face login = %d", rec.Code)
	}
}

func itoa(v uint) string { return strconv.FormatUint(uint64(v), 10) }

func TestAdminHTTPSAndFaceSettings(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	adminHdr := loginAdmin(t, h)

	w, _ := doJSON(t, h, "PUT", "/api/admin/settings",
		`{"https_enabled":true,"https_port":18443,"face_login_enabled":true,"face_server_url":"http://127.0.0.1:18090","face_api_token":"face_secret","face_threshold":0.5,"face_margin":0.06}`, adminHdr)
	if w.Code != http.StatusOK {
		t.Fatalf("save settings: %d %s", w.Code, w.Body.String())
	}
	w, out := doJSON(t, h, "GET", "/api/admin/settings", "", adminHdr)
	data := out["data"].(map[string]any)
	if data["https_enabled"] != true || data["https_port"] != float64(18443) {
		t.Fatalf("https settings = %v", data)
	}
	if data["face_login_enabled"] != true || data["face_server_url"] != "http://127.0.0.1:18090" ||
		data["face_api_token_set"] != true || data["face_threshold"] != 0.5 || data["face_margin"] != 0.06 {
		t.Fatalf("face settings = %v", data)
	}
	if strings.Contains(w.Body.String(), "face_secret") {
		t.Fatal("face token must not be returned")
	}
	if w, _ := doJSON(t, h, "PUT", "/api/admin/settings", `{"https_port":70000}`, adminHdr); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid https port = %d", w.Code)
	}
}
