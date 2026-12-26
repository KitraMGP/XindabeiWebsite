// Package video stores competition evidence outside the public asset tree.
package video

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"smartcar/internal/web"
)

const (
	chunkSize          = 256 << 10
	maxSource          = 50 << 20
	uploadLimitMessage = "上传文件不能超过 50 MiB，请重新选择视频并压缩后上传"
	maxOutput          = 200 << 20
)

type service struct {
	*web.App
	slots chan struct{}
	ready func() bool
}
type upload struct {
	ID          string `json:"id"`
	Received    int64  `json:"received"`
	Complete    bool   `json:"complete"`
	Error       string `json:"error,omitempty"`
	Total       int64  `json:"total"`
	Fingerprint string `json:"-"`
	Busy        bool   `json:"-"`
}

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9]{20,64}$`)
var fingerprintPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func Register(a *web.App, mux *http.ServeMux) {
	s := service{App: a, slots: make(chan struct{}, 6), ready: func() bool {
		_, encoder := exec.LookPath("ffmpeg")
		_, probe := exec.LookPath("ffprobe")
		return encoder == nil && probe == nil
	}}
	registerSettings(a, mux)
	mux.HandleFunc("POST /videos/{team}/begin", s.write)
	mux.HandleFunc("POST /videos/{team}/chunk", s.write)
	mux.HandleFunc("GET /videos/{id}/status", s.status)
	mux.HandleFunc("GET /videos/{id}", s.play)
}

func reply(w http.ResponseWriter, status int, v upload) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type problem struct {
	code    int
	message string
}

func (p problem) Error() string { return p.message }
func reject(w http.ResponseWriter, err error) {
	var p problem
	if errors.As(err, &p) {
		reply(w, p.code, upload{Error: p.message})
		return
	}
	if !errors.Is(err, context.Canceled) {
		log.Printf("视频存储异常: %v", err)
	}
	reply(w, 503, upload{Error: "视频暂时无法保存，请稍后续传"})
}

// The browser-provided MIME type and file name are not trusted. This only gates
// the first block; the worker also probes and decodes the actual video stream.
func containerHeader(b []byte) bool {
	if len(b) < 16 || string(b[4:8]) != "ftyp" {
		return false
	}
	n := binary.BigEndian.Uint32(b)
	if n < 16 || n > 4096 || int(n) > len(b) || n%4 != 0 {
		return false
	}
	for i := 8; i < int(n); i += 4 {
		if i == 12 {
			continue
		}
		switch string(b[i : i+4]) {
		case "qt  ", "isom", "iso2", "iso3", "iso4", "iso5", "iso6", "iso7", "iso8", "iso9", "mp41", "mp42", "avc1", "M4V ", "hvc1", "hev1", "dash", "MSNV", "F4V ":
			return true
		}
	}
	return false
}

func (s *service) write(w http.ResponseWriter, r *http.Request) {
	u := web.Current(r)
	team, e := strconv.ParseInt(r.PathValue("team"), 10, 64)
	if !u.Can("race.submit") || team <= 0 || e != nil {
		reject(w, problem{403, "仅已报名的队员可上传视频"})
		return
	}
	if s.VideoDir == "" {
		reject(w, problem{503, "未配置视频存储"})
		return
	}
	key := fmt.Sprintf("video:%d", u.ID)
	var data []byte
	var offset int64
	var id string
	isChunk := strings.HasSuffix(r.URL.Path, "/chunk")
	if isChunk {
		if !s.Allow(key, 1500, time.Minute) {
			reject(w, problem{429, "上传过于频繁，请稍后续传"})
			return
		}
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			reject(w, problem{429, "上传繁忙，请稍后续传"})
			return
		}
		offset, e = strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
		id = r.Header.Get("Upload-ID")
		if e != nil || offset < 0 || offset%chunkSize != 0 || !idPattern.MatchString(id) || r.ContentLength <= 0 || r.ContentLength > chunkSize || r.Header.Get("Content-Type") != "application/octet-stream" {
			reject(w, problem{400, "视频分片格式不正确"})
			return
		}
		// Never hold a transaction open while receiving a slow mobile upload.
		data = make([]byte, int(r.ContentLength))
		if _, e = io.ReadFull(r.Body, data); e != nil {
			reject(w, problem{400, "分片不完整，请续传"})
			return
		}
		if offset == 0 && !containerHeader(data) {
			reject(w, problem{400, "请选择 MP4 或 MOV 视频"})
			return
		}
	} else if !s.Allow(key+":begin", 20, time.Minute) {
		reject(w, problem{429, "操作过于频繁，请稍后续传"})
		return
	} else if !s.ready() {
		reject(w, problem{503, "服务器未安装视频处理工具，请联系管理员"})
		return
	}
	if !isChunk && s.S3.Endpoint == "" {
		settings, err := limits(r.Context(), s.App)
		if err != nil || settings.Storage != "local" {
			reject(w, problem{503, "视频存储尚未就绪，请联系管理员"})
			return
		}
	}
	var v upload
	var old string
	ctx := r.Context()
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		// Lock the same team row as score submission. Re-check the attempt limit
		// in a second statement after the lock for a fresh READ COMMITTED snapshot.
		var allowed bool
		err := tx.QueryRow(ctx, `SELECT r.self_submit AND now()>=r.submit_start AND now()<r.submit_end
 FROM race_teams g JOIN race_tracks t ON g.track_id=t.id JOIN races r ON t.race_id=r.id
 JOIN race_members m ON m.team_id=g.id WHERE g.id=$1 AND m.user_id=$2 AND has_permission(m.user_id,'race.submit')
 FOR SHARE OF r,m FOR UPDATE OF g`, team, u.ID).Scan(&allowed)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !allowed {
			return problem{403, "请在比赛开放期间以参赛队员身份上传"}
		}
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM race_submissions WHERE team_id=g.id)<r.submit_limit
 FROM race_teams g JOIN race_tracks t ON t.id=g.track_id JOIN races r ON r.id=t.race_id WHERE g.id=$1`, team).Scan(&allowed)
		if err != nil {
			return err
		}
		if !allowed {
			return problem{403, "本队已达到提交次数上限"}
		}
		err = tx.QueryRow(ctx, `SELECT id,received,complete,total,fingerprint,error,coalesce(lease_until>now(),false)
 FROM race_videos v WHERE team_id=$1 AND NOT EXISTS (SELECT 1 FROM race_submissions WHERE video_id=v.id) FOR UPDATE`, team).
			Scan(&v.ID, &v.Received, &v.Complete, &v.Total, &v.Fingerprint, &v.Error, &v.Busy)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if isChunk {
			if v.Total > maxSource {
				return problem{400, uploadLimitMessage}
			}
			if id != v.ID || v.Received != offset || v.Received >= v.Total || int64(len(data)) != min(int64(chunkSize), v.Total-offset) || v.Error != "" {
				return problem{409, "进度已改变，请重新选择原视频续传"}
			}
			if err := s.appendChunk(ctx, tx, &v, data); err != nil || v.Received < v.Total {
				return err
			}
			return (web.AuditEvent{Category: "视频", Action: "上传完成", Team: team, Detail: "视频编号 " + v.ID}).Record(ctx, tx, u.ID)
		}
		size, err := strconv.ParseInt(r.PostFormValue("size"), 10, 64)
		fp := r.PostFormValue("fingerprint")
		if err != nil || size < 16 || size > maxSource || !fingerprintPattern.MatchString(fp) {
			return problem{400, uploadLimitMessage}
		}
		if fp == v.Fingerprint && size == v.Total && v.Error == "" {
			_, err = tx.Exec(ctx, "UPDATE race_videos SET updated_at=now() WHERE id=$1", v.ID)
			return err
		}
		if v.Busy {
			return problem{409, "上一个视频正在压缩，请稍后再换视频"}
		}
		if err = os.MkdirAll(s.VideoDir, 0700); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(91830451)"); err != nil {
			return err
		}
		if v.ID != "" {
			old = v.ID
			if _, err = tx.Exec(ctx, "DELETE FROM race_videos WHERE id=$1", old); err != nil {
				return err
			}
		}
		// Reserve the entire input and worst-case temporary MP4 before accepting data.
		var used int64
		if err = tx.QueryRow(ctx, `SELECT coalesce(sum(CASE WHEN complete THEN output_bytes WHEN error='' THEN total+$1::bigint ELSE 0 END),0)::bigint FROM race_videos WHERE storage='local'`, int64(maxOutput)).Scan(&used); err != nil {
			return err
		}
		quota := s.VideoQuotaMiB
		if quota <= 0 {
			quota = 10240
		}
		if used+size+maxOutput > quota<<20 {
			return problem{507, "视频存储空间不足，请联系管理员"}
		}
		v = upload{ID: rand.Text(), Total: size, Fingerprint: fp}
		_, err = tx.Exec(ctx, `INSERT INTO race_videos(id,team_id,total,fingerprint) VALUES ($1,$2,$3,$4)`, v.ID, team, size, fp)
		if err != nil {
			return err
		}
		event := web.AuditEvent{Category: "视频", Action: "开始上传", Team: team, After: web.AuditState{"视频编号": v.ID}}
		if old != "" {
			event.Action, event.Before = "替换视频草稿", web.AuditState{"视频编号": old}
		}
		return event.Record(ctx, tx, u.ID)
	})
	if err != nil {
		reject(w, err)
		return
	}
	if old != "" {
		RemoveFiles(s.VideoDir, old)
	}
	reply(w, 200, v)
}

func (s *service) appendChunk(ctx context.Context, tx pgx.Tx, v *upload, b []byte) error {
	path := filepath.Join(s.VideoDir, v.ID+".raw")
	flags := os.O_WRONLY
	if v.Received == 0 {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() < v.Received {
		return problem{409, "临时文件不完整，请更换视频"}
	}
	if _, err = f.WriteAt(b, v.Received); err != nil {
		return err
	}
	// A failed commit is safe to retry at the same offset.
	if err = f.Sync(); err != nil {
		return err
	}
	v.Received += int64(len(b))
	_, err = tx.Exec(ctx, "UPDATE race_videos SET received=$2,updated_at=now() WHERE id=$1", v.ID, v.Received)
	return err
}

func (s *service) status(w http.ResponseWriter, r *http.Request) {
	u := web.Current(r)
	if !u.Can("race.submit") {
		reject(w, problem{403, "请登录后查看视频进度"})
		return
	}
	var v upload
	err := s.DB.QueryRow(r.Context(), `SELECT v.id,received,total,complete,error FROM race_videos v
 JOIN race_members m ON m.team_id=v.team_id WHERE m.user_id=$1 AND v.id=$2`, u.ID, r.PathValue("id")).Scan(&v.ID, &v.Received, &v.Total, &v.Complete, &v.Error)
	if err == pgx.ErrNoRows {
		reject(w, problem{404, "视频已过期或已更换"})
		return
	}
	if err != nil {
		reject(w, err)
		return
	}
	reply(w, 200, v)
}

// Keep a bounded idle timeout even when a low-bandwidth stream lasts longer
// than the server's ordinary response deadline.
type playbackWriter struct{ http.ResponseWriter }

func (p playbackWriter) Write(b []byte) (int, error) {
	_ = http.NewResponseController(p.ResponseWriter).SetWriteDeadline(time.Now().Add(45 * time.Second))
	return p.ResponseWriter.Write(b)
}

func (s *service) play(w http.ResponseWriter, r *http.Request) {
	u := web.Current(r)
	id := r.PathValue("id")
	if u == nil || !idPattern.MatchString(id) || s.VideoDir == "" {
		http.NotFound(w, r)
		return
	}
	var size int64
	var storage string
	err := s.DB.QueryRow(r.Context(), `SELECT v.output_bytes,v.storage FROM race_videos v JOIN race_teams g ON g.id=v.team_id
 JOIN race_tracks t ON g.track_id=t.id JOIN races r ON r.id=t.race_id
 WHERE v.id=$1 AND v.complete AND ($2 OR ($3 AND EXISTS (SELECT 1 FROM race_members WHERE user_id=$4 AND team_id=g.id))
 OR ($5 AND r.board AND r.public_videos AND EXISTS (SELECT 1 FROM race_submissions WHERE video_id=v.id AND id=g.current_submission AND valid AND consent))
 OR ($6 AND can_review_track($4,g.track_id) AND EXISTS (
   SELECT 1 FROM race_submissions x WHERE x.video_id=v.id AND x.team_id=g.id AND x.user_id<>$4
   AND (x.reviewed_by=$4 OR x.review_status='pending'))))`,
		id, u.Can("race.score"), u.Can("race.submit"), u.ID, u.Can("race.board"), u.Can("race.review")).Scan(&size, &storage)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if strings.Contains(r.Header.Get("Range"), ",") {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if storage == "s3" {
		serveRemote(w, r, s.App, id)
		return
	}
	f, err := os.Open(filepath.Join(s.VideoDir, id+".mp4"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("ETag", `"`+id+`"`)
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(playbackWriter{w}, r, "video.mp4", time.Time{}, io.NewSectionReader(f, 0, size))
}
