package assistant

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"slices"
	"strings"
	"time"
)

// repositoryWatchDivergedRebaseThreshold 是连续观察到同一个分叉 HEAD 多少次后，
// 判定上游发生了真实的 force-push / 分支历史重写，从而静默重定基线。
// 保留 >= 3 次确认门槛：单次上游旧缓存或瞬时抖动仍会被安全忽略，不会回退重推。
const repositoryWatchDivergedRebaseThreshold = 3

type repositoryDivergedCommit struct {
	head  string
	count int
}

func (p *RepositoryWatchPlugin) recordDivergedCommit(repository, branch, base, head string) int {
	key := repository + "\x00" + strings.TrimSpace(branch) + "\x00" + base
	p.divergedMu.Lock()
	defer p.divergedMu.Unlock()
	if p.diverged == nil {
		p.diverged = map[string]repositoryDivergedCommit{}
	}
	entry := p.diverged[key]
	if entry.head == head {
		entry.count++
	} else {
		entry = repositoryDivergedCommit{head: head, count: 1}
	}
	if entry.count >= repositoryWatchDivergedRebaseThreshold {
		delete(p.diverged, key)
		return entry.count
	}
	p.diverged[key] = entry
	return entry.count
}

func (p *RepositoryWatchPlugin) clearDivergedCommit(repository, branch, base string) {
	key := repository + "\x00" + strings.TrimSpace(branch) + "\x00" + base
	p.divergedMu.Lock()
	delete(p.diverged, key)
	p.divergedMu.Unlock()
}

type repositoryCommitRecord struct {
	SHA     string `json:"sha"`
	HTMLURL string `json:"html_url"`
	Commit  struct {
		Message string `json:"message"`
		Author  struct {
			Name string    `json:"name"`
			Date time.Time `json:"date"`
		} `json:"author"`
	} `json:"commit"`
	Author *struct {
		Login string `json:"login"`
	} `json:"author"`
}

func (p *RepositoryWatchPlugin) forwardCommitRange(ctx context.Context, repository, branch, base, head string, limit int, settings SettingValues) ([]repositoryCommitRecord, int, bool, bool, error) {
	type comparison struct {
		Status  string                   `json:"status"`
		Total   int                      `json:"total_commits"`
		Commits []repositoryCommitRecord `json:"commits"`
	}
	path := "/repos/" + repository + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head) + "?per_page=100"
	var first comparison
	if err := p.getJSON(ctx, path, settings, &first); err != nil {
		return nil, 0, false, false, fmt.Errorf("核对 %s commit 游标祖先关系: %w", repository, err)
	}
	if first.Status != "ahead" {
		if first.Status == "diverged" {
			if seen := p.recordDivergedCommit(repository, branch, base, head); seen >= repositoryWatchDivergedRebaseThreshold {
				log.Printf("diana repository_watch cursor rebased: repository=%q branch=%q previous=%q next=%q reason=%q observations=%d",
					repository, strings.TrimSpace(branch), base, head, first.Status, seen)
				return nil, 0, false, true, nil
			}
		} else {
			p.clearDivergedCommit(repository, branch, base)
		}
		logRepositoryOpaqueCursorRetained(repository, "commit", base, head, first.Status)
		return nil, 0, false, false, nil
	}
	p.clearDivergedCommit(repository, branch, base)
	if len(first.Commits) == 0 {
		return nil, 0, false, false, fmt.Errorf("仓库 %s 的 compare 响应缺少新增提交", repository)
	}
	records := first.Commits
	// Compare returns oldest first. Read the final page(s) of the immutable
	// SHA range so the summary contains the newest verified additions.
	if first.Total > len(records) {
		records = nil
		for page := (first.Total + 99) / 100; page > 0 && len(records) < min(max(limit, 1), 100); page-- {
			var part comparison
			if page == 1 {
				part = first
			} else {
				if err := p.getJSON(ctx, fmt.Sprintf("%s&page=%d", path, page), settings, &part); err != nil {
					return nil, 0, false, false, err
				}
			}
			if part.Status != "ahead" || part.Total != first.Total || len(part.Commits) == 0 {
				return nil, 0, false, false, fmt.Errorf("仓库 %s 的 compare 分页不一致", repository)
			}
			records = append(part.Commits, records...)
		}
	}
	for _, item := range records {
		if item.SHA == "" || item.SHA == base {
			return nil, 0, false, false, fmt.Errorf("仓库 %s 的 compare 提交范围无效", repository)
		}
	}
	slices.Reverse(records)
	return records, max(first.Total, len(records)), true, false, nil
}
