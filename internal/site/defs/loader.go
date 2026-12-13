package defs

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
)

const (
	CustomSiteIDStart = 10001
)

// Catalog 实现 site.Catalog，承载内置站点定义与 <CONFIG_DIR>/sites/ 外部覆盖。
type Catalog struct {
	byID       map[int]site.Definition
	byKey      map[string]int
	byHost     map[string]int
	orderedIDs []int
	invalid    []site.InvalidDefinition
	customDir  string
}

var _ site.Catalog = (*Catalog)(nil)

// DefinitionValidator 可选的架构与专门驱动校验器（由 schemas.Registry 实现）。
type DefinitionValidator interface {
	HasSchema(name string) bool
	HasCustomHandler(name string, siteID int) bool
}

// Load 从内置 YAML 与可选外部覆盖目录加载全部站点定义。
// 单个定义文件出错只会记录到 Invalid() 并写日志，不会阻断程序启动或影响其他站点。
func Load(overrideDir string, logger *slog.Logger) (*Catalog, error) {
	return loadFromFS(BuiltinFS, overrideDir, logger, nil)
}

// LoadWithValidator 在加载站点定义时同步校验 schema 与 custom_handler 是否已注册，
// 避免未知架构延迟到搜索请求时才暴露为错误。
func LoadWithValidator(overrideDir string, logger *slog.Logger, validator DefinitionValidator) (*Catalog, error) {
	return loadFromFS(BuiltinFS, overrideDir, logger, validator)
}

func loadFromFS(builtinFS fs.FS, overrideDir string, logger *slog.Logger, validator DefinitionValidator) (*Catalog, error) {
	if logger == nil {
		logger = slog.Default()
	}
	cat := &Catalog{
		byID:      make(map[int]site.Definition),
		byKey:     make(map[string]int),
		byHost:    make(map[string]int),
		customDir: strings.TrimSpace(overrideDir),
	}

	builtinByFile := make(map[string]site.Definition)
	entries, err := fs.ReadDir(builtinFS, ".")
	if err != nil {
		return nil, fmt.Errorf("读取内置站点定义目录失败: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !isYAMLFile(entry.Name()) {
			continue
		}
		raw, readErr := fs.ReadFile(builtinFS, entry.Name())
		if readErr != nil {
			cat.recordInvalid(logger, entry.Name(), 0, "", readErr)
			continue
		}
		var def site.Definition
		if parseErr := yaml.Unmarshal(raw, &def); parseErr != nil {
			cat.recordInvalid(logger, entry.Name(), 0, "", parseErr)
			continue
		}
		def.FileName = entry.Name()
		if valErr := validateDefinition(def, validator); valErr != nil {
			cat.recordInvalid(logger, entry.Name(), def.ID, def.Key, valErr)
			continue
		}
		builtinByFile[strings.ToLower(entry.Name())] = def
		cat.byID[def.ID] = def
	}

	// 读取外部覆盖目录 <CONFIG_DIR>/sites/
	if cat.customDir != "" {
		if dirEntries, dirErr := os.ReadDir(cat.customDir); dirErr == nil {
			maxCustomID := CustomSiteIDStart - 1
			// 第一遍先收集已经分配好的 10001+ 编号，确保不复用。
			for _, entry := range dirEntries {
				if entry.IsDir() || !isYAMLFile(entry.Name()) {
					continue
				}
				if _, isBuiltin := builtinByFile[strings.ToLower(entry.Name())]; isBuiltin {
					continue
				}
				raw, readErr := os.ReadFile(filepath.Join(cat.customDir, entry.Name()))
				if readErr != nil {
					continue
				}
				var peek struct {
					ID int `yaml:"id"`
				}
				if yaml.Unmarshal(raw, &peek) == nil && peek.ID >= CustomSiteIDStart && peek.ID > maxCustomID {
					maxCustomID = peek.ID
				}
			}

			for _, entry := range dirEntries {
				if entry.IsDir() || !isYAMLFile(entry.Name()) {
					continue
				}
				fullPath := filepath.Join(cat.customDir, entry.Name())
				raw, readErr := os.ReadFile(fullPath)
				if readErr != nil {
					cat.recordInvalid(logger, entry.Name(), 0, "", readErr)
					continue
				}
				lowerName := strings.ToLower(entry.Name())
				if baseDef, isOverride := builtinByFile[lowerName]; isOverride {
					merged, mergeErr := mergeOverrideDefinition(baseDef, raw)
					if mergeErr != nil {
						// 覆盖文件写错只标成定义有误，内置定义继续可用。
						cat.recordInvalid(logger, entry.Name(), baseDef.ID, baseDef.Key, mergeErr)
						continue
					}
					merged.ID = baseDef.ID
					merged.FileName = entry.Name()
					merged.Overridden = true
					if valErr := validateDefinition(merged, validator); valErr != nil {
						cat.recordInvalid(logger, entry.Name(), baseDef.ID, baseDef.Key, valErr)
						continue
					}
					if conflictHost, conflictDef, hasConflict := findHostConflict(cat.byID, merged); hasConflict {
						cat.recordInvalid(logger, entry.Name(), baseDef.ID, baseDef.Key,
							fmt.Errorf("站点域名 %s 与已有站点 %d (%s) 冲突", conflictHost, conflictDef.ID, conflictDef.Name))
						continue
					}
					cat.byID[merged.ID] = merged
					continue
				}

				// 用户新增自定义站点
				var customDef site.Definition
				if parseErr := yaml.Unmarshal(raw, &customDef); parseErr != nil {
					cat.recordInvalid(logger, entry.Name(), 0, "", parseErr)
					continue
				}
				assignedNow := false
				if customDef.ID <= 0 {
					maxCustomID++
					customDef.ID = maxCustomID
					assignedNow = true
				} else if customDef.ID < CustomSiteIDStart {
					cat.recordInvalid(logger, entry.Name(), customDef.ID, customDef.Key, fmt.Errorf("自定义站点编号必须 >= %d 或留空自动分配", CustomSiteIDStart))
					continue
				} else if _, dup := cat.byID[customDef.ID]; dup {
					cat.recordInvalid(logger, entry.Name(), customDef.ID, customDef.Key, fmt.Errorf("自定义站点编号 %d 重复", customDef.ID))
					continue
				}
				if strings.TrimSpace(customDef.Key) == "" {
					customDef.Key = strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
				}
				customDef.FileName = entry.Name()
				customDef.CustomAdded = true
				if valErr := validateDefinition(customDef, validator); valErr != nil {
					cat.recordInvalid(logger, entry.Name(), customDef.ID, customDef.Key, valErr)
					continue
				}
				if conflictHost, conflictDef, hasConflict := findHostConflict(cat.byID, customDef); hasConflict {
					cat.recordInvalid(logger, entry.Name(), customDef.ID, customDef.Key,
						fmt.Errorf("站点域名 %s 与已有站点 %d (%s) 冲突", conflictHost, conflictDef.ID, conflictDef.Name))
					continue
				}
				if assignedNow {
					if writeErr := writeBackAssignedID(fullPath, raw, customDef.ID); writeErr != nil {
						logger.Warn("写回自定义站点分配编号失败", "file", entry.Name(), "id", customDef.ID, "error", writeErr)
					}
				}
				cat.byID[customDef.ID] = customDef
			}
		} else if !errors.Is(dirErr, os.ErrNotExist) {
			logger.Warn("读取外部站点覆盖目录失败", "dir", cat.customDir, "error", dirErr)
		}
	}

	cat.rebuildIndexes()
	return cat, nil
}

func (c *Catalog) recordInvalid(logger *slog.Logger, fileName string, siteID int, key string, err error) {
	c.invalid = append(c.invalid, site.InvalidDefinition{
		FileName: fileName,
		SiteID:   siteID,
		Key:      key,
		Error:    err.Error(),
	})
	logger.Warn("站点定义有误，暂不可用", "file", fileName, "site_id", siteID, "key", key, "error", err)
}

func (c *Catalog) rebuildIndexes() {
	c.orderedIDs = make([]int, 0, len(c.byID))
	for id := range c.byID {
		c.orderedIDs = append(c.orderedIDs, id)
	}
	sort.Ints(c.orderedIDs)

	c.byKey = make(map[string]int, len(c.byID))
	c.byHost = make(map[string]int, len(c.byID)*2)
	for _, id := range c.orderedIDs {
		def := c.byID[id]
		if k := strings.ToLower(strings.TrimSpace(def.Key)); k != "" {
			c.byKey[k] = id
		}
		for _, rawURL := range append(append([]string(nil), def.URLs...), def.LegacyURLs...) {
			if host := normalizeHost(rawURL); host != "" {
				if _, exists := c.byHost[host]; !exists {
					c.byHost[host] = id
				}
				bare := strings.TrimPrefix(host, "www.")
				if bare != host {
					if _, exists := c.byHost[bare]; !exists {
						c.byHost[bare] = id
					}
				}
			}
		}
	}
}

// ByID 按站点编号查找定义。
func (c *Catalog) ByID(id int) (site.Definition, bool) {
	if c == nil {
		return site.Definition{}, false
	}
	d, ok := c.byID[id]
	return d, ok
}

// ByKey 按英文 key 查找定义。
func (c *Catalog) ByKey(key string) (site.Definition, bool) {
	if c == nil {
		return site.Definition{}, false
	}
	id, ok := c.byKey[strings.ToLower(strings.TrimSpace(key))]
	if !ok {
		return site.Definition{}, false
	}
	return c.byID[id], true
}

// ByDomain 按域名或 URL 查找定义（支持主网址、旧网址、www/裸域、以及主域匹配）。
func (c *Catalog) ByDomain(domainOrURL string) (site.Definition, bool) {
	if c == nil {
		return site.Definition{}, false
	}
	host := normalizeHost(domainOrURL)
	if host == "" {
		return site.Definition{}, false
	}
	if id, ok := c.byHost[host]; ok {
		return c.byID[id], true
	}
	bare := strings.TrimPrefix(host, "www.")
	if id, ok := c.byHost[bare]; ok {
		return c.byID[id], true
	}
	// 主域兜底（例如 kp.m-team.cc 与 m-team.cc）
	root := extractRootDomain(bare)
	if root != "" && root != bare {
		if id, ok := c.byHost[root]; ok {
			return c.byID[id], true
		}
		for h, id := range c.byHost {
			if extractRootDomain(h) == root {
				return c.byID[id], true
			}
		}
	}
	return site.Definition{}, false
}

// All 返回所有有效站点定义（含已关站，按编号升序）。
func (c *Catalog) All() []site.Definition {
	if c == nil {
		return nil
	}
	out := make([]site.Definition, 0, len(c.orderedIDs))
	for _, id := range c.orderedIDs {
		out = append(out, c.byID[id])
	}
	return out
}

// Available 返回可添加的站点定义列表（排除已关站）。
func (c *Catalog) Available() []site.Definition {
	if c == nil {
		return nil
	}
	out := make([]site.Definition, 0, len(c.orderedIDs))
	for _, id := range c.orderedIDs {
		def := c.byID[id]
		if !def.Dead {
			out = append(out, def)
		}
	}
	return out
}

// Invalid 返回解析失败或有误的站点定义记录。
func (c *Catalog) Invalid() []site.InvalidDefinition {
	if c == nil {
		return nil
	}
	return append([]site.InvalidDefinition(nil), c.invalid...)
}

// mergeOverrideDefinition 把覆盖 YAML 中写了的字段合并进内置定义副本，未写的沿用内置定义。
func mergeOverrideDefinition(base site.Definition, overrideYAML []byte) (site.Definition, error) {
	baseBytes, err := yaml.Marshal(base)
	if err != nil {
		return site.Definition{}, err
	}
	var baseMap map[string]any
	if err := yaml.Unmarshal(baseBytes, &baseMap); err != nil {
		return site.Definition{}, err
	}
	var overrideMap map[string]any
	if err := yaml.Unmarshal(overrideYAML, &overrideMap); err != nil {
		return site.Definition{}, fmt.Errorf("覆盖文件 YAML 语法错误: %w", err)
	}
	mergedMap := deepMergeMaps(baseMap, overrideMap)
	mergedBytes, err := yaml.Marshal(mergedMap)
	if err != nil {
		return site.Definition{}, err
	}
	var merged site.Definition
	if err := yaml.Unmarshal(mergedBytes, &merged); err != nil {
		return site.Definition{}, fmt.Errorf("合并覆盖定义失败: %w", err)
	}
	return merged, nil
}

func deepMergeMaps(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base))
	for k, v := range base {
		out[k] = v
	}
	for k, ov := range override {
		if ovMap, ok := ov.(map[string]any); ok {
			if baseMap, ok2 := out[k].(map[string]any); ok2 {
				out[k] = deepMergeMaps(baseMap, ovMap)
				continue
			}
		}
		out[k] = ov
	}
	return out
}

func writeBackAssignedID(path string, original []byte, id int) error {
	var root yaml.Node
	if err := yaml.Unmarshal(original, &root); err != nil {
		return err
	}
	if len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		content := fmt.Sprintf("id: %d\n%s", id, string(original))
		return os.WriteFile(path, []byte(content), 0o644)
	}
	mapping := root.Content[0]
	updated := false
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == "id" {
			mapping.Content[i+1].Value = fmt.Sprintf("%d", id)
			mapping.Content[i+1].Tag = "!!int"
			updated = true
			break
		}
	}
	if !updated {
		idKey := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "id"}
		idVal := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprintf("%d", id)}
		mapping.Content = append([]*yaml.Node{idKey, idVal}, mapping.Content...)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&root); err != nil {
		return err
	}
	_ = enc.Close()
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func validateDefinition(def site.Definition, validator DefinitionValidator) error {
	if def.ID <= 0 {
		return errors.New("缺少有效的站点编号 id")
	}
	if strings.TrimSpace(def.Key) == "" {
		return errors.New("缺少站点英文标识 key")
	}
	if strings.TrimSpace(def.Name) == "" {
		return errors.New("缺少站点名称 name")
	}
	schema := strings.TrimSpace(def.Schema)
	handler := strings.TrimSpace(def.CustomHandler)
	if schema == "" && handler == "" {
		return errors.New("缺少站点架构 schema")
	}
	if len(def.URLs) == 0 || strings.TrimSpace(def.URLs[0]) == "" {
		return errors.New("缺少站点网址 urls")
	}
	if validator != nil {
		if handler != "" {
			if !validator.HasCustomHandler(handler, def.ID) {
				return fmt.Errorf("未注册的专门驱动 custom_handler %q", handler)
			}
			if schema != "" && !validator.HasSchema(schema) {
				return formatUnknownSchemaError(schema, validator)
			}
		} else if schema != "" && !validator.HasSchema(schema) {
			return formatUnknownSchemaError(schema, validator)
		}
	}
	return nil
}

func formatUnknownSchemaError(schema string, validator DefinitionValidator) error {
	if namer, ok := validator.(interface{ SchemaNames() []string }); ok {
		if names := namer.SchemaNames(); len(names) > 0 {
			return fmt.Errorf("未注册的站点架构 schema %q（可用架构：%s）", schema, strings.Join(names, ", "))
		}
	}
	return fmt.Errorf("未注册的站点架构 schema %q", schema)
}

func definitionHosts(def site.Definition) []string {
	seen := make(map[string]struct{}, len(def.URLs)*2+len(def.LegacyURLs)*2)
	out := make([]string, 0, len(def.URLs)*2+len(def.LegacyURLs)*2)
	add := func(h string) {
		if h == "" {
			return
		}
		if _, dup := seen[h]; dup {
			return
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	for _, rawURL := range append(append([]string(nil), def.URLs...), def.LegacyURLs...) {
		host := normalizeHost(rawURL)
		if host == "" {
			continue
		}
		add(host)
		if bare := strings.TrimPrefix(host, "www."); bare != host {
			add(bare)
		}
	}
	return out
}

func findHostConflict(existing map[int]site.Definition, candidate site.Definition) (string, site.Definition, bool) {
	candHosts := definitionHosts(candidate)
	if len(candHosts) == 0 {
		return "", site.Definition{}, false
	}
	candSet := make(map[string]struct{}, len(candHosts))
	for _, h := range candHosts {
		candSet[h] = struct{}{}
	}
	ids := make([]int, 0, len(existing))
	for id := range existing {
		if id == candidate.ID {
			continue
		}
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		def := existing[id]
		for _, h := range definitionHosts(def) {
			if _, hit := candSet[h]; hit {
				return h, def, true
			}
		}
	}
	return "", site.Definition{}, false
}

func isYAMLFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml")
}

// NormalizeHost 从 URL 或裸域名提取规范化小写主机名。
func NormalizeHost(raw string) string {
	return normalizeHost(raw)
}

func normalizeHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
}

func extractRootDomain(host string) string {
	labels := strings.Split(strings.TrimPrefix(host, "www."), ".")
	if len(labels) <= 2 {
		return strings.Join(labels, ".")
	}
	lastTwo := labels[len(labels)-2] + "." + labels[len(labels)-1]
	switch lastTwo {
	case "edu.cn", "com.cn", "net.cn", "org.cn", "gov.cn", "co.uk", "org.uk", "co.jp", "com.tw", "com.hk":
		if len(labels) >= 3 {
			return strings.Join(labels[len(labels)-3:], ".")
		}
	}
	return lastTwo
}
