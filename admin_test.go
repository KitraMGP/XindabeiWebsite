package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"smartcar/internal/schema"
	"smartcar/internal/testkit"
	"smartcar/internal/web"
)

func TestAdminBootstrap(t *testing.T) {
	a := testkit.New(t)
	h := routes(a)
	if err := schema.Apply(t.Context(), a.DB, web.Defaults()); err != nil {
		t.Fatal(err)
	}
	output, err := adminCommand(t.Context(), a, []string{"admin", "init"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = adminCommand(t.Context(), a, []string{"admin", "init"}); err == nil {
		t.Fatal("must not replace root")
	}
	temporary := strings.Fields(output)[3]
	cookies := map[string]*http.Cookie{}
	do := func(path string, form url.Values, want int) string {
		t.Helper()
		method := "GET"
		if form != nil {
			method = "POST"
		}
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		browserChecked(r)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d wanted %d", path, w.Code, want)
		}
		for _, c := range w.Result().Cookies() {
			cookies[c.Name] = c
		}
		return w.Body.String()
	}
	token := func(path string) string {
		html := do(path, nil, 200)
		_, s, ok := strings.Cut(html, `name="csrf" value="`)
		if !ok {
			t.Fatal("missing form token")
		}
		return strings.Split(s, `"`)[0]
	}
	login := func(pass string) {
		do("/login", url.Values{"csrf": {token("/login")}, "login": {"admin"}, "password": {pass}}, 303)
	}
	do("/login", url.Values{}, 403)
	login(temporary)
	do("/admin", nil, 303)
	form := url.Values{"csrf": {token("/account")}, "action": {"password"}, "confirm": {"different-password"}, "password": {"test-strong-password"}}
	invalid := do("/account", form, 400)
	if !strings.Contains(invalid, "两次输入的新密码不一致") || strings.Contains(invalid, `name="old"`) || strings.Contains(invalid, "test-strong-password") {
		t.Fatal("check confirmation without asking for the old password or echoing passwords")
	}
	form.Set("confirm", form.Get("password"))
	do("/account", form, 303)
	login("test-strong-password")
	do("/admin", nil, 200)
	do("/admin/mail", nil, 200)
	result, err := a.DB.Exec(t.Context(), `UPDATE users SET name='站务员' WHERE role='root'
 AND name='' AND email='' AND phone='' AND qq='' AND class='' AND grade='' AND temp_until IS NULL`)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatal("first password change did not leave the profile empty", err)
	}
	output, err = adminCommand(t.Context(), a, []string{"admin", "reset"})
	if err != nil {
		t.Fatal(err)
	}
	do("/admin", nil, 403)
	login(strings.Fields(output)[3])
	form.Set("csrf", token("/account"))
	form.Set("password", "after-reset-password")
	form.Set("confirm", form.Get("password"))
	do("/account", form, 303)
	login(form.Get("password"))
	if !strings.Contains(do("/admin", nil, 200), `href="/account">站务员</a>`) {
		t.Fatal("password reset lost the administrator's name")
	}
}

func TestAdminRegistration(t *testing.T) {
	a := testkit.New(t)
	ctx := t.Context()
	seedUsers(t, a, 1)
	if _, err := a.DB.Exec(ctx, `UPDATE users SET qq='',email='' WHERE role='root';
 INSERT INTO races(title,details,reg_start,reg_end,minimum,maximum,fields,board,self_submit,submit_start,submit_end)
 VALUES('校赛','',now(),now()+interval '1 day',1,2,'{}',true,true,now(),now()+interval '1 day');
 INSERT INTO race_tracks(race_id,name,unit,ascending) VALUES(1,'光电组','秒',true)`); err != nil {
		t.Fatal(err)
	}
	h := routes(a)
	register := func(v url.Values, status int) {
		t.Helper()
		requestAs(t, a, h, 1, "/admin/users/new", v, status)
	}
	for _, id := range []string{"A", "7", "Ab12"} {
		register(url.Values{"student_id": {id}, "password": {"account-password"}}, 303)
	}
	var ok bool
	if err := a.DB.QueryRow(ctx, `SELECT count(*)=3 FROM users WHERE student_id IN ('a','7','ab12') AND role='user'
 AND name='' AND grade='' AND class='' AND phone='' AND qq='' AND email='' AND temp_until IS NULL
 AND has_permission(id,'race.signup') AND NOT has_permission(id,'race.score')`).Scan(&ok); err != nil || !ok {
		t.Fatal("minimal accounts did not inherit ordinary permissions", err)
	}
	for _, id := range []string{"", "AdMiN", "a_b", "ab-12", "学号", strings.Repeat("a", 255)} {
		register(url.Values{"student_id": {id}, "password": {"account-password"}}, 400)
	}
	register(url.Values{"student_id": {"ab12"}, "password": {"account-password"}}, 409)
	v := url.Values{"student_id": {"Judge1"}, "race.signup": {"false"}, "race.review": {"true"}}
	register(v, 400)
	v.Set("password", "account-password")
	register(v, 400) // No review group: the account and its overrides must roll back.
	v.Set("review_track", "1")
	register(v, 303)
	if err := a.DB.QueryRow(ctx, `SELECT role='user' AND NOT has_permission(id,'race.signup') AND has_permission(id,'race.review')
 AND EXISTS(SELECT FROM race_review_tracks WHERE user_id=users.id AND track_id=1 AND assigned)
 AND EXISTS(SELECT FROM audit_log WHERE actor=1 AND action='注册账号' AND detail='用户 #'||users.id
 AND after_state->>'角色'='普通用户' AND after_state->>'校赛 · 报名'='禁止'
 AND after_state->>'校赛 · 审核比赛视频'='允许' AND after_state->>'审核组别'='校赛 · 光电组 #1')
 FROM users WHERE student_id='judge1'`).Scan(&ok); err != nil || !ok {
		t.Fatal("new reviewer did not get the requested scope and overrides", err)
	}
	v = url.Values{"student_id": {"Teacher"}, "password": {"account-password"}, "role": {"admin"}, "docs.post": {"true"}, "qq": {"123456"}, "email": {"T@example.org"}}
	register(v, 303)
	if err := a.DB.QueryRow(ctx, `SELECT role='admin' AND has_permission(id,'docs.post') AND email='t@example.org' AND NOT email_verified
 FROM users WHERE student_id='teacher'`).Scan(&ok); err != nil || !ok {
		t.Fatal("admin role or optional profile not saved", err)
	}
	log := requestAs(t, a, h, 1, "/admin/log?category=权限&q=注册账号", nil, 200)
	if strings.Count(log, "<article") != 5 || !strings.Contains(log, "发布资料与公告") || !strings.Contains(log, "校赛 · 光电组 #1") || strings.Contains(log, "account-password") || strings.Contains(log, "t@example.org") {
		t.Fatal("registration history must show only successful registrations and their grants, not credentials or contact details")
	}
	v.Set("student_id", "other")
	v.Del("email")
	register(v, 409)
	v.Del("qq")
	v.Set("email", "t@example.org")
	register(v, 409)
}

func TestAdminRegistrationScope(t *testing.T) {
	a := testkit.New(t)
	seedUsers(t, a, 5)
	if _, err := a.DB.Exec(t.Context(), `UPDATE users SET role='admin' WHERE id IN (2,3,4);
 INSERT INTO user_permissions VALUES (2,'system.users',true),(3,'system.grant',true),
 (4,'system.users',true),(4,'system.grant',true),(5,'system.users',true)`); err != nil {
		t.Fatal(err)
	}
	h := routes(a)
	const path = "/admin/users/new"
	v := url.Values{"student_id": {"test1"}, "password": {"account-password"}}
	for _, actor := range []int{3, 5} {
		requestAs(t, a, h, actor, path, nil, 403)
		requestAs(t, a, h, actor, path, v, 403)
	}
	requestAs(t, a, h, 2, path, v, 303)
	v.Set("student_id", "test2")
	v.Set("race.signup", "false")
	requestAs(t, a, h, 2, path, v, 403)
	v.Set("role", "admin")
	requestAs(t, a, h, 4, path, v, 403)
	v.Del("role")
	v.Set("system.users", "true")
	requestAs(t, a, h, 4, path, v, 403)
	v.Del("system.users")
	requestAs(t, a, h, 4, path, v, 303)
	var ok bool
	if err := a.DB.QueryRow(t.Context(), `SELECT NOT has_permission(id,'race.signup') AND NOT has_permission(id,'system.users')
 FROM users WHERE student_id='test2'`).Scan(&ok); err != nil || !ok {
		t.Fatal("delegated permissions not applied correctly", err)
	}
}

func TestAdminPasswordReset(t *testing.T) {
	a := testkit.New(t)
	seedUsers(t, a, 7)
	ctx := t.Context()
	if _, err := a.DB.Exec(ctx, `UPDATE users SET role='admin' WHERE id IN (2,3);
 UPDATE users SET disabled=true WHERE id=7;
 INSERT INTO user_permissions VALUES (2,'system.users',true),(3,'system.grant',true),
 (5,'race.score',true),(6,'system.users',true);
 INSERT INTO sessions(token_hash,user_id,expires_at) VALUES(sha256('another device'),4,now()+interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	h := routes(a)
	reset := url.Values{"action": {"reset"}}
	for _, tc := range []struct {
		actor int
		path  string
	}{
		{1, "/admin/users/1"}, {1, "/admin/users/7"},
		{2, "/admin/users/1"}, {2, "/admin/users/2"}, {2, "/admin/users/3"},
		{2, "/admin/users/5"}, {3, "/admin/users/4"}, {6, "/admin/users/4"},
	} {
		if strings.Contains(requestAs(t, a, h, tc.actor, tc.path, nil, 200), `value="reset"`) {
			t.Fatalf("unexpected reset control for actor %d on %s", tc.actor, tc.path)
		}
		requestAs(t, a, h, tc.actor, tc.path, reset, 403)
	}
	requestAs(t, a, h, 4, "/admin/users/2", reset, 403)
	password := requestAs(t, a, h, 2, "/admin/users/4", reset, 200)
	requestAs(t, a, h, 4, "/account", nil, 303)
	var ok bool
	if err := a.DB.QueryRow(ctx, `SELECT temp_until BETWEEN now()+interval '23 hours 59 minutes' AND now()+interval '24 hours'
 AND NOT EXISTS (SELECT 1 FROM sessions WHERE user_id=4)
 AND (SELECT count(*) FROM audit_log WHERE action='重置密码')=1
 AND EXISTS (SELECT 1 FROM audit_log WHERE actor=2 AND action='重置密码' AND detail='用户 #4')
 FROM users WHERE id=4`).Scan(&ok); err != nil || !ok {
		t.Fatal("reset expiry, session revocation or audit incorrect", err)
	}
	if strings.Contains(requestAs(t, a, h, 1, "/admin/log", nil, 200), password) || strings.Contains(requestAs(t, a, h, 2, "/admin/users/4", nil, 200), password) {
		t.Fatal("temporary password disclosed again")
	}
	requestAs(t, a, h, 1, "/admin/users/3", reset, 200)
	requestAs(t, a, h, 3, "/account", nil, 303)
}

func TestReviewAssignments(t *testing.T) {
	a := testkit.New(t)
	seedUsers(t, a, 4)
	h := routes(a)
	req := func(id int, path string, v url.Values, status int) string {
		t.Helper()
		return requestAs(t, a, h, id, path, v, status)
	}
	if _, err := a.DB.Exec(t.Context(), `INSERT INTO races(title,details,reg_start,reg_end,minimum,maximum,fields,board,self_submit,submit_start,submit_end)
 SELECT '比赛'||i,'',now()-interval '1 hour',now()+interval '1 day',1,2,'{}',true,true,now(),now()+interval '1 day' FROM generate_series(1,2) i;
 INSERT INTO race_tracks(race_id,name,unit,ascending) VALUES(1,'光电组','秒',true),(1,'电磁组','秒',true),(2,'光电组','秒',true);
 INSERT INTO race_teams(track_id,name) VALUES(1,'甲队'),(2,'乙队'),(3,'丙队');
 INSERT INTO race_members(track_id,team_id,user_id,position,answers) VALUES(1,1,2,1,'{}');
 INSERT INTO race_videos(id,team_id,complete,total,received,fingerprint) SELECT 'video'||id,id,true,100,100,repeat('a',64) FROM race_teams;
 INSERT INTO race_submissions(team_id,video_id,score,user_id) SELECT id,'video'||id,10,3 FROM race_teams;
 INSERT INTO user_permissions VALUES(4,'system.grant',true)`); err != nil {
		t.Fatal(err)
	}
	const path = "/admin/users/2"
	v := url.Values{"action": {"permissions"}, "role": {"user"}}
	for _, p := range web.Permissions {
		if a.PermissionActive(p.Key, "user") {
			v.Set(p.Key, "inherit")
		}
	}
	v.Set("race.review", "true")
	v.Set("review_track", "2")
	req(4, path, v, 303) // Delegated grant operators can set only ordinary defaults.
	req(2, "/admin/reviews", nil, 403)
	req(2, "/account", url.Values{"action": {"view"}, "view": {"player"}}, 403)
	v.Del("review_track")
	req(1, path, v, 400)
	v.Set("review_track", "1")
	req(1, path, v, 400)
	req(2, "/admin/reviews", nil, 403)
	v.Set("review_track", "2")
	req(1, path, v, 303)
	if html := req(2, "/admin/reviews", nil, 200); !strings.Contains(html, "乙队") || strings.Contains(html, "甲队") || strings.Contains(html, "丙队") {
		t.Fatal("queue did not respect the assigned group")
	}
	decision := url.Values{"decision": {"reject"}, "reason": {"无法辨认"}, "submission": {"2"}}
	v.Set("review_track", "3")
	req(1, path, v, 303)
	req(2, "/tracks/2/review", decision, 400)
	decision.Set("submission", "3")
	req(2, "/tracks/3/review", decision, 303)
	req(2, "/tracks/3/signup", nil, 400)
	req(2, "/tracks/2/signup", nil, 200)
	v.Set("race.review", "false")
	req(1, path, v, 303)
	req(2, "/admin/reviews", nil, 403)
	req(2, "/tracks/3/signup", nil, 400)
	if html := req(1, "/admin/log?category=权限", nil, 200); !strings.Contains(html, "比赛1 · 电磁组 #2") || !strings.Contains(html, "比赛2 · 光电组 #3") || !strings.Contains(html, "审核比赛视频") {
		t.Fatal("missing review reassignment history")
	}
}

func TestAdminGrants(t *testing.T) {
	a := testkit.New(t)
	a.ForumEnabled = true
	seedUsers(t, a, 4)
	h := routes(a)
	req := func(id int, path string, v url.Values, status int) string {
		return requestAs(t, a, h, id, path, v, status)
	}
	req(1, "/admin/log", nil, 200)
	req(1, "/admin/users", nil, 200)
	req(1, "/admin/users/2", nil, 200)
	req(1, "/admin/defaults", nil, 200)
	req(2, "/admin/users", nil, 403)
	v := url.Values{"action": {"permissions"}, "role": {"admin"}}
	for _, p := range web.Permissions {
		v.Set(p.Key, "inherit")
	}
	v.Set("tech.moderate", "true")
	v.Set("system.grant", "true")
	req(1, "/admin/users/2", v, 303)
	for _, path := range []string{"/admin/users", "/admin/users/3"} {
		if strings.Contains(req(2, path, nil, 200), "成员3") {
			t.Fatal("grant-only account saw another user's real name")
		}
	}
	req(2, "/tech?view=review", nil, 200)
	req(2, "/docs?view=review", nil, 403)
	req(2, "/admin/defaults", v, 403)
	req(2, "/admin/users/2", v, 403)
	req(2, "/admin/users/1", v, 403)
	v.Set("docs.post", "false")
	v.Set("account.edit", "false")
	req(2, "/admin/users/3", v, 303)
	req(3, "/docs/new", nil, 403)
	req(3, "/account", url.Values{"action": {"profile"}, "name": {"修改姓名"}, "grade": {"25"}, "class": {"一班"}, "qq": {"100003"}, "phone": {"13800000000"}}, 403)
	req(3, "/admin/users", nil, 403)
	req(3, "/tech/new", nil, 200)
	for _, p := range web.Permissions {
		if p.Default {
			v.Set(p.Key, "true")
		}
	}
	v.Set("tech.post", "false")
	req(1, "/admin/defaults", v, 303)
	req(3, "/tech/new", nil, 403)
	req(1, "/tech/new", nil, 200)
	profile := url.Values{"action": {"profile"}, "name": {"测试队员"}, "student_id": {"20260004"}, "grade": {"26"}, "class": {"自动化一班"}, "qq": {"100004"}, "phone": {"13800000000"}}
	req(1, "/admin/users/4", profile, 303)
	if !strings.Contains(req(1, "/admin/users?q=队员", nil, 200), "测试队员") {
		t.Fatal("cannot find the updated account by real name")
	}
	req(1, "/admin/users/4", url.Values{"action": {"disable"}, "disabled": {"true"}}, 303)
	req(4, "/account", nil, 303)
}
