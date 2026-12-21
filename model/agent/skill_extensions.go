// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SuInk/diana/model/netguard"
)

const (
	maxSkillDownloadBytes = 8 << 20
	maxSkillFiles         = 256
	maxSkillFileBytes     = 2 << 20
)

var (
	managedSkillNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	extensionPathLocks      sync.Map
)

type SkillsInstallTool struct {
	manager *ExtensionManager
}

func (t *SkillsInstallTool) Name() string { return "install_skill" }

func (t *SkillsInstallTool) Description() string {
	return `安装受 Diana 管理的 Skill 并刷新能力目录。首次调用被拒，讲清要装什么，用户在后续消息同意后原样重发。`
}

func (t *SkillsInstallTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"content":      toolStringParam("完整 SKILL.md 内容，与 source_url 二选一"),
		"source_url":   toolStringParam("公开 SKILL.md 或 zip 地址，与 content 二选一"),
		"files":        map[string]any{"type": "object", "description": "可选附带文件映射（相对路径 -> UTF-8 文本内容），如 {\"scripts/run.py\": \"...\", \"references/guide.md\": \"...\"}"},
		"delete_files": toolStringArrayParam("覆盖已有 skill 时要删除的附带文件相对路径，可选"),
		"name":         toolStringParam("期望的 skill 名"),
		"subdir":       toolStringParam("zip 内的 skill 子目录"),
		"replace":      toolBoolParam("同名 skill 已存在时是否覆盖"),
	})
}

func (t *SkillsInstallTool) ExplicitUserRequestKind() string { return "skill" }

func (t *SkillsInstallTool) Run(ctx context.Context, input map[string]any) (string, error) {
	files, err := skillFilesMapFromInput(input["files"])
	if err != nil {
		return "", err
	}
	state, err := t.manager.installSkill(ctx, skillInstallRequest{
		Name:        stringFromInput(input, "name"),
		Content:     rawStringFromInput(input, "content"),
		SourceURL:   stringFromInput(input, "source_url"),
		Subdir:      stringFromInput(input, "subdir"),
		Replace:     boolFromInput(input, "replace", false),
		Files:       files,
		DeleteFiles: stringSliceFromInput(input, "delete_files"),
	})
	if err != nil {
		return "", err
	}
	body, err := json.MarshalIndent(map[string]any{
		"installed": state,
		"message":   "Skill 已安装并在当前 Agent 会话中生效。使用前请调用 read_skill 读取完整说明。",
	}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body), nil
}

type SkillsUninstallTool struct {
	manager *ExtensionManager
}

func (t *SkillsUninstallTool) Name() string { return "uninstall_skill" }

func (t *SkillsUninstallTool) Description() string {
	return `卸载 Diana 管理的 Skill，外部只读 Skill 不可卸载。首次调用被拒，讲清要卸什么，用户在后续消息同意后原样重发。`
}

func (t *SkillsUninstallTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"name"}, map[string]any{
		"name": toolStringParam("skill 名"),
	})
}

func (t *SkillsUninstallTool) ExplicitUserRequestKind() string { return "skill" }

func (t *SkillsUninstallTool) Run(_ context.Context, input map[string]any) (string, error) {
	name := stringFromInput(input, "name")
	if name == "" {
		return "", errors.New("name is required")
	}
	recoveryPath, err := t.manager.uninstallSkill(name)
	if err != nil {
		return "", err
	}
	body, err := json.MarshalIndent(map[string]any{
		"uninstalled":   name,
		"recovery_path": recoveryPath,
		"message":       "Skill 已从能力目录卸载；文件已移入本地回收目录。",
	}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body), nil
}

type skillInstallRequest struct {
	Name          string
	Content       string
	SourceURL     string
	ArchiveBase64 string
	Subdir        string
	Replace       bool
	Files         map[string]string
	DeleteFiles   []string
}

func (m *ExtensionManager) installSkill(ctx context.Context, req skillInstallRequest) (SkillMetadata, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.SourceURL = strings.TrimSpace(req.SourceURL)
	req.ArchiveBase64 = strings.TrimSpace(req.ArchiveBase64)
	req.Subdir = strings.TrimSpace(req.Subdir)
	hasContent := strings.TrimSpace(req.Content) != ""
	hasURL := req.SourceURL != ""
	hasArchive := req.ArchiveBase64 != ""
	sourcesCount := 0
	if hasContent {
		sourcesCount++
	}
	if hasURL {
		sourcesCount++
	}
	if hasArchive {
		sourcesCount++
	}
	if sourcesCount != 1 {
		if hasArchive || (sourcesCount > 1 && req.ArchiveBase64 != "") {
			return SkillMetadata{}, errors.New("provide exactly one of content, source_url, or archive_base64")
		}
		return SkillMetadata{}, errors.New("provide exactly one of content or source_url")
	}
	if req.Name != "" && !managedSkillNamePattern.MatchString(req.Name) {
		return SkillMetadata{}, errors.New("name must use only letters, numbers, dot, underscore, or hyphen")
	}

	var (
		packageBody []byte
		source      = "inline"
	)
	switch {
	case hasArchive:
		decoded, err := decodeSkillArchiveBase64(req.ArchiveBase64)
		if err != nil {
			return SkillMetadata{}, err
		}
		packageBody = decoded
		source = "upload:zip"
	case hasURL:
		body, err := downloadSkillPackage(ctx, req.SourceURL)
		if err != nil {
			return SkillMetadata{}, err
		}
		packageBody = body
		source = redactedSourceURL(req.SourceURL)
	default:
		packageBody = []byte(req.Content)
		if len(packageBody) > maxSkillFileBytes {
			return SkillMetadata{}, fmt.Errorf("SKILL.md exceeds %d bytes", maxSkillFileBytes)
		}
	}

	root := filepath.Clean(m.cfg.ManagedSkillRoot)
	lock := extensionPathLock(root)
	lock.Lock()
	defer lock.Unlock()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return SkillMetadata{}, err
	}
	staging, err := os.MkdirTemp(root, ".install-*")
	if err != nil {
		return SkillMetadata{}, err
	}
	defer os.RemoveAll(staging)
	payload := filepath.Join(staging, "payload")
	if err := os.MkdirAll(payload, 0o700); err != nil {
		return SkillMetadata{}, err
	}

	isArchive := isZipPackage(packageBody)
	if hasArchive && !isArchive {
		return SkillMetadata{}, errors.New("uploaded archive is not a valid zip package")
	}
	if isArchive {
		unpacked := filepath.Join(staging, "unpacked")
		if err := extractSkillArchive(packageBody, unpacked); err != nil {
			return SkillMetadata{}, err
		}
		sourceDir, err := selectSkillDirectory(unpacked, req.Subdir, req.Name)
		if err != nil {
			return SkillMetadata{}, err
		}
		if err := copySkillTree(sourceDir, payload); err != nil {
			return SkillMetadata{}, err
		}
	} else {
		if req.Subdir != "" {
			return SkillMetadata{}, errors.New("subdir is only valid for zip skill packages")
		}
		if err := os.WriteFile(filepath.Join(payload, skillFileName), packageBody, 0o600); err != nil {
			return SkillMetadata{}, err
		}
	}

	skill, err := parseSkill(filepath.Join(payload, skillFileName))
	if err != nil {
		return SkillMetadata{}, fmt.Errorf("invalid SKILL.md: %w", err)
	}
	if !managedSkillNamePattern.MatchString(skill.Name) {
		return SkillMetadata{}, errors.New("skill frontmatter name must use only letters, numbers, dot, underscore, or hyphen")
	}
	if req.Name != "" && req.Name != skill.Name {
		return SkillMetadata{}, fmt.Errorf("skill name %q does not match requested name %q", skill.Name, req.Name)
	}
	for _, builtin := range normalizeBuiltinSkills(m.cfg.BuiltinSkills) {
		if builtin.Name == skill.Name {
			return SkillMetadata{}, fmt.Errorf("skill %q is built into Diana and cannot be replaced", skill.Name)
		}
	}
	for _, reserved := range m.cfg.ReservedSkillNames {
		if reserved == skill.Name {
			return SkillMetadata{}, fmt.Errorf("skill %q is reserved by Diana and cannot be replaced", skill.Name)
		}
	}
	for _, existing := range m.Skills() {
		if existing.Name == skill.Name && !existing.Managed {
			return SkillMetadata{}, fmt.Errorf("skill %q is external/read-only and cannot be replaced", skill.Name)
		}
	}

	target := filepath.Join(root, skill.Name)
	targetExists := false
	if info, statErr := os.Stat(target); statErr == nil && info.IsDir() {
		targetExists = true
		if !req.Replace {
			return SkillMetadata{}, fmt.Errorf("skill %q already exists; set replace=true only when the user requested replacement", skill.Name)
		}
		if !managedSkillDirectory(target) {
			return SkillMetadata{}, fmt.Errorf("skill %q is not Diana-managed and cannot be replaced", skill.Name)
		}
		if !isArchive {
			if err := copyExistingSkillResources(target, payload); err != nil {
				return SkillMetadata{}, err
			}
			if prevSource := readSkillInstallSource(target); prevSource != "" && source == "inline" {
				source = prevSource
			}
		}
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return SkillMetadata{}, statErr
	}

	if err := applySkillBundledFileMutations(payload, req.Files, req.DeleteFiles); err != nil {
		return SkillMetadata{}, err
	}
	if err := validateSkillPayloadLimits(payload); err != nil {
		return SkillMetadata{}, err
	}
	// Re-parse so skill.Bundled reflects preserved/added/deleted files accurately.
	skill, err = parseSkill(filepath.Join(payload, skillFileName))
	if err != nil {
		return SkillMetadata{}, fmt.Errorf("invalid SKILL.md: %w", err)
	}

	metadataBody, err := json.MarshalIndent(skillInstallMetadata{
		Source:      source,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
		Managed:     true,
	}, "", "  ")
	if err != nil {
		return SkillMetadata{}, err
	}
	if err := os.WriteFile(filepath.Join(payload, skillInstallMetadataName), append(metadataBody, '\n'), 0o600); err != nil {
		return SkillMetadata{}, err
	}

	if targetExists {
		backup, err := moveSkillToTrash(root, target)
		if err != nil {
			return SkillMetadata{}, err
		}
		if err := os.Rename(payload, target); err != nil {
			_ = os.Rename(backup, target)
			return SkillMetadata{}, err
		}
	} else if err := os.Rename(payload, target); err != nil {
		return SkillMetadata{}, err
	}

	if err := m.reloadSkills(); err != nil {
		m.addWarning("skills: " + err.Error())
	}
	for _, installed := range m.Skills() {
		if installed.Name == skill.Name && installed.Managed {
			return installed, nil
		}
	}
	return SkillMetadata{}, fmt.Errorf("skill %q was written but could not be reloaded", skill.Name)
}

func (m *ExtensionManager) uninstallSkill(name string) (string, error) {
	name = strings.TrimSpace(name)
	var selected SkillMetadata
	for _, skill := range m.Skills() {
		if skill.Name == name {
			selected = skill
			break
		}
	}
	if selected.Name == "" {
		return "", fmt.Errorf("skill %q not found", name)
	}
	if !selected.Managed {
		return "", fmt.Errorf("skill %q is external/read-only and cannot be uninstalled", name)
	}
	root := filepath.Clean(m.cfg.ManagedSkillRoot)
	directory := filepath.Clean(filepath.Dir(selected.Path))
	if !pathWithinRoot(root, directory) || directory == root || !managedSkillDirectory(directory) {
		return "", errors.New("managed skill path validation failed")
	}
	lock := extensionPathLock(root)
	lock.Lock()
	recoveryPath, err := moveSkillToTrash(root, directory)
	lock.Unlock()
	if err != nil {
		return "", err
	}
	if err := m.reloadSkills(); err != nil {
		m.addWarning("skills: " + err.Error())
	}
	return recoveryPath, nil
}

func downloadSkillPackage(ctx context.Context, sourceURL string) ([]byte, error) {
	if err := netguard.ValidatePublicURL(ctx, sourceURL); err != nil {
		return nil, fmt.Errorf("skill source URL rejected: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Diana-Agent-Skill-Installer/1.0")
	resp, err := netguard.NewPublicHTTPClient(30 * time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8<<10))
		return nil, fmt.Errorf("skill source returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSkillDownloadBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxSkillDownloadBytes {
		return nil, fmt.Errorf("skill package exceeds %d bytes", maxSkillDownloadBytes)
	}
	return body, nil
}

func isZipPackage(body []byte) bool {
	return len(body) >= 4 && bytes.Equal(body[:4], []byte{'P', 'K', 3, 4})
}

func extractSkillArchive(body []byte, destination string) error {
	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return fmt.Errorf("invalid skill zip: %w", err)
	}
	if len(reader.File) > maxSkillFiles {
		return fmt.Errorf("skill package contains more than %d files", maxSkillFiles)
	}
	if err := os.MkdirAll(destination, 0o700); err != nil {
		return err
	}
	total := int64(0)
	for _, item := range reader.File {
		name := filepath.Clean(filepath.FromSlash(item.Name))
		if name == "." || filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("unsafe skill archive path %q", item.Name)
		}
		if item.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("skill archive symlink %q is not allowed", item.Name)
		}
		target := filepath.Join(destination, name)
		if !pathWithinRoot(destination, target) {
			return fmt.Errorf("unsafe skill archive path %q", item.Name)
		}
		if item.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			continue
		}
		if item.UncompressedSize64 > maxSkillFileBytes {
			return fmt.Errorf("skill file %q exceeds %d bytes", item.Name, maxSkillFileBytes)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		source, err := item.Open()
		if err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if item.Mode().Perm()&0o111 != 0 {
			mode = 0o700
		}
		output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			_ = source.Close()
			return err
		}
		written, copyErr := io.Copy(output, io.LimitReader(source, maxSkillFileBytes+1))
		closeErr := output.Close()
		_ = source.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if written > maxSkillFileBytes {
			return fmt.Errorf("skill file %q exceeds %d bytes", item.Name, maxSkillFileBytes)
		}
		total += written
		if total > maxSkillDownloadBytes {
			return fmt.Errorf("expanded skill package exceeds %d bytes", maxSkillDownloadBytes)
		}
	}
	return nil
}

func selectSkillDirectory(root, subdir, expectedName string) (string, error) {
	if subdir != "" {
		cleaned := filepath.Clean(filepath.FromSlash(subdir))
		if filepath.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
			return "", errors.New("subdir must remain inside the skill package")
		}
		selected := filepath.Join(root, cleaned)
		if !pathWithinRoot(root, selected) || !fileExists(filepath.Join(selected, skillFileName)) {
			return "", fmt.Errorf("subdir %q does not contain SKILL.md", subdir)
		}
		return selected, nil
	}
	var candidates []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && entry.Name() == skillFileName {
			candidates = append(candidates, filepath.Dir(path))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if expectedName != "" {
		for _, candidate := range candidates {
			skill, parseErr := parseSkill(filepath.Join(candidate, skillFileName))
			if parseErr == nil && skill.Name == expectedName {
				return candidate, nil
			}
		}
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	if len(candidates) == 0 {
		return "", errors.New("skill package does not contain SKILL.md")
	}
	return "", errors.New("skill package contains multiple skills; provide name or subdir")
}

func copySkillTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("skill symlink %q is not allowed", relative)
		}
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(body) > maxSkillFileBytes {
			return fmt.Errorf("skill file %q exceeds %d bytes", relative, maxSkillFileBytes)
		}
		mode := os.FileMode(0o600)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o700
		}
		return os.WriteFile(target, body, mode)
	})
}

func moveSkillToTrash(root, target string) (string, error) {
	trash := filepath.Join(root, ".trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return "", err
	}
	name := filepath.Base(target) + "-" + time.Now().UTC().Format("20060102T150405.000000000")
	recoveryPath := filepath.Join(trash, name)
	if err := os.Rename(target, recoveryPath); err != nil {
		return "", err
	}
	return recoveryPath, nil
}

func managedSkillDirectory(directory string) bool {
	body, err := os.ReadFile(filepath.Join(directory, skillInstallMetadataName))
	if err != nil {
		return false
	}
	var metadata skillInstallMetadata
	return json.Unmarshal(body, &metadata) == nil && metadata.Managed
}

func pathWithinRoot(root, path string) bool {
	root = filepath.Clean(root)
	path = filepath.Clean(path)
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func redactedSourceURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "remote"
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.User = nil
	return parsed.String()
}

func extensionPathLock(path string) *sync.Mutex {
	key := filepath.Clean(path)
	lock, _ := extensionPathLocks.LoadOrStore(key, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func skillFilesMapFromInput(raw any) (map[string]string, error) {
	if raw == nil {
		return nil, nil
	}
	switch typed := raw.(type) {
	case map[string]string:
		if len(typed) == 0 {
			return nil, nil
		}
		out := make(map[string]string, len(typed))
		for k, v := range typed {
			out[k] = v
		}
		return out, nil
	case map[string]any:
		if len(typed) == 0 {
			return nil, nil
		}
		out := make(map[string]string, len(typed))
		for k, v := range typed {
			str, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("files[%q] must be a string", k)
			}
			out[k] = str
		}
		return out, nil
	default:
		return nil, errors.New("files must be an object mapping relative file paths to text content")
	}
}

func decodeSkillArchiveBase64(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "data:") {
		if idx := strings.Index(trimmed, ";base64,"); idx >= 0 {
			trimmed = trimmed[idx+len(";base64,"):]
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid base64 skill archive: %w", err)
		}
	}
	if len(decoded) > maxSkillDownloadBytes {
		return nil, fmt.Errorf("skill package exceeds %d bytes", maxSkillDownloadBytes)
	}
	return decoded, nil
}

func cleanSkillBundledRelPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	trimmed = strings.TrimPrefix(trimmed, "./")
	if trimmed == "" || strings.HasPrefix(trimmed, "/") {
		return "", fmt.Errorf("invalid bundled skill file path %q", raw)
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("unsafe bundled skill file path %q", raw)
	}
	if cleaned == skillFileName || cleaned == skillInstallMetadataName {
		return "", fmt.Errorf("bundled file path %q is reserved", raw)
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." || seg == ".git" || strings.HasPrefix(seg, ".diana-") {
			return "", fmt.Errorf("invalid bundled skill file path %q", raw)
		}
	}
	return cleaned, nil
}

func copyExistingSkillResources(sourceDir, payloadDir string) error {
	return filepath.WalkDir(sourceDir, func(full string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == sourceDir {
			return nil
		}
		rel, err := filepath.Rel(sourceDir, full)
		if err != nil {
			return err
		}
		if rel == skillFileName || rel == skillInstallMetadataName {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		dst := filepath.Join(payloadDir, rel)
		if entry.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		if _, existsErr := os.Stat(dst); existsErr == nil {
			return nil
		}
		body, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if info, infoErr := entry.Info(); infoErr == nil && info.Mode().Perm()&0o111 != 0 {
			mode = 0o700
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		return os.WriteFile(dst, body, mode)
	})
}

func readSkillInstallSource(directory string) string {
	body, err := os.ReadFile(filepath.Join(directory, skillInstallMetadataName))
	if err != nil {
		return ""
	}
	var metadata skillInstallMetadata
	if json.Unmarshal(body, &metadata) != nil {
		return ""
	}
	return strings.TrimSpace(metadata.Source)
}

func applySkillBundledFileMutations(payloadDir string, files map[string]string, deleteFiles []string) error {
	for _, rawDel := range deleteFiles {
		cleaned, err := cleanSkillBundledRelPath(rawDel)
		if err != nil {
			return err
		}
		target, err := safePath(payloadDir, cleaned)
		if err != nil {
			return err
		}
		if info, statErr := os.Stat(target); statErr == nil && !info.IsDir() {
			if err := os.Remove(target); err != nil {
				return err
			}
			pruneEmptySkillDirs(payloadDir, filepath.Dir(target))
		}
	}

	if len(files) == 0 {
		return nil
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rawPath := range keys {
		cleaned, err := cleanSkillBundledRelPath(rawPath)
		if err != nil {
			return err
		}
		content := files[rawPath]
		data := []byte(content)
		if len(data) > maxSkillFileBytes {
			return fmt.Errorf("skill file %q exceeds %d bytes", cleaned, maxSkillFileBytes)
		}
		target := filepath.Join(payloadDir, filepath.FromSlash(cleaned))
		if !pathWithinRoot(payloadDir, target) {
			return fmt.Errorf("unsafe bundled skill file path %q", rawPath)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if isLikelyExecutableSkillFile(cleaned, content) {
			mode = 0o700
		}
		if err := os.WriteFile(target, data, mode); err != nil {
			return err
		}
	}
	return nil
}

func isLikelyExecutableSkillFile(cleanRel, content string) bool {
	if strings.HasPrefix(cleanRel, "scripts/") || strings.HasPrefix(strings.TrimPrefix(content, "\ufeff"), "#!") {
		return true
	}
	switch strings.ToLower(path.Ext(cleanRel)) {
	case ".py", ".sh", ".bash", ".zsh", ".js", ".mjs", ".cjs", ".ts", ".mts", ".ps1", ".rb", ".pl":
		return true
	}
	return false
}

func pruneEmptySkillDirs(root, dir string) {
	root = filepath.Clean(root)
	for cur := filepath.Clean(dir); cur != root && pathWithinRoot(root, cur); cur = filepath.Dir(cur) {
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > 0 {
			return
		}
		_ = os.Remove(cur)
	}
}

func validateSkillPayloadLimits(payloadDir string) error {
	var fileCount int
	var totalBytes int64
	return filepath.WalkDir(payloadDir, func(full string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == payloadDir || entry.IsDir() {
			return nil
		}
		fileCount++
		if fileCount > maxSkillFiles {
			return fmt.Errorf("skill package contains more than %d files", maxSkillFiles)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxSkillFileBytes {
			return fmt.Errorf("skill file %q exceeds %d bytes", entry.Name(), maxSkillFileBytes)
		}
		totalBytes += info.Size()
		if totalBytes > maxSkillDownloadBytes {
			return fmt.Errorf("expanded skill package exceeds %d bytes", maxSkillDownloadBytes)
		}
		return nil
	})
}

type SkillBundledFileEntry struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Editable bool   `json:"editable"`
}

func inspectSkillBundledFiles(skillDir string) []SkillBundledFileEntry {
	relPaths, _ := listSkillBundledFiles(skillDir, 0)
	if len(relPaths) == 0 {
		return nil
	}
	entries := make([]SkillBundledFileEntry, 0, len(relPaths))
	for _, rel := range relPaths {
		full := filepath.Join(skillDir, filepath.FromSlash(rel))
		info, err := os.Stat(full)
		if err != nil || info.IsDir() {
			continue
		}
		editable := info.Size() <= maxSkillFileBytes
		if editable && info.Size() > 0 {
			if f, openErr := os.Open(full); openErr == nil {
				head := make([]byte, 8<<10)
				n, _ := f.Read(head)
				_ = f.Close()
				editable = !looksBinaryContent(head[:n])
			}
		}
		entries = append(entries, SkillBundledFileEntry{
			Path:     rel,
			Size:     info.Size(),
			Editable: editable,
		})
	}
	return entries
}

func readSkillBundledFileForAdmin(skillDir, rawRel string) (map[string]any, error) {
	cleaned, err := cleanSkillBundledRelPath(rawRel)
	if err != nil {
		return nil, err
	}
	full, err := safePath(skillDir, cleaned)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(full)
	if err != nil || info.IsDir() {
		return nil, fmt.Errorf("文件 %s 不存在", cleaned)
	}
	if info.Size() > maxSkillFileBytes {
		return map[string]any{
			"path":     cleaned,
			"size":     info.Size(),
			"editable": false,
		}, nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	if looksBinaryContent(data) || !utf8.Valid(data) {
		return map[string]any{
			"path":     cleaned,
			"size":     info.Size(),
			"editable": false,
		}, nil
	}
	return map[string]any{
		"path":     cleaned,
		"size":     info.Size(),
		"editable": true,
		"content":  string(data),
	}, nil
}
