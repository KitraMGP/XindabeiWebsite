package forum

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"smartcar/internal/web"
)

const forumPageSize = 20

type forumTopic struct {
	ID, Parent, Author                   int64
	Title, Body, AuthorName              string
	Created, Bumped                      time.Time
	Pending, Pinned, Announcement, Liked bool
	Likes, Replies                       int
	Images                               []int
}

type forumBoard struct {
	Code, Title                                                  string
	UID                                                          int64
	Post, Comment, Upload, Like, Moderate, Pin, Manage, Announce bool
	View, Query                                                  string
	Pinned, Items                                                []forumTopic
	Topic                                                        forumTopic
	Prev, Next                                                   string
	Page                                                         int
}

type handler struct{ *web.App }

func Register(app *web.App, mux *http.ServeMux) {
	a := &handler{app}
	for code, title := range map[string]string{"tech": "技术交流", "docs": "教程资料"} {
		if code == "tech" && !a.ForumEnabled {
			continue
		}
		handle := func(route string, fn func(http.ResponseWriter, *http.Request, *forumBoard)) {
			method, suffix, _ := strings.Cut(route, " ")
			mux.HandleFunc(method+" /"+code+suffix, func(w http.ResponseWriter, r *http.Request) {
				b := &forumBoard{Code: code, Title: title}
				u := web.Current(r)
				if u != nil {
					can := func(p string) bool {
						key := code + "." + p
						return a.PermissionActive(key, u.Role) && u.Can(key)
					}
					if !can("read") {
						forumForbidden(w, r)
						return
					}
					b.UID = u.ID
					b.Post, b.Comment, b.Upload, b.Like = can("post"), can("comment"), can("upload"), can("like")
					b.Announce = b.Post && code == "docs" && (u.Role == "root" || u.Role == "admin")
					b.Moderate, b.Pin, b.Manage = can("moderate"), can("pin"), can("manage")
					if method == "GET" && a.Staff(u) && a.ParticipantView(r) && suffix != "/new" {
						b.Moderate, b.Pin, b.Manage, b.Announce = false, false, false, false
						b.Post = b.Post && a.ForumEnabled
					}
				} else if method == "POST" {
					forumForbidden(w, r)
					return
				}
				b.Page = forumPage(r.URL.Query().Get("page"))
				fn(w, r, b)
			})
		}
		handle("GET", a.forumList)
		handle("GET /new", a.forumCompose)
		handle("POST /new", a.forumCreate)
		handle("GET /p/{id}", a.forumDetail)
		handle("GET /p/{id}/image/{num}", a.forumImage)
		handle("POST /p/{id}/reply", a.forumCreate)
		handle("POST /p/{id}/action", a.forumAction)
	}
	mux.HandleFunc("GET /admin/words", a.forumWords)
	mux.HandleFunc("POST /admin/words", a.forumWords)
}
func forumPage(s string) int {
	n, _ := strconv.Atoi(s)
	if n < 1 || n > 100000 {
		return 1
	}
	return n
}
func (b *forumBoard) paginate(path string) {
	link := func(n int) string {
		q := url.Values{}
		if b.View != "" {
			q.Set("view", b.View)
		}
		if b.Query != "" {
			q.Set("q", b.Query)
		}
		q.Set("page", strconv.Itoa(n))
		return path + "?" + q.Encode()
	}
	if b.Page > 1 {
		b.Prev = link(b.Page - 1)
	}
	if len(b.Items) > forumPageSize {
		b.Next = link(b.Page + 1)
		b.Items = b.Items[:forumPageSize]
	}
}
func forumForbidden(w http.ResponseWriter, r *http.Request) {
	web.Fail(w, r, 403, "没有操作权限")
}
func forumError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		web.Fail(w, r, 404, "帖子不存在或已删除")
		return
	}
	log.Printf("forum: %v", err)
	web.Fail(w, r, 500, "论坛服务暂时不可用")
}

const forumColumns = `
 SELECT p.id,coalesce(p.parent_id,0),p.author_id,
 CASE WHEN p.parent_id IS NULL THEN p.title ELSE t.title END, %s,coalesce(u.name,''),
 p.created_at,p.bumped_at,p.pending,p.pin IS NOT NULL,p.announcement,
 EXISTS(SELECT 1 FROM forum_likes WHERE post_id=p.id AND user_id=$2),
 (SELECT count(*) FROM forum_likes WHERE post_id=p.id),
 (SELECT count(*) FROM forum_posts WHERE parent_id=p.id AND NOT pending),
 ARRAY(SELECT ordinal::int FROM forum_images WHERE post_id=p.id ORDER BY ordinal)
 FROM forum_posts p LEFT JOIN users u ON u.id=p.author_id AND $2<>0 LEFT JOIN forum_posts t ON t.id=p.parent_id
 WHERE p.board=$1 AND `

func (a *handler) forumRows(r *http.Request, b *forumBoard, body, where string, extra ...any) ([]forumTopic, error) {
	if !a.ForumEnabled {
		where = "p.parent_id IS NULL AND " + where
	}
	args := append([]any{b.Code, b.UID}, extra...)
	rows, err := a.DB.Query(r.Context(), fmt.Sprintf(forumColumns, body)+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[forumTopic])
}

func (a *handler) forumList(w http.ResponseWriter, r *http.Request, b *forumBoard) {
	b.View = r.URL.Query().Get("view")
	b.Query = strings.TrimSpace(r.URL.Query().Get("q"))
	if !forumValid(b.Query, 80) {
		web.Fail(w, r, 400, "搜索词过长或无效")
		return
	}
	where := "p.parent_id IS NULL AND NOT p.pending AND p.pin IS NULL"
	sort := "p.bumped_at DESC,p.id DESC"
	body := "''::text"
	var err error
	switch b.View {
	case "review":
		if !b.Moderate {
			forumForbidden(w, r)
			return
		}
		where, sort, body = "p.pending", "p.id DESC", "left(p.body,180)"
	case "announcements":
		if b.Code != "docs" {
			web.Fail(w, r, 404, "页面不存在")
			return
		}
		where, sort = "p.announcement AND NOT p.pending", "p.created_at DESC,p.id DESC"
	case "mine":
		if b.UID == 0 || !a.ForumEnabled && !b.Post {
			forumForbidden(w, r)
			return
		}
		where, sort, body = "p.author_id=$2", "p.id DESC", "left(p.body,180)"
	case "":
		if b.Query != "" {
			if !a.Allow("forumSearch:"+web.ClientIP(r), 30, time.Minute) {
				web.Fail(w, r, 429, "搜索过于频繁，请稍后再试")
				return
			}
			where = "p.parent_id IS NULL AND NOT p.pending"
		} else if b.Page == 1 {
			b.Pinned, err = a.forumRows(r, b, body, "p.pin IS NOT NULL ORDER BY p.pin")
			if err != nil {
				forumError(w, r, err)
				return
			}
		}
	default:
		web.Fail(w, r, 404, "页面不存在")
		return
	}
	args := []any{forumPageSize + 1, (b.Page - 1) * forumPageSize}
	if b.Query != "" {
		where += " AND strpos(lower(coalesce(t.title,p.title)), lower($5))>0"
		args = append(args, b.Query)
	}
	b.Items, err = a.forumRows(r, b, body, where+" ORDER BY "+sort+" LIMIT $3 OFFSET $4", args...)
	if err != nil {
		forumError(w, r, err)
		return
	}
	b.paginate(r.URL.Path)
	a.Render(w, r, "forum_list", b.Title, b.Code, b)
}

func (a *handler) forumDetail(w http.ResponseWriter, r *http.Request, b *forumBoard) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	rows, err := a.forumRows(r, b, "p.body", "p.id=$3 AND (NOT p.pending OR p.author_id=$2 OR $4)", id, b.Moderate)
	if err != nil {
		forumError(w, r, err)
		return
	}
	if len(rows) == 0 {
		forumError(w, r, pgx.ErrNoRows)
		return
	}
	b.Topic = rows[0]
	if !a.ForumEnabled {
		a.Render(w, r, "forum_post", b.Topic.Title, b.Code, b)
		return
	}
	if b.Topic.Parent != 0 {
		a.forumRedirect(w, r, b, id, b.Topic.Parent)
		return
	}
	b.Items, err = a.forumRows(r, b, "p.body", "p.parent_id=$3 AND (NOT p.pending OR p.author_id=$2 OR $4) ORDER BY p.id LIMIT $5 OFFSET $6", id, b.Moderate, forumPageSize+1, (b.Page-1)*forumPageSize)
	if err != nil {
		forumError(w, r, err)
		return
	}
	b.paginate(r.URL.Path)
	a.Render(w, r, "forum_post", b.Topic.Title, b.Code, b)
}

var forumDownloads = make(chan struct{}, 12)

func (a *handler) forumImage(w http.ResponseWriter, r *http.Request, b *forumBoard) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	num, _ := strconv.ParseInt(r.PathValue("num"), 10, 16)
	select {
	case forumDownloads <- struct{}{}:
		defer func() { <-forumDownloads }()
	case <-r.Context().Done():
		return
	}
	var img []byte
	var pending bool
	err := a.DB.QueryRow(r.Context(), `SELECT CASE WHEN $6 THEN coalesce(i.thumb,i.data) ELSE i.data END,p.pending FROM forum_images i JOIN forum_posts p ON i.post_id=p.id
 WHERE p.id=$1 AND p.board=$2 AND i.ordinal=$3 AND (NOT p.pending OR p.author_id=$4 OR $5)`, id, b.Code, num, b.UID, b.Moderate, r.URL.Query().Get("preview") == "1").Scan(&img, &pending)
	if err != nil {
		forumError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	if !pending {
		w.Header().Set("Cache-Control", "private, max-age=3600")
	}
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Length", strconv.Itoa(len(img)))
	w.Write(img)
}

func forumNormalize(s string) string {
	return strings.Map(func(c rune) rune {
		if c >= 0xff01 && c <= 0xff5e {
			c -= 0xfee0
		}
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			return unicode.ToLower(c)
		}
		return -1
	}, s)
}
func forumSensitive(s, words string) bool {
	text := forumNormalize(s)
	for _, word := range strings.Split(words, "\n") {
		if w := forumNormalize(word); w != "" && strings.Contains(text, w) {
			return true
		}
	}
	return false
}
func forumValid(s string, n int) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0) && utf8.RuneCountInString(s) <= n
}

func (a *handler) forumWords(w http.ResponseWriter, r *http.Request) {
	if u := web.Current(r); !u.Can("forum.words") || !a.PermissionActive("forum.words", u.Role) {
		forumForbidden(w, r)
		return
	}
	var words string
	if r.Method == "POST" {
		words = strings.TrimSpace(strings.ReplaceAll(r.PostFormValue("words"), "\r\n", "\n"))
		if !forumValid(words, 20000) || strings.Count(words, "\n") >= 1000 || forumNormalize(words) == "" {
			web.Fail(w, r, 400, "请输入有效的敏感词，最多 1000 行、共 20000 字")
			return
		}
		if _, err := a.ExecAudited(r.Context(), web.Current(r).ID, web.AuditEvent{Category: "系统", Action: "更新论坛敏感词"}, "UPDATE forum_filter SET words=$1", words); err != nil {
			forumError(w, r, err)
			return
		}
		http.Redirect(w, r, "/admin/words?saved=1", 303)
		return
	}
	if err := a.DB.QueryRow(r.Context(), "SELECT words FROM forum_filter").Scan(&words); err != nil {
		forumError(w, r, err)
		return
	}
	a.Render(w, r, "forum_words", "敏感词", "admin", struct {
		Words string
		Saved bool
	}{words, r.URL.Query().Get("saved") == "1"})
}
