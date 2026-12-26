package admin

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"smartcar/internal/web"
)

type auditField struct {
	Key, Before, After string
}

type logEntry struct {
	web.AuditEvent
	ID, Actor             int64
	Name, Role, Timestamp string
	Fields                []auditField
}

func (item *logEntry) compare() {
	for key, value := range item.Before {
		item.Fields = append(item.Fields, auditField{key, value, item.After[key]})
	}
	for key, value := range item.After {
		if _, ok := item.Before[key]; !ok {
			item.Fields = append(item.Fields, auditField{key, "", value})
		}
	}
	slices.SortFunc(item.Fields, func(a, b auditField) int {
		if (a.Before == a.After) != (b.Before == b.After) {
			if a.Before == a.After {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Key, b.Key)
	})
}

func (a *handler) auditList(w http.ResponseWriter, r *http.Request) {
	page, offset := adminPager(r)
	q := r.URL.Query()
	d := struct {
		Categories                                []string
		Category, Search, Actor, Team, Submission string
		Prev, Next                                string
		Logs                                      []logEntry
	}{Categories: []string{"审核", "成绩", "视频", "报名", "比赛", "权限", "账号", "内容", "系统", "历史"},
		Category: q.Get("category"), Search: page.Search, Actor: q.Get("actor"), Team: q.Get("team"), Submission: q.Get("submission")}
	if utf8.RuneCountInString(d.Search) > 80 || d.Category != "" && !slices.Contains(d.Categories, d.Category) {
		web.Fail(w, r, 400, "请检查类别和关键词（最多 80 字）")
		return
	}
	var ids [3]int64
	for i, v := range []string{d.Actor, d.Team, d.Submission} {
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			web.Fail(w, r, 400, "操作人、队伍和提交编号须为正整数")
			return
		}
		ids[i] = n
	}
	// Gate name search as well as display. Legacy events have no name snapshot.
	rows, err := a.DB.Query(r.Context(), `SELECT id,created_at,coalesce(actor,0),CASE WHEN $1 THEN actor_name ELSE '' END,actor_role,
 category,action,detail,coalesce(race_id,0),coalesce(track_id,0),coalesce(team_id,0),coalesce(submission_id,0),before_state,after_state
 FROM audit_log WHERE ($2::text='' OR category=$2) AND ($3::bigint=0 OR actor=$3)
 AND ($4::bigint=0 OR team_id=$4) AND ($5::bigint=0 OR submission_id=$5)
 AND ($6::text='' OR strpos(action,$6)>0 OR strpos(detail,$6)>0 OR ($1 AND strpos(actor_name,$6)>0)
 OR strpos(after_state->>'驳回原因',$6)>0 OR strpos(before_state->>'驳回原因',$6)>0)
 ORDER BY id DESC LIMIT 31 OFFSET $7`, web.Current(r).Can("system.users"), d.Category, ids[0], ids[1], ids[2], d.Search, offset)
	if err != nil {
		adminFail(w, r)
		return
	}
	defer rows.Close()
	link := func(n int) string {
		q.Set("page", strconv.Itoa(n))
		return "/admin/log?" + q.Encode()
	}
	if page.Prev > 0 {
		d.Prev = link(page.Prev)
	}
	for rows.Next() {
		if len(d.Logs) == 30 {
			d.Next = link(page.Next)
			break
		}
		var item logEntry
		var at time.Time
		if err := rows.Scan(&item.ID, &at, &item.Actor, &item.Name, &item.Role, &item.Category, &item.Action, &item.Detail,
			&item.Race, &item.Track, &item.Team, &item.Submission, &item.Before, &item.After); err != nil {
			adminFail(w, r)
			return
		}
		item.Timestamp = at.In(web.China).Format("2006-01-02 15:04:05")
		item.compare()
		d.Logs = append(d.Logs, item)
	}
	rows.Close()
	if rows.Err() != nil {
		adminFail(w, r)
		return
	}
	a.Render(w, r, "admin_log", "操作日志", "admin", d)
}
