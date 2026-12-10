// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"regexp"
	"strings"
)

// repositoryWatchFile 是跟在推送卡片后面发出的文件。
type repositoryWatchFile struct {
	Name string
	Data []byte
}

var repositoryWatchFileNameUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// repositoryWatchReleaseFiles 把这一轮要报的 Release 正文各做成一个 .md 文件。
//
// 更新说明动辄几万字，塞进卡片会刷出十几条消息；卡片只报版本号、时间和链接，
// 全文可以放进文件，想看的人点开。文件内容就是 GitHub
// 上的原始 Markdown，不做降级——文件是拿去看的，不是拿来在聊天气泡里排版的。
//
// 默认不发，群里只看卡片和跟评；设置里打开才发。和卡片一样按「每类动态展示条数」
// 取最新的几条；打码推送不发（正文里满是 @作者和链接）。
func repositoryWatchReleaseFiles(item Reminder, change repositoryWatchChange, settings SettingValues) []repositoryWatchFile {
	if !settings.Bool(repositoryWatchSettingReleaseNotesFile, false) || repositoryWatchMasked(item) {
		return nil
	}
	change = limitRepositoryWatchChange(change, settings.Int(repositoryWatchSettingLimit, repositoryWatchDefaultLimit))
	repository := strings.TrimSpace(item.Repository)
	if index := strings.LastIndex(repository, "/"); index >= 0 {
		repository = repository[index+1:]
	}
	var files []repositoryWatchFile
	for _, release := range change.Releases {
		body := strings.TrimSpace(release.Body)
		if body == "" {
			continue
		}
		tag := strings.TrimSpace(release.Tag)
		stem := strings.Trim(repositoryWatchFileNameUnsafe.ReplaceAllString(strings.Trim(repository+"-"+tag, "-"), "_"), "._-")
		if stem == "" {
			stem = "release"
		}
		lines := []string{"# " + firstNonEmpty(strings.TrimSpace(release.Name), tag, "Release")}
		if url := strings.TrimSpace(release.URL); url != "" {
			lines = append(lines, "", url)
		}
		lines = append(lines, "", strings.ReplaceAll(body, "\r\n", "\n"), "")
		files = append(files, repositoryWatchFile{Name: stem + ".md", Data: []byte(strings.Join(lines, "\n"))})
	}
	return files
}

// sendRepositoryWatchFiles 把随附文件发给一个投递目标。不支持发文件的平台（微信、
// iMessage 等）和上传失败都只记日志：卡片里有链接，缺一个文件不影响知道发了版。
func (r *Runtime) sendRepositoryWatchFiles(ctx context.Context, item Reminder, target MessageEvent, files []repositoryWatchFile) {
	for _, file := range files {
		if err := r.sendFileAttachment(ctx, target, file.Name, file.Data); err != nil {
			log.Printf("diana repository_watch %s: send %s to %s failed: %v", item.ID, file.Name, messageEventDeliveryKey(target), err)
		}
	}
}
