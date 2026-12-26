package race

import (
	"context"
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

type raceApp struct {
	*web.App
	hub raceHub
}
type race struct {
	ID                     int64
	Title, Details         string
	Start, End             time.Time
	Min, Max               int
	Fields                 []string
	Board, Xinda, Pending  bool
	SelfSubmit             bool
	PublicVideos           bool
	SubmitStart, SubmitEnd time.Time
	SubmitLimit            int
	Tracks                 []raceTrack
}
type raceTrack struct {
	ID         int64
	Name, Unit string
	Asc        bool
	Version    int64
	Count      int
	Reviewed   bool
}

func (e race) Open() bool {
	now := time.Now()
	return !e.Pending && !now.Before(e.Start) && now.Before(e.End)
}
func (e race) Status() string {
	if e.Pending {
		return "待开放"
	}
	if e.Open() {
		return "报名中"
	}
	if time.Now().Before(e.Start) {
		return "未开始"
	}
	return "报名结束"
}
func (e race) Begin() string        { return e.Start.In(web.China).Format("2006-01-02T15:04") }
func (e race) Finish() string       { return e.End.In(web.China).Format("2006-01-02T15:04") }
func (e race) Extras() string       { return strings.Join(e.Fields, "，") }
func (e race) SubmitBegin() string  { return e.SubmitStart.In(web.China).Format("2006-01-02T15:04") }
func (e race) SubmitFinish() string { return e.SubmitEnd.In(web.China).Format("2006-01-02T15:04") }

func Register(a *web.App, mux *http.ServeMux) {
	s := &raceApp{App: a}
	route := func(pattern, permission string, fn http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			u := web.Current(r)
			if !(permission == "race.read" && u == nil) && !u.Can(permission) {
				if u == nil && r.Method == "GET" && !strings.HasSuffix(r.URL.Path, "/events") {
					http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.Path), 303)
					return
				}
				web.Fail(w, r, 403, "无此竞赛权限")
				return
			}
			if permission == "race.score" && r.Method == "POST" && r.PostFormValue("decision") == "delete" && !u.Can("race.delete") {
				web.Fail(w, r, 403, "没有删除视频成绩的权限")
				return
			}
			if r.Method == "POST" && !s.Allow(fmt.Sprintf("%s:%d", permission, u.ID), map[string]int{"race.signup": 15, "race.manage": 30, "race.entries": 120, "race.score": 180, "race.review": 120, "race.submit": 20}[permission], time.Minute) {
				web.Fail(w, r, 429, "操作频繁，请稍后再试")
				return
			}
			fn(w, r)
		})
	}
	route("GET /races", "race.read", s.list)
	route("GET /boards", "race.board", s.boards)
	for _, path := range []string{"/races/new", "/races/{id}/edit"} {
		route("GET "+path, "race.manage", s.edit)
		route("POST "+path, "race.manage", s.save)
	}
	route("GET /tracks/{id}/signup", "race.signup", s.signup)
	route("POST /tracks/{id}/signup", "race.signup", s.change(s.register))
	route("GET /tracks/{id}/entries", "race.entries", s.roster)
	route("POST /tracks/{id}/entries", "race.entries", s.change(s.removeMember))
	route("GET /tracks/{id}/score", "race.score", s.roster)
	route("POST /tracks/{id}/score", "race.score", s.change(s.score))
	route("GET /admin/reviews", "race.review", s.reviews)
	route("POST /tracks/{id}/review", "race.review", s.change(s.review))
	route("GET /submissions", "race.submit", s.submissions)
	route("GET /tracks/{id}/submit", "race.submit", s.submitPage)
	route("POST /tracks/{id}/submit", "race.submit", s.change(s.submit))
	route("GET /tracks/{id}/board", "race.board", s.board)
	route("GET /tracks/{id}/events", "race.board", s.events)
	// Read-only JSON twins of the pages above. Same permissions, same queries.
	route("GET /api/races", "race.read", s.apiRaces)
	route("GET /api/boards", "race.board", s.apiBoards)
	route("GET /api/tracks/{id}/board", "race.board", s.apiBoard)
}
func raceID(v string) int64 {
	x, err := strconv.ParseInt(v, 10, 64)
	if err != nil || x < 1 {
		return 0
	}
	return x
}
func raceText(v string, n int) bool {
	return v != "" && utf8.ValidString(v) && utf8.RuneCountInString(v) <= n && strings.IndexFunc(v, unicode.IsControl) < 0
}

type raceProblem string

func (p raceProblem) Error() string { return string(p) }
func raceError(w http.ResponseWriter, r *http.Request, err error) {
	if p, ok := err.(raceProblem); ok {
		web.Fail(w, r, 400, string(p))
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		web.Fail(w, r, 404, "比赛或赛道不存在")
		return
	}
	log.Printf("race %s: %v", r.Pattern, err)
	web.Fail(w, r, 500, "竞赛数据读取或保存失败")
}

type raceMine struct {
	TrackID                    int64
	Title, Track, Team, Score  string
	Captain, Board, SelfSubmit bool
}
type raceList struct {
	Notices    []notice
	Mine       []raceMine
	Races      []*race
	Prev, Next int
}

const raceCols = "r.id,r.title,r.details,coalesce(r.reg_start,'epoch'),coalesce(r.reg_end,'epoch'),r.minimum,r.maximum,r.fields,r.board,r.self_submit,coalesce(r.submit_start,r.reg_start,'epoch'),coalesce(r.submit_end,r.reg_end,'epoch'),coalesce(r.submit_limit,0),r.xinda,r.pending_schedule,r.public_videos"

func (e *race) dest() []any {
	return []any{&e.ID, &e.Title, &e.Details, &e.Start, &e.End, &e.Min, &e.Max, &e.Fields, &e.Board, &e.SelfSubmit, &e.SubmitStart, &e.SubmitEnd, &e.SubmitLimit, &e.Xinda, &e.Pending, &e.PublicVideos}
}
func pageParam(r *http.Request) int {
	p := int(raceID(r.URL.Query().Get("p")))
	if p < 1 || p > 100000 {
		p = 1
	}
	return p
}

// raceListData loads the /races view model for both the HTML page and its JSON twin.
func (s *raceApp) raceListData(ctx context.Context, u *web.User, p int) (raceList, error) {
	var d raceList
	var uid int64
	if u != nil {
		uid = u.ID
		rows, err := s.DB.Query(ctx, `SELECT t.id,r.title,t.name,g.name,coalesce(trim_scale(g.score)::text,''),m.position=1,r.board,r.self_submit
  FROM race_members m JOIN race_teams g ON g.id=m.team_id JOIN race_tracks t ON t.id=m.track_id JOIN races r ON r.id=t.race_id
  WHERE user_id=$1 ORDER BY r.reg_end DESC,t.id`, u.ID)
		if err == nil {
			d.Mine, err = pgx.CollectRows(rows, pgx.RowToStructByPos[raceMine])
		}
		if err != nil {
			return d, err
		}
	}
	if p < 1 || p > 100000 {
		p = 1
	}
	d.Prev = p - 1
	rows, err := s.DB.Query(ctx, `SELECT `+raceCols+`,t.id,t.name,t.unit,t.ascending,
 (SELECT count(*) FROM race_teams WHERE track_id=t.id),coalesce(v.reviewed,false)
 FROM (SELECT * FROM races ORDER BY pending_schedule,reg_end>=now() DESC, reg_end DESC,id DESC LIMIT 11 OFFSET $1) r
 JOIN race_tracks t ON t.race_id=r.id LEFT JOIN race_review_tracks v ON v.track_id=t.id AND v.user_id=$2
 ORDER BY r.pending_schedule,r.reg_end>=now() DESC,r.reg_end DESC,r.id DESC,t.id`, 10*(p-1), uid)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	var last *race
	for rows.Next() {
		var e race
		var t raceTrack
		if err = rows.Scan(append(e.dest(), &t.ID, &t.Name, &t.Unit, &t.Asc, &t.Count, &t.Reviewed)...); err != nil {
			return d, err
		}
		if last == nil || last.ID != e.ID {
			if len(d.Races) == 10 {
				d.Next = p + 1
				break
			}
			last = &e
			d.Races = append(d.Races, last)
		}
		last.Tracks = append(last.Tracks, t)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return d, err
	}
	if u == nil || u.Can("docs.read") {
		d.Notices, err = notices(ctx, s.DB)
		if err != nil {
			return d, err
		}
	}
	return d, nil
}

func (s *raceApp) list(w http.ResponseWriter, r *http.Request) {
	d, err := s.raceListData(r.Context(), web.Current(r), pageParam(r))
	if err != nil {
		raceError(w, r, err)
		return
	}
	s.Render(w, r, "races", "竞赛报名", "races", d)
}

func (s *raceApp) edit(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	e := race{Start: now, End: now.AddDate(0, 0, 14), Min: 1, Max: 3, Board: true, SubmitStart: now, SubmitEnd: now.AddDate(0, 0, 14), SubmitLimit: 3, Tracks: []raceTrack{{Unit: "s", Asc: true}}}
	if r.PathValue("id") != "" {
		ctx := r.Context()
		err := s.DB.QueryRow(ctx, "SELECT "+raceCols+" FROM races r WHERE r.id=$1", raceID(r.PathValue("id"))).Scan(e.dest()...)
		if err != nil {
			raceError(w, r, err)
			return
		}
		rows, err := s.DB.Query(ctx, "SELECT id,name,unit,ascending,revision,0,false FROM race_tracks WHERE race_id=$1 ORDER BY id", e.ID)
		if err == nil {
			e.Tracks, err = pgx.CollectRows(rows, pgx.RowToStructByPos[raceTrack])
		}
		if err != nil {
			raceError(w, r, err)
			return
		}
	}
	s.Render(w, r, "race_edit", "比赛设置", "races", e)
}
func raceForm(r *http.Request) (race, error) {
	get := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	e := race{Xinda: get("xinda") == "on", ID: raceID(r.PathValue("id")), Title: get("title"), Details: get("details"), Board: get("board") == "on", Fields: []string{}}
	if r.PathValue("id") != "" && e.ID == 0 {
		return e, pgx.ErrNoRows
	}
	e.Start, _ = time.ParseInLocation("2006-01-02T15:04", get("start"), web.China)
	e.End, _ = time.ParseInLocation("2006-01-02T15:04", get("end"), web.China)
	if !raceText(e.Title, 80) || utf8.RuneCountInString(e.Details) > 2000 || e.Start.IsZero() || !e.End.After(e.Start) {
		return e, raceProblem("检查比赛名称、说明和报名时间")
	}
	e.SelfSubmit = get("self_submit") == "on"
	e.PublicVideos = get("public_videos") == "on"
	e.SubmitStart, _ = time.ParseInLocation("2006-01-02T15:04", get("submit_start"), web.China)
	e.SubmitEnd, _ = time.ParseInLocation("2006-01-02T15:04", get("submit_end"), web.China)
	e.SubmitLimit = int(raceID(get("submit_limit")))
	if e.SubmitStart.IsZero() || !e.SubmitEnd.After(e.SubmitStart) || e.SubmitLimit < 1 || e.SubmitLimit > 20 {
		if e.SelfSubmit {
			return e, raceProblem("请设置有效的成绩提交时段和每队提交次数（1–20 次）")
		}
		e.SubmitStart, e.SubmitEnd, e.SubmitLimit = e.Start, e.End, 3
	}
	if e.ID != 0 {
		return e, nil
	}
	e.Min = int(raceID(get("min")))
	e.Max = int(raceID(get("max")))
	if e.Min < 1 || e.Max < e.Min || e.Max > 30 {
		return e, raceProblem("人数范围须在 1 到 30 之间")
	}
	used := map[string]bool{"姓名": true, "学号": true}
	for _, key := range strings.FieldsFunc(get("fields"), func(c rune) bool { return strings.ContainsRune("，,、\r\n", c) }) {
		key = strings.TrimSpace(key)
		if !raceText(key, 24) || used[key] || len(e.Fields) >= 12 {
			return e, raceProblem("附加字段最多 12 个，每项 1–24 字，不可重复或包含姓名、学号")
		}
		used[key] = true
		e.Fields = append(e.Fields, key)
	}
	names, units, dirs := r.PostForm["track"], r.PostForm["unit"], r.PostForm["order"]
	if len(names) == 0 || len(names) > 30 || len(names) != len(units) || len(names) != len(dirs) {
		return e, raceProblem("请设置 1–30 条赛道")
	}
	used = map[string]bool{}
	for i, v := range names {
		t := raceTrack{Name: strings.TrimSpace(v), Unit: strings.TrimSpace(units[i]), Asc: dirs[i] == "asc"}
		if !raceText(t.Name, 48) || used[t.Name] || !raceText(t.Unit, 12) || (!t.Asc && dirs[i] != "desc") {
			return e, raceProblem("请检查赛道名称、单位和排序，名称不可重复")
		}
		if e.Xinda && (!t.Asc || t.Unit != "秒" || (t.Name != "光电组" && t.Name != "镜头组" && t.Name != "电磁组")) {
			return e, raceProblem("信达杯须用光电组、电磁组或镜头组，按秒从低到高排名")
		}
		used[t.Name] = true
		e.Tracks = append(e.Tracks, t)
	}
	return e, nil
}
func (s *raceApp) save(w http.ResponseWriter, r *http.Request) {
	e, err := raceForm(r)
	if err != nil {
		raceError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		raceError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var changed []int64
	event := web.AuditEvent{Category: "比赛", Action: "创建比赛", Detail: e.Title}
	if e.ID == 0 {
		err = tx.QueryRow(ctx, `INSERT INTO races(title,details,reg_start,reg_end,minimum,maximum,fields,board,xinda)
  VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`, e.Title, e.Details, e.Start, e.End, e.Min, e.Max, e.Fields, e.Board, e.Xinda).Scan(&e.ID)
		for _, t := range e.Tracks {
			if err != nil {
				break
			}
			_, err = tx.Exec(ctx, "INSERT INTO race_tracks(race_id,name,unit,ascending) VALUES ($1,$2,$3,$4)", e.ID, t.Name, t.Unit, t.Asc)
		}
	} else {
		var previous race
		if err = tx.QueryRow(ctx, "SELECT "+raceCols+" FROM races r WHERE r.id=$1 FOR UPDATE", e.ID).Scan(previous.dest()...); err != nil {
			raceError(w, r, err)
			return
		}
		event.Action, event.Before = "修改比赛", previous.auditSettings()
		var visibilityChanged bool
		err = tx.QueryRow(ctx, "UPDATE races SET title=$1,details=$2,reg_start=$3,reg_end=$4,board=$5,pending_schedule=false,submit_limit=COALESCE(submit_limit,3) WHERE id=$6 RETURNING xinda,public_videos<>$7", e.Title, e.Details, e.Start, e.End, e.Board, e.ID, e.PublicVideos).Scan(&e.Xinda, &visibilityChanged)
		if err == nil && (!e.Board || visibilityChanged) {
			var rows pgx.Rows
			rows, err = tx.Query(ctx, "UPDATE race_tracks SET revision=revision+1 WHERE race_id=$1 RETURNING id", e.ID)
			if err == nil {
				changed, err = pgx.CollectRows(rows, pgx.RowTo[int64])
			}
		}
	}
	if err == nil && e.Xinda && !e.SelfSubmit {
		err = raceProblem("信达杯自动计分须开启视频提交并明确提交时段和次数")
	}
	if err == nil {
		_, err = tx.Exec(ctx, "UPDATE races SET self_submit=$1, submit_start=$2, submit_end=$3, submit_limit=$4, public_videos=$5 WHERE id=$6", e.SelfSubmit, e.SubmitStart, e.SubmitEnd, e.SubmitLimit, e.PublicVideos, e.ID)
	}
	if err == nil {
		event.Race, event.After = e.ID, e.auditSettings()
		err = event.Record(ctx, tx, web.Current(r).ID)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		raceError(w, r, err)
		return
	}
	for _, id := range changed {
		s.hub.publish(id, raceEvent{})
	}
	http.Redirect(w, r, "/races", 303)
}

type raceQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func raceTrackInfo(ctx context.Context, q raceQuerier, id int64, lock bool) (race, raceTrack, error) {
	var e race
	var t raceTrack
	sql := "SELECT " + raceCols + ",t.id,t.name,t.unit,t.ascending,t.revision FROM races r JOIN race_tracks t ON r.id=t.race_id WHERE t.id=$1"
	if lock {
		sql += " FOR SHARE OF r FOR UPDATE OF t"
	}
	err := q.QueryRow(ctx, sql, id).Scan(append(e.dest(), &t.ID, &t.Name, &t.Unit, &t.Asc, &t.Version)...)
	return e, t, err
}
