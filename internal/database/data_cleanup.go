package database

import (
	"context"
	"fmt"
	"time"
)

// CleanupExpiredData 对应 V2 `data_cleanup` 定时任务，按保留天数清理历史消息、已完成/失败下载记录、
// 站点用户数据历史与整理记录；days <= 0 表示该表不清理。
func (s *Store) CleanupExpiredData(
	ctx context.Context,
	messageDays int,
	downloadHistoryDays int,
	siteUserDataDays int,
	transferHistoryDays int,
) (int64, error) {
	if s == nil || s.Pool() == nil {
		return 0, nil
	}
	pool := s.Pool()
	now := time.Now().UTC()
	var totalDeleted int64

	if messageDays > 0 {
		cutoff := now.AddDate(0, 0, -messageDays)
		tag, err := pool.Exec(ctx, `DELETE FROM notification_events WHERE created_at < $1`, cutoff)
		if err != nil {
			return totalDeleted, fmt.Errorf("清理历史消息失败: %w", err)
		}
		totalDeleted += tag.RowsAffected()
	}

	if downloadHistoryDays > 0 {
		cutoff := now.AddDate(0, 0, -downloadHistoryDays)
		tag, err := pool.Exec(ctx,
			`DELETE FROM download_intents WHERE created_at < $1 AND state IN ('completed', 'failed')`,
			cutoff,
		)
		if err != nil {
			return totalDeleted, fmt.Errorf("清理下载历史失败: %w", err)
		}
		totalDeleted += tag.RowsAffected()
	}

	if siteUserDataDays > 0 {
		cutoffDay := now.AddDate(0, 0, -siteUserDataDays).Format("2006-01-02")
		tag, err := pool.Exec(ctx, `DELETE FROM site_userdata WHERE updated_day < $1`, cutoffDay)
		if err != nil {
			return totalDeleted, fmt.Errorf("清理站点用户数据历史失败: %w", err)
		}
		totalDeleted += tag.RowsAffected()
	}

	if transferHistoryDays > 0 {
		cutoff := now.AddDate(0, 0, -transferHistoryDays)
		tag, err := pool.Exec(ctx, `DELETE FROM organization_files WHERE updated_at < $1`, cutoff)
		if err != nil {
			return totalDeleted, fmt.Errorf("清理整理历史失败: %w", err)
		}
		totalDeleted += tag.RowsAffected()
	}

	return totalDeleted, nil
}
