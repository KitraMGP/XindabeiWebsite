package main

import (
	"os"
	"smartcar/internal/schema"
	"smartcar/internal/testkit"
	"smartcar/internal/web"
	"testing"
)

func TestMigrationLatestTiedSubmission(t *testing.T) {
	a := testkit.New(t)
	seedUsers(t, a, 2)
	ctx := t.Context()
	// An older installation selected the first tied result. The newest tie was voided.
	if _, err := a.DB.Exec(ctx, `INSERT INTO races(title,details,reg_start,reg_end,minimum,maximum,fields,board,xinda,public_videos)
 VALUES('信达杯','',now(),now()+interval '1 day',1,2,'{}',true,true,true);
 INSERT INTO race_tracks(race_id,name,unit,ascending) VALUES(1,'光电组','秒',true);
 INSERT INTO race_teams(track_id,name) VALUES(1,'甲队');
 INSERT INTO race_members(track_id,team_id,user_id,position,answers) VALUES(1,1,2,1,'{}');
 INSERT INTO race_videos(id,team_id,total,received,fingerprint,complete)
 SELECT 'video'||i,1,100,100,repeat('a',64),true FROM generate_series(1,4) i;
 INSERT INTO race_submissions(team_id,video_id,score,user_id,consent,valid,review_status) VALUES
 (1,'video1',12,2,false,true,'approved'),(1,'video2',12,2,true,true,'approved'),(1,'video3',12,2,true,false,'approved'),(1,'video4',13,2,true,true,'approved');
 UPDATE race_teams SET score=12,current_submission=1`); err != nil {
		t.Fatal(err)
	}
	sql, err := os.ReadFile("internal/schema/migrations/0016_latest_tied_submission.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := a.DB.QueryRow(ctx, `SELECT g.score=12 AND x.video_id='video2' AND x.consent AND t.revision=1
 FROM race_teams g JOIN race_submissions x ON x.id=g.current_submission JOIN race_tracks t ON t.id=g.track_id`).Scan(&ok); err != nil || !ok {
		t.Fatal("existing leaderboard did not switch to the latest valid tied video", err)
	}
}

func TestVideoReviewUpgrade(t *testing.T) {
	a := testkit.Empty(t)
	ctx := t.Context()
	files, err := os.ReadDir("internal/schema/migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Name() >= "0017" {
			break
		}
		data, err := os.ReadFile("internal/schema/migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.DB.Exec(ctx, string(data)); err != nil {
			t.Fatal(err)
		}
	}
	seedUsers(t, a, 2)
	if _, err := a.DB.Exec(ctx, `INSERT INTO races(title,details,reg_start,reg_end,minimum,maximum,fields,board)
 VALUES ('测试','',now(),now()+interval '1 day',1,2,'{}',true);
 INSERT INTO race_tracks(race_id,name,unit,ascending) VALUES(1,'赛道','秒',true);
 INSERT INTO race_teams(track_id,name,score) VALUES(1,'甲队',12);
 INSERT INTO race_videos(id,team_id,total,received,fingerprint,complete)
 SELECT 'video'||i,1,100,100,repeat('a',64),true FROM generate_series(1,3) i;
 INSERT INTO race_submissions(team_id,video_id,score,user_id,valid) VALUES (1,'video1',12,2,true),(1,'video2',11,2,false);
 UPDATE race_teams SET current_submission=1`); err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile("internal/schema/migrations/0017_video_review.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(ctx, `INSERT INTO race_submissions(team_id,video_id,score,user_id) VALUES(1,'video3',10,2)`); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := a.DB.QueryRow(ctx, `SELECT (SELECT score=12 AND current_submission=1 FROM race_teams WHERE id=1)
 AND (SELECT valid AND review_status='approved' FROM race_submissions WHERE id=1)
 AND (SELECT NOT valid AND review_status='approved' FROM race_submissions WHERE id=2)
 AND (SELECT NOT valid AND review_status='pending' FROM race_submissions WHERE id=3)`).Scan(&ok); err != nil || !ok {
		t.Fatal("review migration changed prior results or failed to gate new attempts", err)
	}
	if _, err := a.DB.Exec(ctx, `INSERT INTO permission_defaults VALUES('race.review',false),('race.score',false);
 INSERT INTO user_permissions VALUES(2,'race.review',true),(2,'race.score',true);
 UPDATE race_submissions SET reviewed_by=1,reviewed_at=now() WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	scope, err := os.ReadFile("internal/schema/migrations/0018_review_tracks.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(ctx, string(scope)); err != nil {
		t.Fatal(err)
	}
	if err := a.DB.QueryRow(ctx, `SELECT has_permission(2,'race.delete') AND can_review_track(2,1)
 AND EXISTS (SELECT FROM race_review_tracks WHERE user_id=1 AND track_id=1 AND reviewed)`).Scan(&ok); err != nil || !ok {
		t.Fatal("existing grants or review history lost during upgrade", err)
	}
}

func TestMigrationFromLegacy(t *testing.T) {
	a := testkit.Empty(t)
	ctx := t.Context()
	// The unversioned release predates the migration ledger and video tables.
	for _, name := range []string{"0001_core", "0002_auth", "0003_forum", "0004_race"} {
		sql, err := os.ReadFile("internal/schema/migrations/" + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.DB.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.DB.Exec(ctx, `INSERT INTO users(id,name,qq,nickname,email,grade,student_id,class,phone,password_hash)
 VALUES(2,'成员二','100002','旧作者','2@test.local','25','20250002','自动化一班','13800000000','-');
 INSERT INTO permission_defaults(permission,allowed) VALUES('tech.post',false);
 INSERT INTO audit_log(actor,action,detail) VALUES(2,'旧操作','保留日志');
 INSERT INTO forum_posts(board,author_id,title,body) VALUES('tech',2,'保留','旧数据')`); err != nil {
		t.Fatal(err)
	}
	if err := schema.Check(ctx, a.DB, web.Defaults()); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := a.DB.QueryRow(ctx, "SELECT to_regclass('smartcar_migrations') IS NULL").Scan(&ok); err != nil || !ok {
		t.Fatal("check committed a migration", err)
	}
	for range 2 {
		if err := schema.Apply(ctx, a.DB, web.Defaults()); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.DB.QueryRow(ctx, `SELECT (SELECT count(*) FROM forum_posts WHERE title='保留')=1 AND
 (SELECT count(*) FROM smartcar_migrations)>=8 AND NOT has_permission(2,'tech.post')`).Scan(&ok); err != nil || !ok {
		t.Fatal("legacy data not preserved", err)
	}
	for _, q := range []string{"UPDATE audit_log SET detail=''", "DELETE FROM audit_log", "TRUNCATE audit_log"} {
		if _, err := a.DB.Exec(ctx, q); err == nil {
			t.Fatalf("audit history allowed %s", q)
		}
	}
	if err := a.DB.QueryRow(ctx, `SELECT EXISTS(SELECT FROM audit_log WHERE actor=2 AND detail='保留日志' AND category='历史')`).Scan(&ok); err != nil || !ok {
		t.Fatal("legacy audit record lost", err)
	}
	if _, err := a.DB.Exec(ctx, "UPDATE smartcar_migrations SET checksum='altered' WHERE version=1"); err != nil {
		t.Fatal(err)
	}
	if err := schema.Apply(ctx, a.DB, web.Defaults()); err == nil {
		t.Fatal("changed history accepted")
	}
}
