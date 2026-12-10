// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"regexp"
	"strings"
	"unicode/utf8"
)

// repositoryWatchFile 是跟在推送卡片后面发出的文件；Image 为真时 Data 是 PNG，按图片发。
type repositoryWatchFile struct {
	Name  string
	Data  []byte
	Image bool
}

// repositoryWatchReleaseImageMaxRunes 是画进更新说明图片的正文上限。图片高度有上限
// （renderImageMaxHeight），画不下的部分会被直接截掉，所以先按行截短，末尾写明
// 完整内容去 Release 页面看，不让图片悄悄断在半句话上。
const repositoryWatchReleaseImageMaxRunes = 1800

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
		send := r.sendFileAttachment
		if file.Image {
			send = func(ctx context.Context, target MessageEvent, _ string, data []byte) error {
				return r.sendPNGImage(ctx, target, data)
			}
		}
		if err := send(ctx, target, file.Name, file.Data); err != nil {
			log.Printf("diana repository_watch %s: send %s to %s failed: %v", item.ID, file.Name, messageEventDeliveryKey(target), err)
		}
	}
}

// repositoryWatchReleaseImages 把这一轮要报的 Release 正文各画成一张图。默认关闭；
// 打码推送不画，内置网页渲染不可用或某张画失败时只记日志，卡片照发。
// 每轮只画一次，所有投递目标共用。
func (r *Runtime) repositoryWatchReleaseImages(ctx context.Context, item Reminder, change repositoryWatchChange, settings SettingValues) []repositoryWatchFile {
	if !settings.Bool(repositoryWatchSettingReleaseNotesImage, false) || repositoryWatchMasked(item) {
		return nil
	}
	targets := repositoryWatchDeliveryTargets(item)
	if len(targets) == 0 {
		return nil
	}
	change = limitRepositoryWatchChange(change, settings.Int(repositoryWatchSettingLimit, repositoryWatchDefaultLimit))
	var images []repositoryWatchFile
	for _, release := range change.Releases {
		markdown := repositoryWatchReleaseImageMarkdown(release)
		if markdown == "" {
			continue
		}
		if !r.sandboxedBrowserEnabled(targets[0]) {
			log.Printf("diana repository_watch %s: release notes image skipped: 内置网页渲染不可用", item.ID)
			return images
		}
		title := firstNonEmpty(strings.TrimSpace(release.Name), strings.TrimSpace(release.Tag), "Release")
		png, err := r.renderContentPNG(ctx, targets[0], renderFormatMarkdown, markdown, title)
		if err != nil {
			log.Printf("diana repository_watch %s: render release notes image for %s failed: %v", item.ID, release.Tag, err)
			continue
		}
		images = append(images, repositoryWatchFile{Name: title + ".png", Data: png, Image: true})
	}
	return images
}

// repositoryWatchReleaseImageMarkdown 是画进图片的正文：太长时按整行截到上限，
// 末尾注明完整说明的去处。
func repositoryWatchReleaseImageMarkdown(release repositoryWatchRelease) string {
	body := strings.TrimSpace(strings.ReplaceAll(release.Body, "\r\n", "\n"))
	if body == "" {
		return ""
	}
	if utf8.RuneCountInString(body) <= repositoryWatchReleaseImageMaxRunes {
		return body
	}
	var kept []string
	used := 0
	for _, line := range strings.Split(body, "\n") {
		n := utf8.RuneCountInString(line) + 1
		if used+n > repositoryWatchReleaseImageMaxRunes {
			break
		}
		kept = append(kept, line)
		used += n
	}
	if len(kept) == 0 {
		kept = []string{truncateRunes(body, repositoryWatchReleaseImageMaxRunes)}
	}
	note := "……更新说明较长，完整内容见 Release 页面"
	if url := strings.TrimSpace(release.URL); url != "" {
		note += "：" + url
	}
	return strings.TrimRight(strings.Join(kept, "\n"), "\n") + "\n\n" + note
}
