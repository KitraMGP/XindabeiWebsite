package race

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"smartcar/internal/web"
)

type submissionSummary struct {
	TrackID                         int64
	Title, Track, Team, Score, Unit string
	Start, End                      time.Time
	Attempts, Limit                 int
	Board, Enabled, Xinda           bool
}

func (s submissionSummary) Status() string {
	switch {
	case !s.Enabled:
		return "已关闭"
	case time.Now().Before(s.Start):
		return "未开始"
	case !time.Now().Before(s.End):
		return "已截止"
	case s.Attempts >= s.Limit:
		return "次数已用完"
	}
	return "可提交"
}
func (s submissionSummary) Allowed() bool { return s.Status() == "可提交" }

const summarySQL = `SELECT t.id,r.title,t.name,g.name,coalesce(trim_scale(g.score)::text,''),t.unit,
 coalesce(r.submit_start,r.reg_start),coalesce(r.submit_end,r.reg_end),
 (SELECT count(*) FROM race_submissions x WHERE x.team_id=g.id),r.submit_limit,r.board,r.self_submit,r.xinda
 FROM race_members m JOIN race_teams g ON g.id=m.team_id
 JOIN race_tracks t ON t.id=m.track_id JOIN races r ON r.id=t.race_id
 WHERE m.user_id=$1 `

func (s *raceApp) submissions(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.Query(r.Context(), summarySQL+`AND (r.self_submit OR EXISTS(SELECT 1 FROM race_submissions x WHERE x.team_id=g.id))
 ORDER BY r.self_submit DESC, r.submit_end DESC,t.id`, web.Current(r).ID)
	if err != nil {
		raceError(w, r, err)
		return
	}
	tracks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[submissionSummary])
	if err != nil {
		raceError(w, r, err)
		return
	}
	s.Render(w, r, "submissions", "成绩提交", "submissions", tracks)
}

type attempt struct {
	ID, TeamID                int64
	Team, Name, Score, Video  string
	At                        time.Time
	Valid, Current, Consent   bool
	Raw                       string
	Driver, Parking, Obstacle bool
	Loops, Crossings          int
	Review, Reason            string
}

func (x attempt) Summary() string {
	return (adjustment{x.Raw, x.Driver, x.Parking, x.Obstacle, x.Loops, x.Crossings}).Summary()
}

const attemptFields = `SELECT x.id,g.id,g.name,u.name,trim_scale(x.score)::text,x.video_id,x.submitted_at,x.valid,coalesce(x.id=g.current_submission,false),x.consent,
 coalesce(trim_scale(x.raw_seconds)::text,''),x.own_driver,x.parking_fault,x.obstacle_removed,x.missed_loops,x.wrong_crossings,x.review_status,x.rejection_reason`
const attemptTables = ` FROM race_submissions x JOIN race_teams g ON g.id=x.team_id JOIN users u ON u.id=x.user_id `
const attemptsSQL = attemptFields + attemptTables

type submitData struct {
	submissionSummary
	Groups           []trackChoice
	ID               int64
	Kbps, Seconds    int
	VideoID, Pending string
	History          []attempt
}

func (s *raceApp) submitPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, uid := raceID(r.PathValue("id")), web.Current(r).ID
	rows, err := s.DB.Query(ctx, summarySQL+" AND t.id=$2", uid, id)
	if err != nil {
		raceError(w, r, err)
		return
	}
	var d submitData
	d.submissionSummary, err = pgx.CollectOneRow(rows, pgx.RowToStructByPos[submissionSummary])
	if err == pgx.ErrNoRows {
		web.Fail(w, r, 403, "仅本赛道参赛队员可以提交")
		return
	}
	if err != nil {
		raceError(w, r, err)
		return
	}
	err = s.DB.QueryRow(ctx, `SELECT m.team_id,settings.kbps,settings.seconds,CASE WHEN v.complete THEN v.id ELSE '' END,CASE WHEN NOT v.complete THEN v.id ELSE '' END FROM race_members m
 JOIN video_settings settings ON settings.singleton
 LEFT JOIN LATERAL (
  SELECT id, complete FROM race_videos v WHERE v.team_id=m.team_id AND (v.complete OR (v.received=v.total AND v.error=''))
   AND NOT EXISTS(SELECT 1 FROM race_submissions x WHERE x.video_id=v.id)
  ORDER BY v.updated_at DESC LIMIT 1
 ) v ON true WHERE m.user_id=$1 AND m.track_id=$2`, uid, id).Scan(&d.ID, &d.Kbps, &d.Seconds, &d.VideoID, &d.Pending)
	if err != nil {
		raceError(w, r, err)
		return
	}
	rows, err = s.DB.Query(ctx, attemptsSQL+" WHERE g.id=$1 ORDER BY x.id DESC", d.ID)
	if err == nil {
		d.History, err = pgx.CollectRows(rows, pgx.RowToStructByPos[attempt])
	}
	if err != nil {
		raceError(w, r, err)
		return
	}
	d.Groups, err = s.trackChoices(r, id)
	if err != nil {
		raceError(w, r, err)
		return
	}
	s.Render(w, r, "submission", "提交成绩", "submissions", d)
}

// The track lock serializes submissions, consent changes and moderation.
func (s *raceApp) submit(r *http.Request, tx *raceTx, e race, t raceTrack) (int64, error) {
	ctx := r.Context()
	uid := web.Current(r).ID
	var team int64
	err := tx.QueryRow(ctx, `SELECT g.id FROM race_teams g JOIN race_members m ON m.team_id=g.id
 WHERE g.track_id=$1 AND m.user_id=$2 AND has_permission(m.user_id,'race.submit') FOR UPDATE OF g`, t.ID, uid).Scan(&team)
	if err == pgx.ErrNoRows {
		return 0, raceProblem("仅本赛道参赛队员可以提交")
	}
	if err != nil {
		return 0, err
	}
	if team != raceID(r.PostFormValue("team")) {
		return 0, raceProblem("参赛队伍已变更，请刷新页面")
	}
	// Consent is independent of the submission window and attempt limit.
	if decision := r.PostFormValue("decision"); decision != "" {
		if decision != "grant" && decision != "revoke" {
			return 0, raceProblem("请选择视频公开方式")
		}
		submission := raceID(r.PostFormValue("submission"))
		if submission == 0 {
			return 0, raceProblem("当前成绩已变更，请刷新页面后重试")
		}
		action := "授权公开视频"
		if decision == "revoke" {
			action = "撤销公开授权"
		}
		if err := tx.before(ctx, action, team, submission); err != nil {
			if err == pgx.ErrNoRows {
				return 0, raceProblem("当前成绩已变更，请刷新页面后重试")
			}
			return 0, err
		}
		// Legacy published rows must also clear their approval on revocation.
		cmd, err := tx.Exec(ctx, `UPDATE race_submissions x SET consent=$1,published=false FROM race_teams g
 WHERE g.id=$2 AND x.team_id=g.id AND x.id=g.current_submission AND x.id=$3 AND x.valid`,
			decision == "grant", team, submission)
		if err != nil {
			return 0, err
		}
		if cmd.RowsAffected() == 0 {
			return 0, raceProblem("当前成绩已变更，请刷新页面后重试")
		}
		return team, nil
	}
	if !e.SelfSubmit || time.Now().Before(e.SubmitStart) || !time.Now().Before(e.SubmitEnd) {
		return 0, raceProblem("当前不在成绩提交时段内")
	}
	var attempts int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM race_submissions WHERE team_id=$1", team).Scan(&attempts); err != nil {
		return 0, err
	}
	if attempts >= e.SubmitLimit {
		return 0, raceProblem("本队成绩提交次数已用完")
	}
	score := strings.TrimSpace(r.PostFormValue("score"))
	var adj adjustment
	if e.Xinda {
		adj, score, err = xindaScore(t.Name, r.PostForm)
		if err != nil {
			return 0, err
		}
	} else if !raceNumber.MatchString(score) || strings.HasPrefix(score, "-") {
		return 0, raceProblem("成绩须为非负数，最多 9 位整数、3 位小数")
	}
	video := r.PostFormValue("video")
	var valid bool
	err = tx.QueryRow(ctx, `SELECT complete AND NOT EXISTS(SELECT 1 FROM race_submissions WHERE video_id=$1)
 FROM race_videos WHERE id=$1 AND team_id=$2 FOR UPDATE`, video, team).Scan(&valid)
	if err == pgx.ErrNoRows || err == nil && !valid {
		return 0, raceProblem("请先完成本队比赛视频上传，每个视频只能提交一次")
	}
	if err != nil {
		return 0, err
	}
	if err := tx.before(ctx, "提交成绩", team, 0); err != nil {
		return 0, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO race_submissions(team_id,video_id,score,user_id,raw_seconds,own_driver,parking_fault,obstacle_removed,missed_loops,wrong_crossings,consent)
 VALUES($1,$2,$3::text::numeric,$4,nullif($5::text,'')::numeric,$6,$7,$8,$9,$10,$11) RETURNING id`, team, video, score, uid, adj.Raw, adj.Driver, adj.Parking, adj.Obstacle, adj.Loops, adj.Crossings, len(r.PostForm["consent"]) == 1 && r.PostFormValue("consent") == "on").Scan(&tx.event.Submission)
	if err != nil {
		return 0, err
	}
	tx.skipBoard = true
	return team, nil
}

// Only approved, non-voided submissions can be valid. Use submission order, not review order.
// Xinda uses the fastest valid attempt (latest on ties). Other races use the latest. Manually setting
// (or clearing) a score supersedes earlier submissions without deleting them.
func refreshScore(ctx context.Context, tx pgx.Tx, team int64) error {
	_, err := tx.Exec(ctx, `UPDATE race_teams g SET (score,current_submission)=(
  SELECT coalesce(x.score,g.manual_score),x.id
  FROM (SELECT 1) seed LEFT JOIN LATERAL (
   SELECT id,score FROM race_submissions WHERE team_id=g.id AND valid AND submitted_at>=g.manual_at ORDER BY CASE WHEN r.xinda THEN score END ASC,id DESC LIMIT 1
  ) x ON true
 ) FROM race_tracks t JOIN races r ON t.race_id=r.id WHERE g.id=$1 AND g.track_id=t.id`, team)
	return err
}

func (s *raceApp) moderateSubmission(r *http.Request, tx *raceTx, t raceTrack) (int64, error) {
	decision := r.PostFormValue("decision")
	action := map[string]string{"void": "作废成绩", "restore": "恢复成绩", "delete": "删除成绩和视频"}[decision]
	if action == "" {
		return 0, raceProblem("请选择成绩处理方式")
	}
	if err := tx.before(r.Context(), action, 0, raceID(r.PostFormValue("submission"))); err != nil {
		if err == pgx.ErrNoRows && decision != "delete" {
			return 0, raceProblem("只能作废或恢复已通过审核的成绩")
		}
		return 0, err
	}
	if decision == "delete" {
		ctx := r.Context()
		var team int64
		// Lock the team before its video, as uploads do. Attempts are counted
		// from submissions, so removing one row also refunds a voided attempt.
		err := tx.QueryRow(ctx, `WITH target AS (
 SELECT g.id FROM race_teams g JOIN race_submissions x ON x.team_id=g.id
 WHERE g.track_id=$1 AND x.id=$2 AND has_permission($3,'race.score') AND has_permission($3,'race.delete') FOR UPDATE OF g
), removed AS (
 DELETE FROM race_submissions x USING target WHERE x.team_id=target.id AND x.id=$2
 RETURNING x.team_id,x.video_id
)
DELETE FROM race_videos v USING removed WHERE v.id=removed.video_id AND v.team_id=removed.team_id
 RETURNING v.team_id,v.id`, t.ID, raceID(r.PostFormValue("submission")), web.Current(r).ID).Scan(&team, &tx.deletedVideo)
		if err != nil {
			return 0, err
		}
		return team, refreshScore(ctx, tx, team)
	}
	var team int64
	err := tx.QueryRow(r.Context(), `UPDATE race_submissions x SET valid=$1 FROM race_teams g
 WHERE x.team_id=g.id AND g.track_id=$2 AND x.id=$3 AND x.review_status='approved' RETURNING g.id`, decision == "restore", t.ID, raceID(r.PostFormValue("submission"))).Scan(&team)
	if err == pgx.ErrNoRows {
		return 0, raceProblem("只能作废或恢复已通过审核的成绩")
	}
	if err != nil {
		return 0, err
	}
	return team, refreshScore(r.Context(), tx, team)
}

func (s *raceApp) history(ctx context.Context, d *racePage, page int) error {
	if page < 1 || page > 100000 {
		page = 1
	}
	rows, err := s.DB.Query(ctx, attemptsSQL+" WHERE g.track_id=$1 ORDER BY x.id DESC LIMIT 26 OFFSET $2", d.Track.ID, 25*(page-1))
	if err != nil {
		return err
	}
	d.History, err = pgx.CollectRows(rows, pgx.RowToStructByPos[attempt])
	d.Prev = page - 1
	if len(d.History) > 25 {
		d.History = d.History[:25]
		d.Next = page + 1
	}
	return err
}
