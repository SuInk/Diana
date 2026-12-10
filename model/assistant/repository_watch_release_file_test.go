// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// 一份撑过旧 4000 字读取上限的更新说明，末尾带一句能认出来的收尾。
func repositoryWatchLongReleaseBody() string {
	var b strings.Builder
	b.WriteString("v1.2.0 是一次修订版。\r\n\r\n## 新增功能\n\n- **群聊顺口接话。** 详见 [说明](https://github.com/acme/demo/blob/main/docs/usage.md)。\n\n## 优化改进\n\n")
	for i := 0; i < 150; i++ {
		b.WriteString("- 一条普通的改进条目，用来把正文撑到几千字以上。\n")
	}
	b.WriteString("\n完整对比：v1.1.0...v1.2.0 收尾句")
	return b.String()
}

var repositoryWatchPublicDemo = Reminder{
	ID: "watch-release", Kind: ReminderKindRepositoryWatch, Platform: "onebot",
	GroupID: "20005", OwnerID: "10001", Repository: "acme/demo", RepositoryPrivate: boolPointer(false),
	NotificationEnabled: true, WatchReleases: true, IntervalSeconds: 600,
}

// GitHub 返回的长正文要整段读进来，不能在读取时就截到 4000 字。
func TestRepositoryWatchReadsFullReleaseBody(t *testing.T) {
	f, p := newRepositoryCursorFixture(t)
	at := time.Date(2026, 12, 8, 16, 15, 59, 0, time.UTC)
	f.set("/repos/acme/demo/releases", []any{
		map[string]any{"tag_name": "v1.2.0", "id": 2, "published_at": at, "body": repositoryWatchLongReleaseBody()},
		map[string]any{"tag_name": "v1.1.0", "id": 1, "published_at": at.AddDate(0, 0, -7)},
	})
	cursor := repositoryWatchSnapshot{ReleaseTag: "v1.1.0", ReleasePublishedAt: at.AddDate(0, 0, -7), ReleaseID: 1}
	got, _, err := p.fetchReleases(context.Background(), "acme/demo", cursor, repositoryWatchSelection{}, nil)
	if err != nil || len(got) != 1 {
		t.Fatalf("fetch releases = %v err=%v", got, err)
	}
	if utf8.RuneCountInString(got[0].Body) <= 4000 || !strings.HasSuffix(got[0].Body, "收尾句") {
		t.Fatalf("release body should be read in full, got %d runes", utf8.RuneCountInString(got[0].Body))
	}
}

// 更新说明做成 .md 文件：文件名取仓库名和 tag，内容是标题、链接和原始 Markdown。
// 默认不发；打开设置后才做，打码推送、没有正文时也不做。
func TestRepositoryWatchReleaseFiles(t *testing.T) {
	on := SettingValues{repositoryWatchSettingReleaseNotesFile: true}
	body := repositoryWatchLongReleaseBody()
	change := repositoryWatchChange{Releases: []repositoryWatchRelease{
		{Tag: "v1.2.0", Name: "Demo v1.2.0", Body: body, URL: "https://github.com/acme/demo/releases/tag/v1.2.0"},
		{Tag: "v1.2.0-rc/1", Body: "  "},
	}}

	files := repositoryWatchReleaseFiles(repositoryWatchPublicDemo, change, on)
	if len(files) != 1 || files[0].Name != "demo-v1.2.0.md" {
		t.Fatalf("files = %#v", files)
	}
	content := string(files[0].Data)
	if !strings.HasPrefix(content, "# Demo v1.2.0\n\nhttps://github.com/acme/demo/releases/tag/v1.2.0\n\nv1.2.0 是一次修订版。\n\n## 新增功能\n\n- **群聊顺口接话。**") {
		t.Fatalf("file head = %q", truncateRunes(content, 200))
	}
	if !strings.HasSuffix(content, "收尾句\n") || strings.Contains(content, "\r") {
		t.Fatalf("file should keep the whole body with LF line endings")
	}

	unsafe := repositoryWatchReleaseFiles(repositoryWatchPublicDemo, repositoryWatchChange{Releases: []repositoryWatchRelease{{Tag: "v2.0.0-rc/1 测试", Body: "x"}}}, on)
	if len(unsafe) != 1 || unsafe[0].Name != "demo-v2.0.0-rc_1.md" {
		t.Fatalf("unsafe tag file = %#v", unsafe)
	}
	if got := repositoryWatchReleaseFiles(repositoryWatchPublicDemo, change, SettingValues{}); got != nil {
		t.Fatalf("release notes file should be off by default: %#v", got)
	}
	if got := repositoryWatchReleaseFiles(repositoryWatchPublicDemo, change, SettingValues{repositoryWatchSettingReleaseNotesFile: false}); got != nil {
		t.Fatalf("disabled setting should not build files: %#v", got)
	}
	masked := repositoryWatchPublicDemo
	masked.RepositoryPrivate = boolPointer(true)
	if got := repositoryWatchReleaseFiles(masked, change, on); got != nil {
		t.Fatalf("masked push should not build files: %#v", got)
	}
}

// 卡片本身不带正文；跟评参考资料带正文，但长说明只取前 12000 字。
func TestRepositoryWatchReleaseCardStaysShort(t *testing.T) {
	var long strings.Builder
	for long.Len() < 60000 {
		long.WriteString("- 很长的更新说明条目。\n")
	}
	change := repositoryWatchChange{Repository: "acme/demo", Releases: []repositoryWatchRelease{{Tag: "v1.2.0", Body: long.String() + "收尾句", URL: "https://github.com/acme/demo/releases/tag/v1.2.0"}}}
	message, reference := (&Runtime{}).renderRepositoryWatchDelivery(repositoryWatchPublicDemo, change, SettingValues{})
	if strings.Contains(message, "更新说明条目") || !strings.HasSuffix(message, "https://github.com/acme/demo/releases/tag/v1.2.0") {
		t.Fatalf("card should end at the release link:\n%s", message)
	}
	section := reference[strings.Index(reference, "更新说明：\n")+len("更新说明：\n"):]
	if n := utf8.RuneCountInString(section); n < 4000 || n > repositoryWatchReferenceReleaseMaxRunes+len("...") || strings.Contains(section, "收尾句") {
		t.Fatalf("reference release notes = %d runes", n)
	}
}

type repositoryWatchUploadFailingChannel struct {
	*recordingChannel
}

func (c repositoryWatchUploadFailingChannel) Send(ctx context.Context, msg OutgoingMessage) error {
	_, err := c.SendWithResult(ctx, msg)
	return err
}

func (c repositoryWatchUploadFailingChannel) SendWithResult(ctx context.Context, msg OutgoingMessage) (map[string]any, error) {
	result, err := c.recordingChannel.SendWithResult(ctx, msg)
	if err == nil && len(sentFileSegments([]OutgoingMessage{msg})) > 0 {
		return nil, errors.New("group file storage is full")
	}
	return result, err
}

// 端到端：卡片发出去之后紧跟着把更新说明文件传到同一个群；文件上传失败只记日志，
// 不让这一轮算作投递失败（否则下一轮会把卡片重推一遍）。
func TestRepositoryWatchSendsReleaseFileAfterCard(t *testing.T) {
	change := repositoryWatchChange{Repository: "acme/demo", Releases: []repositoryWatchRelease{{Tag: "v1.2.0", Body: "## 新增功能\n- 一项", URL: "https://github.com/acme/demo/releases/tag/v1.2.0"}}}
	files := repositoryWatchReleaseFiles(repositoryWatchPublicDemo, change, SettingValues{repositoryWatchSettingReleaseNotesFile: true})

	for _, tc := range []struct {
		name       string
		failUpload bool
	}{{"upload ok", false}, {"upload fails", true}} {
		recorder := &recordingChannel{}
		var channel Channel = recorder
		if tc.failUpload {
			channel = repositoryWatchUploadFailingChannel{recorder}
		}
		runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, &stubReminderStore{}, nil, nil)
		_ = runtime.reminders.SaveReminders([]Reminder{repositoryWatchPublicDemo})

		if err := runtime.sendRepositoryWatchChange(context.Background(), repositoryWatchPublicDemo, "GitHub 动态：acme/demo\nRelease v1.2.0", &change, files...); err != nil {
			t.Fatalf("%s: delivery should succeed: %v", tc.name, err)
		}
		sent := recorder.sentSnapshot()
		if len(sent) != 2 || !strings.Contains(sent[0].Text, "Release v1.2.0") {
			t.Fatalf("%s: card = %#v", tc.name, sent)
		}
		if files := sentFileSegments(sent[1:]); len(files) != 1 || files[0].Data["name"] != "demo-v1.2.0.md" || sent[1].GroupID != "20005" {
			t.Fatalf("%s: files = %#v", tc.name, sent[1:])
		}
	}

	// 补投只有落盘的卡片正文，不带文件。
	recorder := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, recorder, NewPluginManager(), nil, &stubReminderStore{}, nil, nil)
	if err := runtime.sendRepositoryWatch(context.Background(), repositoryWatchPublicDemo, "GitHub 动态：acme/demo\nRelease v1.2.0"); err != nil {
		t.Fatal(err)
	}
	if uploads := recordedCallsByAction(recorder.callsSnapshot(), "upload_group_file"); len(uploads) != 0 {
		t.Fatalf("redelivery should not upload files: %#v", uploads)
	}
}

// 更新说明图片默认不画；画的正文超长时按整行截短，末尾指向 Release 页面。
func TestRepositoryWatchReleaseImageMarkdown(t *testing.T) {
	change := repositoryWatchChange{Releases: []repositoryWatchRelease{{Tag: "v1.2.0", Body: "## 新增功能\n- 一项"}}}
	if got := (&Runtime{}).repositoryWatchReleaseImages(context.Background(), repositoryWatchPublicDemo, change, SettingValues{}); got != nil {
		t.Fatalf("release notes image should be off by default: %#v", got)
	}

	short := repositoryWatchRelease{Body: "## 新增功能\r\n- 一项\r\n"}
	if got := repositoryWatchReleaseImageMarkdown(short); got != "## 新增功能\n- 一项" {
		t.Fatalf("short body = %q", got)
	}
	if got := repositoryWatchReleaseImageMarkdown(repositoryWatchRelease{Body: "  "}); got != "" {
		t.Fatalf("empty body = %q", got)
	}

	long := repositoryWatchRelease{Body: repositoryWatchLongReleaseBody(), URL: "https://github.com/acme/demo/releases/tag/v1.2.0"}
	got := repositoryWatchReleaseImageMarkdown(long)
	note := "\n\n……更新说明较长，完整内容见 Release 页面：https://github.com/acme/demo/releases/tag/v1.2.0"
	if !strings.HasSuffix(got, note) || strings.Contains(got, "收尾句") {
		t.Fatalf("long body tail = %q", truncateRunes(got[max(0, len(got)-300):], 300))
	}
	kept := strings.TrimSuffix(got, note)
	if utf8.RuneCountInString(kept) > repositoryWatchReleaseImageMaxRunes || !strings.HasPrefix(strings.ReplaceAll(long.Body, "\r\n", "\n"), kept+"\n") {
		t.Fatalf("long body should be cut on a line boundary within the limit, got %d runes", utf8.RuneCountInString(kept))
	}
}

// 图片附件按图片发在卡片后面，而不是当群文件上传。
func TestRepositoryWatchSendsReleaseImageAfterCard(t *testing.T) {
	change := repositoryWatchChange{Repository: "acme/demo", Releases: []repositoryWatchRelease{{Tag: "v1.2.0", Body: "## 新增功能\n- 一项"}}}
	recorder := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, recorder, NewPluginManager(), nil, &stubReminderStore{}, nil, nil)
	_ = runtime.reminders.SaveReminders([]Reminder{repositoryWatchPublicDemo})
	image := repositoryWatchFile{Name: "v1.2.0.png", Data: []byte("\x89PNG\r\n\x1a\nfake"), Image: true}

	if err := runtime.sendRepositoryWatchChange(context.Background(), repositoryWatchPublicDemo, "GitHub 动态：acme/demo\nRelease v1.2.0", &change, image); err != nil {
		t.Fatal(err)
	}
	sent := recorder.sentSnapshot()
	if len(sent) != 2 || !strings.Contains(sent[0].Text, "Release v1.2.0") {
		t.Fatalf("card = %#v", sent)
	}
	if len(sent[1].ImageURLs) != 1 || !strings.HasPrefix(sent[1].ImageURLs[0], "data:image/png;base64,") || sent[1].GroupID != "20005" {
		t.Fatalf("image = %#v", sent[1])
	}
	if uploads := recordedCallsByAction(recorder.callsSnapshot(), "upload_group_file"); len(uploads) != 0 {
		t.Fatalf("image should not be uploaded as a group file: %#v", uploads)
	}
}
