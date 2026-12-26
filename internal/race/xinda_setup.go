package race

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"smartcar/internal/web"
)

const cupTitle = "湖南科技大学第十二届“童派－信达杯”智能汽车竞赛"
const cupDetails = `每队 1–2 人。光电组使用独立赛道，电磁组与镜头组共用场地，三个组分别排名。请使用不含个人信息的队名。
交车时展示完赛视频。现场每队 5 分钟，限时内发车次数不限。连续行驶一圈，按车模同一位置越线计时，过线后 50 cm 内自主停车。
光电组所有车轮位于循迹线同侧达 1 秒，或电磁组、镜头组任一车轮完全离开赛道达 1 秒，该次成绩无效。到达终点前停驶或循迹异常达 5 秒也须重发。不得触碰或遥控行驶中的车模。
提交时请填写计时器原始读数，按实际情况勾选加减秒项。光电组符合自制要求的电机驱动减 5 秒，未自主停车或手动停车加 20 秒，每漏一个环岛或错误通过一次十字各加 30 秒，电磁组申请移除障碍物加 40 秒。
每队每组取调整后最快有效成绩，同分并列。请上传完整记录行驶过程和计时读数的视频。比赛开启视频公开后，已授权的上榜视频会自动展示。`

// PrepareXinda is an explicit operator action, never a side effect of server startup.
func PrepareXinda(ctx context.Context, db *pgxpool.Pool) (int64, error) {
	var id int64
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE races IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, "SELECT id FROM races WHERE xinda AND title=$1", cupTitle).Scan(&id)
		if err == nil {
			return nil
		}
		if err != pgx.ErrNoRows {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO races(title,details,reg_start,reg_end,minimum,maximum,fields,board,self_submit,submit_limit,xinda,pending_schedule)
 VALUES($1,$2,NULL,NULL,1,2,'{}',false,false,NULL,true,true) RETURNING id`, cupTitle, cupDetails).Scan(&id)
		if err != nil {
			return err
		}
		for _, name := range []string{"光电组", "电磁组", "镜头组"} {
			if _, err = tx.Exec(ctx, "INSERT INTO race_tracks(race_id,name,unit,ascending) VALUES($1,$2,'秒',true)", id, name); err != nil {
				return err
			}
		}
		return (web.AuditEvent{Category: "比赛", Action: "创建信达杯待开放场次", Detail: cupTitle, Race: id}).Record(ctx, tx, 0)
	})
	return id, err
}
