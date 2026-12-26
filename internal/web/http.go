package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

//go:embed static/* templates/*.html
var files embed.FS
var China = time.FixedZone("CST", 8*3600)

func Asset(name string) ([]byte, error) { return files.ReadFile("static/" + name) }

type requestState struct {
	app  *App
	user *User
	csrf string
}
type stateKey struct{}

func WithUser(r *http.Request, app *App, user *User) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), stateKey{}, &requestState{app: app, user: user}))
}
func state(r *http.Request) *requestState {
	s, _ := r.Context().Value(stateKey{}).(*requestState)
	return s
}
func Current(r *http.Request) *User {
	if s := state(r); s != nil {
		return s.user
	}
	return nil
}

func (a *App) User(r *http.Request) (*User, error) {
	id := a.SessionUserID(r)
	if id <= 0 {
		return nil, nil
	}
	var u User
	err := a.DB.QueryRow(r.Context(), `SELECT id,name,qq,role,email,grade,student_id,class,phone,temp_until IS NOT NULL,
 (SELECT jsonb_object_agg(d.permission,COALESCE(p.allowed,d.allowed)) FROM permission_defaults d LEFT JOIN user_permissions p ON p.permission=d.permission AND p.user_id=users.id)
 FROM users WHERE id=$1 AND NOT disabled AND (temp_until IS NULL OR temp_until>now())`, id).Scan(&u.ID, &u.Name, &u.QQ, &u.Role, &u.Email, &u.Grade, &u.StudentID, &u.Class, &u.Phone, &u.Temporary, &u.Grants)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}
func ClientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if net.ParseIP(host).IsLoopback() {
		parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
			return ip.String()
		}
	}
	return host
}

type limitEntry struct {
	until time.Time
	n     int
}

type limiter struct {
	sync.Mutex
	items map[string]limitEntry
	next  time.Time
}

func (a *App) Allow(key string, limit int, window time.Duration) bool {
	limits := &a.limits
	limits.Lock()
	if limits.items == nil {
		limits.items = make(map[string]limitEntry)
	}
	defer limits.Unlock()
	now := time.Now()
	if now.After(limits.next) {
		for k, v := range limits.items {
			if now.After(v.until) {
				delete(limits.items, k)
			}
		}
		limits.next = now.Add(time.Minute)
	}
	v, ok := limits.items[key]
	if !ok && len(limits.items) >= 50000 {
		return false
	}
	if now.After(v.until) {
		v = limitEntry{until: now.Add(window)}
	}
	if v.n >= limit {
		return false
	}
	v.n++
	limits.items[key] = v
	return true
}
func (a *App) Render(w http.ResponseWriter, r *http.Request, name, title, active string, data any) {
	a.RenderStatus(w, r, 200, name, title, active, data)
}
func (a *App) RenderStatus(w http.ResponseWriter, r *http.Request, status int, name, title, active string, data any) {
	s := state(r)
	var b bytes.Buffer
	page := Page{Title: title, Active: active, CSRF: s.csrf, User: s.user, Data: data, Alert: a.takeAlert(w, r)}
	switch name {
	case "races", "boards", "submissions", "race_board", "race_signup", "submission",
		"auth_login", "auth_register", "auth_account", "forum_list", "forum_post":
		if a.ParticipantView(r) {
			page.Scene = name
		}
	}
	if err := a.templates.ExecuteTemplate(&b, name, page); err != nil {
		log.Printf("template %s: %v", name, err)
		http.Error(w, "页面暂时无法加载", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(b.Bytes())
}

// Register mounts one feature on the shared HTTP stack.
type Register func(*App, *http.ServeMux)

func (a *App) Handler(features ...Register) http.Handler {
	mux := http.NewServeMux()
	assets := map[string]string{}
	names, _ := fs.Glob(files, "static/*")
	for _, path := range names {
		b, _ := files.ReadFile(path)
		digest := sha256.Sum256(b)
		assets[strings.TrimPrefix(path, "static/")] = fmt.Sprintf("/%s?v=%x", path, digest[:6])
	}
	a.templates = template.Must(template.New("app").Funcs(template.FuncMap{
		"datefmt":  func(t time.Time) string { return t.In(China).Format("01-02") },
		"timefmt":  func(t time.Time) string { return t.In(China).Format("2006-01-02 15:04") },
		"siteName": func() string { return SiteName },
		"asset":    func(name string) string { return assets[name] },
		"can":      (*User).Can, "staff": a.Staff,
		"forumEnabled": func() bool { return a.ForumEnabled },
	}).ParseFS(files, "templates/*.html"))
	var browserCheck bytes.Buffer
	if err := a.templates.ExecuteTemplate(&browserCheck, "browser_check", nil); err != nil {
		panic(err)
	}
	for _, mount := range features {
		mount(a, mux)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { Fail(w, r, 404, "页面不存在或已删除") })
	uploads := make(chan struct{}, 3)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.Header.Get("X-Form") == "1" {
			w = formWriter{w}
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if !a.allowTraffic(r) {
			h.Set("Retry-After", "10")
			h.Set("Cache-Control", "no-store")
			http.Error(w, "请求过于频繁，请稍后重试", http.StatusTooManyRequests)
			return
		}
		media := "media-src 'self' blob:"
		if a.S3.Endpoint != "" {
			media += " " + a.S3.Endpoint
		}
		h.Set("Content-Security-Policy", media+"; default-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; form-action 'self'; img-src 'self' blob: data:")
		// A submission can open inside any page's navigation sheet. Its top-level
		// document and the compression worker both need cross-origin isolation.
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Embedder-Policy", "require-corp")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if r.Method != "GET" && r.Method != "HEAD" && r.Method != "POST" {
			http.Error(w, "不支持此请求", 405)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/static/") {
			name := strings.TrimPrefix(r.URL.Path, "/static/")
			if assets[name] == "" || r.Method == "POST" {
				http.NotFound(w, r)
				return
			}
			if r.URL.RequestURI() == assets[name] {
				h.Set("Cache-Control", "public,max-age=31536000,immutable")
			}
			// Only the compression worker may load the pinned CDN core and run WASM.
			if name == "video-worker.js" {
				h.Set("Content-Security-Policy", "default-src 'none'; script-src blob: 'wasm-unsafe-eval'; worker-src blob:; connect-src https://cdn.jsdelivr.net/npm/@ffmpeg/core-mt@0.12.10/dist/umd/; frame-ancestors 'none'")
			}
			http.ServeFileFS(w, r, files, "static/"+name)
			return
		}
		h.Set("Cache-Control", "private, no-store")
		if r.URL.Path == "/favicon.ico" {
			http.Redirect(w, r, assets["mark.svg"], 302)
			return
		}
		if r.URL.Path == "/readyz" {
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			if _, err := a.DB.Exec(ctx, "SELECT id FROM users LIMIT 1"); err != nil {
				w.WriteHeader(503)
				return
			}
			h.Set("X-Smartcar-Version", a.Version)
			w.WriteHeader(204)
			return
		}
		if r.URL.Path == "/healthz" {
			w.WriteHeader(204)
			return
		}
		if c, err := r.Cookie("sc_browser"); err != nil || c.Value != "ok" {
			if r.Method == "POST" {
				Fail(w, r, 403, "请启用 JavaScript 和 Cookie 后刷新页面")
				return
			}
			h.Set("Content-Type", "text/html; charset=utf-8")
			w.Write(browserCheck.Bytes())
			return
		}
		if r.URL.Path == "/" {
			r.URL.Path = "/races"
		}
		r = WithUser(r, a, nil)
		s := state(r)
		if r.Method == "POST" {
			origin := r.Header.Get("Origin")
			if (origin != "" && origin != a.Origin) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				Fail(w, r, 403, "请求来源不符")
				return
			}
		}
		var err error
		s.user, err = a.User(r)
		if err != nil {
			Fail(w, r, 503, "服务繁忙，请稍后重试")
			return
		}
		// Bind signed form tokens to either the anonymous browser or its login session.
		var seed string
		if c, e := r.Cookie(SessionCookie); e == nil && s.user != nil {
			seed = "session:" + c.Value
		} else {
			c, e := r.Cookie("sc_form")
			if e != nil || len(c.Value) != 32 {
				b := make([]byte, 24)
				rand.Read(b)
				c = &http.Cookie{Name: "sc_form", Value: base64.RawURLEncoding.EncodeToString(b), Path: "/", HttpOnly: true, Secure: a.Secure, SameSite: http.SameSiteLaxMode}
				http.SetCookie(w, c)
			}
			seed = "guest:" + c.Value
		}
		mac := hmac.New(sha256.New, a.Secret)
		mac.Write([]byte(seed))
		s.csrf = base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		if r.Method == "POST" {
			if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
				if !a.ForumEnabled && (r.URL.Path != "/docs/new" || s.user == nil || (s.user.Role != "root" && s.user.Role != "admin")) {
					Fail(w, r, 403, "未开放用户发布功能")
					return
				}
				if !s.user.Can("tech.upload") && !s.user.Can("docs.upload") {
					Fail(w, r, 403, "没有图片上传权限")
					return
				}
				select {
				case uploads <- struct{}{}:
					defer func() { <-uploads }()
				default:
					Fail(w, r, 429, "上传繁忙，请稍后再试")
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
				err = r.ParseMultipartForm(256 << 10)
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
			} else {
				var limit int64 = 256 << 10
				if strings.HasPrefix(r.URL.Path, "/videos/") && r.Header.Get("Content-Type") == "application/octet-stream" {
					limit = 1 << 20
				}
				r.Body = http.MaxBytesReader(w, r.Body, limit)
				err = r.ParseForm()
			}
			if err != nil {
				Fail(w, r, 413, "请求过大或格式错误")
				return
			}
			token := r.Header.Get("X-CSRF-Token")
			if token == "" {
				token = r.PostFormValue("csrf")
			}
			if !hmac.Equal([]byte(token), []byte(s.csrf)) {
				Fail(w, r, 403, "页面已过期，请刷新后重试")
				return
			}
		}
		if s.user != nil && s.user.Temporary && r.URL.Path != "/logout" {
			if r.URL.Path != "/account" {
				http.Redirect(w, r, "/account", 303)
				return
			}
			if r.Method == "POST" && r.PostFormValue("action") != "password" {
				Fail(w, r, 403, "请先修改临时密码")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}
