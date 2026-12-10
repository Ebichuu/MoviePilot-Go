package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/organization"
)

// TransferHistoryEntry 是整理历史（包含成功快照与失败文件记录）的只读投影，
// 对应 V2 `schemas.TransferHistory` 的展示字段。
type TransferHistoryEntry struct {
	FileID       int64
	BatchID      uuid.UUID
	GroupKey     string
	Username     string
	Manual       bool
	MediaSource  string
	MediaID      string
	TitleYear    string
	MediaType    string
	Category     string
	PosterURL    string
	BackdropURL  string
	FileFacts    []organization.FileFact
	SourcePath   string
	TargetPath   string
	Mode         string
	DownloadHash string
	Failed       bool
	ErrMsg       string
	CreatedAt    time.Time
}

// TransferHistoryFilter 控制整理历史的分页、关键词与成功/失败筛选。
type TransferHistoryFilter struct {
	Username string
	Title    string
	Status   *bool
	Limit    int
	Offset   int
}

// ListTransferHistory 按时间倒序返回整理成功记录；保留原有签名的向后兼容入口。
func (s *Store) ListTransferHistory(ctx context.Context, username, title string, limit, offset int) ([]TransferHistoryEntry, error) {
	ok := true
	return s.ListTransferHistoryFiltered(ctx, TransferHistoryFilter{
		Username: username,
		Title:    title,
		Status:   &ok,
		Limit:    limit,
		Offset:   offset,
	})
}

// CountTransferHistory 返回整理成功记录的总条数；保留向后兼容入口。
func (s *Store) CountTransferHistory(ctx context.Context, username, title string) (int, error) {
	ok := true
	return s.CountTransferHistoryFiltered(ctx, TransferHistoryFilter{
		Username: username,
		Title:    title,
		Status:   &ok,
	})
}

// globTitleToSQLPattern 将 V2 的 glob 通配符（* / ?）或普通关键词转换为 SQL LIKE 模式。
func globTitleToSQLPattern(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "%%"
	}
	if strings.ContainsAny(trimmed, "*?") {
		escaped := strings.ReplaceAll(trimmed, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `%`, `\%`)
		escaped = strings.ReplaceAll(escaped, `_`, `\_`)
		escaped = strings.ReplaceAll(escaped, `*`, `%`)
		escaped = strings.ReplaceAll(escaped, `?`, `_`)
		return escaped
	}
	return "%" + trimmed + "%"
}

// ListTransferHistoryFiltered 返回按条件筛选的整理历史（支持成功、失败与全部）。
func (s *Store) ListTransferHistoryFiltered(ctx context.Context, filter TransferHistoryFilter) ([]TransferHistoryEntry, error) {
	if s == nil || s.db == nil || s.db.Pool == nil {
		return []TransferHistoryEntry{}, nil
	}
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	username := strings.TrimSpace(filter.Username)
	pattern := globTitleToSQLPattern(filter.Title)
	includeSuccess := filter.Status == nil || *filter.Status
	includeFailed := filter.Status == nil || !*filter.Status

	rows, err := s.db.Pool.Query(ctx, `
		WITH combined AS (
			SELECT
				0::bigint AS file_id,
				s.batch_id,
				s.group_key,
				s.username,
				s.manual,
				s.media_source,
				s.media_id,
				s.title_year,
				s.media_type,
				s.category,
				s.poster_url,
				s.backdrop_url,
				s.file_facts,
				COALESCE(f.source_path, '') AS source_path,
				COALESCE(f.target_path, '') AS target_path,
				COALESCE(f.mode, '') AS mode,
				FALSE AS failed,
				''::text AS err_msg,
				s.created_at
			FROM organization_success_snapshots AS s
			LEFT JOIN LATERAL (
				SELECT source_path, target_path, mode
				FROM organization_files
				WHERE batch_id = s.batch_id
				ORDER BY ordinal ASC, id ASC
				LIMIT 1
			) AS f ON TRUE
			WHERE $1::bool
			  AND ($3 = '' OR s.username = $3)
			  AND ($4 = '%%' OR s.title_year ILIKE $4 OR COALESCE(f.source_path, '') ILIKE $4)
			UNION ALL
			SELECT
				f.id AS file_id,
				f.batch_id,
				'manual:' || f.id::text AS group_key,
				''::text AS username,
				TRUE AS manual,
				''::text AS media_source,
				''::text AS media_id,
				f.target_path AS title_year,
				''::text AS media_type,
				''::text AS category,
				''::text AS poster_url,
				''::text AS backdrop_url,
				'[]'::jsonb AS file_facts,
				f.source_path,
				f.target_path,
				f.mode,
				FALSE AS failed,
				''::text AS err_msg,
				COALESCE(f.completed_at, f.updated_at) AS created_at
			FROM organization_files AS f
			WHERE $1::bool
			  AND f.state = 'completed'
			  AND NOT EXISTS (SELECT 1 FROM organization_success_snapshots AS s WHERE s.batch_id = f.batch_id)
			  AND ($3 = '')
			  AND ($4 = '%%' OR f.source_path ILIKE $4 OR f.target_path ILIKE $4)
			UNION ALL
			SELECT
				f.id AS file_id,
				f.batch_id,
				'failed:' || f.id::text AS group_key,
				''::text AS username,
				FALSE AS manual,
				''::text AS media_source,
				''::text AS media_id,
				f.source_path AS title_year,
				''::text AS media_type,
				''::text AS category,
				''::text AS poster_url,
				''::text AS backdrop_url,
				'[]'::jsonb AS file_facts,
				f.source_path,
				f.target_path,
				f.mode,
				TRUE AS failed,
				f.last_error AS err_msg,
				COALESCE(f.completed_at, f.updated_at) AS created_at
			FROM organization_files AS f
			WHERE $2::bool
			  AND f.state IN ('failed', 'terminal_failed')
			  AND ($3 = '')
			  AND ($4 = '%%' OR f.source_path ILIKE $4 OR f.target_path ILIKE $4 OR f.last_error ILIKE $4)
		)
		SELECT file_id, batch_id, group_key, username, manual, media_source, media_id, title_year,
		       media_type, category, poster_url, backdrop_url, file_facts,
		       source_path, target_path, mode, failed, err_msg, created_at
		FROM combined
		ORDER BY created_at DESC, batch_id DESC, group_key DESC
		LIMIT $5 OFFSET $6`,
		includeSuccess, includeFailed, username, pattern, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("查询整理历史: %w", err)
	}
	defer rows.Close()

	entries := make([]TransferHistoryEntry, 0, limit)
	for rows.Next() {
		var entry TransferHistoryEntry
		var facts []byte
		if err := rows.Scan(
			&entry.FileID, &entry.BatchID, &entry.GroupKey, &entry.Username, &entry.Manual,
			&entry.MediaSource, &entry.MediaID, &entry.TitleYear, &entry.MediaType,
			&entry.Category, &entry.PosterURL, &entry.BackdropURL, &facts,
			&entry.SourcePath, &entry.TargetPath, &entry.Mode, &entry.Failed, &entry.ErrMsg, &entry.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("读取整理历史: %w", err)
		}
		if len(facts) > 0 {
			if err := json.Unmarshal(facts, &entry.FileFacts); err != nil {
				return nil, fmt.Errorf("解析整理历史文件: %w", err)
			}
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取整理历史: %w", err)
	}
	return entries, nil
}

// CountTransferHistoryFiltered 返回与 ListTransferHistoryFiltered 相同条件下的总条数。
func (s *Store) CountTransferHistoryFiltered(ctx context.Context, filter TransferHistoryFilter) (int, error) {
	if s == nil || s.db == nil || s.db.Pool == nil {
		return 0, nil
	}
	username := strings.TrimSpace(filter.Username)
	pattern := globTitleToSQLPattern(filter.Title)
	includeSuccess := filter.Status == nil || *filter.Status
	includeFailed := filter.Status == nil || !*filter.Status

	var total int
	err := s.db.Pool.QueryRow(ctx, `
		SELECT
			(CASE WHEN $1::bool THEN (
				SELECT count(*)
				FROM organization_success_snapshots AS s
				LEFT JOIN LATERAL (
					SELECT source_path
					FROM organization_files
					WHERE batch_id = s.batch_id
					ORDER BY ordinal ASC, id ASC
					LIMIT 1
				) AS f ON TRUE
				WHERE ($3 = '' OR s.username = $3)
				  AND ($4 = '%%' OR s.title_year ILIKE $4 OR COALESCE(f.source_path, '') ILIKE $4)
			) ELSE 0 END)
			+
			(CASE WHEN $1::bool AND $3 = '' THEN (
				SELECT count(*)
				FROM organization_files AS f
				WHERE f.state = 'completed'
				  AND NOT EXISTS (SELECT 1 FROM organization_success_snapshots AS s WHERE s.batch_id = f.batch_id)
				  AND ($4 = '%%' OR f.source_path ILIKE $4 OR f.target_path ILIKE $4)
			) ELSE 0 END)
			+
			(CASE WHEN $2::bool AND $3 = '' THEN (
				SELECT count(*)
				FROM organization_files AS f
				WHERE f.state IN ('failed', 'terminal_failed')
				  AND ($4 = '%%' OR f.source_path ILIKE $4 OR f.target_path ILIKE $4 OR f.last_error ILIKE $4)
			) ELSE 0 END)`,
		includeSuccess, includeFailed, username, pattern).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("统计整理历史: %w", err)
	}
	return total, nil
}

// DeleteFailedTransferHistory 删除单条失败的整理文件记录（不影响幂等成功快照）。
func (s *Store) DeleteFailedTransferHistory(ctx context.Context, fileID int64) (bool, error) {
	if s == nil || s.db == nil || s.db.Pool == nil || fileID <= 0 {
		return false, nil
	}
	tag, err := s.db.Pool.Exec(ctx, `
		DELETE FROM organization_files
		WHERE id = $1
		  AND (
			state IN ('failed', 'terminal_failed')
			OR (state = 'completed' AND NOT EXISTS (SELECT 1 FROM organization_success_snapshots AS s WHERE s.batch_id = organization_files.batch_id))
		  )`, fileID)
	if err != nil {
		return false, fmt.Errorf("删除失败整理记录: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteDownloadFileByPath 同步删除与整理源文件关联的下载文件记录（对齐 V2 DownloadFiles.delete_by_fullpath）。
func (s *Store) DeleteDownloadFileByPath(ctx context.Context, fullPath string) error {
	if s == nil || s.db == nil || s.db.Pool == nil {
		return nil
	}
	trimmed := strings.TrimSpace(fullPath)
	if trimmed == "" {
		return nil
	}
	posixPath := strings.ReplaceAll(trimmed, `\`, "/")
	_, err := s.db.Pool.Exec(ctx, `
		DELETE FROM download_files
		WHERE path = $1 OR path = $2`,
		trimmed, posixPath)
	if err != nil {
		return fmt.Errorf("删除下载文件记录: %w", err)
	}
	return nil
}

// HasSuccessfulTransferSource checks whether a source path already has a
// completed organization file record (mirrors V2 TransferHistoryOper.get_by_src).
func (s *Store) HasSuccessfulTransferSource(ctx context.Context, sourcePath string) (bool, error) {
	if s == nil || s.db == nil || s.db.Pool == nil {
		return false, nil
	}
	trimmed := strings.TrimSpace(sourcePath)
	if trimmed == "" {
		return false, nil
	}
	posixPath := strings.ReplaceAll(trimmed, `\`, "/")
	var exists bool
	err := s.db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM organization_files
			WHERE state = 'completed'
			  AND (source_path = $1 OR source_path = $2)
		)`,
		trimmed, posixPath,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("查询已整理源文件记录: %w", err)
	}
	return exists, nil
}

// ResolveIntentTorrent returns the downloader ID and torrent hash associated
// with a download intent so post-organization hooks can tag or clean up the torrent.
func (s *Store) ResolveIntentTorrent(ctx context.Context, intentID uuid.UUID) (string, string, bool, error) {
	if s == nil || s.db == nil || s.db.Pool == nil || intentID == uuid.Nil {
		return "", "", false, nil
	}
	var downloaderID, torrentHash string
	err := s.db.Pool.QueryRow(ctx, `
		SELECT COALESCE(p.downloader_id, ''), COALESCE(i.torrent_hash, '')
		FROM download_intents AS i
		LEFT JOIN download_intent_plans AS p ON p.intent_id = i.id
		WHERE i.id = $1`,
		intentID,
	).Scan(&downloaderID, &torrentHash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", false, nil
		}
		return "", "", false, fmt.Errorf("查询下载意图种子归属: %w", err)
	}
	downloaderID = strings.TrimSpace(downloaderID)
	torrentHash = strings.TrimSpace(torrentHash)
	if downloaderID == "" || torrentHash == "" {
		return "", "", false, nil
	}
	return downloaderID, torrentHash, true, nil
}

func normalizeTransferHistoryDays(days int) int {
	if days <= 0 || days > 31 {
		return 7
	}
	return days
}

func transferHistoryDayWindow(now time.Time, days int, loc *time.Location) (todayStart, windowStart, windowEnd time.Time) {
	if loc == nil {
		loc = time.Local
	}
	days = normalizeTransferHistoryDays(days)
	localNow := now.In(loc)
	todayStart = time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	windowStart = todayStart.AddDate(0, 0, -(days - 1))
	windowEnd = todayStart.AddDate(0, 0, 1)
	return todayStart, windowStart, windowEnd
}

func bucketTransferHistoryByDay(timestamps []time.Time, now time.Time, days int, loc *time.Location) []int {
	days = normalizeTransferHistoryDays(days)
	if loc == nil {
		loc = time.Local
	}
	todayStart, _, _ := transferHistoryDayWindow(now, days, loc)
	dayIndex := make(map[string]int, days)
	for offset := 0; offset < days; offset++ {
		key := todayStart.AddDate(0, 0, -(days - 1 - offset)).Format("2006-01-02")
		dayIndex[key] = offset
	}
	counts := make([]int, days)
	for _, ts := range timestamps {
		if idx, ok := dayIndex[ts.In(loc).Format("2006-01-02")]; ok {
			counts[idx]++
		}
	}
	return counts
}

func transferHistoryMonthWindow(now time.Time, loc *time.Location) (monthStart, nextMonthStart time.Time) {
	if loc == nil {
		loc = time.Local
	}
	localNow := now.In(loc)
	monthStart = time.Date(localNow.Year(), localNow.Month(), 1, 0, 0, 0, 0, loc)
	nextMonthStart = monthStart.AddDate(0, 1, 0)
	return monthStart, nextMonthStart
}

// CountTransferHistoryByDay 返回最近 days 天每天的整理数量，下标 0 是最早的一天，
// 与 V2 `GET /dashboard/transfer?days=N` 的 `List[int]` 顺序一致。
// 未显式指定时区时优先使用 Store 配置的本地时区，否则回落到 `time.Local`。
func (s *Store) CountTransferHistoryByDay(ctx context.Context, days int) ([]int, error) {
	return s.CountTransferHistoryByDayInLocation(ctx, days, nil)
}

// CountTransferHistoryByDayInLocation 按指定时区返回最近 days 天每天的整理数量，
// 下标 0 是最早的一天，下标 days-1 是当天；查询边界与分桶均不依赖 PostgreSQL 会话时区。
func (s *Store) CountTransferHistoryByDayInLocation(ctx context.Context, days int, loc *time.Location) ([]int, error) {
	return s.countTransferHistoryByDayAt(ctx, days, time.Now(), loc)
}

func (s *Store) countTransferHistoryByDayAt(ctx context.Context, days int, now time.Time, loc *time.Location) ([]int, error) {
	days = normalizeTransferHistoryDays(days)
	if s == nil || s.db == nil || s.db.Pool == nil {
		return make([]int, days), nil
	}
	effectiveLoc := s.effectiveLocation(loc)
	_, windowStart, windowEnd := transferHistoryDayWindow(now, days, effectiveLoc)

	rows, err := s.db.Pool.Query(ctx, `
		SELECT created_at
		FROM organization_success_snapshots
		WHERE created_at >= $1 AND created_at < $2`,
		windowStart.UTC(), windowEnd.UTC())
	if err != nil {
		return nil, fmt.Errorf("统计整理历史: %w", err)
	}
	defer rows.Close()

	var timestamps []time.Time
	for rows.Next() {
		var createdAt time.Time
		if err := rows.Scan(&createdAt); err != nil {
			return nil, fmt.Errorf("读取整理历史统计: %w", err)
		}
		timestamps = append(timestamps, createdAt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取整理历史统计: %w", err)
	}

	return bucketTransferHistoryByDay(timestamps, now, days, effectiveLoc), nil
}

// CountTransferHistoryMonth 返回本月整理入库的电影与电视剧数量，对应仪表盘
// `movie_count_month` / `tv_count_month`。
// 未显式指定时区时优先使用 Store 配置的本地时区，否则回落到 `time.Local`。
func (s *Store) CountTransferHistoryMonth(ctx context.Context) (int, int, error) {
	return s.CountTransferHistoryMonthInLocation(ctx, nil)
}

// CountTransferHistoryMonthInLocation 按指定时区的自然月统计整理入库的电影与电视剧数量，
// 不依赖 PostgreSQL 会话时区。
func (s *Store) CountTransferHistoryMonthInLocation(ctx context.Context, loc *time.Location) (int, int, error) {
	return s.countTransferHistoryMonthAt(ctx, time.Now(), loc)
}

func (s *Store) countTransferHistoryMonthAt(ctx context.Context, now time.Time, loc *time.Location) (int, int, error) {
	if s == nil || s.db == nil || s.db.Pool == nil {
		return 0, 0, nil
	}
	effectiveLoc := s.effectiveLocation(loc)
	monthStart, nextMonthStart := transferHistoryMonthWindow(now, effectiveLoc)

	var movies, shows int
	err := s.db.Pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE media_type IN ('电影', 'movie')),
		       count(*) FILTER (WHERE media_type IN ('电视剧', 'tv'))
		FROM organization_success_snapshots
		WHERE created_at >= $1 AND created_at < $2`,
		monthStart.UTC(), nextMonthStart.UTC()).Scan(&movies, &shows)
	if err != nil {
		return 0, 0, fmt.Errorf("统计本月新增: %w", err)
	}
	return movies, shows, nil
}
