package main

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"smartcar/internal/testkit"
	"smartcar/internal/web"
)

func TestSubmissionLatest(t *testing.T) {
	a := testkit.New(t)
	seedUsers(t, a, 6)
	h := routes(a)
	run := func(user int, path string, v url.Values, status int) string {
		t.Helper()
		return requestAs(t, a, h, user, path, v, status)
	}
	form := url.Values{"title": {"无裁判校赛"}, "start": {"2020-01-01T09:00"}, "end": {"2098-12-25T08:00"}, "min": {"1"}, "max": {"2"}, "track": {"赛道"}, "unit": {"s"}, "order": {"asc"}, "board": {"on"}, "self_submit": {"on"}, "submit_start": {"2020-01-01T09:00"}, "submit_end": {"2098-12-25T08:00"}, "submit_limit": {"2"}}
	form.Set("public_videos", "on")
	run(1, "/races/new", form, 303)
	run(2, "/tracks/1/signup", url.Values{"team": {"甲队"}, "name1": {"成员2"}, "student_id1": {"025-a2"}, "name2": {"成员3"}, "student_id2": {"025-a3"}}, 303)
	run(4, "/tracks/1/signup", url.Values{"team": {"乙队"}, "name1": {"成员4"}, "student_id1": {"025-a4"}}, 303)
	run(0, "/submissions", nil, 303)
	run(1, "/tracks/1/submit", nil, 403)
	for _, path := range []string{"/submissions", "/races"} {
		if !strings.Contains(run(3, path, nil, 200), "/tracks/1/submit") {
			t.Fatal("no member link", path)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := a.DB.Exec(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	video := func(n int) string { return fmt.Sprintf("abcdefghijklmnopqrstuvwxy%d", n) }
	add := func(n, team int, complete bool) {
		exec("INSERT INTO race_videos(id,team_id,complete,total,received,fingerprint) VALUES($1,$2,$3,1000,1000,repeat('a',64))", video(n), team, complete)
	}
	add(1, 1, false)
	add(2, 2, true)
	post := func(user, team, n int, score string, want int) {
		t.Helper()
		run(user, "/tracks/1/submit", url.Values{"score": {score}, "team": {fmt.Sprint(team)}, "video": {video(n)}, "consent": {"on"}}, want)
	}
	if !strings.Contains(run(3, "/tracks/1/submit", nil, 200), video(1)) {
		t.Fatal("pending video missing")
	}
	post(2, 1, 1, "12", 400)
	post(2, 1, 2, "12", 400)
	post(2, 2, 2, "12", 400)
	post(1, 1, 1, "12", 400)
	exec("INSERT INTO user_permissions(user_id,permission,allowed) VALUES (2,'race.submit',false)")
	post(2, 1, 1, "12", 403)
	run(2, "/tracks/1/submit", nil, 403)
	exec("DELETE FROM user_permissions WHERE user_id=2 AND permission='race.submit'")
	exec("UPDATE race_videos SET complete=true")
	post(2, 1, 1, "-1", 400)
	post(2, 1, 1, "12.1234", 400)
	post(2, 1, 1, "12", 303)
	post(2, 1, 1, "10", 400)
	approve := url.Values{"submission": {"1"}, "decision": {"approve"}}
	run(4, "/admin/reviews", nil, 403)
	run(4, "/tracks/1/review", approve, 403)
	exec(`INSERT INTO user_permissions(user_id,permission,allowed) VALUES (4,'race.review',true),(3,'race.review',true),(5,'race.review',true),(6,'race.score',true);
 INSERT INTO race_review_tracks(user_id,track_id,assigned) VALUES(3,1,true),(4,1,true)`)
	for _, id := range []int{4, 5} { // Same track, different team; or unassigned reviewer.
		if strings.Contains(run(id, "/admin/reviews", nil, 200), video(1)) {
			t.Fatal("out-of-scope video in queue")
		}
		run(id, "/tracks/1/review", approve, 400)
	}
	exec(`INSERT INTO race_review_tracks(user_id,track_id,assigned) VALUES(5,1,true)`)
	if strings.Contains(run(6, "/tracks/1/score", nil, 200), "删除并返还次数") {
		t.Fatal("scoring alone must not allow permanent deletion")
	}
	run(6, "/tracks/1/score", url.Values{"decision": {"delete"}, "submission": {"1"}}, 403)
	run(6, "/tracks/1/review", approve, 403)
	if html := run(3, "/admin/reviews", nil, 200); strings.Contains(html, video(1)) {
		t.Fatal("a reviewer cannot handle their own team")
	}
	run(3, "/tracks/1/review", approve, 400)
	run(4, "/tracks/1/score", nil, 403)
	run(4, "/admin/users", nil, 403)
	if html := run(5, "/admin/reviews", nil, 200); !strings.Contains(html, video(1)) || strings.Contains(html, video(2)) {
		t.Fatal("only submitted videos belong in the queue")
	}
	if html := run(2, "/tracks/1/submit", nil, 200); !strings.Contains(html, "待审核") || strings.Contains(html, "data-current=\"12\"") {
		t.Fatal("unreviewed attempt must not become current")
	}
	if html := run(4, "/api/tracks/1/board", nil, 200); strings.Contains(html, "甲队") || strings.Contains(html, video(1)) {
		t.Fatal("a pending attempt appeared on the public board")
	}
	run(1, "/tracks/1/score", url.Values{"submission": {"1"}, "decision": {"restore"}}, 400)
	run(5, "/admin/log", nil, 403)
	exec("ALTER TABLE audit_log ADD CONSTRAINT simulate_failure CHECK (category <> '审核')")
	run(5, "/tracks/1/review", approve, 500)
	exec("ALTER TABLE audit_log DROP CONSTRAINT simulate_failure")
	run(5, "/tracks/1/review", approve, 303)
	run(1, "/tracks/1/review", approve, 400)
	if html := run(5, "/admin/reviews?view=mine", nil, 200); !strings.Contains(html, video(1)) || !strings.Contains(html, "当前成绩") {
		t.Fatal("reviewer cannot see their own decision")
	}
	exec("DELETE FROM user_permissions WHERE permission='race.review'")
	run(5, "/admin/reviews?view=mine", nil, 403)
	run(5, "/tracks/1/signup", nil, 400)
	run(5, "/tracks/1/signup", url.Values{"team": {"三队"}, "name1": {"成员5"}, "student_id1": {"025-a5"}}, 400)
	asMember := url.Values{"team": {"三队"}, "name1": {"成员6"}, "student_id1": {"025-a6"}, "name2": {"成员5"}, "student_id2": {"025-a5"}}
	run(6, "/tracks/1/signup", asMember, 400)
	add(3, 1, true)
	server := httptest.NewServer(h)
	defer server.Close()
	req, _ := http.NewRequest("GET", server.URL+"/tracks/1/events?v=3", nil)
	browserChecked(req)
	req.AddCookie(&http.Cookie{Name: web.SessionCookie, Value: "race-test-session-id-4"})
	client := server.Client()
	client.Timeout = 8 * time.Second
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	read := bufio.NewScanner(res.Body)
	if !read.Scan() || read.Text() != "retry:3000" {
		t.Fatal("SSE not connected", read.Text())
	}
	post(3, 1, 3, "15.601", 303)
	if html := run(4, "/tracks/1/board", nil, 200); !strings.Contains(html, video(1)) || strings.Contains(html, video(3)) {
		t.Fatal("a pending score replaced the approved score")
	}
	approve.Set("submission", "2")
	run(1, "/tracks/1/review", approve, 303)
	check := func(score string, n int) {
		t.Helper()
		vid := ""
		if n != 0 {
			vid = video(n)
		}
		expected := fmt.Sprintf(`data:[1,%q,%q,"甲队","成员2、成员3"]`, score, vid)
		if score == "" {
			expected = "data:[1]"
		}
		found := false
		for read.Scan() {
			if strings.HasPrefix(read.Text(), "data:") {
				if read.Text() != expected {
					t.Fatalf("expected %s, got %s", expected, read.Text())
				}
				found = true
				break
			}
		}
		if read.Err() != nil {
			t.Fatal(read.Err())
		}
		if !found {
			t.Fatalf("SSE ended before %s", expected)
		}
		html := run(4, "/tracks/1/board", nil, 200)
		if strings.Contains(html, "乙队") || strings.Contains(html, "甲队") != (score != "") || !strings.Contains(html, score) || n != 0 && !strings.Contains(html, video(n)) || n == 0 && strings.Contains(html, "/videos/") {
			t.Fatal("inconsistent leaderboard")
		}
	}
	check("15.601", 3)
	consent := url.Values{"team": {"1"}, "submission": {"2"}, "decision": {"revoke"}}
	run(4, "/tracks/1/submit", consent, 400) // Another team.
	consent.Set("submission", "1")
	run(2, "/tracks/1/submit", consent, 400) // Stale page after a teammate submitted.
	consent.Set("submission", "2")
	exec("UPDATE race_submissions SET published=true WHERE id=2")
	run(2, "/tracks/1/submit", consent, 303)
	check("15.601", 0)
	if html := run(3, "/tracks/1/submit", nil, 200); !strings.Contains(html, "授权公开视频") || !strings.Contains(html, "已提交 2 / 2 次") {
		t.Fatal("consent must remain editable without refunding an attempt")
	}
	consent.Set("decision", "grant")
	run(3, "/tracks/1/submit", consent, 303)
	check("15.601", 3)
	add(4, 1, true)
	post(2, 1, 4, "10", 400)
	if !strings.Contains(run(3, "/tracks/1/submit", nil, 200), "次数已用完") {
		t.Fatal("missing limit")
	}
	if !strings.Contains(run(1, "/tracks/1/score", nil, 200), video(1)) {
		t.Fatal("missing moderation video")
	}
	decision := url.Values{"submission": {"2"}, "decision": {"void"}}
	run(2, "/tracks/1/score", decision, 403)
	run(1, "/tracks/1/score", decision, 303)
	check("12", 1)
	decision.Set("submission", "1")
	run(1, "/tracks/1/score", decision, 303)
	check("", 0)
	decision.Set("submission", "2")
	decision.Set("decision", "restore")
	run(1, "/tracks/1/score", decision, 303)
	check("15.601", 3)
	run(1, "/tracks/1/score", url.Values{"team": {"1"}, "score": {"20"}}, 303)
	check("20", 0)
	run(3, "/tracks/1/submit", consent, 400)
	decision.Set("decision", "delete")
	decision.Set("submission", "1") // voided but still counted
	run(2, "/tracks/1/score", decision, 403)
	post(2, 1, 4, "10", 400)
	run(1, "/tracks/1/score", decision, 303)
	check("20", 0)
	run(1, "/tracks/1/score", decision, 404)
	run(6, "/tracks/1/signup", asMember, 400) // Removing the video must not clear the conflict.
	if html := run(3, "/tracks/1/submit", nil, 200); strings.Contains(html, video(1)) || !strings.Contains(html, "已提交 1 / 2 次") {
		t.Fatal("deletion must remove the video and refund exactly one team attempt")
	}
	post(2, 1, 4, "10", 303)
	approve.Set("submission", "3")
	run(1, "/tracks/1/review", approve, 303)
	check("10", 4)
	add(5, 1, true)
	post(3, 1, 5, "9", 400)
	post(4, 2, 2, "17", 303)
	form.Set("submit_end", "2020-02-02T10:00")
	run(1, "/races/1/edit", form, 303)
	post(4, 2, 2, "17", 400)
	reject := url.Values{"submission": {"4"}, "decision": {"reject"}, "reason": {"  "}}
	run(1, "/tracks/1/review", reject, 400)
	reject.Set("reason", "未拍到计时器")
	run(1, "/tracks/1/review", reject, 303)
	run(1, "/tracks/1/signup", url.Values{"team": {"三队"}, "name1": {"成员1"}, "student_id1": {"025-a1"}}, 400)
	if html := run(4, "/tracks/1/submit", nil, 200); !strings.Contains(html, "已驳回") || !strings.Contains(html, "未拍到计时器") || !strings.Contains(html, "已提交 1 / 2 次") {
		t.Fatal("participant needs the rejection reason and correct attempt count")
	}
	approve.Set("submission", "4")
	run(1, "/tracks/1/review", approve, 400)
	run(1, "/tracks/1/score", url.Values{"submission": {"4"}, "decision": {"restore"}}, 400)
	consent.Set("submission", "3")
	consent.Set("decision", "revoke")
	run(2, "/tracks/1/submit", consent, 303)
	check("10", 0)
	run(1, "/tracks/1/score", url.Values{"team": {"1"}, "score": {""}}, 303)
	check("", 0)
	form.Del("self_submit")
	run(1, "/races/1/edit", form, 303)
	post(4, 2, 2, "17", 400)
	run(1, "/tracks/1/entries", url.Values{"team": {"1"}, "user": {"2"}, "decision": {"dissolve"}}, 303)
	if strings.Contains(run(1, "/tracks/1/entries", nil, 200), "甲队") {
		t.Fatal("captain removal must dissolve the entire team")
	}
	// The review, its original author and the later deletion must outlive both
	// the submission and the team. A failed or repeated review leaves no decision.
	exec("UPDATE users SET name='改名后' WHERE id=5")
	log := run(1, "/admin/log?submission=1&team=1", nil, 200)
	for _, part := range []string{"甲队", "提交成绩", "成员5 #5", "审核通过", "作废成绩", "删除成绩和视频", "12 s", video(1)} {
		if !strings.Contains(log, part) {
			t.Fatalf("missing evidence %s", part)
		}
	}
	if strings.Contains(log, "乙队") || strings.Contains(log, "改名后") {
		t.Fatal("wrong team or live author name in history")
	}
	if html := run(1, "/admin/log?category=审核&actor=5", nil, 200); strings.Count(html, "<article") != 1 || !strings.Contains(html, "待审核") || !strings.Contains(html, "12 s") {
		t.Fatal("wrong review history")
	}
	if html := run(1, "/admin/log?q=计时器", nil, 200); !strings.Contains(html, "未拍到计时器") || strings.Contains(html, "甲队") {
		t.Fatal("missing rejection evidence")
	}
	exec("INSERT INTO user_permissions VALUES (6,'system.log',true)")
	if html := run(6, "/admin/log?submission=1", nil, 200); strings.Contains(html, "成员5") || !strings.Contains(html, "用户 #5") {
		t.Fatal("log-only access must not grant names")
	}
	if html := run(6, "/admin/log?q=成员5", nil, 200); strings.Contains(html, "<article") {
		t.Fatal("restricted names searchable")
	}
	exec("DELETE FROM user_permissions WHERE permission='system.log'")
	run(6, "/admin/log", nil, 403)
}
