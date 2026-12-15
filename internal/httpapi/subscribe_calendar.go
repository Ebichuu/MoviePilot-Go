package httpapi

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
)

type calendarDayItem struct {
	SubscribeID int64  `json:"subscribe_id,omitempty"`
	MediaKey    string `json:"media_key,omitempty"`
	Title       string `json:"title"`
	Poster      string `json:"poster,omitempty"`
	Type        string `json:"type"`
	Season      int    `json:"season,omitempty"`
	Episode     int    `json:"episode,omitempty"`
	EpisodeText string `json:"episode_text,omitempty"`
	AirDate     string `json:"air_date"`
	Status      string `json:"status"`
	ArrivedAt   string `json:"arrived_at,omitempty"`
	Quality     string `json:"quality,omitempty"`
}

// subscribeCalendar 对应 `GET /api/v1/subscribe/calendar?start=YYYY-MM-DD&end=YYYY-MM-DD`：
// 聚合订阅剧集在时间窗口内的播出排期与已入库记录，供日历页（周/月视图）与首页「本周」条共用。
func (d Dependencies) subscribeCalendar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	loc := d.Config.Location
	if loc == nil {
		loc = time.Local
	}
	now := time.Now().In(loc)
	todayStr := now.Format("2006-01-02")

	startStr := strings.TrimSpace(r.URL.Query().Get("start"))
	endStr := strings.TrimSpace(r.URL.Query().Get("end"))
	startDay, err := time.ParseInLocation("2006-01-02", startStr, loc)
	if err != nil {
		weekdayOffset := int(now.Weekday())
		if weekdayOffset == 0 {
			weekdayOffset = 7
		}
		startDay = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -(weekdayOffset - 1))
	}
	endDay, err := time.ParseInLocation("2006-01-02", endStr, loc)
	if err != nil || endDay.Before(startDay) {
		endDay = startDay.AddDate(0, 0, 6)
	}
	if endDay.Sub(startDay) > 45*24*time.Hour {
		endDay = startDay.AddDate(0, 0, 45)
	}
	startDate := startDay.Format("2006-01-02")
	endDate := endDay.Format("2006-01-02")

	byDate := map[string][]calendarDayItem{}
	seen := map[string]bool{}

	// 1. 从整理历史补入窗口内的实际入库项
	if repo := d.transferHistoryRepo(); repo != nil {
		if entries, listErr := repo.ListTransferHistoryFiltered(ctx, database.TransferHistoryFilter{Limit: 300}); listErr == nil {
			for idx, entry := range entries {
				item := newTransferHistoryItemInLocation(entry, transferHistoryStableID(entry, idx+1), loc)
				if !item.Status || len(item.Date) < 10 {
					continue
				}
				dStr := item.Date[:10]
				if dStr < startDate || dStr > endDate {
					continue
				}
				key := dStr + "|" + item.Title + "|" + item.Seasons + "|" + item.Episodes
				if seen[key] {
					continue
				}
				seen[key] = true
				mediaKey := buildMediaKeyFromTransfer(item)
				arrivedAt := ""
				if len(item.Date) >= 16 {
					arrivedAt = item.Date[11:16]
				}
				byDate[dStr] = append(byDate[dStr], calendarDayItem{
					MediaKey:    mediaKey,
					Title:       item.Title,
					Poster:      item.Image,
					Type:        defaultNonEmpty(item.Type, "电视剧"),
					EpisodeText: strings.TrimSpace(item.Seasons + " " + item.Episodes),
					AirDate:     dStr,
					Status:      "arrived",
					ArrivedAt:   arrivedAt,
				})
			}
		}
	}

	// 2. 从活跃订阅拉取 TMDB 分集播出日期（限制并发与数量防止超时）
	claims, _ := claimsFromContext(ctx)
	if d.Store != nil {
		if subs, subErr := d.Store.ListSubscriptions(ctx, claims.Username, claims.SuperUser); subErr == nil {
			client, hasClient := d.tmdbClient()
			for i, s := range subs {
				if !strings.EqualFold(s.V2State, "R") {
					continue
				}
				tmdbID, _ := anyToInt(s.Config["tmdbid"])
				poster, _ := s.Config["poster"].(string)
				quality, _ := s.Config["resolution"].(string)
				seasonNum := 0
				if s.Season != nil {
					seasonNum = *s.Season
				}
				if hasClient && tmdbID > 0 && seasonNum > 0 && i < 20 {
					if raw, rawErr := client.Raw(ctx, fmt.Sprintf("tv/%d/season/%d", tmdbID, seasonNum), nil); rawErr == nil {
						if rawEps, ok := raw["episodes"].([]any); ok {
							for _, ep := range normalizeTMDBEpisodeSlice(rawEps, seasonNum) {
								airDate, _ := ep["air_date"].(string)
								airDate = strings.TrimSpace(airDate)
								if airDate < startDate || airDate > endDate {
									continue
								}
								epNum, _ := anyToInt(ep["episode_number"])
								epText := fmt.Sprintf("S%02dE%02d", seasonNum, epNum)
								dedup := airDate + "|" + s.Name + "|" + epText
								if seen[dedup] {
									continue
								}
								seen[dedup] = true
								st := "upcoming"
								if airDate <= todayStr {
									st = "aired"
								}
								byDate[airDate] = append(byDate[airDate], calendarDayItem{
									SubscribeID: s.ID,
									MediaKey:    fmt.Sprintf("tmdb:%d", tmdbID),
									Title:       s.Name,
									Poster:      poster,
									Type:        defaultNonEmpty(s.MediaType, "电视剧"),
									Season:      seasonNum,
									Episode:     epNum,
									EpisodeText: epText,
									AirDate:     airDate,
									Status:      st,
									Quality:     quality,
								})
							}
						}
					}
				}
			}
		}
	}

	days := make([]map[string]any, 0)
	for cur := startDay; !cur.After(endDay); cur = cur.AddDate(0, 0, 1) {
		dStr := cur.Format("2006-01-02")
		items := byDate[dStr]
		if items == nil {
			items = []calendarDayItem{}
		}
		sort.Slice(items, func(i, j int) bool {
			return items[i].Title < items[j].Title
		})
		days = append(days, map[string]any{
			"date":     dStr,
			"day_num":  cur.Day(),
			"weekday":  int(cur.Weekday()),
			"is_today": dStr == todayStr,
			"items":    items,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"start": startDate,
		"end":   endDate,
		"days":  days,
	})
}
