package cloud

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mock(t *testing.T, dir string, handler http.HandlerFunc) *Client {
	t.Helper()
	c, err := New(dir, "123")
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	c.passport = s.URL + "/open/"
	c.files = s.URL + "/open/ufile/"
	c.status = s.URL + "/get/status/"
	return c
}

func TestDeviceGrant(t *testing.T) {
	var challenge atomic.Value
	var status atomic.Int32
	c := mock(t, t.TempDir(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/authDeviceCode":
			if r.Method != "POST" || r.FormValue("client_id") != "123" || r.FormValue("code_challenge_method") != "sha256" {
				t.Error("device request")
			}
			challenge.Store(r.FormValue("code_challenge"))
			fmt.Fprint(w, `{"state":1,"code":0,"error":0,"data":{"uid":"device","sign":"signature","qrcode":"https://115.com/test","time":123}}`)
		case "/get/status/":
			if r.Method != "GET" || r.URL.Query().Get("sign") != "signature" || r.URL.Query().Get("time") != "123" {
				t.Error("status request")
			}
			fmt.Fprintf(w, `{"state":1,"data":{"status":%d}}`, status.Load())
		case "/open/deviceCodeToToken":
			v := r.FormValue("code_verifier")
			sum := sha256.Sum256([]byte(v))
			if len(v) != 64 || challenge.Load() != base64.RawURLEncoding.EncodeToString(sum[:]) || r.FormValue("uid") != "device" {
				t.Error("PKCE exchange")
			}
			fmt.Fprint(w, `{"code":0,"data":{"access_token":"a","refresh_token":"b","expires_in":7200}}`)
		default:
			t.Error("unexpected endpoint")
		}
	})
	ctx := t.Context()
	if _, err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	status.Store(-2)
	if s, err := c.Poll(ctx); s != "expired" || err != nil {
		t.Fatal(s, err)
	}
	qr, err := c.Start(ctx)
	if err != nil || !strings.HasPrefix(qr, "data:image/png;base64,iVBOR") {
		t.Fatal("qr", err)
	}
	for i, want := range []string{"waiting", "scanned", "bound"} {
		status.Store(int32(i))
		if s, err := c.Poll(ctx); s != want || err != nil {
			t.Fatal(s, err)
		}
	}
	if !c.Bound() {
		t.Fatal("login did not bind")
	}
}

func TestBindRotateRestartListAndDownload(t *testing.T) {
	var rotates atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/refreshToken":
			n := rotates.Add(1)
			if r.FormValue("refresh_token") != fmt.Sprintf("refresh-%d", n-1) || r.Header.Get("Authorization") != "" {
				t.Error("wrong refresh")
			}
			fmt.Fprintf(w, `{"state":1,"data":{"access_token":"access-%d","refresh_token":"refresh-%d","expires_in":"7200"}}`, n, n)
		case "/open/ufile/files":
			if r.Header.Get("Authorization") == "Bearer access-1" {
				fmt.Fprint(w, `{"state":false,"code":40140116}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer access-2" {
				t.Error("missing rotated access token")
			}
			q := r.URL.Query()
			if q.Get("cid") != "10" || q.Get("limit") != "2" || q.Get("offset") != "20" || q.Get("show_dir") != "1" {
				t.Error("pagination")
			}
			fmt.Fprint(w, `{"state":true,"count":"31","data":[{"fid":"42","fc":"0","fn":"目录"},{"fid":9223372036854775809,"fc":1,"fn":"测试.txt","pc":"pick","fs":"4600000000","sha1":"abc"}]}`)
		case "/open/ufile/downurl":
			if r.Method != "POST" || r.FormValue("pick_code") != "pick" || r.UserAgent() != userAgent || r.Header.Get("Authorization") != "Bearer access-3" {
				t.Error("download request")
			}
			fmt.Fprint(w, `{"state":true,"data":{"42":{"pick_code":"pick","url":{"url":"https://cdn.example/file?private=1"}}}}`)
		default:
			t.Error("unexpected endpoint")
		}
	}
	ctx := t.Context()
	dir := t.TempDir()
	c := mock(t, dir, handler)
	if err := c.Bind(ctx, "refresh-0"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(c.path)
	if err != nil || bytes.Contains(b, []byte("refresh-")) || bytes.Contains(b, []byte("access-")) {
		t.Fatal("invalid storage", err)
	}
	c = mock(t, dir, handler)
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, n, err := c.List(ctx, "10", 20, 2)
			if err != nil || n != 31 || len(e) != 2 || !e[0].Dir || e[1] != (Entry{ID: "9223372036854775809", Name: "测试.txt", PickCode: "pick", Size: 4600000000, SHA1: "abc"}) {
				t.Errorf("unexpected page: %v %d %v", e, n, err)
			}
		}()
	}
	wg.Wait()
	if rotates.Load() != 2 {
		t.Fatal("unexpected rotations")
	}
	c = mock(t, dir, handler)
	c.creds.Expires = time.Now().Add(-time.Second)
	link, h, err := c.Download(ctx, "pick")
	if err != nil || link != "https://cdn.example/file?private=1" || h.Get("User-Agent") != userAgent || h.Get("Authorization") != "" {
		t.Fatal("download headers", err)
	}
	if err := c.Unbind(); err != nil || c.Bound() {
		t.Fatal("unbind", err)
	}
	if mock(t, dir, handler).Bound() {
		t.Fatal("credential persisted after unbind")
	}
}

func TestFailures(t *testing.T) {
	dir := t.TempDir()
	c := mock(t, dir, func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("refresh_token") == "good" {
			fmt.Fprint(w, `{"data":{"access_token":"a","refresh_token":"b"}}`)
			return
		}
		fmt.Fprint(w, `{"state":false,"message":"secret","code":40001}`)
	})
	if err := c.Bind(t.Context(), "good"); err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(t.Context(), "secret"); err == nil || strings.Contains(err.Error(), "secret") || !c.Bound() {
		t.Fatal("bad error handling")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := c.List(ctx, "0", 0, 10); err == nil {
		t.Fatal("missed cancellation")
	}
	if err := os.WriteFile(c.path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir, ""); err == nil {
		t.Fatal("tampered token accepted")
	}
}
