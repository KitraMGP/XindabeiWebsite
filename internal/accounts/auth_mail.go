package accounts

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"time"

	"smartcar/internal/web"
)

type mailConfig struct {
	Enabled bool
	Host    string
	Port    int
	Name    string
	Sender  string
	Mode    string
	Secret  []byte
}

var mailHost = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.-]*[a-zA-Z0-9])?$`)

func validEmail(addr string) bool {
	_, domain, hasAt := strings.Cut(addr, "@")
	if len(addr) > 254 || !hasAt || !strings.Contains(domain, ".") || strings.ContainsAny(addr, " \t\r\n<>") {
		return false
	}
	a, err := mail.ParseAddress(addr)
	return err == nil && a.Name == "" && a.Address == addr && strings.IndexFunc(addr, func(r rune) bool { return r > 127 }) == -1
}

func (c mailConfig) valid() bool {
	return c.Port > 0 && c.Port <= 65535 && len(c.Host) <= 253 && mailHost.MatchString(c.Host) && validEmail(c.Sender) && c.Name != "" && len(c.Name) <= 254 && !strings.ContainsAny(c.Name, "\x00\r\n") && (c.Mode == "tls" || c.Mode == "starttls") && len(c.Secret) > 0
}

// Always complete authenticated TLS before sending credentials.
func (c mailConfig) send(ctx context.Context, password, recipient, title, body string) error {
	if !c.valid() || !validEmail(recipient) || password == "" || strings.ContainsAny(title, "\r\n") {
		return errors.New("invalid mail settings")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err = conn.SetDeadline(deadline); err != nil {
			return err
		}
	}
	tlsCfg := &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}
	if c.Mode == "tls" {
		conn = tls.Client(conn, tlsCfg)
	}
	client, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return err
	}
	defer client.Close()
	if c.Mode == "starttls" {
		if err = client.StartTLS(tlsCfg); err != nil {
			return err
		}
	}
	if err = client.Auth(smtp.PlainAuth("", c.Name, password, c.Host)); err != nil {
		return err
	}
	if err = client.Mail(c.Sender); err != nil {
		return err
	}
	if err = client.Rcpt(recipient); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	subject := mime.BEncoding.Encode("UTF-8", web.SiteName+" · "+title)
	_, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n", c.Sender, recipient, subject, time.Now().Format(time.RFC1123Z), rand.Text(), strings.SplitN(c.Sender, "@", 2)[1])
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	for len(encoded) > 0 {
		n := min(76, len(encoded))
		if _, err = fmt.Fprint(w, encoded[:n], "\r\n"); err != nil {
			return err
		}
		encoded = encoded[n:]
	}
	if err = w.Close(); err != nil {
		return err
	}
	_ = client.Quit()
	return nil
}

func (a *Service) mailSettings(ctx context.Context) (mailConfig, error) {
	var c mailConfig
	err := a.DB.QueryRow(ctx, "SELECT enabled,host,port,mode,sender,username,secret FROM mail_settings WHERE singleton").Scan(&c.Enabled, &c.Host, &c.Port, &c.Mode, &c.Sender, &c.Name, &c.Secret)
	return c, err
}

func (c mailConfig) aad() []byte {
	return []byte(fmt.Sprintf("smtp:%s:%d:%s:%s:%s", c.Host, c.Port, c.Mode, c.Sender, c.Name))
}

func (a *Service) mailCipher() (cipher.AEAD, error) {
	block, err := aes.NewCipher(a.Secret)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (a *Service) sendMail(ctx context.Context, c mailConfig, to, subject, body string) error {
	if !c.Enabled {
		return errors.New("mail disabled")
	}
	box, err := a.mailCipher()
	if err != nil {
		return err
	}
	pass, err := box.Open(nil, nil, c.Secret, c.aad())
	if err != nil {
		return err
	}
	return c.send(ctx, string(pass), to, subject, body)
}

// Claim one message with an expiring lease. No database connection is held during SMTP I/O.
func (a *Service) MailWorker(ctx context.Context) {
	cleanup := time.Time{}
	for ctx.Err() == nil {
		if time.Now().After(cleanup) {
			_, _ = a.DB.Exec(ctx, "DELETE FROM sessions WHERE expires_at<=now()")
			cleanup = time.Now().Add(time.Hour)
		}
		c, err := a.mailSettings(ctx)
		wait := 10 * time.Second
		if err == nil && c.Enabled {
			var id int64
			var to, subject, body string
			err = a.DB.QueryRow(ctx, `UPDATE mail_queue SET due=now()+interval '1 minute' WHERE id=(SELECT id FROM mail_queue WHERE attempts<24 AND due<=now() ORDER BY due LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING id,recipient,subject,body`).Scan(&id, &to, &subject, &body)
			if err == nil {
				if a.sendMail(ctx, c, to, subject, body) == nil {
					_, _ = a.DB.Exec(ctx, "DELETE FROM mail_queue WHERE id=$1", id)
				} else {
					_, _ = a.DB.Exec(ctx, `UPDATE mail_queue SET attempts=attempts+1,due=now()+least(60,1<<least(attempts,6))*interval '1 minute' WHERE id=$1`, id)
				}
				wait = 300 * time.Millisecond
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (h *Service) mailAdmin(w http.ResponseWriter, r *http.Request) {
	u := web.Current(r)
	if !u.Can("system.mail") {
		web.Fail(w, r, 403, "需要邮件配置权限")
		return
	}
	c, err := h.mailSettings(r.Context())
	if err != nil {
		authUnavailable(w, r)
		return
	}
	msg := ""
	if r.Method == "POST" {
		switch r.PostFormValue("action") {
		case "retry":
			_, err = h.ExecAudited(r.Context(), u.ID, web.AuditEvent{Category: "系统", Action: "重试失败邮件"}, "UPDATE mail_queue SET attempts=0,due=now() WHERE attempts>=24")
			msg = "已重新加入队列"
		case "test":
			if u.Email == "" {
				web.Fail(w, r, 400, "请先在个人资料中绑定邮箱")
				return
			}
			if !h.Allow("mailtest:"+web.ClientIP(r), 4, time.Minute) {
				authSlow(w, r)
				return
			}
			if h.sendMail(r.Context(), c, u.Email, "发信测试", "邮件服务连接成功。") != nil {
				web.Fail(w, r, 400, "测试失败，请检查已保存的发信配置")
				return
			}
			err = (web.AuditEvent{Category: "系统", Action: "发送测试邮件"}).Record(r.Context(), h.DB, u.ID)
			msg = "测试邮件已发至 " + u.Email
		case "save":
			form := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
			original := string(c.aad())
			c.Host = form("host")
			c.Port, _ = strconv.Atoi(form("port"))
			c.Name = form("username")
			c.Mode = form("mode")
			c.Sender = form("sender")
			c.Enabled = form("enabled") == "on"
			password := r.PostFormValue("secret")
			if len(password) > 1024 || strings.Contains(password, "\x00") {
				web.Fail(w, r, 400, "请检查 SMTP 密码")
				return
			}
			if password != "" {
				box, e := h.mailCipher()
				if e != nil {
					authUnavailable(w, r)
					return
				}
				c.Secret = box.Seal(nil, nil, []byte(password), c.aad())
			} else if original != string(c.aad()) {
				web.Fail(w, r, 400, "更改发信配置后请重新输入 SMTP 密码")
				return
			}
			if !c.valid() {
				web.Fail(w, r, 400, "请检查 SMTP 地址、端口、账号、密码和发信邮箱")
				return
			}
			_, err = h.ExecAudited(r.Context(), u.ID, web.AuditEvent{Category: "系统", Action: "保存邮件配置"}, `UPDATE mail_settings SET enabled=$1,host=$2,port=$3,mode=$4,sender=$5,username=$6,secret=$7 WHERE singleton`, c.Enabled, c.Host, c.Port, c.Mode, c.Sender, c.Name, c.Secret)
			msg = "配置已保存"
		default:
			web.Fail(w, r, 400, "操作无效")
			return
		}
		if err != nil {
			authUnavailable(w, r)
			return
		}
	}
	d := struct {
		Config          mailConfig
		Pending, Failed int
		Message         string
	}{Config: c, Message: msg}
	if h.DB.QueryRow(r.Context(), "SELECT count(*) FILTER(WHERE attempts<24),count(*) FILTER(WHERE attempts>=24) FROM mail_queue").Scan(&d.Pending, &d.Failed) != nil {
		authUnavailable(w, r)
		return
	}
	h.Render(w, r, "auth_mail", "邮件服务", "admin", d)
}
