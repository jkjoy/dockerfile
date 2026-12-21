package queue

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
	"web115/internal/cloud"
)

type Source interface {
	List(context.Context, string, int, int) ([]cloud.Entry, int, error)
	Download(context.Context, string) (string, http.Header, error)
}

type Task struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Done      int64  `json:"done"`
	Speed     int64  `json:"speed"`
	Status    string `json:"status"`
	Error     string `json:"error"`
	pick, sha string
}

type Queue struct {
	db     *sql.DB
	root   *os.Root
	src    Source
	client *http.Client
	mu     sync.Mutex
	active map[string]*transfer
	stop   context.CancelFunc
	wg     sync.WaitGroup
}

type transfer struct {
	cancel      context.CancelFunc
	done, speed int64
	action      string
}

func Open(config, downloads string, src Source, workers int) (*Queue, error) {
	root, err := os.OpenRoot(downloads)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(config, "tasks.db"))
	if err != nil {
		root.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY,path TEXT NOT NULL,size INTEGER NOT NULL,pick TEXT,sha TEXT,status TEXT,done INTEGER DEFAULT 0,error TEXT DEFAULT '');
 CREATE UNIQUE INDEX IF NOT EXISTS live_path ON tasks(path) WHERE status NOT IN ('canceled','completed');
 UPDATE tasks SET status='queued' WHERE status='running'`)
	if err != nil {
		db.Close()
		root.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	q := &Queue{db: db, root: root, src: src, client: downloadClient(), active: make(map[string]*transfer), stop: cancel}
	for i := 0; i < workers; i++ {
		q.wg.Add(1)
		go q.worker(ctx)
	}
	return q, nil
}

func (q *Queue) Close() { q.stop(); q.wg.Wait(); q.db.Close(); q.root.Close() }

// Resolve metadata from the provider rather than accepting paths or links from the browser.
func (q *Queue) Add(ctx context.Context, folder string, selected []cloud.Entry) (int, error) {
	if len(selected) == 0 || len(selected) > 500 {
		return 0, errors.New("请选择 1 到 500 项")
	}
	wanted := map[string]bool{}
	for _, e := range selected {
		wanted[e.ID] = true
	}
	var batch []Task
	seen := map[string]bool{}
	var walk func(string, string, int) error
	walk = func(id, prefix string, depth int) error {
		if depth > 32 || len(seen) >= 2000 || seen[id] {
			return errors.New("目录过深、过多或重复，请缩小选择范围")
		}
		seen[id] = true
		for off := 0; ; {
			page, total, err := q.src.List(ctx, id, off, 100)
			if err != nil {
				return err
			}
			for _, e := range page {
				if depth == 0 {
					if !wanted[e.ID] {
						continue
					}
					delete(wanted, e.ID)
				}
				if !validName(e.Name) {
					return errors.New("存在不安全或不支持的文件名")
				}
				name := prefix + e.Name
				if e.Dir {
					if err := walk(e.ID, name+"/", depth+1); err != nil {
						return err
					}
					continue
				}
				if e.PickCode == "" || e.Size < 0 {
					return errors.New("网盘未返回有效下载信息")
				}
				if len(batch) >= 5000 {
					return errors.New("单次最多添加 5000 个文件")
				}
				if _, err := q.root.Lstat(filepath.FromSlash(name)); err == nil {
					continue
				} else if !errors.Is(err, os.ErrNotExist) {
					return errors.New("无法检查目标路径")
				}
				batch = append(batch, Task{ID: rand.Text(), Path: name, Size: e.Size, pick: e.PickCode, sha: e.SHA1})
			}
			off += len(page)
			if off >= total || (depth == 0 && len(wanted) == 0) {
				break
			}
			if len(page) == 0 || off > 100000 {
				return errors.New("目录分页异常或超过十万项")
			}
		}
		return nil
	}
	if err := walk(folder, "", 0); err != nil {
		return 0, err
	}
	if len(wanted) != 0 {
		return 0, errors.New("文件列表有变，请刷新后重新选择")
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, t := range batch {
		r, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO tasks(id,path,size,pick,sha,status) VALUES(?,?,?,?,?,'queued')`, t.ID, t.Path, t.Size, t.pick, t.sha)
		if err != nil {
			return 0, err
		}
		count, _ := r.RowsAffected()
		n += int(count)
	}
	return n, tx.Commit()
}

func validName(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= 255 && !strings.ContainsAny(s, "/\\:\x00\n\r") && !strings.HasPrefix(s, ".115-part-") && filepath.IsLocal(s)
}

func (q *Queue) Tasks() ([]Task, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	rows, err := q.db.Query(`SELECT id,path,size,status,done,error FROM tasks ORDER BY rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		var t Task
		if err = rows.Scan(&t.ID, &t.Path, &t.Size, &t.Status, &t.Done, &t.Error); err != nil {
			return nil, err
		}
		if a := q.active[t.ID]; a != nil {
			t.Done = a.done
			t.Speed = a.speed
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (q *Queue) Busy() bool {
	var n int
	return q.db.QueryRow(`SELECT count(*) FROM tasks WHERE status NOT IN ('completed','canceled')`).Scan(&n) != nil || n != 0
}

func (q *Queue) Action(id, action string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	var status string
	if err := q.db.QueryRow(`SELECT status FROM tasks WHERE id=?`, id).Scan(&status); err != nil {
		return errors.New("任务不存在")
	}
	next := ""
	switch {
	case action == "pause" && (status == "queued" || status == "running"):
		next = "paused"
	case action == "resume" && status == "paused", action == "retry" && status == "failed":
		next = "queued"
	case action == "cancel" && status != "completed" && status != "canceled":
		next = "canceled"
	default:
		return errors.New("当前状态不支持该操作")
	}
	if a := q.active[id]; a != nil {
		a.action = next
		a.cancel()
		return nil
	}
	_, err := q.db.Exec(`UPDATE tasks SET status=?,error='' WHERE id=?`, next, id)
	if err == nil && next == "canceled" {
		q.root.Remove(part(id))
	}
	return err
}

func part(id string) string { return ".115-part-" + id }

func (q *Queue) claim(ctx context.Context) (Task, *transfer, context.Context) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var t Task
	if err := q.db.QueryRow(`SELECT id,path,size,pick,sha FROM tasks WHERE status='queued' ORDER BY rowid LIMIT 1`).Scan(&t.ID, &t.Path, &t.Size, &t.pick, &t.sha); err != nil {
		return t, nil, nil
	}
	if _, err := q.db.Exec(`UPDATE tasks SET status='running' WHERE id=?`, t.ID); err != nil {
		return t, nil, nil
	}
	child, cancel := context.WithCancel(ctx)
	a := &transfer{cancel: cancel}
	q.active[t.ID] = a
	return t, a, child
}

func (q *Queue) worker(ctx context.Context) {
	defer q.wg.Done()
	for ctx.Err() == nil {
		t, a, child := q.claim(ctx)
		if a == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(450 * time.Millisecond):
				continue
			}
		}
		err := q.run(child, t, a)
		a.cancel()
		q.mu.Lock()
		delete(q.active, t.ID)
		status, msg := "completed", ""
		switch {
		case err == nil:
			a.done = t.Size
		case a.action != "":
			status = a.action
		case ctx.Err() != nil:
			status = "queued"
		default:
			status = "failed"
			msg = err.Error()
		}
		if status == "canceled" {
			q.root.Remove(part(t.ID))
		}
		if _, err = q.db.Exec(`UPDATE tasks SET status=?,done=?,error=? WHERE id=?`, status, a.done, msg, t.ID); err != nil {
			fmt.Println("保存任务状态失败:", err)
		}
		q.mu.Unlock()
	}
}

func validHash(s string) bool { _, err := hex.DecodeString(s); return len(s) == 40 && err == nil }
