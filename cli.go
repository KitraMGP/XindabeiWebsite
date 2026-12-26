package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"

	"smartcar/internal/accounts"
	"smartcar/internal/web"
)

// systemd supplies EnvironmentFile. Local admin commands read the same file
// directly, without evaluating its contents as shell input.
func readConfig(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok || strings.ContainsAny(val, "\"'\\") || strings.TrimSpace(val) != val {
			return fmt.Errorf("配置文件第 %d 行应为 KEY=value，请将连接串特殊字符做 URL 编码", i+1)
		}
		switch key {
		case "DATABASE_URL", "ORIGIN", "APP_SECRET", "LISTEN", "FORUM_ENABLED", "VIDEO_DIR", "VIDEO_QUOTA_MIB", "S3_ENDPOINT", "S3_STYLE", "S3_REGION", "S3_BUCKET", "S3_ACCESS_KEY", "S3_SECRET_KEY":
			if _, exists := os.LookupEnv(key); !exists {
				if err := os.Setenv(key, val); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("未知配置项 %s", key)
		}
	}
	return nil
}

func adminCommand(ctx context.Context, a *web.App, args []string) (string, error) {
	if len(args) < 2 || args[0] != "admin" || !(args[1] == "init" && len(args) == 2 || args[1] == "reset" && len(args) <= 3) {
		return "", errors.New("用法 smartcar admin init 或 smartcar admin reset [学号]")
	}
	login := "admin"
	if len(args) == 3 {
		login = strings.ToLower(strings.TrimSpace(args[2]))
	}
	var password string
	err := pgx.BeginFunc(ctx, a.DB, func(tx pgx.Tx) error {
		var id int64
		var err error
		if args[1] == "init" {
			var hash string
			password, hash, err = accounts.NewTemporaryPassword()
			if err != nil {
				return err
			}
			err = tx.QueryRow(ctx, `INSERT INTO users(name,qq,role,grade,student_id,class,phone,password_hash,temp_until)
 VALUES ('','','root','','admin','','',$1,now()+interval '24 hours')
 ON CONFLICT DO NOTHING RETURNING id`, hash).Scan(&id)
			if err == pgx.ErrNoRows {
				return errors.New("最高管理员或 admin 账号已存在，不会覆盖原密码")
			}
		} else {
			id, password, err = accounts.ResetPassword(ctx, tx, login)
			if err == pgx.ErrNoRows {
				return errors.New("账号不存在或已停用")
			}
		}
		if err != nil {
			return err
		}
		return (web.AuditEvent{Category: "系统", Action: "本地命令 " + args[1], Detail: fmt.Sprintf("用户 #%d", id)}).Record(ctx, tx, 0)
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("登录账号 %s\n临时密码 %s\n请在 24 小时内登录并修改密码。", login, password), nil
}
