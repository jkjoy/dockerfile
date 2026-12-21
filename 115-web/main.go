package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"web115/internal/cloud"
	"web115/internal/queue"
)

type provider interface {
	queue.Source
	Bound() bool
	Start(context.Context) (string, error)
	Poll(context.Context) (string, error)
	Bind(context.Context, string) error
	Unbind() error
}

type server struct {
	src      provider
	jobs     *queue.Queue
	username string
	password [32]byte
	openQR   bool
	auth     sync.Mutex
	sessions map[string]time.Time
	window   time.Time
	attempts int
	account  sync.Mutex
}

type object map[string]any

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, msg string) { respond(w, status, object{"error": msg}) }
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(v); err != nil {
		fail(w, 400, "请求格式错误或内容过大")
		return false
	}
	return true
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var input struct{ Username, Password string }
	if !decode(w, r, &input) {
		return
	}
	s.auth.Lock()
	defer s.auth.Unlock()
	now := time.Now()
	if now.After(s.window) {
		s.attempts = 0
		s.window = now.Add(time.Minute)
	}
	if s.attempts >= 10 {
		fail(w, 429, "登录尝试过多，请稍后再试")
		return
	}
	hash := sha256.Sum256([]byte(input.Password))
	if subtle.ConstantTimeCompare(hash[:], s.password[:]) != 1 || input.Username != s.username {
		s.attempts++
		fail(w, 401, "用户名或密码错误")
		return
	}
	for token, end := range s.sessions {
		if now.After(end) || len(s.sessions) >= 16 {
			delete(s.sessions, token)
		}
	}
	sid := rand.Text()
	s.sessions[sid] = now.Add(12 * time.Hour)
	http.SetCookie(w, &http.Cookie{Name: "web115", Value: sid, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", MaxAge: 43200})
	respond(w, 200, object{"ok": true})
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("web115"); err == nil {
			s.auth.Lock()
			delete(s.sessions, c.Value)
			s.auth.Unlock()
		}
		http.SetCookie(w, &http.Cookie{Name: "web115", Path: "/", MaxAge: -1, HttpOnly: true})
		respond(w, 200, object{"ok": true})
	})
	mux.HandleFunc("GET /api/files", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		id := q.Get("folder")
		if id == "" {
			id = "0"
		}
		offset, _ := strconv.Atoi(q.Get("offset"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit < 1 || limit > 100 {
			limit = 100
		}
		if !validFolder(id) || offset < 0 {
			fail(w, 400, "目录参数无效")
			return
		}
		items, total, err := s.src.List(r.Context(), id, offset, limit)
		if err != nil {
			fail(w, 502, err.Error())
			return
		}
		if items == nil {
			items = []cloud.Entry{}
		}
		respond(w, 200, object{"items": items, "total": total})
	})
	mux.HandleFunc("GET /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		ts, err := s.jobs.Tasks()
		if err != nil {
			fail(w, 500, "无法读取下载记录")
			return
		}
		respond(w, 200, object{"tasks": ts})
	})
	mux.HandleFunc("POST /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Folder string
			Items  []cloud.Entry
		}
		if !decode(w, r, &input) {
			return
		}
		if !validFolder(input.Folder) {
			fail(w, 400, "无效目录")
			return
		}
		if !s.account.TryLock() {
			fail(w, 409, "正在处理其他目录或授权请求，请稍后再试")
			return
		}
		defer s.account.Unlock()
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		n, err := s.jobs.Add(ctx, input.Folder, input.Items)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		respond(w, 200, object{"added": n})
	})
	mux.HandleFunc("POST /api/tasks/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.jobs.Action(r.PathValue("id"), r.PathValue("action")); err != nil {
			fail(w, 409, err.Error())
			return
		}
		respond(w, 200, object{"ok": true})
	})
	for _, path := range []string{"bind", "unbind", "qr/start", "qr/poll"} {
		mux.HandleFunc("POST /api/"+path, s.binding)
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { fail(w, 404, "未知接口") })
	mux.Handle("/", http.FileServer(http.Dir("web/dist")))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
			if r.Method == "POST" && (r.Header.Get("X-115-Web") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")) {
				fail(w, 403, "请求来源无效")
				return
			}
			authenticated := false
			if c, err := r.Cookie("web115"); err == nil {
				s.auth.Lock()
				authenticated = time.Now().Before(s.sessions[c.Value])
				s.auth.Unlock()
			}
			if r.URL.Path == "/api/session" && r.Method == "GET" {
				user := ""
				if authenticated {
					user = s.username
				}
				respond(w, 200, object{"authenticated": authenticated, "username": user, "bound": authenticated && s.src.Bound(), "qrEnabled": authenticated, "webQR": authenticated && !s.openQR})
				return
			}
			if !authenticated && r.URL.Path != "/api/login" {
				fail(w, 401, "请先登录")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func validFolder(id string) bool { _, err := strconv.ParseUint(id, 10, 64); return err == nil }

func (s *server) binding(w http.ResponseWriter, r *http.Request) {
	if !s.account.TryLock() {
		fail(w, 409, "请等待当前操作完成")
		return
	}
	defer s.account.Unlock()
	if r.URL.Path != "/api/unbind" && s.src.Bound() {
		fail(w, 409, "请先解除原有授权")
		return
	}
	var err error
	out := object{"ok": true}
	switch r.URL.Path {
	case "/api/bind":
		var input struct{ RefreshToken string }
		if !decode(w, r, &input) {
			return
		}
		err = s.src.Bind(r.Context(), strings.TrimSpace(input.RefreshToken))
	case "/api/unbind":
		if s.jobs.Busy() {
			fail(w, 409, "请先完成或取消未完成的下载任务")
			return
		}
		err = s.src.Unbind()
	case "/api/qr/start":
		out["image"], err = s.src.Start(r.Context())
	case "/api/qr/poll":
		out["status"], err = s.src.Poll(r.Context())
	}
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	respond(w, 200, out)
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	password := os.Getenv("ADMIN_PASSWORD")
	if len(password) < 12 {
		log.Fatal("ADMIN_PASSWORD 至少需要 12 个字节")
	}
	config, downloads := env("CONFIG_DIR", "config"), env("DOWNLOAD_DIR", "downloads")
	for _, path := range []string{config, downloads} {
		if err := os.MkdirAll(path, 0700); err != nil {
			log.Fatal(err)
		}
	}
	workers, err := strconv.Atoi(env("MAX_DOWNLOADS", "2"))
	if err != nil || workers < 1 || workers > 8 {
		log.Fatal("MAX_DOWNLOADS 必须在 1 到 8 之间")
	}
	cid := os.Getenv("CLIENT_ID_115")
	src, err := cloud.New(config, cid)
	if err != nil {
		log.Fatal(err)
	}
	jobs, err := queue.Open(config, downloads, src, workers)
	if err != nil {
		log.Fatal(err)
	}
	defer jobs.Close()
	s := &server{src: src, jobs: jobs, username: env("ADMIN_USERNAME", "admin"), password: sha256.Sum256([]byte(password)), sessions: make(map[string]time.Time), openQR: strings.TrimSpace(cid) != ""}
	srv := &http.Server{Addr: env("LISTEN_ADDR", "127.0.0.1:8115"), Handler: s.handler(), ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second, WriteTimeout: 110 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		log.Printf("115 Web listening on %s", srv.Addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	srv.Shutdown(shutdown)
}
