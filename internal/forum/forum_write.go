package forum

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"smartcar/internal/web"
)

func (a *handler) forumCompose(w http.ResponseWriter, r *http.Request, b *forumBoard) {
	if !b.Post {
		forumForbidden(w, r)
		return
	}
	title := "发布主题"
	if !a.ForumEnabled {
		title = "发布资料"
	}
	if b.Announce && r.URL.Query().Get("announcement") == "1" {
		title = "发布通知公告"
		b.Topic.Announcement = true
	}
	a.Render(w, r, "forum_new", title, b.Code, b)
}

var errForumQuota = errors.New("图片空间不足或已达到今日上传限额")

func forumSaveImages(ctx context.Context, tx pgx.Tx, id, author int64, images []forumImageData) error {
	if len(images) == 0 {
		return nil
	}
	total := 0
	for _, img := range images {
		total += len(img.Full) + len(img.Thumb)
	}
	// Serialize quota accounting across requests, even if multiple app instances share a database.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(77003000)"); err != nil {
		return err
	}
	var all, own int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(octet_length(data)+coalesce(octet_length(thumb),0)),0),
 coalesce(sum(octet_length(data)+coalesce(octet_length(thumb),0)) FILTER(WHERE author_id=$1),0)
 FROM forum_images i JOIN forum_posts p ON p.id=i.post_id`, author).Scan(&all, &own); err != nil {
		return err
	}
	if all+int64(total) > 8<<30 || own+int64(total) > 64<<20 {
		return errForumQuota
	}
	if _, err := tx.Exec(ctx, "DELETE FROM forum_usage WHERE day<current_date"); err != nil {
		return err
	}
	var used int
	if err := tx.QueryRow(ctx, `INSERT INTO forum_usage(user_id,bytes) VALUES ($1,$2)
 ON CONFLICT(day,user_id) DO UPDATE SET bytes=forum_usage.bytes+excluded.bytes RETURNING bytes`, author, total).Scan(&used); err != nil {
		return err
	}
	if used > 8<<20 {
		return errForumQuota
	}
	for i, img := range images {
		if _, err := tx.Exec(ctx, "INSERT INTO forum_images(post_id,ordinal,data,thumb) VALUES ($1,$2,$3,$4)", id, i+1, img.Full, img.Thumb); err != nil {
			return err
		}
	}
	return nil
}

func (a *handler) forumCreate(w http.ResponseWriter, r *http.Request, b *forumBoard) {
	ctx := r.Context()
	reply := r.PathValue("id") != ""
	var announcement bool
	switch r.PostFormValue("announcement") {
	case "1", "true", "on":
		announcement = true
	case "", "0", "false":
	default:
		web.Fail(w, r, 400, "公告选项无效")
		return
	}
	if announcement && (!b.Announce || reply) {
		forumForbidden(w, r)
		return
	}
	if (reply && !b.Comment) || (!reply && !b.Post) {
		forumForbidden(w, r)
		return
	}
	var title string
	var parent int64
	body := strings.TrimSpace(r.PostFormValue("body"))
	var images []forumImageData
	if reply {
		parent, _ = strconv.ParseInt(r.PathValue("id"), 10, 64)
		if parent < 1 || body == "" || !forumValid(body, 3000) {
			web.Fail(w, r, 400, "请填写 1 至 3000 字的回复")
			return
		}
	} else {
		title = strings.TrimSpace(r.PostFormValue("title"))
		if title == "" || !forumValid(title, 100) || body == "" || !forumValid(body, 20000) {
			web.Fail(w, r, 400, "请填写标题（1 至 100 字）和正文（1 至 20000 字）")
			return
		}
	}
	if !a.Allow(fmt.Sprintf("forumCreate:%d", b.UID), 10, time.Minute) {
		web.Fail(w, r, 429, "发布过于频繁，请稍后再试")
		return
	}
	if r.MultipartForm != nil && len(r.MultipartForm.File) > 0 {
		if !b.Upload || reply {
			forumForbidden(w, r)
			return
		}
		var err error
		images, err = forumReadImages(r.MultipartForm.File["images"])
		if err != nil {
			web.Fail(w, r, 400, err.Error())
			return
		}
	}
	tx, err := a.DB.Begin(ctx)
	if err != nil {
		forumError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var words string
	if err = tx.QueryRow(ctx, "SELECT words FROM forum_filter").Scan(&words); err != nil {
		forumError(w, r, err)
		return
	}
	pending := forumSensitive(title+body, words)
	if reply {
		err = tx.QueryRow(ctx, "SELECT id FROM forum_posts WHERE board=$1 AND id=$2 AND parent_id IS NULL AND NOT pending FOR UPDATE", b.Code, parent).Scan(&parent)
		if err != nil {
			forumError(w, r, err)
			return
		}
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO forum_posts(board,author_id,parent_id,title,body,pending,announcement)
 VALUES($1,$2,nullif($3::bigint,0),$4,$5,$6,$7) RETURNING id`, b.Code, b.UID, parent, title, body, pending, announcement).Scan(&id)
	if err == nil {
		err = forumSaveImages(ctx, tx, id, b.UID, images)
	}
	if errors.Is(err, errForumQuota) {
		web.Fail(w, r, 413, err.Error())
		return
	}
	if err == nil && reply && !pending {
		_, err = tx.Exec(ctx, "UPDATE forum_posts SET bumped_at=clock_timestamp() WHERE id=$1", parent)
	}
	if err == nil {
		action := "发布主题"
		if reply {
			action = "发表评论"
		} else if announcement {
			action = "发布公告"
		}
		err = (web.AuditEvent{Category: "内容", Action: action, Detail: fmt.Sprintf("%s #%d", b.Code, id)}).Record(ctx, tx, b.UID)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		forumError(w, r, err)
		return
	}
	a.forumRedirect(w, r, b, id, parent)
}

func (a *handler) forumRedirect(w http.ResponseWriter, r *http.Request, b *forumBoard, id, parent int64) {
	path := fmt.Sprintf("/%s/p/%d", b.Code, id)
	if parent > 0 {
		var n int
		err := a.DB.QueryRow(r.Context(), `SELECT count(*) FROM forum_posts WHERE parent_id=$1 AND id<$2 AND (NOT pending OR author_id=$3 OR $4)`, parent, id, b.UID, b.Moderate).Scan(&n)
		if err != nil {
			forumError(w, r, err)
			return
		}
		path = fmt.Sprintf("/%s/p/%d?page=%d#reply-%d", b.Code, parent, n/forumPageSize+1, id)
	}
	http.Redirect(w, r, path, 303)
}

func (a *handler) forumAction(w http.ResponseWriter, r *http.Request, b *forumBoard) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	ctx := r.Context()
	op := r.PostFormValue("op")
	if !a.ForumEnabled && (op == "like" || op == "unlike" || !(b.Post || b.Manage || b.Moderate || b.Pin)) {
		forumForbidden(w, r)
		return
	}
	if !a.Allow(fmt.Sprintf("forumAct:%d", b.UID), 100, time.Minute) {
		web.Fail(w, r, 429, "操作过于频繁，请稍后再试")
		return
	}
	tx, err := a.DB.Begin(ctx)
	if err != nil {
		forumError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var parent, author int64
	var pending, pinned bool
	err = tx.QueryRow(ctx, `SELECT coalesce(parent_id,0),author_id,pending,pin IS NOT NULL FROM forum_posts
 WHERE id=$1 AND board=$2 FOR UPDATE`, id, b.Code).Scan(&parent, &author, &pending, &pinned)
	if err != nil {
		forumError(w, r, err)
		return
	}
	if !a.ForumEnabled && parent != 0 {
		forumForbidden(w, r)
		return
	}
	changed := true
	switch op {
	case "like", "unlike":
		if !b.Like || pending {
			forumForbidden(w, r)
			return
		}
		query := "DELETE FROM forum_likes WHERE post_id=$1 AND user_id=$2"
		if op == "like" {
			query = "INSERT INTO forum_likes(post_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING"
		}
		tag, e := tx.Exec(ctx, query, id, b.UID)
		changed, err = tag.RowsAffected() != 0, e
	case "pin", "unpin":
		if !b.Pin || pending || parent != 0 {
			forumForbidden(w, r)
			return
		}
		changed = (op == "pin") != pinned
		if !changed {
			break
		}
		if op == "pin" {
			if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(77003001)"); err == nil {
				var slot int
				err = tx.QueryRow(ctx, `SELECT n FROM generate_series(1,10) n WHERE NOT EXISTS (SELECT 1 FROM forum_posts WHERE board=$1 AND pin=n) ORDER BY n LIMIT 1`, b.Code).Scan(&slot)
				if errors.Is(err, pgx.ErrNoRows) {
					web.Fail(w, r, 409, "本版已有 10 个置顶帖，请先取消一个置顶")
					return
				}
				if err == nil {
					_, err = tx.Exec(ctx, "UPDATE forum_posts SET pin=$1 WHERE id=$2", slot, id)
				}
			}
		} else {
			_, err = tx.Exec(ctx, "UPDATE forum_posts SET pin=NULL WHERE id=$1", id)
		}
	case "approve":
		if !b.Moderate || !pending {
			forumForbidden(w, r)
			return
		}
		_, err = tx.Exec(ctx, "UPDATE forum_posts SET pending=false,bumped_at=now() WHERE id=$1 OR id=$2", id, parent)
	case "reject", "delete":
		own := author == b.UID && ((parent == 0 && b.Post) || (parent != 0 && b.Comment))
		if op == "reject" && (!b.Moderate || !pending) || op == "delete" && (!own && !b.Manage) {
			forumForbidden(w, r)
			return
		}
		_, err = tx.Exec(ctx, "DELETE FROM forum_posts WHERE id=$1", id)
	default:
		web.Fail(w, r, 400, "无效的操作")
		return
	}
	if err == nil && changed {
		action := map[string]string{"like": "点赞", "unlike": "取消点赞", "pin": "置顶", "unpin": "取消置顶", "approve": "通过内容审核", "reject": "驳回内容", "delete": "删除内容"}[op]
		err = (web.AuditEvent{Category: "内容", Action: action, Detail: fmt.Sprintf("%s #%d · 作者 #%d", b.Code, id, author)}).Record(ctx, tx, b.UID)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		forumError(w, r, err)
		return
	}
	switch op {
	case "reject", "approve":
		http.Redirect(w, r, "/"+b.Code+"?view=review", 303)
	case "delete":
		if parent == 0 {
			http.Redirect(w, r, "/"+b.Code, 303)
		} else {
			a.forumRedirect(w, r, b, parent, 0)
		}
	default:
		a.forumRedirect(w, r, b, id, parent)
	}
}
