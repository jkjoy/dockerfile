package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	goadminconfig "github.com/GoAdminGroup/go-admin/modules/config"
)

func TestBuildMailMessageDoesNotExposeBcc(t *testing.T) {
	cfg := smtpConfig{
		FromEmail:  "sender@example.com",
		FromName:   "Gomail",
		Encryption: "starttls",
	}
	req := sendMailRequest{
		To:      []string{"to@example.com"},
		Cc:      []string{"cc@example.com"},
		Bcc:     []string{"hidden@example.com"},
		Subject: "Hello",
		Text:    "plain body",
		HTML:    "<p>html body</p>",
	}

	message, recipients, err := buildMailMessage(cfg, req, time.Date(2026, 5, 29, 1, 2, 3, 0, time.UTC))
	if err != nil {
		t.Fatalf("buildMailMessage() error = %v", err)
	}

	if len(recipients) != 3 {
		t.Fatalf("recipients len = %d, want 3", len(recipients))
	}

	raw := string(message)
	for _, want := range []string{
		`From: "Gomail" <sender@example.com>`,
		"To: <to@example.com>",
		"Cc: <cc@example.com>",
		"Content-Type: multipart/alternative;",
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("message missing %q:\n%s", want, raw)
		}
	}
	if strings.Contains(raw, "Bcc:") || strings.Contains(raw, "hidden@example.com") {
		t.Fatalf("message exposes bcc recipient:\n%s", raw)
	}
}

func TestPutSMTPPreservesPasswordWhenOmitted(t *testing.T) {
	a := newTestApp(t)

	putJSON(t, a, "/api/admin/smtp", `{
		"host":"smtp.example.com",
		"port":587,
		"username":"sender@example.com",
		"password":"first-secret",
		"from_email":"sender@example.com",
		"from_name":"Gomail",
		"encryption":"starttls"
	}`, http.StatusOK)

	putJSON(t, a, "/api/admin/smtp", `{
		"host":"smtp.example.com",
		"port":587,
		"username":"new-user@example.com",
		"from_email":"sender@example.com",
		"from_name":"Gomail",
		"encryption":"starttls"
	}`, http.StatusOK)

	cfg, _, ok, err := a.getSMTPConfig(context.Background())
	if err != nil {
		t.Fatalf("getSMTPConfig() error = %v", err)
	}
	if !ok {
		t.Fatal("smtp config not found")
	}
	if cfg.Password != "first-secret" {
		t.Fatalf("password = %q, want preserved secret", cfg.Password)
	}
	if cfg.Username != "new-user@example.com" {
		t.Fatalf("username = %q, want updated username", cfg.Username)
	}
}

func TestBuildSMTPConfigPreservesSavedPasswordForTestPayload(t *testing.T) {
	a := newTestApp(t)

	putJSON(t, a, "/api/admin/smtp", `{
		"host":"smtp.example.com",
		"port":587,
		"username":"sender@example.com",
		"password":"saved-secret",
		"from_email":"sender@example.com",
		"from_name":"Gomail",
		"encryption":"starttls"
	}`, http.StatusOK)

	cfg, err := a.buildSMTPConfig(context.Background(), smtpConfigRequest{
		Host:       "smtp-alt.example.com",
		Port:       465,
		Username:   "sender@example.com",
		FromEmail:  "sender@example.com",
		FromName:   "Gomail",
		Encryption: "tls",
	})
	if err != nil {
		t.Fatalf("buildSMTPConfig() error = %v", err)
	}
	if cfg.Password != "saved-secret" {
		t.Fatalf("password = %q, want saved password", cfg.Password)
	}
	if cfg.Host != "smtp-alt.example.com" || cfg.Encryption != "tls" {
		t.Fatalf("cfg = %+v, want test request values with saved password", cfg)
	}
}

func TestSMTPDiagnosticClassifiesCommonFailures(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantKind string
		wantHint string
	}{
		{
			name:     "dns",
			err:      statusError{status: http.StatusBadGateway, message: "smtp delivery failed: dial tcp: lookup smtp.invalid: no such host"},
			wantKind: "dns",
			wantHint: "Host",
		},
		{
			name:     "ssl on starttls port",
			err:      statusError{status: http.StatusBadGateway, message: "smtp delivery failed: tls: first record does not look like a TLS handshake"},
			wantKind: "encryption",
			wantHint: "STARTTLS",
		},
		{
			name:     "auth",
			err:      statusError{status: http.StatusBadGateway, message: "smtp delivery failed: 535 5.7.8 Username and Password not accepted"},
			wantKind: "auth",
			wantHint: "password",
		},
		{
			name:     "config missing",
			err:      statusError{status: http.StatusConflict, message: "smtp config not set"},
			wantKind: "config",
			wantHint: "Save",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diag := smtpDiagnostic(tt.err)
			if diag.Kind != tt.wantKind {
				t.Fatalf("kind = %q, want %q", diag.Kind, tt.wantKind)
			}
			if !strings.Contains(diag.Hint, tt.wantHint) {
				t.Fatalf("hint = %q, want to contain %q", diag.Hint, tt.wantHint)
			}
			payload := smtpErrorPayload(tt.err)
			if payload["kind"] != tt.wantKind {
				t.Fatalf("payload kind = %v, want %q", payload["kind"], tt.wantKind)
			}
			if payload["status"] != mailErrorStatus(tt.err) {
				t.Fatalf("payload status = %v, want %d", payload["status"], mailErrorStatus(tt.err))
			}
		})
	}
}

func TestCreateAPIKeyCanAuthorizeSendPermission(t *testing.T) {
	a := newTestApp(t)

	req := httptest.NewRequest(http.MethodPost, "/api/admin/api-keys", strings.NewReader(`{"name":"test-client"}`))
	req.Header.Set("Authorization", "Bearer test-admin")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()

	a.routes().ServeHTTP(res, req)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}

	var payload createAPIKeyResponse
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Key == "" {
		t.Fatal("created api key is empty")
	}

	protected := a.requirePermission(sendMailPerm, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	sendReq := httptest.NewRequest(http.MethodPost, "/protected", nil)
	sendReq.Header.Set("Authorization", "Bearer "+payload.Key)
	sendRes := httptest.NewRecorder()

	protected(sendRes, sendReq)
	if sendRes.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", sendRes.Code, sendRes.Body.String())
	}
}

func TestMailOnlyRoutesAndPermissions(t *testing.T) {
	routes := newTestApp(t).routes()
	for _, path := range []string{"/api/admin/ip/lookup", "/api/admin/qrcode", "/api/v1/ip", "/api/v1/ip/me", "/api/v1/ip/8.8.8.8", "/api/v1/qrcode"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			res := httptest.NewRecorder()
			routes.ServeHTTP(res, httptest.NewRequest(method, path, nil))
			if res.Code != http.StatusNotFound {
				t.Fatalf("%s %s: got %d, want 404", method, path, res.Code)
			}
		}
	}
	for _, permission := range []string{"lookup:ip", "generate:qrcode", "unknown"} {
		if validatePermissions([]string{permission}) == nil {
			t.Fatalf("unexpectedly accepted permission %q", permission)
		}
	}
}

func TestMigratePreservesOnlyExistingMailAccess(t *testing.T) {
	a := newTestApp(t)
	_, err := a.db.Exec(`INSERT INTO api_keys (name, key_hash, key_prefix, permissions, created_at) VALUES
		('mixed', 'hash1', 'one', '["lookup:ip","send:mail","generate:qrcode"]', '2026-01-01'),
		('tools', 'hash2', 'two', '["lookup:ip"]', '2026-01-01')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(context.Background(), a.db); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"mixed": `["send:mail"]`, "tools": `[]`} {
		var got string
		if err := a.db.QueryRow(`SELECT permissions FROM api_keys WHERE name = ?`, name).Scan(&got); err != nil || got != want {
			t.Fatalf("key %s: permissions = %q, want %q, err = %v", name, got, want, err)
		}
	}
}

func TestHomePageDocumentsAPIs(t *testing.T) {
	a := newTestApp(t)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "docs.example.test"
	res := httptest.NewRecorder()

	a.routes().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("Content-Type"); !strings.Contains(got, "text/html") {
		t.Fatalf("content-type = %q, want text/html", got)
	}
	body := res.Body.String()
	for _, want := range []string{
		"Gomail Suite API 调用文档",
		"http://docs.example.test",
		"POST /api/v1/mail/send",
		"Authorization: Bearer",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("home page missing %q", want)
		}
	}
}

func TestMigrateGoAdminSeedsAdminAndMenus(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "goadmin.db"))
	if err != nil {
		t.Fatalf("openDB() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := migrateGoAdmin(context.Background(), db, "admin", "secret"); err != nil {
		t.Fatalf("migrateGoAdmin() error = %v", err)
	}

	var userCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM goadmin_users WHERE username = 'admin'`).Scan(&userCount); err != nil {
		t.Fatalf("query user count: %v", err)
	}
	if userCount != 1 {
		t.Fatalf("user count = %d, want 1", userCount)
	}

	var menuCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM goadmin_menu WHERE title = 'Gomail'`).Scan(&menuCount); err != nil {
		t.Fatalf("query menu count: %v", err)
	}
	if menuCount != 1 {
		t.Fatalf("menu count = %d, want 1", menuCount)
	}

	var smtpURI string
	if err := db.QueryRow(`SELECT uri FROM goadmin_menu WHERE id = 101`).Scan(&smtpURI); err != nil {
		t.Fatalf("query smtp menu uri: %v", err)
	}
	if smtpURI != "/tools/smtp" {
		t.Fatalf("smtp menu uri = %q, want /tools/smtp", smtpURI)
	}

	var apiKeysURI string
	if err := db.QueryRow(`SELECT uri FROM goadmin_menu WHERE id = 102`).Scan(&apiKeysURI); err != nil {
		t.Fatalf("query api keys menu uri: %v", err)
	}
	if apiKeysURI != "/tools/api-keys" {
		t.Fatalf("api keys menu uri = %q, want /tools/api-keys", apiKeysURI)
	}

	if _, err := db.Exec(`INSERT INTO goadmin_menu (id, parent_id, title, icon, uri) VALUES
		(110, 0, 'Utilities', '', ''), (111, 110, 'IP Lookup', '', '/tools/ip'), (112, 110, 'QR Code', '', '/tools/qrcode');
		INSERT INTO goadmin_role_menu (role_id, menu_id) VALUES (1, 110), (1, 111), (1, 112)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO goadmin_site ("key", value, state) VALUES ('index_url', '/admin', 1)`); err != nil {
		t.Fatalf("insert stale index_url: %v", err)
	}
	if err := migrateGoAdmin(context.Background(), db, "admin", "secret"); err != nil {
		t.Fatalf("second migrateGoAdmin() error = %v", err)
	}
	var tools int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM goadmin_menu WHERE id IN (110,111,112)) +
		(SELECT COUNT(*) FROM goadmin_role_menu WHERE menu_id IN (110,111,112))`).Scan(&tools); err != nil || tools != 0 {
		t.Fatalf("obsolete menus or role mappings = %d, err = %v", tools, err)
	}
	var indexURL string
	if err := db.QueryRow(`SELECT value FROM goadmin_site WHERE "key" = 'index_url'`).Scan(&indexURL); err != nil {
		t.Fatalf("query index_url: %v", err)
	}
	if indexURL != "/" {
		t.Fatalf("persisted index_url = %q, want /", indexURL)
	}

	var permCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM goadmin_user_permissions WHERE user_id = 1 AND permission_id = 1`).Scan(&permCount); err != nil {
		t.Fatalf("query permission count: %v", err)
	}
	if permCount != 1 {
		t.Fatalf("permission count = %d, want 1", permCount)
	}
}

func TestGoAdminIndexURLDoesNotDoublePrefix(t *testing.T) {
	a := newTestApp(t)
	a.goAdminDBPath = filepath.Join(t.TempDir(), "goadmin.db")

	cfg := a.goadminConfig()
	if cfg.IndexUrl != "/" {
		t.Fatalf("IndexUrl = %q, want /", cfg.IndexUrl)
	}

	goadminconfig.Initialize(&cfg)
	if got := goadminconfig.Get().GetIndexURL(); got != "/admin" {
		t.Fatalf("GetIndexURL() = %q, want /admin", got)
	}
}

func newTestApp(t *testing.T) *app {
	t.Helper()

	db, err := openDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("openDB() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := migrate(context.Background(), db); err != nil {
		t.Fatalf("migrate() error = %v", err)
	}

	a := newApp(db, "test-admin")
	a.now = func() time.Time { return time.Date(2026, 5, 29, 0, 0, 0, 0, time.UTC) }
	return a
}

func putJSON(t *testing.T, a *app, path string, body string, wantStatus int) {
	t.Helper()

	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-admin")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()

	a.routes().ServeHTTP(res, req)
	if res.Code != wantStatus {
		t.Fatalf("status = %d, want %d, body = %s", res.Code, wantStatus, res.Body.String())
	}
}
