package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// SiteSchema 对齐 V2 `app/modules/indexer/parser/__init__.py` 全部 20 类站点用户数据解析框架。
type SiteSchema string

const (
	SiteSchemaDiscuzX        SiteSchema = "DiscuzX"
	SiteSchemaGazelle        SiteSchema = "Gazelle"
	SiteSchemaIpt            SiteSchema = "IPTorrents"
	SiteSchemaNexusPhp       SiteSchema = "NexusPhp"
	SiteSchemaNexusProject   SiteSchema = "NexusProject"
	SiteSchemaNexusRabbit    SiteSchema = "NexusRabbit"
	SiteSchemaNexusHhanclub  SiteSchema = "NexusHhanclub"
	SiteSchemaNexusAudiences SiteSchema = "NexusAudiences"
	SiteSchemaSmallHorse     SiteSchema = "Small Horse"
	SiteSchemaUnit3d         SiteSchema = "Unit3d"
	SiteSchemaTorrentLeech   SiteSchema = "TorrentLeech"
	SiteSchemaFileList       SiteSchema = "FileList"
	SiteSchemaTNode          SiteSchema = "TNode"
	SiteSchemaMTorrent       SiteSchema = "MTorrent"
	SiteSchemaYema           SiteSchema = "Yema"
	SiteSchemaHDDolby        SiteSchema = "HDDolby"
	SiteSchemaZhixing        SiteSchema = "Zhixing"
	SiteSchemaBitpt          SiteSchema = "Bitpt"
	SiteSchemaRousiPro       SiteSchema = "RousiPro"
	SiteSchemaSunnyPT        SiteSchema = "SunnyPT"
)

// SupportedSiteSchemas 列出本包支持的全部 20 类 V2 站点解析框架（7 个专用适配器 + 13 个通用解析器）。
func SupportedSiteSchemas() []SiteSchema {
	return []SiteSchema{
		SiteSchemaDiscuzX,
		SiteSchemaGazelle,
		SiteSchemaIpt,
		SiteSchemaNexusPhp,
		SiteSchemaNexusProject,
		SiteSchemaNexusRabbit,
		SiteSchemaNexusHhanclub,
		SiteSchemaNexusAudiences,
		SiteSchemaSmallHorse,
		SiteSchemaUnit3d,
		SiteSchemaTorrentLeech,
		SiteSchemaFileList,
		SiteSchemaTNode,
		SiteSchemaMTorrent,
		SiteSchemaYema,
		SiteSchemaHDDolby,
		SiteSchemaZhixing,
		SiteSchemaBitpt,
		SiteSchemaRousiPro,
		SiteSchemaSunnyPT,
	}
}

// DetectSiteSchema 按域名和首页 HTML 特征识别 V2 `SiteSchema`（对齐 `SiteUtils.is_logged_in` 与 `SiteParserBase` 工厂规则）。
func DetectSiteSchema(domain, htmlText string) SiteSchema {
	lowerDomain := strings.ToLower(strings.TrimSpace(domain))
	lowerHTML := strings.ToLower(htmlText)

	switch {
	case strings.Contains(lowerDomain, "hhanclub") || strings.Contains(lowerHTML, `id="user-info-panel"`):
		return SiteSchemaNexusHhanclub
	case strings.Contains(lowerDomain, "audiences") || strings.Contains(lowerHTML, "site-userbar__compact-tool"):
		return SiteSchemaNexusAudiences
	case strings.Contains(lowerDomain, "zhixing.bjtu") || strings.Contains(lowerHTML, "user-details-tabs"):
		return SiteSchemaZhixing
	case strings.Contains(lowerDomain, "bitpt.cn") || strings.Contains(lowerHTML, `id="userinfotop"`):
		return SiteSchemaBitpt
	case strings.Contains(lowerDomain, "filelist.io") || strings.Contains(lowerHTML, "snatchlist.php"):
		return SiteSchemaFileList
	case strings.Contains(lowerDomain, "iptorrents") || (strings.Contains(lowerHTML, `href="/u/`) && strings.Contains(lowerHTML, `class="stats"`)):
		return SiteSchemaIpt
	case strings.Contains(lowerHTML, "/users/") && strings.Contains(lowerHTML, "/settings") && (strings.Contains(lowerHTML, "unit3d") || strings.Contains(lowerHTML, "bonus/earnings") || strings.Contains(lowerHTML, "badge-user")):
		return SiteSchemaUnit3d
	case strings.Contains(lowerHTML, "forum.php") && strings.Contains(lowerHTML, "&uid="):
		return SiteSchemaDiscuzX
	case strings.Contains(lowerHTML, `class="stats nobullet"`):
		return SiteSchemaSmallHorse
	case strings.Contains(lowerHTML, "api/general") && strings.Contains(lowerHTML, "user.php?id="):
		return SiteSchemaNexusRabbit
	case strings.Contains(lowerHTML, "header-uploaded-value") || strings.Contains(lowerHTML, "box_userinfo_stats") || (strings.Contains(lowerHTML, "user.php?id=") && strings.Contains(lowerHTML, "torrents.php?type=seeding")):
		return SiteSchemaGazelle
	case strings.Contains(lowerHTML, "viewusertorrents.php"):
		return SiteSchemaNexusProject
	case strings.Contains(lowerHTML, "userdetails.php") || strings.Contains(lowerHTML, "mybonus.php") || strings.Contains(lowerHTML, "nexusphp"):
		return SiteSchemaNexusPhp
	default:
		return SiteSchemaNexusPhp
	}
}

// ParsedSitePages 保存一次多阶段 HTML/AJAX 解析后需补充抓取的子页面路径。
type ParsedSitePages struct {
	DetailPath     string
	SeedingPath    string
	SeedingIsJSON  bool
	SeedingPayload map[string]any
}

// ParseSiteUserDataHTML 按指定 V2 SiteSchema 解析站点首页（以及可选的详情页/做种页）为标准 SiteUserData。
func ParseSiteUserDataHTML(schema SiteSchema, base *url.URL, indexHTML, detailHTML, seedingHTML string) (SiteUserData, ParsedSitePages) {
	data := newSiteUserData(base)
	var pages ParsedSitePages
	switch schema {
	case SiteSchemaUnit3d:
		parseUnit3d(&data, &pages, indexHTML, detailHTML, seedingHTML)
	case SiteSchemaGazelle:
		parseGazelle(&data, &pages, indexHTML, detailHTML, seedingHTML)
	case SiteSchemaDiscuzX:
		parseDiscuzX(&data, &pages, indexHTML, detailHTML, seedingHTML)
	case SiteSchemaSmallHorse:
		parseSmallHorse(&data, &pages, indexHTML, detailHTML, seedingHTML)
	case SiteSchemaIpt:
		parseIPTorrents(&data, &pages, indexHTML, detailHTML, seedingHTML)
	case SiteSchemaFileList:
		parseFileList(&data, &pages, indexHTML, detailHTML, seedingHTML)
	case SiteSchemaZhixing:
		parseZhixing(&data, &pages, indexHTML, seedingHTML)
	case SiteSchemaBitpt:
		parseBitpt(&data, &pages, indexHTML, seedingHTML)
	case SiteSchemaNexusRabbit:
		parseNexusRabbit(&data, &pages, indexHTML, seedingHTML)
	case SiteSchemaNexusHhanclub:
		parseNexusHhanclub(&data, &pages, indexHTML, detailHTML, seedingHTML)
	case SiteSchemaNexusAudiences:
		parseNexusAudiences(&data, &pages, indexHTML, detailHTML, seedingHTML)
	case SiteSchemaNexusProject:
		parseNexusPhp(&data, &pages, indexHTML, detailHTML, seedingHTML, true)
	default:
		parseNexusPhp(&data, &pages, indexHTML, detailHTML, seedingHTML, false)
	}
	if data.Ratio == 0 && data.Download > 0 {
		data.Ratio = math.Round(float64(data.Upload)/float64(data.Download)*1000) / 1000
	}
	now := time.Now().In(siteUserDataLocation()).Format("15:04:05")
	data.UpdatedTime = &now
	return data, pages
}

// FetchSiteUserData 使所有通用 HTML 站点（NexusPHP/变种/Unit3D/Gazelle/DiscuzX/SmallHorse/IPT/FileList/Zhixing/Bitpt）
// 均可自动识别 V2 SiteSchema 并刷新用户数据。
func (a *DeclarativeAdapter) FetchSiteUserData(ctx context.Context) (SiteUserData, error) {
	if a == nil || a.client == nil || a.base == nil {
		return SiteUserData{}, errSiteUserDataUnsupported
	}
	headers := a.userDataHeaders()
	indexBody, err := a.client.get(ctx, a.base.String(), headers)
	if err != nil {
		return SiteUserData{}, err
	}
	indexHTML := string(indexBody)
	schema := DetectSiteSchema(a.base.Hostname(), indexHTML)
	data, pages := ParseSiteUserDataHTML(schema, a.base, indexHTML, "", "")

	var detailHTML, seedingHTML string
	if pages.DetailPath != "" {
		if target := resolveRelativeURL(a.base, pages.DetailPath); target != "" {
			if body, derr := a.client.get(ctx, target, headers); derr == nil {
				detailHTML = string(body)
			}
		}
	}
	if pages.SeedingPath != "" {
		if target := resolveRelativeURL(a.base, pages.SeedingPath); target != "" {
			if pages.SeedingIsJSON {
				h := headers.Clone()
				h.Set("X-Requested-With", "XMLHttpRequest")
				h.Set("Accept", "application/json, text/plain, */*")
				if body, serr := a.client.postJSON(ctx, target, h, pages.SeedingPayload); serr == nil {
					seedingHTML = string(body)
				}
			} else {
				seedingHTML = fetchPaginatedSeedingHTML(ctx, a.client, a.base, headers, pages.SeedingPath, false)
			}
		}
	}
	if detailHTML != "" || seedingHTML != "" {
		data, _ = ParseSiteUserDataHTML(schema, a.base, indexHTML, detailHTML, seedingHTML)
	}
	return data, nil
}

func (a *DeclarativeAdapter) userDataHeaders() http.Header {
	headers := make(http.Header)
	for k, v := range a.def.Headers {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			headers.Set(k, v)
		}
	}
	if strings.TrimSpace(a.def.Cookie) != "" {
		headers.Set("Cookie", a.def.Cookie)
	}
	if strings.TrimSpace(a.def.UserAgent) != "" {
		headers.Set("User-Agent", a.def.UserAgent)
	}
	return headers
}

func resolveRelativeURL(base *url.URL, rel string) string {
	rel = strings.TrimSpace(rel)
	if base == nil || rel == "" {
		return ""
	}
	parsed, err := url.Parse(rel)
	if err != nil {
		return ""
	}
	return base.ResolveReference(parsed).String()
}

var _ SiteUserDataFetcher = (*DeclarativeAdapter)(nil)

// ---------------------------------------------------------------------------
// Schema parsers (13 V2 generic / variant schemas)
// ---------------------------------------------------------------------------

var (
	reNexusUserID      = regexp.MustCompile(`userdetails\.php\?id=(\d+)`)
	reGenericUserID    = regexp.MustCompile(`user(?:\.php)?\?id=(\d+)`)
	reUnit3dUser       = regexp.MustCompile(`/users/([^/]+)/settings`)
	reDiscuzUID        = regexp.MustCompile(`&uid=(\d+)`)
	reIptUID           = regexp.MustCompile(`/u/(\d+)`)
	rePreparePx        = regexp.MustCompile(`\d+px`)
	rePrepareHashNum   = regexp.MustCompile(`#\d+`)
	reUploadCN         = regexp.MustCompile(`(?i)(?:^|[^总])上[传傳]量?[:：_<>/a-zA-Z0-9_="';\-\s#]{0,80}?([\d,.\s]+(?:[KMGTPE]i?B|B))`)
	reDownloadCN       = regexp.MustCompile(`(?i)(?:^|[^总子影力])下[载載]量?[:：_<>/a-zA-Z0-9_="';\-\s#]{0,80}?([\d,.\s]+(?:[KMGTPE]i?B|B))`)
	reRatioCN          = regexp.MustCompile(`(?i)分享率[:：_<>/a-zA-Z0-9_="';\-\s#]{0,80}?([\d,.]+)`)
	reBonusNumber      = regexp.MustCompile(`([\d,.]+)`)
	reNexusMyBonusCtx  = regexp.MustCompile(`mybonus\.[\[\]:：<>/a-zA-Z_\-="'\s#;.(使用魔力值豆]+\s*([\d,.]+)[<()&\s]`)
	reLeechingCN       = regexp.MustCompile(`(?:Torrents leeching|下载中)[^\d]{0,120}(\d+)`)
	reMessageUnread    = regexp.MustCompile(`(?:信息箱\s*|\(|你有[\s\x{00a0}]*)(\d+)(\s*[:：])?`)
	reSizeValue        = regexp.MustCompile(`(?i)([\d,.]+)\s*(Ti?B|Gi?B|Mi?B|Ki?B|TB|GB|MB|KB|B)`)
	reBitptBonus       = regexp.MustCompile(`累计([\d.]+)`)
	reBitptSeedSummary = regexp.MustCompile(`当前上传的种子\((\d+)个,\s*共([\d.]+\s*[KMGT]B)\)`)
	reNexusSeedSummary = regexp.MustCompile(`(?is)(?:<b>\s*)?(\d[\d,]*)(?:\s*</b>)?\s*(?:条记录|个种子|records?)\s*[|｜,，/]\s*(?:总大小|总体积|总容量|共|Total\s*size)\s*[:：]?\s*([\d,.]+\s*(?:[KMGTPE]i?B|B))`)
	reNexusSeedStatCnt = regexp.MustCompile(`(?i)总做种数[:：\s]+(\d+)`)
	reNexusSeedStatSz  = regexp.MustCompile(`(?i)总做种体积[:：\s]+([\d,.\s]+(?:[KMGTPE]i?B|B))`)
	reSeedingPageParam = regexp.MustCompile(`[?&]page=(\d+)\b`)
)

func prepareNexusHTML(htmlText string) string {
	cleaned := rePreparePx.ReplaceAllString(htmlText, "")
	return rePrepareHashNum.ReplaceAllString(cleaned, "")
}

const maxPaginatedSeedingPages = 50

func parseNexusPhp(data *SiteUserData, pages *ParsedSitePages, indexHTML, detailHTML, seedingHTML string, isProject bool) {
	preparedIndex := prepareNexusHTML(indexHTML)
	if m := reNexusUserID.FindStringSubmatch(preparedIndex); len(m) == 2 {
		data.UserID = m[1]
		pages.DetailPath = "userdetails.php?id=" + m[1]
		if isProject {
			pages.SeedingPath = "viewusertorrents.php?id=" + m[1] + "&show=seeding"
		} else {
			pages.SeedingPath = "getusertorrentlistajax.php?userid=" + m[1] + "&type=seeding"
		}
	}
	parseChineseTraffic(data, preparedIndex)
	if m := reLeechingCN.FindStringSubmatch(preparedIndex); len(m) == 2 {
		data.Leeching = userDataInt64(m[1])
	}

	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		uid := fmt.Sprint(data.UserID)
		doc.Find(`a[href*="userdetails"]`).EachWithBreak(func(_ int, s *goquery.Selection) bool {
			href, _ := s.Attr("href")
			if uid != "" && uid != "<nil>" && !strings.Contains(href, uid) {
				return true
			}
			name := strings.TrimSpace(s.Find("b").First().Text())
			if name == "" {
				name = strings.TrimSpace(s.Find("strong").First().Text())
			}
			if name == "" {
				name = strings.TrimSpace(s.Text())
			}
			if name != "" {
				data.Username = &name
				return false
			}
			return true
		})
		if bText := strings.TrimSpace(doc.Find(`a[href*="mybonus"]`).First().Text()); bText != "" {
			if m := reBonusNumber.FindStringSubmatch(bText); len(m) == 2 {
				data.Bonus = parseFloatComma(m[1])
			}
		}
		if data.Bonus == 0 {
			if m := reNexusMyBonusCtx.FindStringSubmatch(preparedIndex); len(m) == 2 {
				data.Bonus = parseFloatComma(m[1])
			}
		}
		if msgParent := doc.Find(`a[href*="messages.php"]`).First().Parent(); msgParent.Length() > 0 {
			txt := strings.TrimSpace(msgParent.Text())
			matches := reMessageUnread.FindAllStringSubmatch(txt, -1)
			for i := len(matches) - 1; i >= 0; i-- {
				if len(matches[i]) >= 3 && strings.TrimSpace(matches[i][2]) != "" {
					continue
				}
				data.MessageUnread = int(userDataInt64(matches[i][1]))
				break
			}
		}
	}

	if seedingHTML != "" {
		parseGenericSeedingTable(data, seedingHTML, 2, 3)
	}

	if detailHTML != "" {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(detailHTML)); err == nil {
			doc.Find("tr").Each(func(_ int, tr *goquery.Selection) {
				var label string
				var valCell *goquery.Selection
				if head := tr.Find("td.rowhead").First(); head.Length() > 0 {
					label = strings.TrimSpace(head.Text())
					valCell = tr.Find("td.rowfollow").First()
				} else {
					tds := tr.ChildrenFiltered("td")
					if tds.Length() < 2 {
						return
					}
					label = strings.TrimSpace(tds.Eq(0).Text())
					valCell = tds.Eq(1)
				}
				if valCell == nil || valCell.Length() == 0 {
					return
				}
				valText := strings.TrimSpace(valCell.Text())
				switch {
				case strings.Contains(label, "等级") || strings.Contains(label, "等級") || strings.EqualFold(label, "Class"):
					if alt, ok := valCell.Find("img").First().Attr("title"); ok && strings.TrimSpace(alt) != "" {
						s := strings.TrimSpace(alt)
						data.UserLevel = &s
					} else if valText != "" {
						data.UserLevel = &valText
					}
				case strings.Contains(label, "加入日期") || strings.Contains(label, "注册日期") || strings.Contains(label, "Join"):
					if parts := strings.Split(valText, "("); len(parts) > 0 {
						j := strings.TrimSpace(parts[0])
						if j != "" {
							data.JoinAt = userDataDateTime(j)
						}
					}
				case (label == "魔力值" || label == "猫粮") && data.Bonus == 0:
					if m := reBonusNumber.FindStringSubmatch(valText); len(m) == 2 {
						data.Bonus = parseFloatComma(m[1])
					}
				case label == "做种统计":
					if data.Seeding == 0 {
						if m := reNexusSeedStatCnt.FindStringSubmatch(valText); len(m) == 2 {
							data.Seeding = userDataInt64(m[1])
						}
					}
					if data.SeedingSize == 0 {
						if m := reNexusSeedStatSz.FindStringSubmatch(valText); len(m) == 2 {
							data.SeedingSize = parseHumanFileSize(m[1])
						}
					}
				case label == "当前上传" && data.Seeding == 0:
					if subHTML, herr := valCell.Html(); herr == nil && strings.TrimSpace(subHTML) != "" {
						parseGenericSeedingTable(data, subHTML, 3, 4)
					}
				}
			})
		}
	}
}

func parseNexusHhanclub(data *SiteUserData, pages *ParsedSitePages, indexHTML, detailHTML, seedingHTML string) {
	parseNexusPhp(data, pages, indexHTML, detailHTML, seedingHTML, false)
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		panel := doc.Find("#user-info-panel")
		if panel.Length() > 0 {
			text := panel.Text()
			parseChineseTraffic(data, text)
		}
		if lvl := strings.TrimSpace(doc.Find(`b[class*="_Name"]`).First().Text()); lvl != "" {
			data.UserLevel = &lvl
		}
	}
	if detailHTML != "" {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(detailHTML)); err == nil {
			doc.Find("span").Each(func(_ int, s *goquery.Selection) {
				if strings.Contains(s.Text(), "加入日期") {
					if title, ok := s.Next().Find("span").First().Attr("title"); ok && strings.TrimSpace(title) != "" {
						j := strings.TrimSpace(title)
						data.JoinAt = &j
					}
				}
			})
		}
	}
}

func parseNexusAudiences(data *SiteUserData, pages *ParsedSitePages, indexHTML, detailHTML, seedingHTML string) {
	parseNexusPhp(data, pages, indexHTML, detailHTML, seedingHTML, false)
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		badge := strings.TrimSpace(doc.Find(`.site-userbar__compact-tool-badge--unread`).First().Text())
		if badge != "" {
			if n := int(userDataInt64(badge)); n > 0 {
				data.MessageUnread = n
			}
		}
	}
}

func parseNexusRabbit(data *SiteUserData, pages *ParsedSitePages, indexHTML, seedingJSON string) {
	parseChineseTraffic(data, indexHTML)
	if m := reGenericUserID.FindStringSubmatch(indexHTML); len(m) == 2 {
		data.UserID = m[1]
		uidInt, _ := strconv.Atoi(m[1])
		pages.DetailPath = "user.php?id=" + m[1]
		pages.SeedingPath = "api/general"
		pages.SeedingIsJSON = true
		pages.SeedingPayload = map[string]any{
			"page":   1,
			"limit":  5000000,
			"action": "userTorrentsList",
			"data":   map[string]any{"type": "seeding", "id": uidInt},
		}
	}
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		if name := strings.TrimSpace(doc.Find(`a[href*="user.php?id="]`).First().Text()); name != "" {
			data.Username = &name
		}
	}
	if strings.TrimSpace(seedingJSON) != "" {
		var payload struct {
			Data []struct {
				Seeders int `json:"seeders"`
				Size    any `json:"size"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(seedingJSON), &payload) == nil {
			var total int64
			for _, item := range payload.Data {
				sz := parseAnySize(item.Size)
				total += sz
				data.SeedingInfo = append(data.SeedingInfo, []int64{int64(item.Seeders), sz})
			}
			data.Seeding = int64(len(payload.Data))
			data.SeedingSize = total
		}
	}
}

func parseUnit3d(data *SiteUserData, pages *ParsedSitePages, indexHTML, detailHTML, seedingHTML string) {
	parseChineseTraffic(data, indexHTML)
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		doc.Find(`a[href*="/users/"][href*="settings"]`).First().Each(func(_ int, s *goquery.Selection) {
			if href, ok := s.Attr("href"); ok {
				if m := reUnit3dUser.FindStringSubmatch(href); len(m) == 2 {
					name := m[1]
					data.Username = &name
					pages.DetailPath = "/users/" + name
					pages.SeedingPath = "/users/" + name + "/active?perPage=100&client=&seeding=include"
				}
			}
		})
		if bonusText := strings.TrimSpace(doc.Find(`a[href*="bonus/earnings"]`).First().Text()); bonusText != "" {
			if m := reBonusNumber.FindStringSubmatch(bonusText); len(m) == 2 {
				data.Bonus = parseFloatComma(m[1])
			}
		}
	}
	if detailHTML != "" {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(detailHTML)); err == nil {
			if lvl := strings.TrimSpace(doc.Find(`.badge-user`).First().Text()); lvl != "" {
				data.UserLevel = &lvl
			}
			doc.Find("h4").Each(func(_ int, s *goquery.Selection) {
				txt := strings.TrimSpace(s.Text())
				for _, prefix := range []string{"注册日期", "註冊日期", "Registration date"} {
					if strings.Contains(txt, prefix) {
						cleaned := strings.TrimSpace(strings.TrimLeft(strings.ReplaceAll(txt, prefix, ""), ":： "))
						if cleaned != "" {
							data.JoinAt = &cleaned
						}
					}
				}
			})
		}
	}
	if seedingHTML != "" {
		parseGenericSeedingTable(data, seedingHTML, 8, 1)
	}
}

func parseGazelle(data *SiteUserData, pages *ParsedSitePages, indexHTML, detailHTML, seedingHTML string) {
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		doc.Find(`a[href*="user.php?id="], a[href*="user?id="]`).First().Each(func(_ int, s *goquery.Selection) {
			if href, ok := s.Attr("href"); ok {
				if m := reGenericUserID.FindStringSubmatch(href); len(m) == 2 {
					data.UserID = m[1]
					pages.DetailPath = "user.php?id=" + m[1]
					pages.SeedingPath = "torrents.php?type=seeding&userid=" + m[1]
				}
			}
			if name := strings.TrimSpace(s.Text()); name != "" {
				data.Username = &name
			}
		})
		if up, ok := doc.Find("#header-uploaded-value").Attr("data-value"); ok {
			data.Upload = parseHumanFileSize(up)
		} else if up := strings.TrimSpace(doc.Find("#stats_seeding span").First().Text()); up != "" {
			data.Upload = parseHumanFileSize(up)
		}
		if down, ok := doc.Find("#header-downloaded-value").Attr("data-value"); ok {
			data.Download = parseHumanFileSize(down)
		} else if down := strings.TrimSpace(doc.Find("#stats_leeching span").First().Text()); down != "" {
			data.Download = parseHumanFileSize(down)
		}
		bonusNode := doc.Find(`a[href*="bonus"]`).First()
		if tip, ok := bonusNode.Attr("data-tooltip"); ok && tip != "" {
			if m := reBonusNumber.FindStringSubmatch(tip); len(m) == 2 {
				data.Bonus = parseFloatComma(m[1])
			}
		} else if txt := strings.TrimSpace(bonusNode.Text()); txt != "" {
			if m := reBonusNumber.FindStringSubmatch(txt); len(m) == 2 {
				data.Bonus = parseFloatComma(m[1])
			}
		}
	}
	if detailHTML != "" {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(detailHTML)); err == nil {
			if lvl, ok := doc.Find("#class-value").Attr("data-value"); ok && strings.TrimSpace(lvl) != "" {
				s := strings.TrimSpace(lvl)
				data.UserLevel = &s
			}
			if join, ok := doc.Find("#join-date-value").Attr("data-value"); ok && strings.TrimSpace(join) != "" {
				s := strings.TrimSpace(join)
				data.JoinAt = &s
			}
		}
	}
	if seedingHTML != "" {
		parseGenericSeedingTable(data, seedingHTML, 2, 4)
	}
}

func parseDiscuzX(data *SiteUserData, pages *ParsedSitePages, indexHTML, detailHTML, seedingHTML string) {
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		doc.Find(`a[href*="&uid="]`).First().Each(func(_ int, s *goquery.Selection) {
			if href, ok := s.Attr("href"); ok {
				if m := reDiscuzUID.FindStringSubmatch(href); len(m) == 2 {
					data.UserID = m[1]
					pages.DetailPath = href
					pages.SeedingPath = "forum.php?&mod=torrents&cat_5up=on"
				}
			}
			if name := strings.TrimSpace(s.Text()); name != "" {
				data.Username = &name
			}
		})
	}
	if detailHTML != "" {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(detailHTML)); err == nil {
			if lvl := strings.TrimSpace(doc.Find(`a[href*="usergroup"]`).Last().Text()); lvl != "" {
				data.UserLevel = &lvl
			}
			doc.Find("li").Each(func(_ int, li *goquery.Selection) {
				em := strings.TrimSpace(li.Find("em").First().Text())
				val := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(li.Text()), em))
				switch {
				case em == "注册时间" && val != "":
					data.JoinAt = &val
				case em == "积分" && val != "":
					data.Bonus = parseFloatComma(val)
				case strings.Contains(em, "上传量"):
					parts := strings.Split(val, "/")
					data.Upload = parseHumanFileSize(parts[len(parts)-1])
				case strings.Contains(em, "下载量"):
					parts := strings.Split(val, "/")
					data.Download = parseHumanFileSize(parts[len(parts)-1])
				}
			})
		}
	}
	if seedingHTML != "" {
		parseGenericSeedingTable(data, seedingHTML, 2, 3)
	}
}

func parseSmallHorse(data *SiteUserData, pages *ParsedSitePages, indexHTML, detailHTML, seedingHTML string) {
	if m := reGenericUserID.FindStringSubmatch(indexHTML); len(m) == 2 {
		data.UserID = m[1]
		pages.DetailPath = "user.php?id=" + m[1]
		pages.SeedingPath = "torrents.php?type=seeding&userid=" + m[1]
	}
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		if name := strings.TrimSpace(doc.Find(`a[href*="user.php"]`).First().Text()); name != "" {
			data.Username = &name
		}
	}
	src := detailHTML
	if src == "" {
		src = indexHTML
	}
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(src)); err == nil {
		doc.Find(`ul.stats.nobullet li`).Each(func(_ int, li *goquery.Selection) {
			txt := strings.TrimSpace(li.Text())
			lower := strings.ToLower(txt)
			parts := strings.SplitN(txt, ":", 2)
			if len(parts) != 2 {
				return
			}
			val := strings.TrimSpace(parts[1])
			switch {
			case strings.HasPrefix(lower, "joined"):
				if span := strings.TrimSpace(li.Find("span").First().Text()); span != "" {
					data.JoinAt = &span
				} else if val != "" {
					data.JoinAt = &val
				}
			case strings.HasPrefix(lower, "uploaded"):
				data.Upload = parseHumanFileSize(val)
			case strings.HasPrefix(lower, "downloaded"):
				data.Download = parseHumanFileSize(val)
			case strings.HasPrefix(lower, "ratio"):
				data.Ratio = parseFloatComma(strings.ReplaceAll(val, "∞", "0"))
			case strings.HasPrefix(lower, "bonus"):
				data.Bonus = parseFloatComma(val)
			case strings.HasPrefix(lower, "class"):
				if val != "" {
					data.UserLevel = &val
				}
			}
		})
	}
	if seedingHTML != "" {
		parseGenericSeedingTable(data, seedingHTML, 5, 7)
	}
}

func parseIPTorrents(data *SiteUserData, pages *ParsedSitePages, indexHTML, detailHTML, seedingHTML string) {
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		links := doc.Find(`a[href*="/u/"]`)
		if links.Length() > 0 {
			if name := strings.TrimSpace(links.Last().Text()); name != "" {
				data.Username = &name
			}
			if href, ok := links.First().Attr("href"); ok {
				if m := reIptUID.FindStringSubmatch(href); len(m) == 2 {
					data.UserID = m[1]
					pages.DetailPath = "user.php?u=" + m[1]
					pages.SeedingPath = "peers?u=" + m[1]
				}
			}
		}
		stats := doc.Find(`div.stats > div > div`).First()
		if stats.Length() > 0 {
			spans := stats.Find("span")
			if spans.Length() >= 3 {
				data.Ratio = parseFloatComma(strings.ReplaceAll(strings.TrimSpace(spans.Eq(0).Text()), "-", "0"))
				data.Upload = parseHumanFileSize(spans.Eq(1).Text())
				data.Download = parseHumanFileSize(spans.Eq(2).Text())
			}
			anchors := stats.Find("a")
			if anchors.Length() >= 4 {
				data.Bonus = parseFloatComma(anchors.Eq(3).Text())
			}
		}
	}
	if detailHTML != "" {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(detailHTML)); err == nil {
			doc.Find("tr").Each(func(_ int, tr *goquery.Selection) {
				th := strings.TrimSpace(tr.Find("th").First().Text())
				td := strings.TrimSpace(tr.Find("td").First().Text())
				switch th {
				case "Class":
					if td != "" {
						data.UserLevel = &td
					}
				case "Join date":
					if j := strings.TrimSpace(strings.Split(td, " (")[0]); j != "" {
						data.JoinAt = &j
					}
				}
			})
		}
	}
	if seedingHTML != "" {
		parseGenericSeedingTable(data, seedingHTML, 5, 4)
	}
}

func parseFileList(data *SiteUserData, pages *ParsedSitePages, indexHTML, detailHTML, seedingHTML string) {
	if m := reNexusUserID.FindStringSubmatch(indexHTML); len(m) == 2 {
		data.UserID = m[1]
		pages.DetailPath = "userdetails.php?id=" + m[1]
		pages.SeedingPath = "snatchlist.php?id=" + m[1] + "&action=torrents&type=seeding"
	}
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML)); err == nil {
		if name := strings.TrimSpace(doc.Find(`a[href*="userdetails"]`).First().Text()); name != "" {
			data.Username = &name
		}
	}
	if detailHTML != "" {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(detailHTML)); err == nil {
			doc.Find("table tr").Each(func(_ int, tr *goquery.Selection) {
				tds := tr.Find("td")
				if tds.Length() < 2 {
					return
				}
				key := strings.TrimSpace(tds.Eq(0).Text())
				val := strings.TrimSpace(tds.Eq(1).Text())
				switch {
				case key == "Uploaded":
					data.Upload = parseHumanFileSize(val)
				case key == "Downloaded":
					data.Download = parseHumanFileSize(val)
				case key == "Share ratio":
					data.Ratio = parseFloatComma(val)
				case key == "Class" && val != "":
					data.UserLevel = &val
				case strings.Contains(key, "Join"):
					if j := strings.TrimSpace(strings.Split(val, "(")[0]); j != "" {
						data.JoinAt = &j
					}
				}
			})
			if bonus := strings.TrimSpace(doc.Find(`a[href*="shop.php"]`).First().Text()); bonus != "" {
				data.Bonus = parseFloatComma(bonus)
			}
		}
	}
	if seedingHTML != "" {
		parseGenericSeedingTable(data, seedingHTML, 5, 6)
	}
}

func parseZhixing(data *SiteUserData, pages *ParsedSitePages, htmlText, seedingHTML string) {
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlText)); err == nil {
		kv := make(map[string]string)
		doc.Find("div.user-details-tabs p").Each(func(_ int, p *goquery.Selection) {
			txt := strings.TrimSpace(p.Text())
			var k, v string
			if parts := strings.SplitN(txt, "：", 2); len(parts) == 2 {
				k, v = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			} else if parts := strings.SplitN(txt, ":", 2); len(parts) == 2 {
				k, v = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			} else {
				return
			}
			v = strings.TrimSpace(strings.Split(strings.Split(v, "(")[0], "查看")[0])
			kv[k] = v
		})
		if uid := kv["UID"]; uid != "" {
			data.UserID = uid
			pages.SeedingPath = "user/" + uid + "/seeding"
		}
		if name := kv["用户名"]; name != "" {
			data.Username = &name
		}
		if lvl := kv["用户组"]; lvl != "" {
			data.UserLevel = &lvl
		}
		if join := kv["注册时间"]; join != "" {
			data.JoinAt = &join
		}
		data.Upload = parseHumanFileSize(kv["上传流量"])
		data.Download = parseHumanFileSize(kv["下载流量"])
		data.Ratio = parseFloatComma(kv["共享率"])
		data.Bonus = parseFloatComma(kv["保种积分"])
		data.Seeding = userDataInt64(kv["当前保种数量"])
		data.SeedingSize = parseHumanFileSize(kv["当前保种容量"])
	}
	if seedingHTML != "" {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(seedingHTML)); err == nil {
			var count, total int64
			doc.Find("tr[id^='t']").Each(func(_ int, tr *goquery.Selection) {
				if szTxt := strings.TrimSpace(tr.Find("td.r").First().Text()); szTxt != "" {
					count++
					total += parseHumanFileSize(szTxt)
				}
			})
			if count > 0 {
				data.Seeding = count
				data.SeedingSize = total
			}
		}
	}
}

func parseBitpt(data *SiteUserData, pages *ParsedSitePages, htmlText, seedingHTML string) {
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlText)); err == nil {
		kv := make(map[string]string)
		doc.Find("table.frmtable tr").Each(func(_ int, tr *goquery.Selection) {
			tds := tr.Find("td")
			if tds.Length() == 2 {
				kv[strings.TrimSpace(tds.Eq(0).Text())] = strings.TrimSpace(tds.Eq(1).Text())
			}
		})
		if uid := kv["UID"]; uid != "" {
			data.UserID = uid
			pages.SeedingPath = "browse.php?t=myseed&st=2&d=desc"
		}
		if name := strings.TrimSpace(strings.Split(kv["用户名"], "\u00a0")[0]); name != "" {
			data.Username = &name
		}
		if lvl := kv["用户级别"]; lvl != "" {
			data.UserLevel = &lvl
		}
		if join := kv["注册时间"]; join != "" {
			data.JoinAt = &join
		}
		data.Upload = parseHumanFileSize(kv["上传流量"])
		data.Download = parseHumanFileSize(kv["下载流量"])
		data.Ratio = parseFloatComma(kv["共享率"])
		if m := reBitptBonus.FindStringSubmatch(kv["星辰"]); len(m) == 2 {
			data.Bonus = parseFloatComma(m[1])
		}
		if m := reBitptSeedSummary.FindStringSubmatch(htmlText); len(m) == 3 {
			data.Seeding = userDataInt64(m[1])
			data.SeedingSize = parseHumanFileSize(m[2])
		}
	}
	if seedingHTML != "" {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(seedingHTML)); err == nil {
			var count, total int64
			doc.Find("table.torrenttable tr.btr").Each(func(_ int, tr *goquery.Selection) {
				if szTxt := strings.TrimSpace(tr.Find("td.r").First().Text()); szTxt != "" {
					count++
					total += parseHumanFileSize(szTxt)
				}
			})
			if count > 0 {
				data.Seeding = count
				data.SeedingSize = total
			}
		}
	}
}

func parseChineseTraffic(data *SiteUserData, htmlText string) {
	if m := reUploadCN.FindStringSubmatch(htmlText); len(m) == 2 {
		if v := parseHumanFileSize(m[1]); v > 0 {
			data.Upload = v
		}
	}
	if m := reDownloadCN.FindStringSubmatch(htmlText); len(m) == 2 {
		if v := parseHumanFileSize(m[1]); v > 0 {
			data.Download = v
		}
	}
	if m := reRatioCN.FindStringSubmatch(htmlText); len(m) == 2 {
		if v := parseFloatComma(m[1]); v > 0 {
			data.Ratio = v
		}
	}
}

func fetchPaginatedSeedingHTML(
	ctx context.Context,
	client *HTTPClient,
	base *url.URL,
	headers http.Header,
	seedingPath string,
	checkNexusAuth bool,
) string {
	target := resolveRelativeURL(base, seedingPath)
	if target == "" || client == nil {
		return ""
	}
	firstBody, err := client.get(ctx, target, headers.Clone())
	if err != nil || (checkNexusAuth && nexusPHPLooksUnauthenticated(firstBody)) {
		return ""
	}
	firstHTML := string(firstBody)
	lowerPath := strings.ToLower(seedingPath)
	if !strings.Contains(lowerPath, "getusertorrentlistajax.php") &&
		!strings.Contains(lowerPath, "viewusertorrents.php") {
		return firstHTML
	}

	scriptName := "getusertorrentlistajax.php"
	if strings.Contains(lowerPath, "viewusertorrents.php") {
		scriptName = "viewusertorrents.php"
	}
	maxPage := detectMaxSeedingPage(firstHTML, scriptName)
	if maxPage <= 0 {
		return firstHTML
	}
	if maxPage > maxPaginatedSeedingPages {
		maxPage = maxPaginatedSeedingPages
	}

	pageBodies := make([]string, maxPage+1)
	pageBodies[0] = firstHTML

	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for page := 1; page <= maxPage; page++ {
		if ctx.Err() != nil {
			break
		}
		pageURL := buildSeedingPageURL(target, page)
		if pageURL == "" {
			continue
		}
		wg.Add(1)
		go func(p int, u string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			body, ferr := client.get(ctx, u, headers.Clone())
			if ferr != nil || (checkNexusAuth && nexusPHPLooksUnauthenticated(body)) {
				return
			}
			pageBodies[p] = string(body)
		}(page, pageURL)
	}
	wg.Wait()

	// 若最后一页仍暴露了更大的页码（滑动分页窗口场景），顺序补抓至上限。
	for nextMax := detectMaxSeedingPage(pageBodies[len(pageBodies)-1], scriptName); nextMax >= len(pageBodies) && len(pageBodies) <= maxPaginatedSeedingPages; nextMax = detectMaxSeedingPage(pageBodies[len(pageBodies)-1], scriptName) {
		if ctx.Err() != nil {
			break
		}
		nextPage := len(pageBodies)
		pageURL := buildSeedingPageURL(target, nextPage)
		if pageURL == "" {
			break
		}
		body, ferr := client.get(ctx, pageURL, headers.Clone())
		if ferr != nil || (checkNexusAuth && nexusPHPLooksUnauthenticated(body)) {
			break
		}
		pageBodies = append(pageBodies, string(body))
	}

	var b strings.Builder
	for _, part := range pageBodies {
		if strings.TrimSpace(part) == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(part)
	}
	return b.String()
}

func detectMaxSeedingPage(htmlText, scriptName string) int {
	if strings.TrimSpace(htmlText) == "" {
		return 0
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlText))
	if err != nil {
		return 0
	}
	maxPage := 0
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		href, ok := a.Attr("href")
		if !ok {
			return
		}
		if scriptName != "" && !strings.Contains(strings.ToLower(href), scriptName) && !strings.HasPrefix(strings.TrimSpace(href), "?") {
			return
		}
		if m := reSeedingPageParam.FindStringSubmatch(href); len(m) == 2 {
			if p, convErr := strconv.Atoi(m[1]); convErr == nil && p > maxPage {
				maxPage = p
			}
		}
	})
	return maxPage
}

func buildSeedingPageURL(baseTarget string, page int) string {
	parsed, err := url.Parse(baseTarget)
	if err != nil {
		return ""
	}
	q := parsed.Query()
	q.Set("page", strconv.Itoa(page))
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func parseGenericSeedingTable(data *SiteUserData, htmlText string, defaultSizeIdx, defaultSeedersIdx int) {
	var summaryCount, summarySize int64
	if m := reNexusSeedSummary.FindStringSubmatch(htmlText); len(m) == 3 {
		summaryCount = userDataInt64(m[1])
		summarySize = parseHumanFileSize(m[2])
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlText))
	if err != nil {
		if summaryCount > 0 {
			data.Seeding = max(data.Seeding, summaryCount)
		}
		if summarySize > 0 {
			data.SeedingSize = max(data.SeedingSize, summarySize)
		}
		return
	}

	var count, total int64
	tables := doc.Find("table")
	if tables.Length() == 0 {
		parseSeedingRowsSelection(data, doc.Find("tr"), defaultSizeIdx, defaultSeedersIdx, &count, &total)
	} else {
		tables.Each(func(_ int, table *goquery.Selection) {
			rows := directTableRows(table)
			if rows.Length() == 0 {
				return
			}
			parseSeedingRowsSelection(data, rows, defaultSizeIdx, defaultSeedersIdx, &count, &total)
		})
	}

	if count > 0 {
		data.Seeding = count
		data.SeedingSize = total
	}
	if summaryCount > data.Seeding {
		data.Seeding = summaryCount
	}
	if summarySize > 0 && (data.SeedingSize == 0 || (summaryCount > count && summarySize > data.SeedingSize)) {
		data.SeedingSize = summarySize
	}
}

func directTableRows(table *goquery.Selection) *goquery.Selection {
	direct := table.ChildrenFiltered("tr")
	sectioned := table.ChildrenFiltered("thead, tbody").ChildrenFiltered("tr")
	if direct.Length() == 0 {
		return sectioned
	}
	if sectioned.Length() == 0 {
		return direct
	}
	return direct.AddSelection(sectioned)
}

func parseSeedingRowsSelection(
	data *SiteUserData,
	rows *goquery.Selection,
	defaultSizeIdx, defaultSeedersIdx int,
	count, total *int64,
) {
	sizeIdx, seedersIdx := defaultSizeIdx, defaultSeedersIdx
	headerDetected := false
	rows.Each(func(i int, tr *goquery.Selection) {
		headerCells := tr.ChildrenFiltered("th, td.colhead")
		if headerCells.Length() > 0 {
			allCells := tr.ChildrenFiltered("th, td")
			if sIdx, sdIdx, ok := detectSeedingHeaderColumns(allCells, defaultSizeIdx, defaultSeedersIdx); ok {
				sizeIdx, seedersIdx = sIdx, sdIdx
				headerDetected = true
			}
			return
		}
		tds := tr.ChildrenFiltered("td")
		if tds.Length() == 0 {
			return
		}
		if i == 0 && !headerDetected {
			if sIdx, sdIdx, ok := detectSeedingHeaderColumns(tds, defaultSizeIdx, defaultSeedersIdx); ok {
				sizeIdx, seedersIdx = sIdx, sdIdx
				headerDetected = true
				return
			}
			// 兼容无 th/td.colhead 标记的首行表头。
			return
		}
		if tds.Length() <= sizeIdx || tds.Length() <= seedersIdx {
			return
		}
		sz := parseHumanFileSize(tds.Eq(sizeIdx).Text())
		if sz <= 0 {
			return
		}
		seeders := userDataInt64(tds.Eq(seedersIdx).Text())
		*count++
		*total += sz
		data.SeedingInfo = append(data.SeedingInfo, []int64{seeders, sz})
	})
}

func detectSeedingHeaderColumns(cells *goquery.Selection, defaultSizeIdx, defaultSeedersIdx int) (int, int, bool) {
	foundSize := -1
	foundSeeders := -1
	cells.Each(func(idx int, cell *goquery.Selection) {
		txt := strings.ToLower(strings.TrimSpace(cell.Text()))
		hasSizeImg := false
		hasSeedersImg := false
		cell.Find("img").Each(func(_ int, img *goquery.Selection) {
			cls := strings.ToLower(img.AttrOr("class", ""))
			alt := strings.ToLower(img.AttrOr("alt", ""))
			title := strings.ToLower(img.AttrOr("title", ""))
			src := strings.ToLower(img.AttrOr("src", ""))
			if cls == "size" || strings.Contains(cls, "c_size") || alt == "size" ||
				strings.Contains(title, "大小") || strings.Contains(title, "体积") || title == "size" {
				hasSizeImg = true
			}
			if cls == "seeders" || strings.Contains(cls, "seeder") || strings.Contains(alt, "seeder") ||
				strings.Contains(title, "种子") || strings.Contains(title, "做种") || strings.Contains(title, "顺种") ||
				strings.Contains(title, "seeder") || strings.Contains(src, "seeders") {
				hasSeedersImg = true
			}
		})
		if foundSize < 0 && (hasSizeImg || txt == "大小" || txt == "尺寸" || txt == "体积" || txt == "容量" || txt == "size") {
			foundSize = idx
		}
		if foundSeeders < 0 && (hasSeedersImg || txt == "种子" || txt == "种子数" || txt == "做种" ||
			txt == "做种数" || txt == "在做种" || txt == "做种者" || txt == "顺种" || txt == "保种" || txt == "seeders" || txt == "seeding") {
			foundSeeders = idx
		}
	})
	if foundSize < 0 && foundSeeders < 0 {
		return defaultSizeIdx, defaultSeedersIdx, false
	}
	sizeIdx := defaultSizeIdx
	seedersIdx := defaultSeedersIdx
	if foundSize >= 0 {
		sizeIdx = foundSize
		if foundSeeders < 0 && defaultSeedersIdx == defaultSizeIdx+1 {
			seedersIdx = foundSize + 1
		}
	}
	if foundSeeders >= 0 {
		seedersIdx = foundSeeders
	}
	return sizeIdx, seedersIdx, true
}

func parseFloatComma(raw string) float64 {
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	v, err := strconv.ParseFloat(cleaned, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func parseAnySize(raw any) int64 {
	switch v := raw.(type) {
	case int64:
		return max(v, 0)
	case float64:
		if v > 0 {
			return int64(v)
		}
		return 0
	case string:
		return parseHumanFileSize(v)
	default:
		return parseHumanFileSize(fmt.Sprint(raw))
	}
}

func parseHumanFileSize(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if m := reSizeValue.FindStringSubmatch(s); len(m) == 3 {
		num := parseFloatComma(m[1])
		unit := strings.ToUpper(strings.TrimSpace(m[2]))
		switch unit {
		case "B":
			return int64(math.Round(num))
		case "KB", "KIB":
			return int64(math.Round(num * 1024))
		case "MB", "MIB":
			return int64(math.Round(num * 1024 * 1024))
		case "GB", "GIB":
			return int64(math.Round(num * 1024 * 1024 * 1024))
		case "TB", "TIB":
			return int64(math.Round(num * 1024 * 1024 * 1024 * 1024))
		case "PB", "PIB":
			return int64(math.Round(num * 1024 * 1024 * 1024 * 1024 * 1024))
		}
	}
	return userDataInt64(s)
}
