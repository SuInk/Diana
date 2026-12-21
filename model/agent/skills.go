// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/SuInk/diana/model/llm"
)

const (
	skillFileName            = "SKILL.md"
	skillInstallMetadataName = ".diana-skill.json"
)

type SkillMetadata struct {
	Name             string `json:"name"`
	Description      string `json:"description"`
	Path             string `json:"path"`
	ShortDescription string `json:"short_description,omitempty"`
	Source           string `json:"source,omitempty"`
	Managed          bool   `json:"managed,omitempty"`
	// Resident 是用户给这个 skill 配的档位：true 正文每轮都带，false 只进目录、要用
	// 得 read_skill，nil 跟随默认——声明了 keywords 就命中才带正文，没声明就只进目录。
	Resident *bool `json:"resident,omitempty"`
	// Keywords 是 SKILL.md 自己声明的触发词。命中就把正文带上，不必等模型想起来去
	// read_skill——上下文一长它就是不去读，这是整套按需加载最常见的失效方式。
	Keywords []string `json:"keywords,omitempty"`
	// IncludeBody 是本轮的判定结果：正文要不要随这次请求下发。由 Runner 按档位和
	// 关键词算出来，不来自配置。
	IncludeBody bool `json:"-"`
	// Bundled 表示这个 skill 目录里除 SKILL.md 外还带了脚本或资源。正文之外的
	// 文件只有拿得到 run_command / read_file 的会话才碰得到，权限提示要说清楚。
	Bundled bool `json:"bundled,omitempty"`
	// Content is populated only for skills embedded in the Diana binary. It is
	// excluded from catalogs and registry cache keys; read_skill returns it.
	Content string `json:"-"`
}

type skillInstallMetadata struct {
	Source      string `json:"source,omitempty"`
	InstalledAt string `json:"installed_at,omitempty"`
	Managed     bool   `json:"managed"`
}

type skillFrontmatter struct {
	Name        string       `yaml:"name"`
	Description string       `yaml:"description"`
	Keywords    skillKeyList `yaml:"keywords"`
	Metadata    struct {
		ShortDescription string       `yaml:"short-description"`
		Keywords         skillKeyList `yaml:"keywords"`
	} `yaml:"metadata"`
}

// skillKeyList 同时接受 `keywords: a, b` 和 `keywords: [a, b]` 两种写法：两种都是
// 常见手写形式，为此报一个解析错误、让整个 skill 加载失败不值当。
type skillKeyList []string

func (l *skillKeyList) UnmarshalYAML(node *yaml.Node) error {
	var list []string
	if err := node.Decode(&list); err == nil {
		*l = cleanSkillKeywords(list)
		return nil
	}
	var single string
	if err := node.Decode(&single); err != nil {
		return err
	}
	*l = cleanSkillKeywords(strings.Split(single, ","))
	return nil
}

func cleanSkillKeywords(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		folded := strings.ToLower(value)
		if seen[folded] {
			continue
		}
		seen[folded] = true
		out = append(out, value)
	}
	return out
}

// LoadSkills scans configured roots for local SKILL.md skill folders.
func LoadSkills(roots []string) ([]SkillMetadata, error) {
	var skills []SkillMetadata
	var errs []string
	seen := map[string]bool{}
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		info, err := os.Stat(root)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			errs = append(errs, fmt.Sprintf("%s: %v", root, err))
			continue
		}
		if !info.IsDir() {
			continue
		}
		if filepath.Base(root) == skillFileName {
			if skill, err := parseSkill(root); err == nil {
				if !seen[skill.Path] {
					seen[skill.Path] = true
					skills = append(skills, skill)
				}
			} else {
				errs = append(errs, fmt.Sprintf("%s: %v", root, err))
			}
			continue
		}
		if direct := filepath.Join(root, skillFileName); fileExists(direct) {
			if skill, err := parseSkill(direct); err == nil {
				if !seen[skill.Path] {
					seen[skill.Path] = true
					skills = append(skills, skill)
				}
			} else {
				errs = append(errs, fmt.Sprintf("%s: %v", direct, err))
			}
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", root, err))
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			path := filepath.Join(root, entry.Name(), skillFileName)
			if !fileExists(path) {
				continue
			}
			skill, err := parseSkill(path)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", path, err))
				continue
			}
			if !seen[skill.Path] {
				seen[skill.Path] = true
				skills = append(skills, skill)
			}
		}
	}
	sort.Slice(skills, func(i, j int) bool {
		if skills[i].Name == skills[j].Name {
			return skills[i].Path < skills[j].Path
		}
		return skills[i].Name < skills[j].Name
	})
	if len(errs) > 0 {
		return skills, errors.New(strings.Join(errs, "; "))
	}
	return skills, nil
}

func parseSkill(path string) (SkillMetadata, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return SkillMetadata{}, err
	}
	frontmatter, err := parseSkillFrontmatter(string(body))
	if err != nil {
		return SkillMetadata{}, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return SkillMetadata{}, err
	}
	skill := SkillMetadata{
		Name:             strings.TrimSpace(frontmatter.Name),
		Description:      strings.TrimSpace(frontmatter.Description),
		ShortDescription: strings.TrimSpace(frontmatter.Metadata.ShortDescription),
		Keywords:         append(append([]string(nil), frontmatter.Keywords...), frontmatter.Metadata.Keywords...),
		Path:             abs,
	}
	skill.Keywords = cleanSkillKeywords(skill.Keywords)
	skill.Bundled = skillFolderHasResources(filepath.Dir(abs))
	if metadataBody, readErr := os.ReadFile(filepath.Join(filepath.Dir(abs), skillInstallMetadataName)); readErr == nil {
		var installed skillInstallMetadata
		if json.Unmarshal(metadataBody, &installed) == nil {
			skill.Source = strings.TrimSpace(installed.Source)
			skill.Managed = installed.Managed
		}
	}
	if skill.Name == "" {
		return SkillMetadata{}, errors.New("missing skill name")
	}
	if skill.Description == "" {
		return SkillMetadata{}, errors.New("missing skill description")
	}
	return skill, nil
}

// skillFolderHasResources 判断 skill 目录里除正文和安装元数据外还有没有别的文件。
func skillFolderHasResources(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == skillFileName || name == skillInstallMetadataName {
			continue
		}
		return true
	}
	return false
}

// skillFilesMaxListed 限制「附带文件」列多少个；插件目录里偶尔有成百上千个文件。
const skillFilesMaxListed = 30

// listSkillBundledFiles 列出 skill 目录里除 SKILL.md 和内部元数据以外的相对文件路径。
func listSkillBundledFiles(dir string, maxCollect int) (files []string, total int) {
	_ = filepath.WalkDir(dir, func(full string, entry fs.DirEntry, err error) error {
		if err != nil || full == dir {
			return nil
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || name == "node_modules" || name == "__pycache__" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		rel, relErr := filepath.Rel(dir, full)
		if relErr != nil || rel == skillFileName || rel == skillInstallMetadataName {
			return nil
		}
		total++
		if maxCollect <= 0 || len(files) < maxCollect {
			files = append(files, filepath.ToSlash(rel))
		}
		if maxCollect > 0 && total > 500 {
			return filepath.SkipAll
		}
		return nil
	})
	sort.Strings(files)
	return files, total
}

// skillFilesNote 列出 skill 目录里 SKILL.md 之外的文件（相对路径），给 read_skill 的 path 和 run_skill_script 用。
// 跳过隐藏文件和安装元数据，不跟符号链接；没有别的文件时返回空串。
func skillFilesNote(dir string) string {
	files, total := listSkillBundledFiles(dir, skillFilesMaxListed)
	if total == 0 {
		return ""
	}
	note := "这个 skill 附带的文件（文字资料用 read_skill 的 path 读，脚本用 run_skill_script 执行）：" + strings.Join(files, "、")
	switch {
	case total > 500:
		note += " 等，共 500 个以上"
	case total > len(files):
		note += fmt.Sprintf(" 等，共 %d 个", total)
	}
	return note
}

func parseSkillFrontmatter(markdown string) (skillFrontmatter, error) {
	trimmed := strings.TrimLeft(markdown, "\ufeff\r\n\t ")
	if !strings.HasPrefix(trimmed, "---") {
		return skillFrontmatter{}, errors.New("missing YAML frontmatter")
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) < 3 {
		return skillFrontmatter{}, errors.New("incomplete YAML frontmatter")
	}
	var yamlLines []string
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			var frontmatter skillFrontmatter
			if err := yaml.Unmarshal([]byte(strings.Join(yamlLines, "\n")), &frontmatter); err != nil {
				return skillFrontmatter{}, err
			}
			return frontmatter, nil
		}
		yamlLines = append(yamlLines, lines[i])
	}
	return skillFrontmatter{}, errors.New("unterminated YAML frontmatter")
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// RenderSkillsCatalog 渲染 skills 目录：名称加用途，不含正文，也不含磁盘路径。
//
// 这份目录按会话变——skill 可以按机器人、按群分档开放，装一个卸一个也会改它。放进
// 系统提示词就等于每换一个群、每装一个 skill 都把整条 prompt 的前缀缓存作废，和
// 之前 loadedContracts 夹在中段是同一个坑。调用方把它挂在消息尾部的易变块里。
func RenderSkillsCatalog(skills []SkillMetadata, budget int) string {
	catalog, _ := renderSkillsCatalog(skills, budget)
	return catalog
}

// renderSkillsCatalog 额外返回正文真正写进去的那几份。IncludeBody 只是判定，正文
// 读不出来或超了预算就没有下发，「先 read_skill」的提示要按实际下发的算。
func renderSkillsCatalog(skills []SkillMetadata, budget int) (string, map[string]bool) {
	if len(skills) == 0 {
		return "", nil
	}
	if budget <= 0 {
		budget = DefaultSkillsListBudget
	}
	var builder strings.Builder
	builder.WriteString("## Skills（任务匹配或用户以 `$SkillName` 点名时，未展开正文的先调 `read_skill` 读全文；相对路径按返回的 `path` 目录解析）\n")
	var resident []SkillMetadata
	for _, skill := range skills {
		line := fmt.Sprintf("- %s: %s\n", skill.Name, skill.Description)
		if builder.Len()+len(line) > budget {
			builder.WriteString("- ...（超出预算已省略其余 skills）\n")
			break
		}
		builder.WriteString(line)
		if skill.IncludeBody {
			resident = append(resident, skill)
		}
	}
	// 常驻 skill 的正文直接跟在目录后面:用户把它配成常驻,就是因为「要用时再读」
	// 在长上下文里读不到。正文在这里给全,模型不必再 read_skill。
	remaining := ResidentSkillBodyBudget
	delivered := map[string]bool{}
	for _, skill := range resident {
		body := strings.TrimSpace(skillBody(skill))
		if body == "" {
			continue
		}
		if len(body) > remaining {
			builder.WriteString(fmt.Sprintf("\n### %s (resident, body too long)\nCall `read_skill` with %q: it is marked resident but its body did not fit the budget.\n", skill.Name, skill.Name))
			continue
		}
		remaining -= len(body)
		delivered[skill.Name] = true
		builder.WriteString("\n### Resident skill: " + skill.Name + "\n")
		builder.WriteString("Its full `SKILL.md` follows; do not call `read_skill` for it.\n")
		if (skill.Content == "" || filepath.IsAbs(skill.Path)) && skill.Path != "" {
			if note := skillFilesNote(filepath.Dir(skill.Path)); note != "" {
				builder.WriteString(note + "\n")
			}
		}
		builder.WriteString("\n")
		builder.WriteString(body)
		builder.WriteString("\n")
	}
	return strings.TrimSpace(builder.String()), delivered
}

// withSkillAudience 给不是人人能用的 skill 在简介后面注明对谁开放，并且不让它的正文进
// 目录后面的常驻段：那一段对谁都是同一份，用不了的人不该读到正文。能用的人要正文时
// 走尾部（renderTriggeredSkillBodies）。
func withSkillAudience(skills []SkillMetadata, audience map[string]string) []SkillMetadata {
	if len(audience) == 0 {
		return skills
	}
	out := make([]SkillMetadata, len(skills))
	for i, skill := range skills {
		if note := audience[skill.Name]; note != "" {
			skill.Description = strings.TrimSpace(skill.Description) + "〔" + note + "〕"
			skill.IncludeBody = false
		}
		out[i] = skill
	}
	return out
}

// residentSkillsOnly 只保留常驻 skill 的正文开关：目录和常驻正文进历史之前的稳定段，
// 关键词命中的正文由 renderTriggeredSkillBodies 放进尾部。
func residentSkillsOnly(skills []SkillMetadata) []SkillMetadata {
	out := make([]SkillMetadata, len(skills))
	for i, skill := range skills {
		if skill.Resident == nil {
			skill.IncludeBody = false
		}
		out[i] = skill
	}
	return out
}

// renderTriggeredSkillBodies 给出本轮按关键词命中、还没在常驻段里给过的 skill 正文。
// delivered 会被补上这些名字，供显式点名提示判断是否已经给了正文。
func renderTriggeredSkillBodies(skills []SkillMetadata, delivered map[string]bool) string {
	var builder strings.Builder
	remaining := ResidentSkillBodyBudget
	for _, skill := range skills {
		if skill.Resident != nil || !skill.IncludeBody || delivered[skill.Name] {
			continue
		}
		body := strings.TrimSpace(skillBody(skill))
		if body == "" || len(body) > remaining {
			continue
		}
		remaining -= len(body)
		delivered[skill.Name] = true
		builder.WriteString("### Skill matched this turn: " + skill.Name + "\n")
		builder.WriteString("Its full `SKILL.md` follows; do not call `read_skill` for it.\n")
		if (skill.Content == "" || filepath.IsAbs(skill.Path)) && skill.Path != "" {
			if note := skillFilesNote(filepath.Dir(skill.Path)); note != "" {
				builder.WriteString(note + "\n")
			}
		}
		builder.WriteString("\n")
		builder.WriteString(body)
		builder.WriteString("\n\n")
	}
	return strings.TrimSpace(builder.String())
}

// skillBody 返回 SKILL.md 正文；内嵌 skill 自带正文,本地 skill 现读。读不出来就当
// 没有正文,目录行仍在,模型还能走 read_skill。
func skillBody(skill SkillMetadata) string {
	if skill.Content != "" {
		return skill.Content
	}
	if skill.Path == "" {
		return ""
	}
	data, err := os.ReadFile(skill.Path)
	if err != nil {
		return ""
	}
	return string(data)
}

// SelectSkillBodies 决定这一轮哪些 skill 的正文随请求下发，返回带 IncludeBody 的副本。
//
// 档位优先于关键词：用户把一个 skill 按到「常驻」或「按需」就是不想再让它自己变。
// 没配过档位的按 SKILL.md 自己声明的 keywords 判定——命中就带正文。用户点名 $skill
// 时同样带上，省掉一次「先 read_skill 再动手」的往返。
//
// 判定放在运行时，而不是让模型自己决定要不要 read_skill：上下文一长模型就是不去读
// 那一步，写得再细的 skill 也等于没有。
func SelectSkillBodies(skills []SkillMetadata, scanned string) []SkillMetadata {
	if len(skills) == 0 {
		return nil
	}
	out := make([]SkillMetadata, 0, len(skills))
	for _, skill := range skills {
		if skill.Resident != nil {
			skill.IncludeBody = *skill.Resident
			out = append(out, skill)
			continue
		}
		skill.IncludeBody = skillMatchesScan(skill, scanned)
		out = append(out, skill)
	}
	return out
}

// skillMatchesScan 做大小写不敏感的子串匹配，不按整词。整词匹配对中文是错的——
// 中文不用空格分词，「点歌」在「帮我点歌」里就不是一个独立的词。
func skillMatchesScan(skill SkillMetadata, scanned string) bool {
	scanned = strings.TrimSpace(scanned)
	if scanned == "" {
		return false
	}
	if hasExplicitSkillMention(scanned, skill.Name) {
		return true
	}
	folded := strings.ToLower(scanned)
	for _, keyword := range skill.Keywords {
		if keyword = strings.ToLower(strings.TrimSpace(keyword)); keyword != "" && strings.Contains(folded, keyword) {
			return true
		}
	}
	return false
}

// SkillScanText 取最近 depth 条用户消息拼成关键词扫描文本。
//
// 只扫最近几条，不扫整段历史：一个很久以前提过一次的词不该让这份正文从此每轮都在。
func SkillScanText(messages []llm.Message, depth int) string {
	if depth <= 0 {
		depth = DefaultSkillTriggerScanDepth
	}
	var parts []string
	for index := len(messages) - 1; index >= 0 && len(parts) < depth; index-- {
		if messages[index].Role != llm.RoleUser {
			continue
		}
		if text := strings.TrimSpace(messages[index].Content); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

func SelectExplicitSkills(skills []SkillMetadata, text string) []SkillMetadata {
	if strings.TrimSpace(text) == "" || len(skills) == 0 {
		return nil
	}
	var selected []SkillMetadata
	for _, skill := range skills {
		if hasExplicitSkillMention(text, skill.Name) {
			selected = append(selected, skill)
		}
	}
	return selected
}

// hasExplicitSkillMention 认 `$名字`，前后紧挨着名字字符的不算（$demo 不命中
// $demo-skill）。边界只看 ASCII：中文不用空格分词，「用$music帮我点歌」里 music
// 后面紧跟汉字也是点名。以前按字节取前后字符，汉字的 UTF-8 首字节被当成 å、ç 这类
// 拉丁字母，后面接中文的点名一律落空。
func hasExplicitSkillMention(text, name string) bool {
	if name == "" {
		return false
	}
	pattern := regexp.MustCompile(`\$` + regexp.QuoteMeta(name))
	matches := pattern.FindAllStringIndex(text, -1)
	for _, match := range matches {
		before, _ := utf8.DecodeLastRuneInString(text[:match[0]])
		after, _ := utf8.DecodeRuneInString(text[match[1]:])
		if !isSkillNameRune(before) && !isSkillNameRune(after) {
			return true
		}
	}
	return false
}

func isSkillNameRune(r rune) bool {
	return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-')
}

type SkillTools struct {
	Read *SkillsReadTool
	Run  *SkillsRunScriptTool
}

func NewSkillTools(skills []SkillMetadata) SkillTools {
	copied := append([]SkillMetadata(nil), skills...)
	return newLiveSkillTools(func() []SkillMetadata {
		return append([]SkillMetadata(nil), copied...)
	})
}

func newLiveSkillTools(provider func() []SkillMetadata) SkillTools {
	return newLiveSkillToolsWithConfig(provider, Config{})
}

func newLiveSkillToolsWithConfig(provider func() []SkillMetadata, cfg Config) SkillTools {
	tools := SkillTools{
		Read: &SkillsReadTool{provider: provider},
	}
	if !cfg.SkillScriptsDisabled {
		tools.Run = &SkillsRunScriptTool{provider: provider, cfg: cfg}
	}
	return tools
}

type SkillsReadTool struct {
	provider func() []SkillMetadata
	// locked 报告某份 skill 是不是目录里有、当前发言者却用不了，见 ToolRegistry.SetSkillAudience。
	locked func(name string) (audience string, locked bool)
}

func (t *SkillsReadTool) Name() string {
	return "read_skill"
}

// 读本地 SKILL.md。按需加载本来就多花一次往返（先读、再照着做），再扣一格预算就是
// 双重惩罚——和 tools_load 同一个理由。
func (t *SkillsReadTool) Introspection(map[string]any) bool { return true }

func (t *SkillsReadTool) Description() string {
	return "读取某个 skill 的 SKILL.md，用法和 read 一样：按行读，没读完给续读 offset。从头读而一页放不下时附章节目录（标题带行号）；" +
		"query 搜关键词，返回命中的行号和所在章节。path 读同一个 skill 目录里的其他文件（references/、示例等）。"
}

func (t *SkillsReadTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"name"}, map[string]any{
		"name":        toolStringParam("skill 名称"),
		"path":        toolStringParam("skill 目录里的相对路径，可选；不填读 SKILL.md"),
		"offset":      toolIntParam("起始行，从 1 起"),
		"limit":       toolIntParam("最多行数，可选；不填时读到单次结果上限为止"),
		"char_offset": toolIntParam("单行超过上限时，从 offset 那一行的第几个字接着读（从 0 起），照结果里给的填"),
		"query":       toolStringParam("在 SKILL.md 里搜索，不区分大小写；多个词用空格隔开，优先列同一行全有的，凑不到就列含部分词的行"),
	})
}

func (t *SkillsReadTool) Run(ctx context.Context, input map[string]any) (string, error) {
	name := stringFromInput(input, "name")
	if name == "" {
		return "", errors.New("name is required")
	}
	for _, skill := range t.skills() {
		if skill.Name == name {
			return readSkill(ctx, skill, input)
		}
	}
	if t.locked != nil {
		if audience, locked := t.locked(name); locked {
			if audience == "" {
				audience = "没有对当前发言者开放"
			}
			return "", fmt.Errorf("skill %q %s，当前发言者不能用；不要重试，也不要凭目录里的一句简介去执行它", name, audience)
		}
	}
	return "", fmt.Errorf("skill %q not found", name)
}

func (t *SkillsReadTool) skills() []SkillMetadata {
	if t == nil || t.provider == nil {
		return nil
	}
	return t.provider()
}

// readSkill 读 skill 的正文或目录里的其他文件。翻页交给 read 的同一套实现：SKILL.md 用
// readTextPage 读（内置 skill 和插件 skill 的正文在内存里，不一定和磁盘一致）；其他文件
// 用一个以 skill 目录为根的 read，越界、符号链接和二进制的处理都和 read 一样。
func readSkill(ctx context.Context, skill SkillMetadata, input map[string]any) (string, error) {
	rel := strings.TrimSpace(stringFromInput(input, "path"))
	if rel != "" && path.Clean(filepath.ToSlash(rel)) != skillFileName {
		if skill.Content != "" && !filepath.IsAbs(skill.Path) {
			return "", fmt.Errorf("skill %q 是内置的，目录里没有别的文件", skill.Name)
		}
		root := filepath.Dir(skill.Path)
		// 先自己看一眼：不存在或是目录时，read 的报错会让人去用 find_files、说「工作目录」，
		// 群友既没有那个工具，这里也不是工作目录。改成直接列出这个 skill 有哪些文件。
		if full, err := safePath(root, rel); err != nil {
			return "", err
		} else if info, statErr := os.Stat(full); statErr != nil || info.IsDir() {
			return "", fmt.Errorf("skill %s 里没有 %s 这个文件。%s", skill.Name, rel, skillFilesNote(root))
		}
		reader := &ReadFileTool{root: root}
		out, err := reader.Run(ctx, map[string]any{"path": rel, "offset": input["offset"], "limit": input["limit"], "char_offset": input["char_offset"]})
		if err == nil && len(reader.ToolResultParts("")) > 0 {
			return "", fmt.Errorf("%s 是图片，read_skill 只读文字", rel)
		}
		return out, err
	}
	content := skill.Content
	if content == "" {
		body, err := os.ReadFile(skill.Path)
		if err != nil {
			return "", err
		}
		content = string(body)
	}
	budget := toolBudget(ctx)
	header := fmt.Sprintf("skill %s：%s\n", skill.Name, skill.Path)
	if query := strings.TrimSpace(stringFromInput(input, "query")); query != "" {
		out, err := searchSkill(content, query, budget-utf8.RuneCountInString(header))
		return header + out, err
	}
	offset := max(intFromInput(input, "offset", 0), 0)
	charOffset := max(intFromInput(input, "char_offset", 0), 0)
	if offset <= 1 && charOffset == 0 {
		// 从头读（模型常显式带 offset=1）时，告诉它目录里还附带了哪些文件，不然只能瞎猜 path。
		if skill.Content == "" || filepath.IsAbs(skill.Path) {
			if note := skillFilesNote(filepath.Dir(skill.Path)); note != "" {
				header += note + "\n"
			}
		}
		if utf8.RuneCountInString(header)+utf8.RuneCountInString(content)+200 > budget {
			// 一页放不下：先给章节目录，模型照行号跳，不必一页页翻。
			header += skillOutline(content)
		}
	}
	page, err := readTextPage(strings.NewReader(content), skillFileName, max(offset, 1), max(intFromInput(input, "limit", 0), 0),
		charOffset, max(budget-utf8.RuneCountInString(header), 1000))
	if err != nil {
		return "", err
	}
	return header + page, nil
}
