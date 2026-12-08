// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// repositoryWatchReleaseNotesBody 拼一份像真实更新说明的 Markdown：开头一段摘要，
// 标题、加粗、列表、嵌套列表、链接、HTML 注释和成段空行都有，再用重复的条目把
// 长度撑过旧的 4000 字读取上限，末尾放一句能认出来的收尾。
func repositoryWatchReleaseNotesBody() string {
	var b strings.Builder
	b.WriteString("v1.2.0 是一次修订版，主线有两条。\r\n\r\n")
	b.WriteString("<!-- 发布脚本的内部注释，不该出现在群里 -->\n")
	b.WriteString("## 新增功能\n\n")
	b.WriteString("- **群聊顺口接话。** 没点名也会接一句。\n")
	b.WriteString("  - 子项说明保留缩进。\n")
	b.WriteString("- 详见 [使用说明](https://github.com/acme/demo/blob/main/docs/usage.md)。\n\n\n")
	b.WriteString("## 优化改进\n\n")
	for i := 0; i < 120; i++ {
		b.WriteString("- 第一百二十项以内的普通改进条目，用来把正文撑到几千字以上。\n")
	}
	b.WriteString("\n完整对比：v1.1.0...v1.2.0 收尾句")
	return b.String()
}

func repositoryWatchReleaseNotesChange(t *testing.T) repositoryWatchChange {
	t.Helper()
	f, p := newRepositoryCursorFixture(t)
	at := time.Date(2026, 12, 8, 16, 15, 59, 0, time.UTC)
	f.set("/repos/acme/demo/releases", []any{
		map[string]any{
			"tag_name": "v1.2.0", "id": 2, "name": "Demo v1.2.0", "published_at": at,
			"html_url": "https://github.com/acme/demo/releases/tag/v1.2.0",
			"body":     repositoryWatchReleaseNotesBody(),
		},
		map[string]any{"tag_name": "v1.1.0", "id": 1, "name": "Demo v1.1.0", "published_at": at.AddDate(0, 0, -7)},
	})
	cursor := repositoryWatchSnapshot{ReleaseTag: "v1.1.0", ReleasePublishedAt: at.AddDate(0, 0, -7), ReleaseID: 1}
	releases, _, err := p.fetchReleases(context.Background(), "acme/demo", cursor, repositoryWatchSelection{}, nil)
	if err != nil || len(releases) != 1 {
		t.Fatalf("fetch releases = %v err=%v", releases, err)
	}
	if got := utf8.RuneCountInString(releases[0].Body); got <= 4000 {
		t.Fatalf("release body should be read in full, got %d runes", got)
	}
	return repositoryWatchChange{Repository: "acme/demo", Releases: releases}
}

var repositoryWatchPublicItem = Reminder{Kind: ReminderKindRepositoryWatch, Repository: "acme/demo", RepositoryPrivate: boolPointer(false)}

// 默认设置下，Release 推送在链接下面带上完整更新说明：Markdown 降成纯文本，段落、
// 列表和链接都在，空行和 HTML 注释去掉；整条过长时由通知分条按长度拆开，拆完拼回
// 去一字不少。
func TestRepositoryWatchReleasePushIncludesFullNotesByDefault(t *testing.T) {
	change := repositoryWatchReleaseNotesChange(t)
	message, _ := (&Runtime{}).renderRepositoryWatchDelivery(repositoryWatchPublicItem, change, SettingValues{})

	head := "GitHub 动态：acme/demo\nRelease v1.2.0\n发布于 " + formatRepositoryWatchTime(change.Releases[0].PublishedAt) +
		"\nhttps://github.com/acme/demo/releases/tag/v1.2.0\nv1.2.0 是一次修订版，主线有两条。\n新增功能\n1. 群聊顺口接话。 没点名也会接一句。\n  - 子项说明保留缩进。\n"
	if !strings.HasPrefix(message, head) {
		t.Fatalf("release push head mismatch:\n%s", truncateRunes(message, 400))
	}
	for _, want := range []string{
		"使用说明 (https://github.com/acme/demo/blob/main/docs/usage.md)",
		"\n优化改进\n1. 第一百二十项以内",
		"\n120. 第一百二十项以内",
		"完整对比：v1.1.0...v1.2.0 收尾句",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("release push missing %q", want)
		}
	}
	for _, leaked := range []string{"##", "**", "<!--", "内部注释", "\n\n", "\r"} {
		if strings.Contains(message, leaked) {
			t.Fatalf("release push should not contain %q", leaked)
		}
	}

	chunks := splitReply(message, notificationChunkSize)
	if len(chunks) < 2 {
		t.Fatalf("long release notes should be split into several messages, got %d", len(chunks))
	}
	for index, chunk := range chunks {
		if n := utf8.RuneCountInString(chunk); n > notificationChunkSize {
			t.Fatalf("chunk %d has %d runes, over %d", index, n, notificationChunkSize)
		}
	}
	if !strings.HasSuffix(chunks[len(chunks)-1], "收尾句") {
		t.Fatalf("last chunk should end with the release notes tail: %q", chunks[len(chunks)-1])
	}
}

// 关掉开关只推版本号、时间和链接；设了字数上限就在整行处截断并指去 Release 页面。
func TestRepositoryWatchReleaseNotesSettings(t *testing.T) {
	change := repositoryWatchReleaseNotesChange(t)
	runtime := &Runtime{}

	off, _ := runtime.renderRepositoryWatchDelivery(repositoryWatchPublicItem, change, SettingValues{repositoryWatchSettingReleaseNotes: false})
	if !strings.HasSuffix(off, "\nhttps://github.com/acme/demo/releases/tag/v1.2.0") || strings.Contains(off, "主线有两条") {
		t.Fatalf("notes disabled should end at the link:\n%s", off)
	}

	limited, _ := runtime.renderRepositoryWatchDelivery(repositoryWatchPublicItem, change, SettingValues{repositoryWatchSettingReleaseNotesLimit: float64(60)})
	if !strings.HasSuffix(limited, "\nv1.2.0 是一次修订版，主线有两条。\n新增功能\n1. 群聊顺口接话。 没点名也会接一句。\n……（更新说明较长，完整内容见 Release 页面）") {
		t.Fatalf("limited notes should cut at a whole line:\n%s", limited)
	}
}

// 打码推送不附更新说明（正文里满是 @作者和链接）；跟评参考资料仍带着，但只取前
// 4000 字，不把几万字塞进提示词。
func TestRepositoryWatchReleaseNotesMaskedAndReference(t *testing.T) {
	change := repositoryWatchReleaseNotesChange(t)
	runtime := &Runtime{}

	masked := Reminder{Kind: ReminderKindRepositoryWatch, Repository: "acme/demo", RepositoryPrivate: boolPointer(true)}
	message, reference := runtime.renderRepositoryWatchDelivery(masked, change, SettingValues{})
	if strings.Contains(message, "主线有两条") || strings.Contains(message, "github.com") {
		t.Fatalf("masked push should not include release notes:\n%s", message)
	}
	if !strings.Contains(reference, "Release v1.2.0 更新说明：\nv1.2.0 是一次修订版") {
		t.Fatalf("reference should still carry release notes:\n%s", truncateRunes(reference, 400))
	}
	if strings.Contains(reference, "收尾句") {
		t.Fatal("reference release notes should be capped")
	}

	_, publicReference := runtime.renderRepositoryWatchDelivery(repositoryWatchPublicItem, change, SettingValues{})
	section := publicReference[strings.Index(publicReference, "更新说明：\n")+len("更新说明：\n"):]
	if n := utf8.RuneCountInString(section); n > repositoryWatchReferenceBodyMaxRunes+len("...") {
		t.Fatalf("reference release notes = %d runes, want <= %d", n, repositoryWatchReferenceBodyMaxRunes)
	}
}
