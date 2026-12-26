package video

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"smartcar/internal/web"
	"strconv"
)

type settings struct {
	Kbps, Seconds    int
	Storage          string
	S3, Tools, Saved bool
}

func (v settings) Mbps() string { return strconv.FormatFloat(float64(v.Kbps)/1000, 'f', -1, 64) }
func limits(ctx context.Context, a *web.App) (settings, error) {
	var v settings
	err := a.DB.QueryRow(ctx, "SELECT kbps,seconds,storage FROM video_settings WHERE singleton").Scan(&v.Kbps, &v.Seconds, &v.Storage)
	return v, err
}

func registerSettings(a *web.App, mux *http.ServeMux) {
	page := func(w http.ResponseWriter, r *http.Request) {
		if !web.Current(r).Can("video.settings") {
			web.Fail(w, r, 403, "没有视频设置权限")
			return
		}
		c, err := limits(r.Context(), a)
		if err != nil {
			web.Fail(w, r, 503, "读取视频设置失败")
			return
		}
		c.S3 = a.S3.Endpoint != ""
		_, ff := exec.LookPath("ffmpeg")
		_, probe := exec.LookPath("ffprobe")
		c.Tools = ff == nil && probe == nil
		if r.Method == "POST" {
			kbps, e1 := strconv.ParseFloat(r.PostFormValue("mbps"), 64)
			seconds, e2 := strconv.Atoi(r.PostFormValue("seconds"))
			storage := r.PostFormValue("storage")
			if e1 != nil || !(kbps >= 0.3 && kbps <= 5) || e2 != nil || seconds < 1 || seconds > 300 {
				web.Fail(w, r, 400, "码率须为 0.3–5 Mbps，时长须为 1–300 秒")
				return
			}
			if storage != "local" && !(storage == "s3" && c.S3) {
				web.Fail(w, r, 400, "请先在服务器配置对象存储")
				return
			}
			if storage == "s3" {
				if err := testStorage(r.Context(), a); err != nil {
					web.Fail(w, r, 400, "对象存储读写或删除测试失败，请检查连接和存储桶权限")
					return
				}
			}
			_, err = a.ExecAudited(r.Context(), web.Current(r).ID, web.AuditEvent{Category: "系统", Action: "视频设置", Detail: fmt.Sprintf("%s %g Mbps %d 秒", storage, kbps, seconds)}, "UPDATE video_settings SET kbps=$1,seconds=$2,storage=$3 WHERE singleton", int(kbps*1000), seconds, storage)
			if err != nil {
				web.Fail(w, r, 503, "保存失败")
				return
			}
			http.Redirect(w, r, "/admin/video?saved=1", 303)
			return
		}
		c.Saved = r.URL.Query().Get("saved") == "1"
		a.Render(w, r, "video_settings", "视频设置", "admin", c)
	}
	mux.HandleFunc("GET /admin/video", page)
	mux.HandleFunc("POST /admin/video", page)
}
