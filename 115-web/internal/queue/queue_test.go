package queue

import (
	"context"
	"crypto/sha1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"web115/internal/cloud"
)

type fixture struct {
	url  string
	file cloud.Entry
}

func (f fixture) List(_ context.Context, id string, offset, limit int) ([]cloud.Entry, int, error) {
	if id == "0" {
		return []cloud.Entry{{ID: "2", Name: "资料", Dir: true}}, 1, nil
	}
	return []cloud.Entry{f.file}, 1, nil
}
func (f fixture) Download(_ context.Context, _ string) (string, http.Header, error) {
	return f.url, http.Header{"User-Agent": {"test-agent"}}, nil
}

func waitTask(t *testing.T, q *Queue, ok func(Task) bool) Task {
	t.Helper()
	var all []Task
	var err error
	for start := time.Now(); time.Since(start) < 8*time.Second; {
		all, err = q.Tasks()
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 && ok(all[0]) {
			return all[0]
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("unexpected queue: %+v", all)
	return Task{}
}

func TestPauseAndResumeAfterReopen(t *testing.T) {
	data := strings.Repeat("abc", 65536)
	var hits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != "test-agent" {
			t.Error("provider user agent missing")
		}
		if hits.Add(1) == 1 {
			fmt.Fprint(w, data[:4096])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		if r.Header.Get("Range") != "bytes=4096-" {
			t.Errorf("range %q", r.Header.Get("Range"))
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 4096-%d/%d", len(data)-1, len(data)))
		w.WriteHeader(206)
		fmt.Fprint(w, data[4096:])
	}))
	defer upstream.Close()
	src := fixture{upstream.URL, cloud.Entry{ID: "9", Name: "文件.bin", PickCode: "verified", Size: int64(len(data)), SHA1: fmt.Sprintf("%x", sha1.Sum([]byte(data)))}}
	cfg, dir := t.TempDir(), t.TempDir()
	open := func() *Queue {
		q, e := Open(cfg, dir, src, 0)
		if e != nil {
			t.Fatal(e)
		}
		q.client = upstream.Client()
		ctx, stop := context.WithCancel(context.Background())
		q.stop()
		q.stop = stop
		q.wg.Add(1)
		go q.worker(ctx)
		return q
	}
	q := open()
	defer func() {
		if q != nil {
			q.Close()
		}
	}()
	add := func(want int) {
		t.Helper()
		n, err := q.Add(context.Background(), "0", []cloud.Entry{{ID: "2", Name: "../../tampered"}})
		if n != want || err != nil {
			t.Fatalf("added %d, err: %v", n, err)
		}
	}
	add(1)
	add(0)
	task := waitTask(t, q, func(x Task) bool { return x.Done == 4096 })
	if err := q.Action(task.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	waitTask(t, q, func(x Task) bool { return x.Status == "paused" })
	q.Close()
	q = nil
	q = open()
	if err := q.Action(task.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	waitTask(t, q, func(x Task) bool { return x.Status == "completed" })
	add(0)
	b, err := os.ReadFile(filepath.Join(dir, "资料", "文件.bin"))
	if err != nil || string(b) != data || hits.Load() != 2 {
		t.Fatal("resumed file mismatch", err)
	}
}

func TestForeignPathsAndCancellation(t *testing.T) {
	for _, name := range []string{"..", "/bad", "../../bad", `..\bad`, "x:y", ".115-part-abc", ""} {
		if validName(name) {
			t.Fatal(name)
		}
	}
	q, err := Open(t.TempDir(), t.TempDir(), fixture{file: cloud.Entry{ID: "1", Name: "file", PickCode: "pick"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if _, err = q.Add(context.Background(), "0", []cloud.Entry{{ID: "2"}}); err != nil {
		t.Fatal(err)
	}
	tasks, _ := q.Tasks()
	if !q.Busy() {
		t.Fatal("empty queue")
	}
	if err = q.Action(tasks[0].ID, "cancel"); err != nil || q.Busy() {
		t.Fatal("cancel failed", err)
	}
}
