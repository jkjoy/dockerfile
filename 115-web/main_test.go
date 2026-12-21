package main

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"web115/internal/cloud"
	"web115/internal/queue"
)

func TestAdminSession(t *testing.T) {
	cfg := t.TempDir()
	src, err := cloud.New(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := queue.Open(cfg, t.TempDir(), src, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	s := server{src: src, jobs: jobs, username: "admin", password: sha256.Sum256([]byte("test-only-secret")), sessions: map[string]time.Time{}}
	h := s.handler()
	var cookie *http.Cookie
	call := func(method, path, body string, header bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if header {
			r.Header.Set("X-115-Web", "1")
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d: %s", path, w.Code, w.Body.String())
		}
		return w
	}
	call("GET", "tasks", "", false, 401)
	body := `{"username":"admin","password":"test-only-secret"}`
	call("POST", "login", body, false, 403)
	call("POST", "login", "{}", true, 401)
	cookie = call("POST", "login", body, true, 200).Result().Cookies()[0]
	if !cookie.HttpOnly {
		t.Fatal("session exposed to scripts")
	}
	call("GET", "tasks", "", false, 200)
	call("GET", "files?folder=bad", "", false, 400)
	if !strings.Contains(call("GET", "session", "", false, 200).Body.String(), `"webQR":true`) {
		t.Fatal("web login unavailable")
	}
	call("POST", "qr/poll", "{}", true, 200)
	call("POST", "logout", "{}", true, 200)
	call("POST", "qr/start", "{}", true, 401)
	call("GET", "tasks", "", false, 401)
}
