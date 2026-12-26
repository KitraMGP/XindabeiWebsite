package race

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"smartcar/internal/outbox"
	"smartcar/internal/video"
	"smartcar/internal/web"
)

type racePage struct {
	Race       race
	Track      raceTrack
	Groups     []trackChoice
	MyTeam     int64
	Slots      []int
	Entries    []raceEntry
	Rows       []raceRow
	Scoring    bool
	History    []attempt
	Prev, Next int
}

type trackChoice struct {
	ID, Team   int64
	Name, Unit string
	Reviewed   bool
}

// Keep group numbers stable across views, including tracks without a score.
func (s *raceApp) trackChoices(r *http.Request, id int64) ([]trackChoice, error) {
	u := web.Current(r)
	if !s.ParticipantView(r) {
		return nil, nil
	}
	rows, err := s.DB.Query(r.Context(), `SELECT t.id,coalesce(m.team_id,0),t.name,t.unit,coalesce(v.reviewed,false)
  FROM race_tracks t LEFT JOIN race_members m ON m.track_id=t.id AND m.user_id=$2
  LEFT JOIN race_review_tracks v ON v.track_id=t.id AND v.user_id=$2
  WHERE t.race_id=(SELECT race_id FROM race_tracks WHERE id=$1) ORDER BY t.id`, id, u.ID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[trackChoice])
}

func (s *raceApp) signup(w http.ResponseWriter, r *http.Request) {
	e, t, err := raceTrackInfo(r.Context(), s.DB, raceID(r.PathValue("id")), false)
	if err != nil {
		raceError(w, r, err)
		return
	}
	if !e.Open() {
		web.Fail(w, r, 400, "不在报名时间内")
		return
	}
	var reviewed bool
	if err := s.DB.QueryRow(r.Context(), `SELECT EXISTS (SELECT FROM race_review_tracks
 WHERE user_id=$1 AND track_id=$2 AND reviewed)`, web.Current(r).ID, t.ID).Scan(&reviewed); err != nil {
		raceError(w, r, err)
		return
	}
	if reviewed {
		web.Fail(w, r, 400, "你已审核过本组成绩，不能再报名本组")
		return
	}
	d := racePage{Race: e, Track: t}
	d.Groups, err = s.trackChoices(r, t.ID)
	if err != nil {
		raceError(w, r, err)
		return
	}
	for i := 1; i <= e.Max; i++ {
		d.Slots = append(d.Slots, i)
	}
	s.Render(w, r, "race_signup", "队伍报名", "races", d)
}

type raceTx struct {
	pgx.Tx
	deletedVideo string
	event        web.AuditEvent
	dissolved    bool
	skipBoard    bool // A pending or rejected submission has no public effect.
}

type raceChange func(*http.Request, *raceTx, race, raceTrack) (int64, error)

// A track row lock serializes each roster/score edit and revision. No DB connection
// is retained while streaming. Missed or reordered notifications trigger a resync.
func (s *raceApp) change(fn raceChange) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		tx, err := s.DB.Begin(ctx)
		if err != nil {
			raceError(w, r, err)
			return
		}
		defer tx.Rollback(ctx)
		e, t, err := raceTrackInfo(ctx, tx, raceID(r.PathValue("id")), true)
		if err != nil {
			raceError(w, r, err)
			return
		}
		change := raceTx{Tx: tx, event: web.AuditEvent{Race: e.ID, Track: t.ID, Category: "成绩"}}
		id, err := fn(r, &change, e, t)
		var event raceEvent
		updateBoard := id != 0 && !change.skipBoard
		if err == nil && updateBoard {
			_, err = tx.Exec(ctx, "UPDATE race_tracks SET revision=revision+1 WHERE id=$1", t.ID)
			if err == nil && e.Board {
				event, err = raceDelta(ctx, tx, t, id)
			}
		}
		if err == nil {
			change.event.Team = id
			if !change.dissolved {
				change.event.After, err = change.snapshot(ctx)
			}
			if err == nil {
				change.event.Detail = e.Title + " · " + t.Name + " · " + change.event.Detail
				err = change.event.Record(ctx, tx, web.Current(r).ID)
			}
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			if pg, ok := err.(*pgconn.PgError); ok && pg.Code == "23505" {
				err = raceProblem("本赛道已有同名队伍，或队员已报名")
			}
			raceError(w, r, err)
			return
		}
		if e.Board && updateBoard {
			s.hub.publish(t.ID, event)
		}
		if change.deletedVideo != "" {
			video.RemoveFiles(s.VideoDir, change.deletedVideo)
		}
		dst := "/races"
		if strings.HasSuffix(r.URL.Path, "/review") {
			dst = "/admin/reviews"
		}
		if strings.HasSuffix(r.URL.Path, "/score") || strings.HasSuffix(r.URL.Path, "/entries") || strings.HasSuffix(r.URL.Path, "/submit") {
			dst = r.URL.Path
		}
		http.Redirect(w, r, dst, 303)
	}
}

func (s *raceApp) register(r *http.Request, tx *raceTx, e race, t raceTrack) (int64, error) {
	if !e.Open() {
		return 0, raceProblem("不在报名时间内")
	}
	get := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	team := get("team")
	if !raceText(team, 32) {
		return 0, raceProblem("队名应为 1–32 字")
	}
	// Reject mismatched forms (including stale roster sizes) before creating a team.
	for key, values := range r.PostForm {
		if key == "team" || key == "csrf" {
			continue
		}
		var k string
		switch {
		case strings.HasPrefix(key, "name"):
			k = strings.TrimPrefix(key, "name")
		case strings.HasPrefix(key, "student_id"):
			k = strings.TrimPrefix(key, "student_id")
		case strings.HasPrefix(key, "f"):
			field := strings.TrimPrefix(key, "f")
			slot, index, found := strings.Cut(field, "_")
			n, err := strconv.Atoi(index)
			if !found || err != nil || n < 0 || n >= len(e.Fields) {
				return 0, raceProblem("附加字段不匹配，请重新打开报名表")
			}
			k = slot
		}
		if n := raceID(k); n == 0 || n > int64(e.Max) || len(values) != 1 {
			return 0, raceProblem("报名人数或字段不匹配，请重新打开报名表")
		}
	}
	ctx := r.Context()
	var id int64
	err := tx.QueryRow(ctx, "INSERT INTO race_teams(track_id,name) VALUES ($1,$2) RETURNING id", t.ID, team).Scan(&id)
	if err != nil {
		return 0, err
	}
	var recipients []string
	for i := 1; i <= e.Max; i++ {
		key := strconv.Itoa(i)
		name, studentID := get("name"+key), strings.ToLower(get("student_id"+key))
		answers := make([]string, len(e.Fields))
		empty := name == "" && studentID == ""
		for j := range answers {
			answers[j] = get("f" + key + "_" + strconv.Itoa(j))
			empty = empty && answers[j] == ""
		}
		if i > e.Min && empty {
			continue
		}
		if !raceText(name, 40) || !raceText(studentID, 32) {
			return 0, raceProblem("请完整填写队员姓名和学号")
		}
		for j, v := range answers {
			if !raceText(v, 128) {
				return 0, raceProblem("请填写每名队员的" + e.Fields[j] + "（限 128 字）")
			}
		}
		var uid int64
		var email string
		var reviewed bool
		err = tx.QueryRow(ctx, `SELECT id,email,EXISTS (SELECT FROM race_review_tracks WHERE user_id=users.id AND track_id=$3 AND reviewed)
 FROM users WHERE name=$1 AND student_id=$2 AND has_permission(id,'race.signup') FOR SHARE`, name, studentID, t.ID).Scan(&uid, &email, &reviewed)
		if err == pgx.ErrNoRows {
			return 0, raceProblem("队员 " + key + " 的姓名和学号未匹配到可报名账号")
		}
		if err != nil {
			return 0, err
		}
		if i == 1 && web.Current(r).ID != uid {
			return 0, raceProblem("队员 1 须为当前登录用户")
		}
		if reviewed {
			return 0, raceProblem("队员 " + key + " 已审核过本组成绩，不能报名本组")
		}
		_, err = tx.Exec(ctx, "INSERT INTO race_members(track_id,team_id,user_id,position,answers) VALUES ($1,$2,$3,$4,$5)", t.ID, id, uid, i, answers)
		if err != nil {
			return 0, err
		}
		if email != "" {
			recipients = append(recipients, email)
		}
	}
	tx.event.Category, tx.event.Action = "报名", "队伍报名"
	if len(recipients) == 0 {
		return id, nil
	}
	body := fmt.Sprintf("你已加入“%s”，成功报名%s · %s。\n如需退出，请联系报名管理员。\n%s/races", team, e.Title, t.Name, s.Origin)
	for _, email := range recipients {
		if err = outbox.Enqueue(ctx, tx, email, "竞赛报名成功", body); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (s *raceApp) removeMember(r *http.Request, tx *raceTx, e race, t raceTrack) (int64, error) {
	ctx := r.Context()
	id := raceID(r.PostFormValue("team"))
	uid := raceID(r.PostFormValue("user"))
	var dissolve bool
	err := tx.QueryRow(ctx, `SELECT position=1 OR (SELECT count(*) FROM race_members WHERE team_id=m.team_id)<=$4
 FROM race_members m WHERE track_id=$1 AND user_id=$2 AND team_id=$3`, t.ID, uid, id, e.Min).Scan(&dissolve)
	if err == pgx.ErrNoRows {
		return 0, raceProblem("该队员已不在队伍中，请刷新报名表")
	}
	if err != nil {
		return 0, err
	}
	// A stale remove-member confirmation must never dissolve the whole team.
	decision := r.PostFormValue("decision")
	if (dissolve && decision != "dissolve") || (!dissolve && decision != "remove") {
		return 0, raceProblem("请刷新报名表并重新确认移除范围")
	}
	tx.event.Category, tx.dissolved = "报名", dissolve
	action := "移除队员"
	if dissolve {
		action = "解散队伍"
	}
	if err = tx.before(ctx, action, id, 0); err != nil {
		return 0, err
	}
	if dissolve {
		_, err = tx.Exec(ctx, "DELETE FROM race_teams WHERE id=$1", id)
	} else {
		_, err = tx.Exec(ctx, "DELETE FROM race_members WHERE team_id=$1 AND user_id=$2", id, uid)
	}
	return id, err
}

var raceNumber = regexp.MustCompile(`^-?[0-9]{1,9}([.][0-9]{1,3})?$`)

func (s *raceApp) score(r *http.Request, tx *raceTx, e race, t raceTrack) (int64, error) {
	if r.PostFormValue("submission") != "" || r.PostFormValue("decision") != "" {
		return s.moderateSubmission(r, tx, t)
	}
	if e.Xinda {
		return 0, raceProblem("信达杯请通过视频提交记录复核成绩")
	}
	id := raceID(r.PostFormValue("team"))
	score := strings.TrimSpace(r.PostFormValue("score"))
	if score != "" && !raceNumber.MatchString(score) {
		return 0, raceProblem("成绩最多 9 位整数、3 位小数")
	}
	action := "人工录分"
	if score == "" {
		action = "清空成绩"
	}
	if err := tx.before(r.Context(), action, id, 0); err != nil {
		if err == pgx.ErrNoRows {
			return 0, raceProblem("队伍不存在")
		}
		return 0, err
	}
	cmd, err := tx.Exec(r.Context(), "UPDATE race_teams SET score=nullif($1,'')::numeric,manual_score=nullif($1,'')::numeric,manual_at=clock_timestamp(),current_submission=NULL WHERE id=$2 AND track_id=$3", score, id, t.ID)
	if err == nil && cmd.RowsAffected() != 1 {
		err = raceProblem("队伍不存在")
	}
	return id, err
}

type raceEntry struct {
	ID          int64
	Team, Score string
	Members     []raceMember
}
type raceMember struct {
	ID              int64
	Name, StudentID string
	Captain         bool
	Answers         []string
}

func (s *raceApp) roster(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	e, t, err := raceTrackInfo(ctx, s.DB, raceID(r.PathValue("id")), false)
	if err != nil {
		raceError(w, r, err)
		return
	}
	d := racePage{Race: e, Track: t, Scoring: strings.HasSuffix(r.URL.Path, "/score")}
	rows, err := s.DB.Query(ctx, `SELECT g.id,g.name,coalesce(trim_scale(g.score)::text,''),u.id,u.name,
 CASE WHEN $2 THEN '' ELSE u.student_id END, m.position=1,CASE WHEN $2 THEN '{}'::text[] ELSE m.answers END
 FROM race_teams g JOIN race_members m ON m.team_id=g.id JOIN users u ON u.id=m.user_id
 WHERE g.track_id=$1 ORDER BY g.id,m.position`, t.ID, d.Scoring)
	if err != nil {
		raceError(w, r, err)
		return
	}
	defer rows.Close()
	var last *raceEntry
	for rows.Next() {
		var entry raceEntry
		var m raceMember
		if err = rows.Scan(&entry.ID, &entry.Team, &entry.Score, &m.ID, &m.Name, &m.StudentID, &m.Captain, &m.Answers); err != nil {
			raceError(w, r, err)
			return
		}
		if last == nil || last.ID != entry.ID {
			d.Entries = append(d.Entries, entry)
			last = &d.Entries[len(d.Entries)-1]
		}
		last.Members = append(last.Members, m)
	}
	if rows.Err() != nil {
		raceError(w, r, rows.Err())
		return
	}
	if d.Scoring {
		if err = s.history(ctx, &d, int(raceID(r.URL.Query().Get("p")))); err != nil {
			raceError(w, r, err)
			return
		}
	}
	s.Render(w, r, "race_roster", "参赛队伍", "races", d)
}
