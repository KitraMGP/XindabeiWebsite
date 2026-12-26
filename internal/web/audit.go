package web

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// AuditState contains only explicitly selected, human-readable fields. Never
// serialize forms, requests, user records or configuration objects here.
type AuditState map[string]string

type AuditEvent struct {
	Category, Action, Detail      string
	Race, Track, Team, Submission int64
	Before, After                 AuditState
}

type auditWriter interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// Record uses the caller's transaction, including for destructive changes.
func (e AuditEvent) Record(ctx context.Context, db auditWriter, actor int64) error {
	_, err := db.Exec(ctx, `INSERT INTO audit_log(actor,actor_name,actor_role,category,action,detail,
 race_id,track_id,team_id,submission_id,before_state,after_state)
 SELECT $1,coalesce(u.name,''),coalesce(u.role,''),$2,$3,$4,
 nullif($5::bigint,0),nullif($6::bigint,0),nullif($7::bigint,0),nullif($8::bigint,0),$9,$10
 FROM (SELECT 1) seed LEFT JOIN users u ON u.id=$1`, actor, e.Category, e.Action, e.Detail,
		e.Race, e.Track, e.Team, e.Submission, e.Before, e.After)
	return err
}

// ExecAudited makes a single write and its log inseparable. No matching row
// means no action (for example an already-expired login).
func (a *App) ExecAudited(ctx context.Context, actor int64, event AuditEvent, sql string, args ...any) (pgconn.CommandTag, error) {
	var tag pgconn.CommandTag
	err := pgx.BeginFunc(ctx, a.DB, func(tx pgx.Tx) error {
		var err error
		tag, err = tx.Exec(ctx, sql, args...)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return event.Record(ctx, tx, actor)
	})
	return tag, err
}
