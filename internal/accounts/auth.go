package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"

	"smartcar/internal/web"
)

func NewTemporaryPassword() (string, string, error) {
	password := rand.Text()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return password, string(hash), err
}

// ResetPassword replaces an active account's password and revokes its sessions.
// The caller authorizes the target and commits the audit entry before disclosure.
func ResetPassword(ctx context.Context, tx pgx.Tx, login string) (int64, string, error) {
	password, hash, err := NewTemporaryPassword()
	if err != nil {
		return 0, "", err
	}
	var id int64
	err = tx.QueryRow(ctx, `UPDATE users SET password_hash=$1,temp_until=now()+interval '24 hours'
 WHERE student_id=$2 AND NOT disabled RETURNING id`, hash, login).Scan(&id)
	if err != nil {
		return 0, "", err
	}
	if _, err = tx.Exec(ctx, "DELETE FROM sessions WHERE user_id=$1", id); err != nil {
		return 0, "", err
	}
	return id, password, nil
}

type Service struct {
	*web.App
	challenges proofStore
	hashing    chan struct{}
	sending    chan struct{}
}

func New(a *web.App) *Service {
	return &Service{App: a, hashing: make(chan struct{}, 4), sending: make(chan struct{}, 4)}
}
func Register(a *web.App, m *http.ServeMux) {
	h := New(a)
	for path, fn := range map[string]http.HandlerFunc{
		"/login": h.login, "/register": h.register, "/account": h.account, "/admin/mail": h.mailAdmin,
	} {
		m.HandleFunc("GET "+path, fn)
		m.HandleFunc("POST "+path, fn)
	}
	m.HandleFunc("POST /logout", h.logout)
	m.HandleFunc("GET /auth/image", h.image)
}

func (h *Service) logout(w http.ResponseWriter, r *http.Request) {
	if u := web.Current(r); u != nil {
		if _, err := h.ExecAudited(r.Context(), u.ID, web.AuditEvent{Category: "账号", Action: "退出登录"}, "DELETE FROM sessions WHERE token_hash=$1", web.SessionDigest(r)); err != nil {
			authUnavailable(w, r)
			return
		}
	} else if _, err := h.DB.Exec(r.Context(), "DELETE FROM sessions WHERE token_hash=$1", web.SessionDigest(r)); err != nil {
		authUnavailable(w, r)
		return
	}
	h.WriteSession(w, "")
	http.Redirect(w, r, "/login", 303)
}

func authUnavailable(w http.ResponseWriter, r *http.Request) {
	web.Fail(w, r, 503, "暂时无法处理，请稍后重试")
}
func authSlow(w http.ResponseWriter, r *http.Request) {
	web.Fail(w, r, 429, "操作过于频繁，请稍后重试")
}

func (h *Service) acquire(w http.ResponseWriter, r *http.Request) bool {
	select {
	case h.hashing <- struct{}{}:
		return true
	default:
		authUnavailable(w, r)
		return false
	}
}

var afterLogin = regexp.MustCompile(`^/(?:tracks/[0-9]+/(?:signup|board|submit)|(?:tech|docs)/new|races|boards|submissions)$`)

func (h *Service) login(w http.ResponseWriter, r *http.Request) {
	if web.Current(r) != nil {
		http.Redirect(w, r, "/account", 303)
		return
	}
	if r.Method != "POST" {
		status := ""
		if r.URL.Query().Get("registered") == "1" {
			status = "registered"
		}
		h.Render(w, r, "auth_login", "登录", "account", status)
		return
	}
	key := strings.ToLower(strings.TrimSpace(r.PostFormValue("login")))
	pass := r.PostFormValue("password")
	if key == "" || len(key) > 254 || len(pass) > 72 || pass == "" {
		web.Fail(w, r, 400, "请填写学号或邮箱和密码")
		return
	}
	if !h.Allow("loginip:"+web.ClientIP(r), 150, time.Minute) || !h.Allow("login:"+key, 12, time.Minute) {
		authSlow(w, r)
		return
	}
	if !h.acquire(w, r) {
		return
	}
	defer func() { <-h.hashing }()
	var id int64
	var hash string
	var disabled bool
	err := h.DB.QueryRow(r.Context(), "SELECT id,password_hash,disabled FROM users WHERE (student_id=$1 OR (email<>'' AND email=$1)) AND (temp_until IS NULL OR temp_until>now())", key).Scan(&id, &hash, &disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		hash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"
	} else if err != nil {
		authUnavailable(w, r)
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(pass)) != nil || disabled || id == 0 {
		h.Render(w, r, "auth_login", "登录", "account", "账号或密码不正确，或账号已停用")
		return
	}
	token := rand.Text()
	digest := sha256.Sum256([]byte(token))
	result, err := h.ExecAudited(r.Context(), id, web.AuditEvent{Category: "账号", Action: "登录"}, `INSERT INTO sessions(token_hash,user_id,expires_at) SELECT $1,id,now()+interval '14 days' FROM users WHERE id=$2 AND password_hash=$3 AND NOT disabled FOR SHARE`, digest[:], id, hash)
	if err != nil || result.RowsAffected() != 1 {
		authUnavailable(w, r)
		return
	}
	h.WriteSession(w, token)
	next := r.URL.Query().Get("next")
	if !afterLogin.MatchString(next) {
		next = "/"
	}
	http.Redirect(w, r, next, 303)
}

var (
	studentPattern      = regexp.MustCompile(`^[a-zA-Z0-9-]{4,32}$`)
	adminStudentPattern = regexp.MustCompile(`^[a-zA-Z0-9]{1,254}$`)
	qqPattern           = regexp.MustCompile(`^[1-9][0-9]{4,11}$`)
	gradePattern        = regexp.MustCompile(`^[0-9]{2}$`)
	phonePattern        = regexp.MustCompile(`^1[3-9][0-9]{9}$`)
)

func validProfileText(s string, max int) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= max && strings.IndexFunc(s, unicode.IsControl) < 0
}

func validPassword(pass string) bool {
	return len(pass) <= 72 && utf8.ValidString(pass) && utf8.RuneCountInString(strings.TrimSpace(pass)) >= 8
}

func readProfile(r *http.Request, u *web.User) {
	u.Name = strings.TrimSpace(r.PostFormValue("name"))
	u.Grade = strings.TrimSpace(r.PostFormValue("grade"))
	u.Class = strings.TrimSpace(r.PostFormValue("class"))
	u.QQ = strings.TrimSpace(r.PostFormValue("qq"))
	u.Phone = strings.TrimSpace(r.PostFormValue("phone"))
}

func editableProfileError(u *web.User, required bool) string {
	switch {
	case (required || u.Name != "") && !validProfileText(u.Name, 40):
		return "请填写真实姓名"
	case (required || u.Grade != "") && !gradePattern.MatchString(u.Grade):
		return "年级请填写入学年份后两位，例如 26"
	case (required || u.Class != "") && !validProfileText(u.Class, 60):
		return "请填写专业班级"
	case (required || u.QQ != "") && !qqPattern.MatchString(u.QQ):
		return "请检查 QQ 号"
	case (required || u.Phone != "") && !phonePattern.MatchString(u.Phone):
		return "请填写 11 位手机号"
	}
	return ""
}

// ReadAdminProfile accepts partial profiles, including on subsequent edits.
// Existing public registrations can also have hyphenated student IDs.
func ReadAdminProfile(r *http.Request, u *web.User) string {
	readProfile(r, u)
	id := strings.TrimSpace(r.PostFormValue("student_id"))
	if !adminStudentPattern.MatchString(id) && !(u.ID != 0 && studentPattern.MatchString(id)) {
		return "学号须为 1 至 254 位英文字母或数字"
	}
	u.StudentID = strings.ToLower(id)
	if u.StudentID == "admin" {
		return "该学号为系统保留账号"
	}
	if u.ID == 0 && !validPassword(r.PostFormValue("password")) {
		return "密码至少 8 个字符，最多 72 字节"
	}
	u.Email = strings.ToLower(strings.TrimSpace(r.PostFormValue("email")))
	if u.Email != "" && !validEmail(u.Email) {
		return "请检查邮箱地址"
	}
	return editableProfileError(u, false)
}

func ProfileError(u web.User) string {
	if msg := editableProfileError(&u, u.Role != "root"); msg != "" {
		return msg
	}
	if !studentPattern.MatchString(u.StudentID) {
		return "学号须为 4 至 32 位字母、数字或短横线"
	}
	if u.Email != "" && !validEmail(u.Email) {
		return "请检查邮箱地址"
	}
	return ""
}

type registerPage struct {
	web.User
	Error, Challenge string
}

func (h *Service) register(w http.ResponseWriter, r *http.Request) {
	if web.Current(r) != nil {
		http.Redirect(w, r, "/account", 303)
		return
	}
	form := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	var d registerPage
	if !h.Allow("signupip:"+web.ClientIP(r), 180, time.Minute) {
		authSlow(w, r)
		return
	}
	show := func(msg string) {
		d.Error = msg
		d.Challenge = h.challenges.newImage()
		if d.Challenge == "" {
			authUnavailable(w, r)
			return
		}
		h.Render(w, r, "auth_register", "注册", "account", d)
	}
	if r.Method != "POST" {
		show("")
		return
	}
	readProfile(r, &d.User)
	d.StudentID = strings.ToLower(form("student_id"))
	if form("website") != "" || !h.Allow("signupcheck:"+web.ClientIP(r), 80, 10*time.Minute) {
		authSlow(w, r)
		return
	}
	if !h.challenges.match(form("challenge"), form("answer"), true) {
		show("图中数字不正确或已过期，请重试")
		return
	}
	if d.StudentID == "admin" {
		web.Fail(w, r, 400, "该学号为系统保留账号")
		return
	}
	if msg := ProfileError(d.User); msg != "" {
		show(msg)
		return
	}
	pass := r.PostFormValue("password")
	if !validPassword(pass) {
		show("密码至少 8 个字符，最多 72 字节")
		return
	}
	if !h.Allow("signupok:"+web.ClientIP(r), 40, time.Hour) {
		authSlow(w, r)
		return
	}
	if !h.acquire(w, r) {
		return
	}
	defer func() { <-h.hashing }()
	hashed, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		authUnavailable(w, r)
		return
	}
	ctx := r.Context()
	err = pgx.BeginFunc(ctx, h.DB, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO users(name,qq,grade,student_id,class,phone,password_hash) VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id`,
			d.Name, d.QQ, d.Grade, d.StudentID, d.Class, d.Phone, string(hashed)).Scan(&id); err != nil {
			return err
		}
		return (web.AuditEvent{Category: "账号", Action: "注册账号"}).Record(ctx, tx, id)
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			show("学号或 QQ 已注册")
			return
		}
		authUnavailable(w, r)
		return
	}
	http.Redirect(w, r, "/login?registered=1", 303)
}

func verificationKey(id int64, email string) string {
	return "account:" + strconv.FormatInt(id, 10) + ":" + email
}

func (h *Service) account(w http.ResponseWriter, r *http.Request) {
	u := web.Current(r)
	if u == nil {
		http.Redirect(w, r, "/login", 303)
		return
	}
	if r.Method == "POST" && r.PostFormValue("action") == "view" {
		if u.Temporary || !h.Staff(u) {
			web.Fail(w, r, 403, "没有切换管理视角的权限")
			return
		}
		switch r.PostFormValue("view") {
		case "player":
			if !u.Can("race.read") {
				web.Fail(w, r, 403, "没有查看比赛的权限")
				return
			}
			h.SetPlayerView(w, true)
			http.Redirect(w, r, "/races", 303)
		case "classic":
			h.SetPlayerView(w, false)
			http.Redirect(w, r, "/admin", 303)
		default:
			web.Fail(w, r, 400, "请选择有效视角")
		}
		return
	}
	var d struct {
		Verified, CanVerify                  bool
		Message, PasswordError, PendingEmail string
	}
	ctx := r.Context()
	if !u.Temporary && h.DB.QueryRow(ctx, "SELECT email_verified,(SELECT enabled FROM mail_settings WHERE singleton) FROM users WHERE id=$1", u.ID).Scan(&d.Verified, &d.CanVerify) != nil {
		authUnavailable(w, r)
		return
	}
	if r.Method == "POST" {
		action := r.PostFormValue("action")
		if u.Temporary && action != "password" {
			web.Fail(w, r, 403, "请先修改临时密码")
			return
		}
		if !u.Temporary && !u.Can("account.edit") {
			web.Fail(w, r, 403, "没有修改资料的权限")
			return
		}
		switch action {
		case "profile":
			profile := *u
			readProfile(r, &profile)
			if msg := editableProfileError(&profile, profile.Role != "root"); msg != "" {
				web.Fail(w, r, 400, msg)
				return
			}
			result, err := h.ExecAudited(ctx, u.ID, web.AuditEvent{Category: "账号", Action: "修改个人资料"}, `UPDATE users SET name=$2,grade=$3,class=$4,qq=$5,phone=$6
 WHERE id=$1 AND NOT disabled AND temp_until IS NULL AND has_permission(id,'account.edit')`,
				u.ID, profile.Name, profile.Grade, profile.Class, profile.QQ, profile.Phone)
			var conflict *pgconn.PgError
			if errors.As(err, &conflict) && conflict.Code == "23505" {
				web.Fail(w, r, 409, "该 QQ 已绑定其他账号")
				return
			}
			if err != nil {
				authUnavailable(w, r)
				return
			}
			if result.RowsAffected() != 1 {
				web.Fail(w, r, 403, "没有修改资料的权限")
				return
			}
			*u = profile
			d.Message = "个人信息已保存"
		case "password":
			invalid := func(status int, msg string) {
				if r.Header.Get("X-Form") == "1" {
					web.Fail(w, r, status, msg)
					return
				}
				d.PasswordError = msg
				h.RenderStatus(w, r, status, "auth_account", "修改密码", "account", d)
			}
			pass := r.PostFormValue("password")
			if u.Temporary && pass != r.PostFormValue("confirm") {
				invalid(400, "两次输入的新密码不一致")
				return
			}
			if !validPassword(pass) {
				invalid(400, "密码至少 8 个字符，最多 72 字节")
				return
			}
			if !h.Allow("password:"+u.StudentID, 6, time.Minute) {
				invalid(429, "操作频繁，请稍后再试")
				return
			}
			select {
			case h.hashing <- struct{}{}:
			default:
				invalid(503, "操作繁忙，请稍后重试")
				return
			}
			defer func() { <-h.hashing }()
			var old string
			if h.DB.QueryRow(ctx, "SELECT password_hash FROM users WHERE id=$1", u.ID).Scan(&old) != nil {
				invalid(503, "暂时无法保存，请稍后重试")
				return
			}
			if u.Temporary {
				if bcrypt.CompareHashAndPassword([]byte(old), []byte(pass)) == nil {
					invalid(400, "新密码不能与临时密码相同")
					return
				}
			} else {
				if bcrypt.CompareHashAndPassword([]byte(old), []byte(r.PostFormValue("old"))) != nil {
					invalid(400, "当前密码不正确")
					return
				}
				if pass == r.PostFormValue("old") {
					invalid(400, "新密码不能与当前密码相同")
					return
				}
			}
			hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
			if err != nil {
				invalid(503, "暂时无法保存，请稍后重试")
				return
			}
			err = pgx.BeginFunc(ctx, h.DB, func(tx pgx.Tx) error {
				result, e := tx.Exec(ctx, `UPDATE users SET password_hash=$1,temp_until=NULL
 WHERE id=$2 AND password_hash=$3 AND NOT disabled AND
 ((NOT $4 AND temp_until IS NULL) OR
 ($4 AND temp_until>now() AND EXISTS(SELECT 1 FROM sessions WHERE user_id=$2 AND token_hash=$5 AND expires_at>now())))`,
					string(hash), u.ID, old, u.Temporary, web.SessionDigest(r))
				if e != nil {
					return e
				}
				if result.RowsAffected() != 1 {
					return errors.New("password changed")
				}
				if _, e = tx.Exec(ctx, "DELETE FROM sessions WHERE user_id=$1", u.ID); e != nil {
					return e
				}
				return (web.AuditEvent{Category: "账号", Action: "修改密码"}).Record(ctx, tx, u.ID)
			})
			if err != nil {
				invalid(503, "暂时无法保存，请稍后重试")
				return
			}
			h.WriteSession(w, "")
			http.Redirect(w, r, "/login", 303)
			return
		case "send", "verify":
			if d.Verified || !d.CanVerify {
				web.Fail(w, r, 400, "无需验证")
				return
			}
			email := u.Email
			if email == "" {
				email = strings.ToLower(strings.TrimSpace(r.PostFormValue("email")))
			}
			if !validEmail(email) {
				web.Fail(w, r, 400, "请检查邮箱地址")
				return
			}
			key := verificationKey(u.ID, email)
			if action == "send" {
				if !h.Allow("senduser:"+u.StudentID, 1, time.Minute) || !h.Allow("send:"+email, 1, time.Minute) ||
					!h.Allow("sendip:"+web.ClientIP(r), 40, 10*time.Minute) || !h.Allow("mailhour:"+email, 6, time.Hour) {
					authSlow(w, r)
					return
				}
				select {
				case h.sending <- struct{}{}:
					defer func() { <-h.sending }()
				default:
					authUnavailable(w, r)
					return
				}
				c, err := h.mailSettings(ctx)
				code := randomDigits(6)
				if err != nil || h.sendMail(ctx, c, email, "邮箱验证", "验证码为 "+code+"，10 分钟内有效。若非本人操作，请忽略。") != nil || !h.challenges.put(key, code, 10*time.Minute) {
					authUnavailable(w, r)
					return
				}
				if err := (web.AuditEvent{Category: "账号", Action: "发送邮箱验证码"}).Record(ctx, h.DB, u.ID); err != nil {
					authUnavailable(w, r)
					return
				}
				d.Message = "验证码已发至 " + email + "，10 分钟内有效。"
				d.PendingEmail = email
			} else {
				if !h.challenges.match(key, strings.TrimSpace(r.PostFormValue("code")), false) {
					web.Fail(w, r, 400, "邮箱验证码不正确或已过期")
					return
				}
				result, err := h.ExecAudited(ctx, u.ID, web.AuditEvent{Category: "账号", Action: "验证邮箱"}, "UPDATE users SET email=$2,email_verified=true WHERE id=$1 AND email=$3 AND NOT email_verified", u.ID, email, u.Email)
				var conflict *pgconn.PgError
				if errors.As(err, &conflict) && conflict.Code == "23505" {
					web.Fail(w, r, 409, "该邮箱已绑定其他账号")
					return
				}
				if err != nil || result.RowsAffected() != 1 {
					authUnavailable(w, r)
					return
				}
				u.Email = email
				d.Verified = true
				d.Message = "邮箱验证成功"
			}
		default:
			web.Fail(w, r, 400, "操作无效")
			return
		}
	}
	h.Render(w, r, "auth_account", "个人资料", "account", d)
}
