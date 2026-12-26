package race

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"smartcar/internal/web"
)

// The caller holds the track lock from before the first snapshot through commit.
// Resolve the team from the submission itself for reviewer and scorer actions.
func (tx *raceTx) before(ctx context.Context, action string, team, submission int64) error {
	tx.event.Action, tx.event.Team, tx.event.Submission = action, team, submission
	state, err := tx.snapshot(ctx)
	tx.event.Before = state
	return err
}

func (tx *raceTx) snapshot(ctx context.Context) (web.AuditState, error) {
	e := &tx.event
	var team, current int64
	var name, score, unit string
	err := tx.QueryRow(ctx, `SELECT g.id,g.name,coalesce(trim_scale(g.score)::text,''),coalesce(g.current_submission,0),t.unit
 FROM race_teams g JOIN race_tracks t ON t.id=g.track_id WHERE t.id=$1
 AND g.id=CASE WHEN $2::bigint>0 THEN $2 ELSE (SELECT team_id FROM race_submissions WHERE id=$3) END`,
		e.Track, e.Team, e.Submission).Scan(&team, &name, &score, &current, &unit)
	if err != nil {
		return nil, err
	}
	e.Team = team
	if e.Detail == "" {
		e.Detail = name
	}
	state := web.AuditState{"队伍成绩": "暂无"}
	if score != "" {
		state["队伍成绩"] = score + " " + unit
	}
	if current != 0 {
		state["计分提交"] = fmt.Sprintf("#%d", current)
	}
	if e.Category == "报名" {
		var members, attempts string
		err = tx.QueryRow(ctx, `SELECT (SELECT string_agg('#'||user_id,'、' ORDER BY position) FROM race_members WHERE team_id=$1),
 (SELECT coalesce(string_agg('#'||id,'、' ORDER BY id),'') FROM race_submissions WHERE team_id=$1)`, team).Scan(&members, &attempts)
		if err != nil {
			return nil, err
		}
		state["队员（队长在前）"] = members
		if attempts != "" {
			state["已有提交"] = attempts
		}
	}
	if e.Submission == 0 || tx.deletedVideo != "" {
		return state, nil
	}
	var adj adjustment
	var submitted, video, status, reason string
	var valid, consent bool
	var author, reviewer int64
	err = tx.QueryRow(ctx, `SELECT user_id,video_id,trim_scale(score)::text,review_status,rejection_reason,valid,consent,coalesce(reviewed_by,0),
 coalesce(trim_scale(raw_seconds)::text,''),own_driver,parking_fault,obstacle_removed,missed_loops,wrong_crossings
 FROM race_submissions WHERE id=$1 AND team_id=$2`, e.Submission, team).Scan(&author, &video, &submitted, &status, &reason, &valid, &consent, &reviewer,
		&adj.Raw, &adj.Driver, &adj.Parking, &adj.Obstacle, &adj.Loops, &adj.Crossings)
	if err != nil {
		return nil, err
	}
	state["提交人"] = fmt.Sprintf("用户 #%d", author)
	state["视频编号"] = video
	state["提交成绩"] = submitted + " " + unit
	state["提交状态"] = map[string]string{"pending": "待审核", "approved": "审核通过", "rejected": "已驳回"}[status]
	if status == "approved" && !valid {
		state["提交状态"] = "已作废"
	}
	if reason != "" {
		state["驳回原因"] = reason
	}
	if reviewer != 0 {
		state["审核人"] = fmt.Sprintf("用户 #%d", reviewer)
	}
	if adj.Raw != "" {
		state["计时明细"] = adj.Summary()
	}
	state["公开授权"] = yesNo(consent)
	return state, nil
}

func yesNo(v bool) string {
	if v {
		return "是"
	}
	return "否"
}

func (e race) auditSettings() web.AuditState {
	d := web.AuditState{"比赛名称": e.Title, "比赛说明": e.Details, "开放排行榜": yesNo(e.Board), "公开视频": yesNo(e.PublicVideos), "视频提交": yesNo(e.SelfSubmit)}
	if e.Pending {
		d["报名时段"] = "待开放"
	} else {
		d["报名时段"] = strings.ReplaceAll(e.Begin()+" — "+e.Finish(), "T", " ")
	}
	if e.SelfSubmit && !e.Pending {
		d["提交时段"] = strings.ReplaceAll(e.SubmitBegin()+" — "+e.SubmitFinish(), "T", " ")
		d["每队提交次数"] = strconv.Itoa(e.SubmitLimit)
	}
	return d
}
