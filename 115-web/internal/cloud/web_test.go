package cloud

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type webTransport func(*http.Request) (*http.Response, error)

func (t webTransport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }

func TestWebQRSession(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	poll, logins := 0, 0
	transport := webTransport(func(r *http.Request) (*http.Response, error) {
		var body string
		switch r.URL.Path {
		case "/api/1.0/web/1.0/token":
			body = `{"state":1,"data":{"qrcode":"https://115.com/login/test","uid":"test-code","time":123,"sign":"test-sign"}}`
		case "/get/status/":
			if r.URL.Query().Get("uid") != "test-code" {
				t.Fatal("missing QR session")
			}
			body = fmt.Sprintf(`{"state":1,"data":{"status":%d}}`, poll)
			poll++
		case "/app/1.0/web/1.0/login/qrcode":
			logins++
			if poll != 3 || r.FormValue("account") != "test-code" {
				t.Fatal("login before consent or wrong QR code")
			}
			body = `{"state":1,"data":{"cookie":{"UID":"mock-user","CID":"mock-cid","SEID":"private-test-session"}}}`
		case "/files":
			if cookie, err := r.Cookie("SEID"); err != nil || cookie.Value != "private-test-session" {
				t.Fatal("missing restored session")
			}
			if r.URL.Query().Get("offset") != "2" || r.URL.Query().Get("limit") != "2" {
				t.Fatal("bad pagination")
			}
			body = `{"state":true,"cid":"0","count":4,"offset":2,"data":[{"cid":"5","n":"目录"},{"cid":"0","fid":"8","n":"样本.txt","s":"16","pc":"sample"}]}`
		default:
			t.Fatalf("unexpected SDK route: %s", r.URL.Path)
		}
		return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	c, err := New(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = transport
	png, err := c.Start(ctx)
	if err != nil || !strings.HasPrefix(png, "data:image/png;base64,iVBOR") {
		t.Fatal("QR", err)
	}
	for _, want := range []string{"waiting", "scanned", "bound"} {
		got, err := c.Poll(ctx)
		if err != nil || got != want {
			t.Fatal(got, want, err)
		}
	}
	if !c.Bound() || logins != 1 {
		t.Fatal("unexpected login count")
	}
	b, err := os.ReadFile(filepath.Join(dir, "cloud.enc"))
	if err != nil || strings.Contains(string(b), "private-test-session") {
		t.Fatal("storage", err)
	}
	c, err = New(dir, "other-app")
	if err != nil || !c.Bound() {
		t.Fatal("reload", err)
	}
	c.http.Transport = transport
	list, total, err := c.List(ctx, "0", 2, 2)
	if err != nil || total != 4 || len(list) != 2 || list[0].ID != "5" || !list[0].Dir || list[1].PickCode != "sample" || list[1].Size != 16 {
		t.Fatal(list, total, err)
	}
	if err = c.Unbind(); err != nil || c.Bound() {
		t.Fatal("unbind", err)
	}
	c, err = New(dir, "")
	if err != nil || c.Bound() {
		t.Fatal("unexpected session", err)
	}
}

func TestWebDownloadHeaders(t *testing.T) {
	h := downloadHeaders(http.Header{"Cookie": {"UID=mock; CID=test; SEID=secret; KID=mock; transfer=mock-transfer; Path=/; HttpOnly"}, "Authorization": {"secret"}})
	if h.Get("Cookie") != "transfer=mock-transfer" || h.Get("User-Agent") != userAgent || h.Get("Authorization") != "" {
		t.Fatal("unsafe CDN headers")
	}
}
