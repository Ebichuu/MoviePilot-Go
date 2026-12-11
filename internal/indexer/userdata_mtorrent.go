package indexer

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

const mTorrentUserDataPageSize = 200

func (a *MTorrentAdapter) FetchSiteUserData(ctx context.Context) (SiteUserData, error) {
	result := newSiteUserData(a.site)
	profileEndpoint, err := resolveSiteURL(a.api, "/api/member/profile")
	if err != nil {
		return result, err
	}
	profileBody, err := a.postUserDataForm(ctx, profileEndpoint, url.Values{"uid": {""}})
	if err != nil {
		return result, err
	}
	profile, err := decodeJSONObject(profileBody)
	if err != nil {
		return result, err
	}
	if !probeZero(profile["code"]) {
		return result, nil
	}
	user, ok := profile["data"].(map[string]any)
	if !ok {
		return result, nil
	}
	result.UserID = userDataID(user["id"])
	result.Username = userDataString(user["username"])
	if roleName := userDataString(user["roleName"]); roleName != nil && strings.TrimSpace(*roleName) != "" {
		result.UserLevel = roleName
	} else {
		result.UserLevel = mTorrentUserDataLevel(user["role"])
	}
	if status, ok := user["memberStatus"].(map[string]any); ok {
		result.JoinAt = userDataDateTime(status["createdDate"])
	}
	if count, ok := user["memberCount"].(map[string]any); ok {
		result.Upload = userDataInt64(count["uploaded"])
		result.Download = userDataInt64(count["downloaded"])
		rawRatio, hasRatio := count["shareRate"]
		if !hasRatio || rawRatio == nil || strings.TrimSpace(valueString(rawRatio)) == "" {
			result.Ratio = 0
			result.RatioNull = true
		} else {
			result.Ratio = userDataFloat(rawRatio)
		}
		result.Bonus = userDataFloat(count["bonus"])
	} else {
		result.RatioNull = true
	}
	if siteUserDataMessagesEnabled(ctx) {
		if err := a.fetchMTorrentUserDataMessages(ctx, &result); err != nil {
			return result, err
		}
	}

	seedingEndpoint, err := resolveSiteURL(a.api, "/api/member/getUserTorrentList")
	if err != nil {
		return result, err
	}
	trackerEndpoint, err := resolveSiteURL(a.api, "/api/tracker/myPeerStatus")
	if err != nil {
		return result, err
	}
	const maxMTorrentSeedingPages = 500
	for pageNumber := 1; pageNumber <= maxMTorrentSeedingPages; pageNumber++ {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		body, requestErr := a.client.postJSON(a.withProxy(ctx), seedingEndpoint, a.headers.Clone(), map[string]any{
			"pageNumber": pageNumber,
			"pageSize":   mTorrentUserDataPageSize,
			"type":       "SEEDING",
			"userid":     result.UserID,
		})
		if requestErr != nil {
			return result, requestErr
		}
		seeding, decodeErr := decodeJSONObject(body)
		if decodeErr != nil {
			return result, decodeErr
		}
		if !probeZero(seeding["code"]) {
			return result, nil
		}
		data, ok := seeding["data"].(map[string]any)
		if !ok {
			return result, nil
		}
		items, ok := data["data"].([]any)
		if !ok {
			return result, nil
		}
		for _, raw := range items {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			torrent, ok := item["torrent"].(map[string]any)
			if !ok {
				continue
			}
			size := userDataInt64(torrent["size"])
			if size == 0 {
				size = userDataInt64(item["size"])
			}
			var seeders int64
			if status, statusOK := torrent["status"].(map[string]any); statusOK && status["seeders"] != nil {
				seeders = userDataInt64(status["seeders"])
			} else if torrent["seeders"] != nil {
				seeders = userDataInt64(torrent["seeders"])
			} else {
				seeders = userDataInt64(torrent["source"])
			}
			result.Seeding++
			result.SeedingSize += size
			result.SeedingInfo = append(result.SeedingInfo, []int64{seeders, size})
		}

		trackerBody, trackerErr := a.postUserDataForm(ctx, trackerEndpoint, url.Values{
			"uid": {valueString(result.UserID)},
		})
		if trackerErr != nil {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			return result, nil
		}
		tracker, decodeErr := decodeJSONObject(trackerBody)
		if decodeErr != nil {
			return result, nil
		}
		trackerData, _ := tracker["data"].(map[string]any)
		if result.Leeching == 0 && trackerData != nil && trackerData["leecher"] != nil {
			result.Leeching = userDataInt64(trackerData["leecher"])
		}
		total := userDataInt64(trackerData["seeder"])
		if len(items) == 0 {
			if result.Seeding == 0 && total > 0 {
				result.Seeding = total
			}
			if result.SeedingSize == 0 && trackerData != nil {
				if sz := userDataInt64(trackerData["seedSize"]); sz > 0 {
					result.SeedingSize = sz
				}
			}
			return result, nil
		}
		if total == 0 || result.Seeding >= total {
			return result, nil
		}
	}
	return result, nil
}

func (a *MTorrentAdapter) fetchMTorrentUserDataMessages(ctx context.Context, result *SiteUserData) error {
	searchEndpoint, err := resolveSiteURL(a.api, "/api/msg/search")
	if err != nil {
		return err
	}
	body, err := a.postUserDataForm(ctx, searchEndpoint, url.Values{
		"keyword":  {""},
		"box":      {"-2"},
		"type":     {"pageNumber"},
		"pageSize": {"100"},
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return nil
	}
	document, err := decodeJSONObject(body)
	if err != nil {
		return err
	}
	if !probeZero(document["code"]) {
		return nil
	}
	data, _ := document["data"].(map[string]any)
	messages, _ := data["data"].([]any)
	markReadEndpoint, err := resolveSiteURL(a.api, "/api/msg/markRead")
	if err != nil {
		return err
	}
	for _, raw := range messages {
		if err := ctx.Err(); err != nil {
			return err
		}
		message, ok := raw.(map[string]any)
		if !ok || !valueBool(message["unread"]) {
			continue
		}
		title := valueString(message["title"])
		date := valueString(message["createdDate"])
		content := valueString(message["context"])
		if title == "" || date == "" || content == "" {
			continue
		}
		result.MessageUnreadContents = append(result.MessageUnreadContents, []any{title, date, content})
		_, markErr := a.postUserDataForm(ctx, markReadEndpoint, url.Values{
			"msgId": {valueString(message["id"])},
		})
		if markErr != nil && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

func (a *MTorrentAdapter) postUserDataForm(ctx context.Context, endpoint string, values url.Values) ([]byte, error) {
	headers := a.headers.Clone()
	headers.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	return a.client.do(a.withProxy(ctx), http.MethodPost, endpoint, headers, []byte(values.Encode()))
}

func mTorrentUserDataLevel(value any) *string {
	role := strings.TrimSpace(valueString(value))
	if role == "" {
		role = "1"
	}
	levels := map[string]string{
		"1": "User", "2": "Power User", "3": "Elite User", "4": "Crazy User",
		"5": "Insane User", "6": "Veteran User", "7": "Extreme User", "8": "Ultimate User",
		"9": "Nexus Master", "10": "VIP", "11": "Retiree", "12": "Uploader",
		"13": "Moderator", "14": "Administrator", "15": "Sysop", "16": "Staff",
		"17": "Offer memberStaff", "18": "Bet memberStaff",
	}
	level, ok := levels[role]
	if !ok {
		return nil
	}
	return &level
}
