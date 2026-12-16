package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
)

type routeAuthTier string

const (
	tierPublic           routeAuthTier = "public"
	tierFrontendOrBearer routeAuthTier = "frontend_or_bearer"
	tierResource         routeAuthTier = "resource"
	tierLoggingSuperuser routeAuthTier = "logging_superuser"
	tierAPIToken         routeAuthTier = "api_token"
	tierSeerrAPIToken    routeAuthTier = "seerr_api_token"
	tierServarrAPIKey    routeAuthTier = "servarr_api_key"
	tierVerifyToken      routeAuthTier = "verify_token"
	tierActiveUser       routeAuthTier = "active_user"
	tierManageUser       routeAuthTier = "manage_user"
	tierSuperuser        routeAuthTier = "superuser"
)

// expectedRouteAuthTiers 声明路由表上每个标准 HTTP 路由（不含自动镜像的 /api/v2/*）的权限档位。
// 新增或修改任何接口权限时必须同步更新此表，否则 TestAllRoutesAuthTierMatrix 会立即失败，
// 防止接口误暴露、管理用户越权或权限档位静默降级。
var expectedRouteAuthTiers = map[string]routeAuthTier{
	"DELETE /api/v1/download/{hashString}":                          tierVerifyToken,
	"DELETE /api/v1/history/download":                               tierManageUser,
	"DELETE /api/v1/history/download/":                              tierManageUser,
	"DELETE /api/v1/history/transfer":                               tierManageUser,
	"DELETE /api/v1/history/transfer/":                              tierManageUser,
	"DELETE /api/v1/llm/provider-auth/{provider_id}":                tierSuperuser,
	"DELETE /api/v1/message/agent/sessions/{session_id}":            tierVerifyToken,
	"DELETE /api/v1/message/notification":                           tierSuperuser,
	"DELETE /api/v1/message/notification/":                          tierSuperuser,
	"DELETE /api/v1/plugin/AutomaticSubscriptionAssistant/*":        tierSuperuser,
	"DELETE /api/v1/plugin/SiteStatistic/*":                         tierSuperuser,
	"DELETE /api/v1/plugin/api/{plugin_id}/*":                       tierSuperuser,
	"DELETE /api/v1/plugin/data/{plugin_id}":                        tierSuperuser,
	"DELETE /api/v1/plugin/folders/{folder_name}":                   tierSuperuser,
	"DELETE /api/v1/plugin/{plugin_id}":                             tierSuperuser,
	"DELETE /api/v1/site/{siteid}":                                  tierSuperuser,
	"DELETE /api/v1/subscribe/follow":                               tierManageUser,
	"DELETE /api/v1/subscribe/follow/":                              tierManageUser,
	"DELETE /api/v1/subscribe/history/{history_id}":                 tierActiveUser,
	"DELETE /api/v1/subscribe/media/{mediaid}":                      tierActiveUser,
	"DELETE /api/v1/subscribe/share/{share_id}":                     tierManageUser,
	"DELETE /api/v1/subscribe/{subid}":                              tierActiveUser,
	"DELETE /api/v1/tmdb/cache":                                     tierSuperuser,
	"DELETE /api/v1/tmdb/cache/":                                    tierSuperuser,
	"DELETE /api/v1/tmdb/cache/*":                                   tierSuperuser,
	"DELETE /api/v1/torrent/cache":                                  tierSuperuser,
	"DELETE /api/v1/torrent/cache/":                                 tierSuperuser,
	"DELETE /api/v1/torrent/cache/{domain}/{torrent_hash}":          tierSuperuser,
	"DELETE /api/v1/transfer/queue":                                 tierManageUser,
	"DELETE /api/v1/user/id/{user_id}":                              tierSuperuser,
	"DELETE /api/v1/user/name/{user_name}":                          tierSuperuser,
	"DELETE /api/v1/workflow/share/{share_id}":                      tierManageUser,
	"DELETE /api/v1/workflow/{workflow_id}":                         tierManageUser,
	"DELETE /api/v3/movie/{mid}":                                    tierServarrAPIKey,
	"DELETE /api/v3/series/{tid}":                                   tierServarrAPIKey,
	"DELETE /debug/pprof/":                                          tierSuperuser,
	"DELETE /debug/pprof/allocs":                                    tierSuperuser,
	"DELETE /debug/pprof/cmdline":                                   tierSuperuser,
	"DELETE /debug/pprof/goroutine":                                 tierSuperuser,
	"DELETE /debug/pprof/heap":                                      tierSuperuser,
	"DELETE /debug/pprof/mutex":                                     tierSuperuser,
	"DELETE /debug/pprof/profile":                                   tierSuperuser,
	"DELETE /debug/pprof/symbol":                                    tierSuperuser,
	"DELETE /debug/pprof/threadcreate":                              tierSuperuser,
	"DELETE /debug/pprof/trace":                                     tierSuperuser,
	"DELETE /metrics":                                               tierPublic,
	"GET /api/v1/anilist/credits/{anilist_id}":                      tierVerifyToken,
	"GET /api/v1/anilist/discover":                                  tierVerifyToken,
	"GET /api/v1/anilist/person/credits/{person_id}":                tierVerifyToken,
	"GET /api/v1/anilist/person/{person_id}":                        tierVerifyToken,
	"GET /api/v1/anilist/popular-this-season":                       tierVerifyToken,
	"GET /api/v1/anilist/recommend/{anilist_id}":                    tierVerifyToken,
	"GET /api/v1/anilist/trending":                                  tierVerifyToken,
	"GET /api/v1/anilist/{anilist_id}":                              tierVerifyToken,
	"GET /api/v1/auth/providers":                                    tierPublic,
	"GET /api/v1/auth/sso/remoteEntry.js":                           tierPublic,
	"GET /api/v1/auth/sso/{provider_id}/authorize":                  tierPublic,
	"GET /api/v1/auth/sso/{provider_id}/callback":                   tierPublic,
	"GET /api/v1/bangumi/credits/{bangumiid}":                       tierVerifyToken,
	"GET /api/v1/bangumi/person/credits/{person_id}":                tierVerifyToken,
	"GET /api/v1/bangumi/person/{person_id}":                        tierVerifyToken,
	"GET /api/v1/bangumi/recommend/{bangumiid}":                     tierVerifyToken,
	"GET /api/v1/bangumi/{bangumiid}":                               tierVerifyToken,
	"GET /api/v1/command":                                           tierVerifyToken,
	"GET /api/v1/command/":                                          tierVerifyToken,
	"GET /api/v1/command/list":                                      tierVerifyToken,
	"GET /api/v1/dashboard/cpu":                                     tierSuperuser,
	"GET /api/v1/dashboard/cpu2":                                    tierAPIToken,
	"GET /api/v1/dashboard/downloader":                              tierSuperuser,
	"GET /api/v1/dashboard/downloader2":                             tierAPIToken,
	"GET /api/v1/dashboard/events":                                  tierSuperuser,
	"GET /api/v1/dashboard/memory":                                  tierSuperuser,
	"GET /api/v1/dashboard/memory2":                                 tierAPIToken,
	"GET /api/v1/dashboard/metrics/history":                         tierSuperuser,
	"GET /api/v1/dashboard/network":                                 tierSuperuser,
	"GET /api/v1/dashboard/network2":                                tierAPIToken,
	"GET /api/v1/dashboard/processes":                               tierSuperuser,
	"GET /api/v1/dashboard/schedule":                                tierSuperuser,
	"GET /api/v1/dashboard/schedule/{job_id}/progress":              tierSuperuser,
	"GET /api/v1/dashboard/schedule2":                               tierAPIToken,
	"GET /api/v1/dashboard/schedule2/{job_id}/progress":             tierAPIToken,
	"GET /api/v1/dashboard/statistic":                               tierSuperuser,
	"GET /api/v1/dashboard/statistic2":                              tierAPIToken,
	"GET /api/v1/dashboard/storage":                                 tierSuperuser,
	"GET /api/v1/dashboard/storage2":                                tierAPIToken,
	"GET /api/v1/dashboard/today":                                   tierActiveUser,
	"GET /api/v1/dashboard/system":                                  tierSuperuser,
	"GET /api/v1/dashboard/transfer":                                tierSuperuser,
	"GET /api/v1/discover/bangumi":                                  tierVerifyToken,
	"GET /api/v1/discover/douban_movies":                            tierVerifyToken,
	"GET /api/v1/discover/douban_tvs":                               tierVerifyToken,
	"GET /api/v1/discover/source":                                   tierVerifyToken,
	"GET /api/v1/discover/tmdb_movies":                              tierVerifyToken,
	"GET /api/v1/discover/tmdb_tvs":                                 tierVerifyToken,
	"GET /api/v1/douban/credits/{doubanid}/{type_name}":             tierVerifyToken,
	"GET /api/v1/douban/person/credits/{person_id}":                 tierVerifyToken,
	"GET /api/v1/douban/person/{person_id}":                         tierVerifyToken,
	"GET /api/v1/douban/recommend/{doubanid}/{type_name}":           tierVerifyToken,
	"GET /api/v1/douban/{doubanid}":                                 tierVerifyToken,
	"GET /api/v1/download":                                          tierVerifyToken,
	"GET /api/v1/download/":                                         tierVerifyToken,
	"GET /api/v1/download/clients":                                  tierVerifyToken,
	"GET /api/v1/download/paths":                                    tierVerifyToken,
	"GET /api/v1/download/start/{hashString}":                       tierVerifyToken,
	"GET /api/v1/download/stop/{hashString}":                        tierVerifyToken,
	"GET /api/v1/history/download":                                  tierVerifyToken,
	"GET /api/v1/history/download/":                                 tierVerifyToken,
	"GET /api/v1/history/empty/transfer":                            tierSuperuser,
	"GET /api/v1/history/transfer":                                  tierVerifyToken,
	"GET /api/v1/history/transfer/":                                 tierVerifyToken,
	"GET /api/v1/library/items":                                     tierActiveUser,
	"GET /api/v1/library/items/{media_key}":                         tierActiveUser,
	"GET /api/v1/llm/models":                                        tierVerifyToken,
	"GET /api/v1/llm/provider-auth/callback/{provider_id}":          tierSuperuser,
	"GET /api/v1/llm/provider-auth/{session_id}":                    tierSuperuser,
	"GET /api/v1/llm/providers":                                     tierVerifyToken,
	"GET /api/v1/login/wallpaper":                                   tierPublic,
	"GET /api/v1/login/wallpapers":                                  tierPublic,
	"GET /api/v1/mcp/tools":                                         tierSuperuser,
	"GET /api/v1/mcp/tools/{tool_name}":                             tierSuperuser,
	"GET /api/v1/mcp/tools/{tool_name}/schema":                      tierSuperuser,
	"GET /api/v1/media/category":                                    tierVerifyToken,
	"GET /api/v1/media/category/config":                             tierActiveUser,
	"GET /api/v1/media/group/seasons/{episode_group}":               tierVerifyToken,
	"GET /api/v1/media/groups/{tmdbid}":                             tierVerifyToken,
	"GET /api/v1/media/recognize":                                   tierVerifyToken,
	"GET /api/v1/media/recognize2":                                  tierAPIToken,
	"GET /api/v1/media/recognize_file":                              tierVerifyToken,
	"GET /api/v1/media/recognize_file2":                             tierAPIToken,
	"GET /api/v1/media/search":                                      tierVerifyToken,
	"GET /api/v1/media/seasons":                                     tierVerifyToken,
	"GET /api/v1/media/{mediaid}":                                   tierVerifyToken,
	"GET /api/v1/mediaserver/clients":                               tierVerifyToken,
	"GET /api/v1/mediaserver/exists":                                tierVerifyToken,
	"GET /api/v1/mediaserver/latest":                                tierVerifyToken,
	"GET /api/v1/mediaserver/library":                               tierVerifyToken,
	"GET /api/v1/mediaserver/play/*":                                tierVerifyToken,
	"GET /api/v1/mediaserver/playing":                               tierVerifyToken,
	"GET /api/v1/message":                                           tierAPIToken,
	"GET /api/v1/message/":                                          tierAPIToken,
	"GET /api/v1/message/agent/commands":                            tierVerifyToken,
	"GET /api/v1/message/agent/file/{file_id}":                      tierVerifyToken,
	"GET /api/v1/message/agent/mcp/servers":                         tierVerifyToken,
	"GET /api/v1/message/agent/sessions":                            tierVerifyToken,
	"GET /api/v1/message/agent/sessions/{session_id}":               tierVerifyToken,
	"GET /api/v1/message/notification":                              tierVerifyToken,
	"GET /api/v1/message/notification/":                             tierVerifyToken,
	"GET /api/v1/message/web":                                       tierVerifyToken,
	"GET /api/v1/mfa/passkey/list":                                  tierActiveUser,
	"GET /api/v1/mfa/status/{username}":                             tierPublic,
	"GET /api/v1/monitor/runtime":                                   tierSuperuser,
	"GET /api/v1/notification/wechatclawbot/status":                 tierSuperuser,
	"GET /api/v1/notification/wechatclawbot/test":                   tierSuperuser,
	"GET /api/v1/openai/v1/models":                                  tierSuperuser,
	"GET /api/v1/plugin":                                            tierSuperuser,
	"GET /api/v1/plugin/":                                           tierSuperuser,
	"GET /api/v1/plugin/AutomaticSubscriptionAssistant/*":           tierSuperuser,
	"GET /api/v1/plugin/SiteStatistic/*":                            tierSuperuser,
	"GET /api/v1/plugin/api/{plugin_id}/*":                          tierSuperuser,
	"GET /api/v1/plugin/dashboard/meta":                             tierSuperuser,
	"GET /api/v1/plugin/dashboard/{plugin_id}":                      tierSuperuser,
	"GET /api/v1/plugin/dashboard/{plugin_id}/{key}":                tierSuperuser,
	"GET /api/v1/plugin/data/{plugin_id}":                           tierSuperuser,
	"GET /api/v1/plugin/file/{plugin_id}":                           tierVerifyToken,
	"GET /api/v1/plugin/file/{plugin_id}/*":                         tierResource,
	"GET /api/v1/plugin/folders":                                    tierSuperuser,
	"GET /api/v1/plugin/form/{plugin_id}":                           tierSuperuser,
	"GET /api/v1/plugin/history/{plugin_id}":                        tierSuperuser,
	"GET /api/v1/plugin/install/{plugin_id}":                        tierSuperuser,
	"GET /api/v1/plugin/installed":                                  tierSuperuser,
	"GET /api/v1/plugin/page/{plugin_id}":                           tierSuperuser,
	"GET /api/v1/plugin/rating":                                     tierSuperuser,
	"GET /api/v1/plugin/rating/{plugin_id}":                         tierSuperuser,
	"GET /api/v1/plugin/releases/{plugin_id}":                       tierSuperuser,
	"GET /api/v1/plugin/reload/{plugin_id}":                         tierSuperuser,
	"GET /api/v1/plugin/remotes":                                    tierFrontendOrBearer,
	"GET /api/v1/plugin/reset/{plugin_id}":                          tierSuperuser,
	"GET /api/v1/plugin/sidebar_nav":                                tierVerifyToken,
	"GET /api/v1/plugin/statistic":                                  tierVerifyToken,
	"GET /api/v1/plugin/{plugin_id}":                                tierSuperuser,
	"GET /api/v1/plugin/{plugin_id}/logs":                           tierSuperuser,
	"GET /api/v1/recommend/bangumi_calendar":                        tierVerifyToken,
	"GET /api/v1/recommend/douban_movie_hot":                        tierVerifyToken,
	"GET /api/v1/recommend/douban_movie_top250":                     tierVerifyToken,
	"GET /api/v1/recommend/douban_movies":                           tierVerifyToken,
	"GET /api/v1/recommend/douban_showing":                          tierVerifyToken,
	"GET /api/v1/recommend/douban_tv_animation":                     tierVerifyToken,
	"GET /api/v1/recommend/douban_tv_hot":                           tierVerifyToken,
	"GET /api/v1/recommend/douban_tv_weekly_chinese":                tierVerifyToken,
	"GET /api/v1/recommend/douban_tv_weekly_global":                 tierVerifyToken,
	"GET /api/v1/recommend/douban_tvs":                              tierVerifyToken,
	"GET /api/v1/recommend/source":                                  tierVerifyToken,
	"GET /api/v1/recommend/tmdb_movies":                             tierVerifyToken,
	"GET /api/v1/recommend/tmdb_trending":                           tierVerifyToken,
	"GET /api/v1/recommend/tmdb_tvs":                                tierVerifyToken,
	"GET /api/v1/resource/download/{siteid}/{resourceid}":           tierResource,
	"GET /api/v1/resource/files/{siteid}/{resourceid}":              tierActiveUser,
	"GET /api/v1/search/last":                                       tierVerifyToken,
	"GET /api/v1/search/last/context":                               tierVerifyToken,
	"GET /api/v1/search/media/{mediaid}":                            tierVerifyToken,
	"GET /api/v1/search/media/{mediaid}/stream":                     tierResource,
	"GET /api/v1/search/subtitle/media/{mediaid}":                   tierVerifyToken,
	"GET /api/v1/search/subtitle/media/{mediaid}/stream":            tierResource,
	"GET /api/v1/search/subtitle/title":                             tierVerifyToken,
	"GET /api/v1/search/subtitle/title/stream":                      tierResource,
	"GET /api/v1/search/title":                                      tierVerifyToken,
	"GET /api/v1/search/title/stream":                               tierResource,
	"GET /api/v1/site":                                              tierManageUser,
	"GET /api/v1/site/":                                             tierManageUser,
	"GET /api/v1/site/auth":                                         tierVerifyToken,
	"GET /api/v1/site/category/{site_id}":                           tierVerifyToken,
	"GET /api/v1/site/cookie/{site_id}":                             tierSuperuser,
	"GET /api/v1/site/cookiecloud":                                  tierSuperuser,
	"GET /api/v1/site/domain/{site_url}":                            tierVerifyToken,
	"GET /api/v1/site/icon/{site_id}":                               tierVerifyToken,
	"GET /api/v1/site/mapping":                                      tierSuperuser,
	"GET /api/v1/site/reset":                                        tierSuperuser,
	"GET /api/v1/site/resource/{site_id}":                           tierManageUser,
	"GET /api/v1/site/rss":                                          tierVerifyToken,
	"GET /api/v1/site/statistic":                                    tierVerifyToken,
	"GET /api/v1/site/statistic/{site_url}":                         tierVerifyToken,
	"GET /api/v1/site/supporting":                                   tierSuperuser,
	"GET /api/v1/site/test/{site_id}":                               tierVerifyToken,
	"GET /api/v1/site/userdata/latest":                              tierManageUser,
	"GET /api/v1/site/userdata/{site_id}":                           tierManageUser,
	"GET /api/v1/site/{siteid}":                                     tierManageUser,
	"GET /api/v1/site/{siteid}/checks":                              tierActiveUser,
	"GET /api/v1/storage/auth_url/{name}":                           tierVerifyToken,
	"GET /api/v1/storage/check/{name}":                              tierVerifyToken,
	"GET /api/v1/storage/qrcode/{name}":                             tierVerifyToken,
	"GET /api/v1/storage/rclone/remotes":                            tierSuperuser,
	"GET /api/v1/storage/reset/{name}":                              tierSuperuser,
	"GET /api/v1/storage/transtype/{name}":                          tierSuperuser,
	"GET /api/v1/storage/usage/{name}":                              tierSuperuser,
	"GET /api/v1/subscribe":                                         tierActiveUser,
	"GET /api/v1/subscribe/":                                        tierActiveUser,
	"GET /api/v1/subscribe/calendar":                                tierActiveUser,
	"GET /api/v1/subscribe/check":                                   tierActiveUser,
	"GET /api/v1/subscribe/files/{subscribe_id}":                    tierActiveUser,
	"GET /api/v1/subscribe/follow":                                  tierManageUser,
	"GET /api/v1/subscribe/follow/":                                 tierManageUser,
	"GET /api/v1/subscribe/history/{mtype}":                         tierActiveUser,
	"GET /api/v1/subscribe/list":                                    tierAPIToken,
	"GET /api/v1/subscribe/media/{mediaid}":                         tierActiveUser,
	"GET /api/v1/subscribe/popular":                                 tierVerifyToken,
	"GET /api/v1/subscribe/refresh":                                 tierActiveUser,
	"GET /api/v1/subscribe/reset/{subid}":                           tierActiveUser,
	"GET /api/v1/subscribe/search":                                  tierActiveUser,
	"GET /api/v1/subscribe/search/{subscribe_id}":                   tierActiveUser,
	"GET /api/v1/subscribe/share/statistics":                        tierVerifyToken,
	"GET /api/v1/subscribe/shares":                                  tierVerifyToken,
	"GET /api/v1/subscribe/shares/":                                 tierVerifyToken,
	"GET /api/v1/subscribe/user/{username}":                         tierActiveUser,
	"GET /api/v1/subscribe/{subscribe_id}":                          tierActiveUser,
	"GET /api/v1/system/backup":                                     tierSuperuser,
	"GET /api/v1/system/cache/image":                                tierResource,
	"GET /api/v1/system/doctor":                                     tierSuperuser,
	"GET /api/v1/system/env":                                        tierSuperuser,
	"GET /api/v1/system/global":                                     tierFrontendOrBearer,
	"GET /api/v1/system/global/user":                                tierActiveUser,
	"GET /api/v1/system/img":                                        tierResource,
	"GET /api/v1/system/img/*":                                      tierResource,
	"GET /api/v1/system/logging":                                    tierLoggingSuperuser,
	"GET /api/v1/system/logging/download/{name}":                    tierLoggingSuperuser,
	"GET /api/v1/system/message":                                    tierResource,
	"GET /api/v1/system/modulelist":                                 tierVerifyToken,
	"GET /api/v1/system/moduletest/{moduleid}":                      tierVerifyToken,
	"GET /api/v1/system/nettest":                                    tierVerifyToken,
	"GET /api/v1/system/nettest/targets":                            tierVerifyToken,
	"GET /api/v1/system/ping":                                       tierActiveUser,
	"GET /api/v1/system/progress/{process_type}":                    tierResource,
	"GET /api/v1/system/restart":                                    tierSuperuser,
	"GET /api/v1/system/ruletest":                                   tierVerifyToken,
	"GET /api/v1/system/runscheduler":                               tierSuperuser,
	"GET /api/v1/system/runscheduler2":                              tierAPIToken,
	"GET /api/v1/system/setting/public/PLUGIN_MARKET":               tierActiveUser,
	"GET /api/v1/system/setting/public/{key}":                       tierActiveUser,
	"GET /api/v1/system/setting/{key}":                              tierSuperuser,
	"GET /api/v1/system/usage/statistic":                            tierActiveUser,
	"GET /api/v1/system/ui":                                         tierPublic,
	"GET /api/v1/system/versions":                                   tierVerifyToken,
	"GET /api/v1/tmdb/cache":                                        tierSuperuser,
	"GET /api/v1/tmdb/cache/":                                       tierSuperuser,
	"GET /api/v1/tmdb/collection/{collection_id}":                   tierVerifyToken,
	"GET /api/v1/tmdb/credits/{tmdbid}/{type_name}":                 tierVerifyToken,
	"GET /api/v1/tmdb/person/credits/{person_id}":                   tierVerifyToken,
	"GET /api/v1/tmdb/person/{person_id}":                           tierVerifyToken,
	"GET /api/v1/tmdb/recommend/{tmdbid}/{type_name}":               tierVerifyToken,
	"GET /api/v1/tmdb/seasons/{tmdbid}":                             tierVerifyToken,
	"GET /api/v1/tmdb/similar/{tmdbid}/{type_name}":                 tierVerifyToken,
	"GET /api/v1/tmdb/{tmdbid}/{season}":                            tierVerifyToken,
	"GET /api/v1/torrent/cache":                                     tierSuperuser,
	"GET /api/v1/torrent/cache/":                                    tierSuperuser,
	"GET /api/v1/transfer/name":                                     tierVerifyToken,
	"GET /api/v1/transfer/now":                                      tierAPIToken,
	"GET /api/v1/transfer/queue":                                    tierVerifyToken,
	"GET /api/v1/user":                                              tierSuperuser,
	"GET /api/v1/user/":                                             tierSuperuser,
	"GET /api/v1/user/config/{key}":                                 tierActiveUser,
	"GET /api/v1/user/current":                                      tierActiveUser,
	"GET /api/v1/workflow/{workflow_id}/runs":                       tierManageUser,
	"GET /api/v1/user/{username}":                                   tierActiveUser,
	"GET /api/v1/webhook":                                           tierAPIToken,
	"GET /api/v1/webhook/":                                          tierAPIToken,
	"GET /api/v1/workflow":                                          tierManageUser,
	"GET /api/v1/workflow/":                                         tierManageUser,
	"GET /api/v1/workflow/actions":                                  tierManageUser,
	"GET /api/v1/workflow/event_types":                              tierManageUser,
	"GET /api/v1/workflow/plugin/actions":                           tierManageUser,
	"GET /api/v1/workflow/shares":                                   tierManageUser,
	"GET /api/v1/workflow/{workflow_id}":                            tierManageUser,
	"GET /api/v3/languageprofile":                                   tierServarrAPIKey,
	"GET /api/v3/movie":                                             tierServarrAPIKey,
	"GET /api/v3/movie/lookup":                                      tierServarrAPIKey,
	"GET /api/v3/movie/{mid}":                                       tierServarrAPIKey,
	"GET /api/v3/qualityProfile":                                    tierServarrAPIKey,
	"GET /api/v3/qualityprofile":                                    tierServarrAPIKey,
	"GET /api/v3/rootfolder":                                        tierServarrAPIKey,
	"GET /api/v3/series":                                            tierServarrAPIKey,
	"GET /api/v3/series/lookup":                                     tierServarrAPIKey,
	"GET /api/v3/series/{tid}":                                      tierServarrAPIKey,
	"GET /api/v3/system/status":                                     tierServarrAPIKey,
	"GET /api/v3/tag":                                               tierServarrAPIKey,
	"GET /cookiecloud/":                                             tierPublic,
	"GET /cookiecloud/get/{uuid}":                                   tierPublic,
	"GET /debug/pprof/":                                             tierSuperuser,
	"GET /debug/pprof/allocs":                                       tierSuperuser,
	"GET /debug/pprof/cmdline":                                      tierSuperuser,
	"GET /debug/pprof/goroutine":                                    tierSuperuser,
	"GET /debug/pprof/heap":                                         tierSuperuser,
	"GET /debug/pprof/mutex":                                        tierSuperuser,
	"GET /debug/pprof/profile":                                      tierSuperuser,
	"GET /debug/pprof/symbol":                                       tierSuperuser,
	"GET /debug/pprof/threadcreate":                                 tierSuperuser,
	"GET /debug/pprof/trace":                                        tierSuperuser,
	"GET /healthz":                                                  tierPublic,
	"GET /metrics":                                                  tierPublic,
	"GET /readyz":                                                   tierPublic,
	"GET /ui/switch":                                                tierPublic,
	"PATCH /api/v1/plugin/AutomaticSubscriptionAssistant/*":         tierSuperuser,
	"PATCH /api/v1/plugin/SiteStatistic/*":                          tierSuperuser,
	"PATCH /api/v1/plugin/api/{plugin_id}/*":                        tierSuperuser,
	"PATCH /debug/pprof/":                                           tierSuperuser,
	"PATCH /debug/pprof/allocs":                                     tierSuperuser,
	"PATCH /debug/pprof/cmdline":                                    tierSuperuser,
	"PATCH /debug/pprof/goroutine":                                  tierSuperuser,
	"PATCH /debug/pprof/heap":                                       tierSuperuser,
	"PATCH /debug/pprof/mutex":                                      tierSuperuser,
	"PATCH /debug/pprof/profile":                                    tierSuperuser,
	"PATCH /debug/pprof/symbol":                                     tierSuperuser,
	"PATCH /debug/pprof/threadcreate":                               tierSuperuser,
	"PATCH /debug/pprof/trace":                                      tierSuperuser,
	"PATCH /metrics":                                                tierPublic,
	"POST /api/v1/anthropic/v1/messages":                            tierSuperuser,
	"POST /api/v1/auth/exchange":                                    tierPublic,
	"POST /api/v1/command":                                          tierVerifyToken,
	"POST /api/v1/command/":                                         tierVerifyToken,
	"POST /api/v1/command/{name}":                                   tierVerifyToken,
	"POST /api/v1/download":                                         tierActiveUser,
	"POST /api/v1/download/":                                        tierActiveUser,
	"POST /api/v1/download/add":                                     tierActiveUser,
	"POST /api/v1/download/clients/test":                            tierSuperuser,
	"POST /api/v1/download/manual":                                  tierActiveUser,
	"POST /api/v1/download/subtitle":                                tierActiveUser,
	"POST /api/v1/history/transfer/ai-redo":                         tierSuperuser,
	"POST /api/v1/history/transfer/{history_id}/ai-redo":            tierSuperuser,
	"POST /api/v1/llm/provider-auth/start":                          tierSuperuser,
	"POST /api/v1/llm/provider-auth/{session_id}/poll":              tierSuperuser,
	"POST /api/v1/llm/test":                                         tierSuperuser,
	"POST /api/v1/login/access-token":                               tierPublic,
	"POST /api/v1/mcp/tools/call":                                   tierSuperuser,
	"POST /api/v1/media/category/config":                            tierSuperuser,
	"POST /api/v1/media/scrape/{storage}":                           tierManageUser,
	"POST /api/v1/media/recognize/preview":                          tierActiveUser,
	"POST /api/v1/media/rematch":                                    tierActiveUser,
	"POST /api/v1/mediaserver/clients/test":                         tierSuperuser,
	"POST /api/v1/mediaserver/exists_batch":                         tierActiveUser,
	"POST /api/v1/mediaserver/exists_remote":                        tierVerifyToken,
	"POST /api/v1/mediaserver/notexists":                            tierVerifyToken,
	"POST /api/v1/message":                                          tierAPIToken,
	"POST /api/v1/message/":                                         tierAPIToken,
	"POST /api/v1/message/agent/callback":                           tierVerifyToken,
	"POST /api/v1/message/agent/mcp/servers":                        tierVerifyToken,
	"POST /api/v1/message/agent/mcp/servers/test":                   tierVerifyToken,
	"POST /api/v1/message/agent/sessions/{session_id}/stop":         tierVerifyToken,
	"POST /api/v1/message/agent/stream":                             tierVerifyToken,
	"POST /api/v1/message/agent/upload":                             tierVerifyToken,
	"POST /api/v1/message/web":                                      tierSuperuser,
	"POST /api/v1/message/webpush/send":                             tierVerifyToken,
	"POST /api/v1/message/webpush/subscribe":                        tierVerifyToken,
	"POST /api/v1/mfa/otp/disable":                                  tierActiveUser,
	"POST /api/v1/mfa/otp/generate":                                 tierActiveUser,
	"POST /api/v1/mfa/otp/verify":                                   tierActiveUser,
	"POST /api/v1/mfa/passkey/authenticate/finish":                  tierPublic,
	"POST /api/v1/mfa/passkey/authenticate/start":                   tierPublic,
	"POST /api/v1/mfa/passkey/delete":                               tierActiveUser,
	"POST /api/v1/mfa/passkey/register/finish":                      tierActiveUser,
	"POST /api/v1/mfa/passkey/register/start":                       tierActiveUser,
	"POST /api/v1/notification/wechatclawbot/logout":                tierSuperuser,
	"POST /api/v1/notification/wechatclawbot/migrate":               tierSuperuser,
	"POST /api/v1/notification/wechatclawbot/refresh":               tierSuperuser,
	"POST /api/v1/openai/v1/chat/completions":                       tierSuperuser,
	"POST /api/v1/openai/v1/responses":                              tierSuperuser,
	"POST /api/v1/plugin/AutomaticSubscriptionAssistant/*":          tierSuperuser,
	"POST /api/v1/plugin/SiteStatistic/*":                           tierSuperuser,
	"POST /api/v1/plugin/api/{plugin_id}/*":                         tierSuperuser,
	"POST /api/v1/plugin/clone/{plugin_id}":                         tierSuperuser,
	"POST /api/v1/plugin/folders":                                   tierSuperuser,
	"POST /api/v1/plugin/folders/{folder_name}":                     tierSuperuser,
	"POST /api/v1/plugin/rating/{plugin_id}":                        tierSuperuser,
	"POST /api/v1/plugin/{plugin_id}/action":                        tierSuperuser,
	"POST /api/v1/plugin/{plugin_id}/state":                         tierSuperuser,
	"POST /api/v1/search/recommend":                                 tierVerifyToken,
	"POST /api/v1/site":                                             tierSuperuser,
	"POST /api/v1/site/":                                            tierSuperuser,
	"POST /api/v1/site/auth":                                        tierSuperuser,
	"POST /api/v1/site/cookie/{site_id}":                            tierSuperuser,
	"POST /api/v1/site/cookiecloud":                                 tierSuperuser,
	"POST /api/v1/site/priorities":                                  tierManageUser,
	"POST /api/v1/site/userdata/{site_id}":                          tierManageUser,
	"POST /api/v1/storage/delete":                                   tierManageUser,
	"POST /api/v1/storage/download":                                 tierManageUser,
	"POST /api/v1/storage/image":                                    tierManageUser,
	"POST /api/v1/storage/list":                                     tierManageUser,
	"POST /api/v1/storage/mkdir":                                    tierManageUser,
	"POST /api/v1/storage/rename":                                   tierManageUser,
	"POST /api/v1/storage/save/{name}":                              tierSuperuser,
	"POST /api/v1/subscribe":                                        tierActiveUser,
	"POST /api/v1/notification/test":                                tierSuperuser,
	"POST /api/v1/storage/list_enriched":                            tierManageUser,
	"POST /api/v1/storage/test/{name}":                              tierSuperuser,
	"POST /api/v1/system/ruletest/batch":                            tierActiveUser,
	"POST /api/v1/subscribe/":                                       tierActiveUser,
	"POST /api/v1/subscribe/follow":                                 tierManageUser,
	"POST /api/v1/subscribe/follow/":                                tierManageUser,
	"POST /api/v1/subscribe/fork":                                   tierActiveUser,
	"POST /api/v1/subscribe/fork/":                                  tierActiveUser,
	"POST /api/v1/subscribe/seerr":                                  tierSeerrAPIToken,
	"POST /api/v1/subscribe/seerr/":                                 tierSeerrAPIToken,
	"POST /api/v1/subscribe/share":                                  tierActiveUser,
	"POST /api/v1/subscribe/share/":                                 tierActiveUser,
	"POST /api/v1/system/env":                                       tierSuperuser,
	"POST /api/v1/system/restore":                                   tierSuperuser,
	"POST /api/v1/system/runscheduler":                              tierSuperuser,
	"POST /api/v1/system/runscheduler2":                             tierAPIToken,
	"POST /api/v1/system/setting/PLUGIN_MARKET/sync-wiki":           tierSuperuser,
	"POST /api/v1/system/setting/{key}":                             tierSuperuser,
	"POST /api/v1/system/upgrade":                                   tierSuperuser,
	"POST /api/v1/torrent/cache/refresh":                            tierSuperuser,
	"POST /api/v1/torrent/cache/reidentify/{domain}/{torrent_hash}": tierSuperuser,
	"POST /api/v1/transfer/episode-format/recommend":                tierManageUser,
	"POST /api/v1/transfer/manual":                                  tierManageUser,
	"POST /api/v1/transfer/manual/history":                          tierManageUser,
	"POST /api/v1/transfer/manual/target-path":                      tierManageUser,
	"POST /api/v1/user":                                             tierSuperuser,
	"POST /api/v1/user/":                                            tierSuperuser,
	"POST /api/v1/user/avatar/{user_id}":                            tierActiveUser,
	"POST /api/v1/user/config/{key}":                                tierActiveUser,
	"POST /api/v1/user/me/password":                                 tierActiveUser,
	"POST /api/v1/webhook":                                          tierAPIToken,
	"POST /api/v1/webhook/":                                         tierAPIToken,
	"POST /api/v1/workflow":                                         tierManageUser,
	"POST /api/v1/workflow/":                                        tierManageUser,
	"POST /api/v1/workflow/fork":                                    tierManageUser,
	"POST /api/v1/workflow/share":                                   tierManageUser,
	"POST /api/v1/workflow/{workflow_id}/pause":                     tierManageUser,
	"POST /api/v1/workflow/{workflow_id}/reset":                     tierManageUser,
	"POST /api/v1/workflow/{workflow_id}/run":                       tierManageUser,
	"POST /api/v1/workflow/{workflow_id}/start":                     tierManageUser,
	"POST /api/v3/movie":                                            tierServarrAPIKey,
	"POST /api/v3/series":                                           tierServarrAPIKey,
	"POST /cookiecloud/":                                            tierPublic,
	"POST /cookiecloud/get/{uuid}":                                  tierPublic,
	"POST /cookiecloud/update":                                      tierPublic,
	"POST /debug/pprof/":                                            tierSuperuser,
	"POST /debug/pprof/allocs":                                      tierSuperuser,
	"POST /debug/pprof/cmdline":                                     tierSuperuser,
	"POST /debug/pprof/goroutine":                                   tierSuperuser,
	"POST /debug/pprof/heap":                                        tierSuperuser,
	"POST /debug/pprof/mutex":                                       tierSuperuser,
	"POST /debug/pprof/profile":                                     tierSuperuser,
	"POST /debug/pprof/symbol":                                      tierSuperuser,
	"POST /debug/pprof/threadcreate":                                tierSuperuser,
	"POST /debug/pprof/trace":                                       tierSuperuser,
	"POST /metrics":                                                 tierPublic,
	"PUT /api/v1/message/agent/sessions/{session_id}/display":       tierVerifyToken,
	"PUT /api/v1/plugin/AutomaticSubscriptionAssistant/*":           tierSuperuser,
	"PUT /api/v1/plugin/SiteStatistic/*":                            tierSuperuser,
	"PUT /api/v1/plugin/api/{plugin_id}/*":                          tierSuperuser,
	"PUT /api/v1/plugin/folders/{folder_name}/plugins":              tierSuperuser,
	"PUT /api/v1/plugin/{plugin_id}":                                tierSuperuser,
	"PUT /api/v1/site":                                              tierSuperuser,
	"PUT /api/v1/site/":                                             tierSuperuser,
	"PUT /api/v1/site/{siteid}":                                     tierSuperuser,
	"PUT /api/v1/storage/rename":                                    tierManageUser,
	"PUT /api/v1/subscribe":                                         tierActiveUser,
	"PUT /api/v1/subscribe/":                                        tierActiveUser,
	"PUT /api/v1/subscribe/status/{subid}":                          tierActiveUser,
	"PUT /api/v1/system/setting/{key}":                              tierSuperuser,
	"PUT /api/v1/user":                                              tierSuperuser,
	"PUT /api/v1/user/":                                             tierSuperuser,
	"PUT /api/v1/user/me":                                           tierActiveUser,
	"PUT /api/v1/user/{username}":                                   tierSuperuser,
	"PUT /api/v1/workflow/{workflow_id}":                            tierManageUser,
	"PUT /api/v3/series":                                            tierServarrAPIKey,
	"PUT /debug/pprof/":                                             tierSuperuser,
	"PUT /debug/pprof/allocs":                                       tierSuperuser,
	"PUT /debug/pprof/cmdline":                                      tierSuperuser,
	"PUT /debug/pprof/goroutine":                                    tierSuperuser,
	"PUT /debug/pprof/heap":                                         tierSuperuser,
	"PUT /debug/pprof/mutex":                                        tierSuperuser,
	"PUT /debug/pprof/profile":                                      tierSuperuser,
	"PUT /debug/pprof/symbol":                                       tierSuperuser,
	"PUT /debug/pprof/threadcreate":                                 tierSuperuser,
	"PUT /debug/pprof/trace":                                        tierSuperuser,
	"PUT /metrics":                                                  tierPublic,
}

// TestAllRoutesAuthTierMatrix 遍历 NewRouter 注册的全部标准方法路由（含 /api/v2/* 镜像），
// 1) 强制每个已注册路由都出现在 expectedRouteAuthTiers 中（且无陈旧条目）；
// 2) 使用匿名、非法 JWT、停用用户、普通用户、管理用户、超级管理员、资源令牌与 API_TOKEN 实时验证每个路由的鉴权结果。
func TestAllRoutesAuthTierMatrix(t *testing.T) {
	t.Parallel()

	const apiToken = "matrix-audit-api-token"
	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	manageUser := auth.User{ID: 2, Username: "manager", SuperUser: false, Permissions: map[string]any{"manage": true}}
	regularUser := auth.User{ID: 3, Username: "alice", SuperUser: false}
	inactiveUser := auth.User{ID: 4, Username: "disabled", SuperUser: false}

	authSvc := auth.NewService(nil, "matrix-jwt-secret", "matrix-res-secret", time.Hour)
	adminJWT, err := authSvc.AccessToken(adminUser)
	if err != nil {
		t.Fatalf("sign admin JWT: %v", err)
	}
	manageJWT, err := authSvc.AccessToken(manageUser)
	if err != nil {
		t.Fatalf("sign manage JWT: %v", err)
	}
	regularJWT, err := authSvc.AccessToken(regularUser)
	if err != nil {
		t.Fatalf("sign regular JWT: %v", err)
	}
	inactiveJWT, err := authSvc.AccessToken(inactiveUser)
	if err != nil {
		t.Fatalf("sign inactive JWT: %v", err)
	}
	regularRes, err := authSvc.ResourceToken(regularUser, 30*time.Minute)
	if err != nil {
		t.Fatalf("sign regular resource token: %v", err)
	}
	manageRes, err := authSvc.ResourceToken(manageUser, 30*time.Minute)
	if err != nil {
		t.Fatalf("sign manage resource token: %v", err)
	}
	adminRes, err := authSvc.ResourceToken(adminUser, 30*time.Minute)
	if err != nil {
		t.Fatalf("sign admin resource token: %v", err)
	}

	cfgStore := &authTierTestConfigStore{}
	falseVal := false
	_ = cfgStore.SetSetting(context.Background(), "user-profile:v1:4", map[string]any{"is_active": &falseVal}, false)

	router := NewRouter(Dependencies{
		Auth: authSvc,
		Users: authTierTestUserLookup{users: map[int64]auth.User{
			1: adminUser,
			2: manageUser,
			3: regularUser,
			4: inactiveUser,
		}},
		UserConfigs: cfgStore,
		Config: config.Config{
			APIToken:          apiToken,
			BootstrapUsername: "admin",
			MaxRequestBody:    1 << 20,
			FrontendDir:       t.TempDir(),
		},
	})

	doReq := func(method, path, body, authHeader, cookieVal string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		if cookieVal != "" {
			req.AddCookie(&http.Cookie{Name: resourceCookieName, Value: cookieVal})
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	seen := make(map[string]struct{}, len(expectedRouteAuthTiers))
	var v2Routes []string
	var missing []string

	err = chi.Walk(router.(chi.Routes), func(method string, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		switch method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			return nil
		}
		key := method + " " + route
		if strings.HasPrefix(route, "/api/v2/") {
			v2Routes = append(v2Routes, key)
			return nil
		}
		seen[key] = struct{}{}
		tier, ok := expectedRouteAuthTiers[key]
		if !ok {
			missing = append(missing, key)
			return nil
		}
		assertRouteEnforcesAuthTier(t, doReq, method, route, tier, apiToken, regularJWT, manageJWT, adminJWT, inactiveJWT, regularRes, manageRes, adminRes)
		return nil
	})
	if err != nil {
		t.Fatalf("chi.Walk failed: %v", err)
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf("unclassified routes missing from expectedRouteAuthTiers (%d):\n  %s", len(missing), strings.Join(missing, "\n  "))
	}

	var stale []string
	for key := range expectedRouteAuthTiers {
		if _, ok := seen[key]; !ok {
			stale = append(stale, key)
		}
	}
	if len(stale) > 0 {
		sort.Strings(stale)
		t.Errorf("stale entries in expectedRouteAuthTiers no longer registered on router (%d):\n  %s", len(stale), strings.Join(stale, "\n  "))
	}

	// Verify every /api/v2/* mirrored route enforces the exact same auth tier as its /api/v1/* counterpart.
	for _, v2Key := range v2Routes {
		parts := strings.SplitN(v2Key, " ", 2)
		method, v2Route := parts[0], parts[1]
		v1Key := method + " " + strings.Replace(v2Route, "/api/v2/", "/api/v1/", 1)
		tier, ok := expectedRouteAuthTiers[v1Key]
		if !ok {
			t.Errorf("mirrored route %q has no /api/v1 counterpart %q in expectedRouteAuthTiers", v2Key, v1Key)
			continue
		}
		assertRouteEnforcesAuthTier(t, doReq, method, v2Route, tier, apiToken, regularJWT, manageJWT, adminJWT, inactiveJWT, regularRes, manageRes, adminRes)
	}
}

func assertRouteEnforcesAuthTier(
	t *testing.T,
	doReq func(method, path, body, authHeader, cookieVal string, extraHeaders map[string]string) *httptest.ResponseRecorder,
	method, rawRoute string,
	tier routeAuthTier,
	apiToken, regularJWT, manageJWT, adminJWT, inactiveJWT, regularRes, manageRes, adminRes string,
) {
	t.Helper()
	path := materializeRouteParams(rawRoute)
	body := ""
	if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete {
		body = `{}`
	}
	label := method + " " + rawRoute

	isInsufficientPerm := func(rec *httptest.ResponseRecorder) bool {
		return rec.Code == http.StatusBadRequest && strings.Contains(rec.Body.String(), "用户权限不足")
	}

	switch tier {
	case tierPublic:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code == http.StatusUnauthorized && strings.Contains(anon.Body.String(), "Not authenticated") {
			t.Errorf("[%s] want public, got 401 Not authenticated", label)
		}
		if anon.Code == http.StatusForbidden && strings.Contains(anon.Body.String(), "token") {
			t.Errorf("[%s] want public, got 403 token error: %s", label, anon.Body.String())
		}
		if isInsufficientPerm(anon) {
			t.Errorf("[%s] want public, got 400 用户权限不足", label)
		}

	case tierFrontendOrBearer:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusUnprocessableEntity {
			t.Errorf("[%s] want 422 without token, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		wrong := doReq(method, path+"?token=wrong", body, "", "", nil)
		if wrong.Code != http.StatusForbidden {
			t.Errorf("[%s] want 403 with wrong token, got %d (%s)", label, wrong.Code, wrong.Body.String())
		}
		ok := doReq(method, path+"?token=moviepilot", body, "", "", nil)
		if ok.Code == http.StatusUnauthorized || ok.Code == http.StatusForbidden || ok.Code == http.StatusUnprocessableEntity {
			t.Errorf("[%s] valid static frontend token rejected with %d (%s)", label, ok.Code, ok.Body.String())
		}

	case tierResource:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusForbidden {
			t.Errorf("[%s] want 403 without resource cookie, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		ok := doReq(method, path, body, "", regularRes, nil)
		if ok.Code == http.StatusUnauthorized || ok.Code == http.StatusForbidden {
			t.Errorf("[%s] valid resource cookie rejected with %d (%s)", label, ok.Code, ok.Body.String())
		}

	case tierLoggingSuperuser:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusForbidden {
			t.Errorf("[%s] want 403 anonymous, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		for role, cookie := range map[string]string{"regular": regularRes, "manage": manageRes} {
			rec := doReq(method, path, body, "", cookie, nil)
			if rec.Code != http.StatusForbidden {
				t.Errorf("[%s] want 403 for %s resource cookie, got %d (%s)", label, role, rec.Code, rec.Body.String())
			}
		}
		ok := doReq(method, path, body, "", adminRes, nil)
		if ok.Code == http.StatusUnauthorized || ok.Code == http.StatusForbidden {
			t.Errorf("[%s] superuser resource cookie rejected with %d (%s)", label, ok.Code, ok.Body.String())
		}

	case tierAPIToken:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusUnauthorized {
			t.Errorf("[%s] want 401 anonymous, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		reg := doReq(method, path, body, "Bearer "+regularJWT, "", nil)
		if reg.Code != http.StatusUnauthorized {
			t.Errorf("[%s] want 401 for regular user JWT, got %d (%s)", label, reg.Code, reg.Body.String())
		}
		ok := doReq(method, path+"?token="+apiToken, body, "", "", nil)
		if ok.Code == http.StatusUnauthorized || ok.Code == http.StatusForbidden {
			t.Errorf("[%s] valid API_TOKEN rejected with %d (%s)", label, ok.Code, ok.Body.String())
		}

	case tierSeerrAPIToken:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusBadRequest {
			t.Errorf("[%s] want 400 anonymous, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		reg := doReq(method, path, body, "Bearer "+regularJWT, "", nil)
		if reg.Code != http.StatusBadRequest {
			t.Errorf("[%s] want 400 regular JWT, got %d (%s)", label, reg.Code, reg.Body.String())
		}
		ok := doReq(method, path, body, apiToken, "", nil)
		if ok.Code == http.StatusUnauthorized || ok.Code == http.StatusForbidden || (ok.Code == http.StatusBadRequest && strings.Contains(ok.Body.String(), "授权失败")) {
			t.Errorf("[%s] valid seerr API_TOKEN rejected with %d (%s)", label, ok.Code, ok.Body.String())
		}

	case tierServarrAPIKey:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusUnauthorized {
			t.Errorf("[%s] want 401 anonymous, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		reg := doReq(method, path, body, "Bearer "+regularJWT, "", nil)
		if reg.Code != http.StatusUnauthorized {
			t.Errorf("[%s] want 401 regular JWT, got %d (%s)", label, reg.Code, reg.Body.String())
		}
		ok := doReq(method, path, body, "", "", map[string]string{"X-Api-Key": apiToken})
		if ok.Code == http.StatusUnauthorized || ok.Code == http.StatusForbidden {
			t.Errorf("[%s] valid servarr X-Api-Key rejected with %d (%s)", label, ok.Code, ok.Body.String())
		}

	case tierVerifyToken:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusUnauthorized {
			t.Errorf("[%s] want 401 anonymous, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		badJWT := doReq(method, path, body, "Bearer not-a-valid-jwt", "", nil)
		if badJWT.Code != http.StatusForbidden {
			t.Errorf("[%s] want 403 invalid JWT, got %d (%s)", label, badJWT.Code, badJWT.Body.String())
		}
		reg := doReq(method, path, body, "Bearer "+regularJWT, "", nil)
		if reg.Code == http.StatusUnauthorized || reg.Code == http.StatusForbidden || isInsufficientPerm(reg) {
			t.Errorf("[%s] regular user rejected with %d (%s)", label, reg.Code, reg.Body.String())
		}

	case tierActiveUser:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusUnauthorized {
			t.Errorf("[%s] want 401 anonymous, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		badJWT := doReq(method, path, body, "Bearer not-a-valid-jwt", "", nil)
		if badJWT.Code != http.StatusForbidden {
			t.Errorf("[%s] want 403 invalid JWT, got %d (%s)", label, badJWT.Code, badJWT.Body.String())
		}
		inactive := doReq(method, path, body, "Bearer "+inactiveJWT, "", nil)
		if inactive.Code != http.StatusForbidden {
			t.Errorf("[%s] want 403 inactive user JWT, got %d (%s)", label, inactive.Code, inactive.Body.String())
		}
		reg := doReq(method, path, body, "Bearer "+regularJWT, "", nil)
		if reg.Code == http.StatusUnauthorized || reg.Code == http.StatusForbidden || isInsufficientPerm(reg) {
			t.Errorf("[%s] regular active user rejected with %d (%s)", label, reg.Code, reg.Body.String())
		}

	case tierManageUser:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusUnauthorized {
			t.Errorf("[%s] want 401 anonymous, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		badJWT := doReq(method, path, body, "Bearer not-a-valid-jwt", "", nil)
		if badJWT.Code != http.StatusForbidden {
			t.Errorf("[%s] want 403 invalid JWT, got %d (%s)", label, badJWT.Code, badJWT.Body.String())
		}
		reg := doReq(method, path, body, "Bearer "+regularJWT, "", nil)
		if !isInsufficientPerm(reg) {
			t.Errorf("[%s] want 400 用户权限不足 for regular user, got %d (%s)", label, reg.Code, reg.Body.String())
		}
		mgr := doReq(method, path, body, "Bearer "+manageJWT, "", nil)
		if mgr.Code == http.StatusUnauthorized || mgr.Code == http.StatusForbidden || isInsufficientPerm(mgr) {
			t.Errorf("[%s] manage user rejected with %d (%s)", label, mgr.Code, mgr.Body.String())
		}

	case tierSuperuser:
		anon := doReq(method, path, body, "", "", nil)
		if anon.Code != http.StatusUnauthorized {
			t.Errorf("[%s] want 401 anonymous, got %d (%s)", label, anon.Code, anon.Body.String())
		}
		badJWT := doReq(method, path, body, "Bearer not-a-valid-jwt", "", nil)
		if badJWT.Code != http.StatusForbidden {
			t.Errorf("[%s] want 403 invalid JWT, got %d (%s)", label, badJWT.Code, badJWT.Body.String())
		}
		for role, tok := range map[string]string{"regular": regularJWT, "manage": manageJWT} {
			rec := doReq(method, path, body, "Bearer "+tok, "", nil)
			if !isInsufficientPerm(rec) {
				t.Errorf("[%s] want 400 用户权限不足 for %s user, got %d (%s)", label, role, rec.Code, rec.Body.String())
			}
		}
		// pprof CPU profile / execution trace handlers block for profiling duration; skip admin execution on those two.
		if rawRoute == "/debug/pprof/profile" || rawRoute == "/debug/pprof/trace" {
			return
		}
		admin := doReq(method, path, body, "Bearer "+adminJWT, "", nil)
		if admin.Code == http.StatusUnauthorized || admin.Code == http.StatusForbidden || isInsufficientPerm(admin) {
			t.Errorf("[%s] superuser rejected with %d (%s)", label, admin.Code, admin.Body.String())
		}

	default:
		t.Errorf("[%s] unknown auth tier %q", label, tier)
	}
}

func materializeRouteParams(route string) string {
	replacer := strings.NewReplacer(
		"{id}", "1",
		"{user_id}", "1",
		"{user_name}", "alice",
		"{username}", "alice",
		"{site_id}", "1",
		"{site_domain}", "example.com",
		"{site_url}", "example.com",
		"{subid}", "1",
		"{subscribe_id}", "1",
		"{share_id}", "1",
		"{history_id}", "1",
		"{hid}", "1",
		"{workflow_id}", "1",
		"{plugin_id}", "demo",
		"{key}", "demo",
		"{hash}", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"{domain}", "example.com",
		"{mediaid}", "tmdb:1",
		"{tmdbid}", "1",
		"{doubanid}", "1",
		"{bangumiid}", "1",
		"{anilist_id}", "1",
		"{person_id}", "1",
		"{collection_id}", "1",
		"{type_name}", "电影",
		"{mtype}", "电影",
		"{itemid}", "1",
		"{storage}", "local",
		"{moduleid}", "demo",
		"{name}", "demo",
		"{folder_name}", "demo",
		"{process_type}", "batchrename",
		"{proxy}", "0",
		"{uuid}", "demo-uuid",
		"{token}", "demo",
		"{category}", "movie",
		"*", "demo",
	)
	out := replacer.Replace(route)
	for {
		start := strings.IndexByte(out, '{')
		if start < 0 {
			break
		}
		end := strings.IndexByte(out[start:], '}')
		if end < 0 {
			break
		}
		out = out[:start] + "1" + out[start+end+1:]
	}
	return out
}
