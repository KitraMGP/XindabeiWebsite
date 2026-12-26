package race

import (
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"smartcar/internal/web"
)

type reviewItem struct {
	attempt
	TrackID            int64
	Title, Track, Unit string
	ReviewedAt         *time.Time
}

type reviewPage struct {
	Items      []reviewItem
	Mine       bool
	Prev, Next int
}

// Check the actual track, not its name or the submitting team.
const independentReviewer = `x.user_id <> $1 AND can_review_track($1,g.track_id)`

func (s *raceApp) reviews(w http.ResponseWriter, r *http.Request) {
	page := pageParam(r)
	d := reviewPage{Mine: r.URL.Query().Get("view") == "mine", Prev: page - 1}
	query := attemptFields + `,t.id,r.title,t.name,t.unit,x.reviewed_at ` + attemptTables + `
 JOIN race_tracks t ON t.id=g.track_id JOIN races r ON r.id=t.race_id `
	if d.Mine {
		query += `WHERE x.reviewed_by=$1 AND ` + independentReviewer + ` ORDER BY x.reviewed_at DESC,x.id DESC`
	} else {
		query += `WHERE x.review_status='pending' AND ` + independentReviewer + ` ORDER BY x.id`
	}
	const size = 10
	rows, err := s.DB.Query(r.Context(), query+` LIMIT $2 OFFSET $3`, web.Current(r).ID, size+1, (page-1)*size)
	if err == nil {
		d.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[reviewItem])
	}
	if err != nil {
		raceError(w, r, err)
		return
	}
	if len(d.Items) > size {
		d.Items = d.Items[:size]
		d.Next = page + 1
	}
	s.Render(w, r, "video_reviews", "比赛视频审核", "admin", d)
}

func (s *raceApp) review(r *http.Request, tx *raceTx, _ race, t raceTrack) (int64, error) {
	var status, reason string
	switch r.PostFormValue("decision") {
	case "approve":
		status = "approved"
	case "reject":
		status = "rejected"
		reason = strings.TrimSpace(r.PostFormValue("reason"))
		if !raceText(reason, 200) {
			return 0, raceProblem("请填写驳回原因（1–200 字，单行）")
		}
	default:
		return 0, raceProblem("请选择审核通过或驳回")
	}
	ctx := r.Context()
	tx.event.Category = "审核"
	action := "审核通过"
	if status == "rejected" {
		action = "驳回成绩"
	}
	if err := tx.before(ctx, action, 0, raceID(r.PostFormValue("submission"))); err != nil {
		if err == pgx.ErrNoRows {
			return 0, raceProblem("该记录已移除或不属于本组")
		}
		return 0, err
	}
	var team int64
	err := tx.QueryRow(ctx, `UPDATE race_submissions x SET review_status=$2,valid=($2='approved'),
 reviewed_by=$1,reviewed_at=clock_timestamp(),rejection_reason=$3
 FROM race_teams g WHERE g.id=x.team_id AND g.track_id=$4 AND x.id=$5
 AND x.review_status='pending' AND has_permission($1,'race.review') AND `+independentReviewer+`
 RETURNING g.id`, web.Current(r).ID, status, reason, t.ID, raceID(r.PostFormValue("submission"))).Scan(&team)
	if err == pgx.ErrNoRows {
		return 0, raceProblem("该记录已处理、已移除或不可由你审核，请刷新待审核列表")
	}
	if err != nil {
		return 0, err
	}
	// Under the same track lock as registration, keep the conflict even if
	// a scoring operator later deletes this submission or dissolves the team.
	_, err = tx.Exec(ctx, `INSERT INTO race_review_tracks(user_id,track_id,reviewed) VALUES($1,$2,true)
 ON CONFLICT (user_id,track_id) DO UPDATE SET reviewed=true WHERE NOT race_review_tracks.reviewed`, web.Current(r).ID, t.ID)
	if err != nil {
		return 0, err
	}
	if status == "rejected" {
		tx.skipBoard = true
		return team, nil
	}
	return team, refreshScore(ctx, tx, team)
}
