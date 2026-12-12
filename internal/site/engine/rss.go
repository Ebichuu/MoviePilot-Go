package engine

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mmcdole/gofeed"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
)

// ParseRSSFeed 使用 gofeed 解析标准 RSS/Atom 内容为统一的 []site.RSSItem。
func ParseRSSFeed(siteID int, siteName string, body []byte, limit int) ([]site.RSSItem, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	parser := gofeed.NewParser()
	feed, err := parser.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("解析 RSS 内容失败: %w", err)
	}
	if limit < 1 {
		limit = 200
	}
	items := make([]site.RSSItem, 0, min(len(feed.Items), limit))
	for _, entry := range feed.Items {
		if entry == nil {
			continue
		}
		title := strings.TrimSpace(entry.Title)
		if title == "" {
			continue
		}
		detailURL := strings.TrimSpace(entry.Link)
		downloadURL := ""
		var sizeBytes int64
		for _, enc := range entry.Enclosures {
			if enc == nil {
				continue
			}
			if downloadURL == "" && strings.TrimSpace(enc.URL) != "" {
				downloadURL = strings.TrimSpace(enc.URL)
			}
			if sizeBytes == 0 && strings.TrimSpace(enc.Length) != "" {
				if n, err := strconv.ParseInt(strings.TrimSpace(enc.Length), 10, 64); err == nil && n > 0 {
					sizeBytes = n
				}
			}
		}
		if downloadURL == "" {
			downloadURL = detailURL
		}
		var published time.Time
		if entry.PublishedParsed != nil {
			published = *entry.PublishedParsed
		} else if entry.UpdatedParsed != nil {
			published = *entry.UpdatedParsed
		} else if entry.Published != "" {
			published = ParseTime(entry.Published)
		}
		desc := strings.TrimSpace(entry.Description)
		if sizeBytes == 0 {
			sizeBytes = ParseSize(title + " " + desc)
		}
		category := ""
		if len(entry.Categories) > 0 {
			category = strings.TrimSpace(entry.Categories[0])
		}
		imdbID := ExtractIMDbID(title + " " + desc + " " + detailURL)
		guid := strings.TrimSpace(entry.GUID)
		itemKey := service.RSSItemKey(siteID, guid, detailURL, downloadURL, title, published, sizeBytes)
		res := site.Resource{
			SiteID:      siteID,
			Site:        siteName,
			ItemKey:     itemKey,
			Title:       title,
			Description: desc,
			DetailURL:   detailURL,
			DownloadURL: downloadURL,
			SizeBytes:   sizeBytes,
			PublishedAt: published,
			IMDBID:      imdbID,
			Category:    category,
		}
		items = append(items, site.RSSItem{
			ItemKey:  itemKey,
			GUID:     guid,
			Resource: res,
		})
		if len(items) >= limit {
			break
		}
	}
	return items, nil
}
