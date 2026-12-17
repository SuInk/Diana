// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"
)

// browser_render 交给模型的输出：正文之外附上页面链接和页内查找结果。
//
// 以前只给正文，链接只留给搜索引擎后端用。10-01 问 DimAgent 的价格，模型打开英文
// 首页，导航上写着「Docs」却拿不到它链到哪，只能猜网址：猜 /docs/pricing 落到账户
// 中心，第一轮就断言「没有付费套餐」，第二轮才撞上 /docs/credits。Codex 的 web.run
// 有 open / click / find：打开页面后按编号点链接、在页内找关键词，不用猜。这里不留
// 跨调用的状态，直接把链接的真实网址交给模型，下一步照抄网址打开即可。
const (
	browserRenderMaxFindTerm = 8
	// browserRenderMatchContext 是命中处前后各带几行：够看清一条价格或一段规则。
	browserRenderMatchContext = 1
)

type browserRenderPayload struct {
	// 分页字段放在最前面：单条过长被 Runner 硬截时，续读方式也不会被截掉。
	// Offset 是这一页从哪里开始；TotalPositions 是整页有多少个位置（查找命中、正文
	// 每一行、每张图片、跳转前页面的页头和每一行、每条链接各占一个）；NextOffset 非零
	// 表示后面还有，照抄进 offset 接着读。
	Offset         int    `json:"offset,omitempty"`
	TotalPositions int    `json:"total_positions"`
	NextOffset     int    `json:"next_offset,omitempty"`
	ReadNotice     string `json:"read_notice,omitempty"`
	RenderedPage
	Links []string `json:"links,omitempty"`
	// LinksTotal 只在带 find 时给：整页一共多少条链接，links 里只列了命中关键词的。
	LinksTotal  int      `json:"links_total,omitempty"` // 带 find 时 links 只列命中的
	FindMatches []string `json:"find_matches,omitempty"`
	// FindOffsets 和 FindMatches 一一对应：命中段落在正文里的位置，填进 offset 就从那里读正文。
	FindOffsets []int  `json:"find_offsets,omitempty"`
	FindNote    string `json:"find_note,omitempty"`
	LinksNote   string `json:"links_note,omitempty"`
}

// linksNote 带 find 时说明 links 只列了命中的，要全部链接就不带 find 再读。
func (s browserRenderSequence) linksNote() string {
	if s.find == "" || s.linksTotal == 0 {
		return ""
	}
	return fmt.Sprintf("links 只列了命中 find 的链接；整页共 %d 条，要全部就不带 find 再读。", s.linksTotal)
}

// browserRenderLineChars 是一行最多几个字。照 Pi 的 read 按行计位置；压缩成一行的
// 正文按这个长度折成几行，每页至少装得下一行，续读一定往前走。
const browserRenderLineChars = 500

// browserRenderLinkTextChars 是一条链接文字的上限。
const browserRenderLinkTextChars = 200

// browserRenderSequence 是一页的全部内容，排成一列分段：查找命中、正文、图片、跳转前
// 页面（页头一条、正文按行），最后是链接。照 Pi 的做法分页：每次从 offset 起按整条
// 装进单次上限，装不下的留到下一页并写明 next_offset，不缩短、不抽样、不丢。
//
// 位置按行和条数：查找命中、图片、跳转前页面的页头、链接每条一个，正文按行一个。
// 以前正文和链接按字计位置，链接多的站点（2685 条链接）一页就有十几万个位置，
// 续读要翻几十页才把链接读完；带 find 时这些链接大多是噪音，现在只列命中关键词的，
// 其余给条数（links_total），链接排在最后，不挡正文。
type browserRenderSequence struct {
	page       RenderedPage
	matches    []browserFindMatch
	segments   []browserRenderSegment
	find       string
	findNote   string
	linksTotal int
	// textLineStarts 是正文每一行第一个字在正文里的位置，find_offsets 用它把字位置换成行。
	textLineStarts []int
}

type browserRenderSegmentKind int

const (
	segmentMatches browserRenderSegmentKind = iota
	segmentText
	segmentImages
	segmentPreviousHeader
	segmentPreviousText
	segmentLinks
)

// browserRenderSegment 是序列里的一段。lines 不为空的段（正文、跳转前页面正文、链接）
// 每行一个位置，其余按 count 条。
type browserRenderSegment struct {
	kind  browserRenderSegmentKind
	start int
	lines []string
	count int
	index int // 跳转前页面的下标
}

func (seg browserRenderSegment) size() int {
	if seg.lines != nil {
		return len(seg.lines)
	}
	return seg.count
}

func (seg browserRenderSegment) end() int { return seg.start + seg.size() }

// browserRenderTextLines 把正文切成行，每行带着原来的换行；超过 browserRenderLineChars
// 的行折成几段，只有最后一段带换行，拼回去和原文一字不差。starts 是每行在原文里的字位置。
func browserRenderTextLines(text string) (lines []string, starts []int) {
	runes := []rune(text)
	for position := 0; position < len(runes); {
		end := position
		for end < len(runes) && runes[end] != '\n' && end-position < browserRenderLineChars {
			end++
		}
		if end < len(runes) && runes[end] == '\n' {
			end++
		}
		lines = append(lines, string(runes[position:end]))
		starts = append(starts, position)
		position = end
	}
	return lines, starts
}

func newBrowserRenderSequence(page RenderedPage, find string) browserRenderSequence {
	// 验证提示不能作为正文或 find 命中，也不应引导模型反复续读同一张快照。
	if browserVerificationPage(page) {
		page.SourceStage = sourceStageVerification
		page.SourceNotice = "当前是人机验证页，尚未取得目标正文。"
		return browserRenderSequence{page: page}
	}
	terms := browserRenderFindTerms(find)
	seq := browserRenderSequence{page: page, find: find}
	if len(terms) > 0 {
		seq.matches = browserRenderFindMatches(page.Text, terms)
		if len(seq.matches) == 0 {
			seq.findNote = "整页正文里没找到 " + strings.Join(terms, "、") + "；页面没写不等于没有，可以不带 find 再读一次拿全部链接，打开相关页面接着找。"
		}
	}
	position := 0
	add := func(seg browserRenderSegment) {
		seg.start = position
		if seg.size() > 0 {
			seq.segments = append(seq.segments, seg)
			position = seg.end()
		}
	}
	add(browserRenderSegment{kind: segmentMatches, count: len(seq.matches)})
	textLines, starts := browserRenderTextLines(page.Text)
	seq.textLineStarts = starts
	add(browserRenderSegment{kind: segmentText, lines: textLines})
	add(browserRenderSegment{kind: segmentImages, count: len(page.Images)})
	for index, previous := range page.PreviousPages {
		add(browserRenderSegment{kind: segmentPreviousHeader, count: 1, index: index})
		lines, _ := browserRenderTextLines(previous.Text)
		add(browserRenderSegment{kind: segmentPreviousText, lines: lines, index: index})
	}
	links := browserRenderLinks(page, terms)
	if len(terms) > 0 {
		seq.linksTotal = len(links)
		var hits []string
		for _, link := range links {
			if containsAnyFold(link, terms) {
				hits = append(hits, link)
			}
		}
		links = hits
	}
	add(browserRenderSegment{kind: segmentLinks, lines: links})
	return seq
}

func (s browserRenderSequence) total() int {
	if len(s.segments) == 0 {
		return 0
	}
	return s.segments[len(s.segments)-1].end()
}

// textStart 是正文第一行的位置，find_offsets 按它换算。
func (s browserRenderSequence) textStart() int {
	for _, seg := range s.segments {
		if seg.kind == segmentText {
			return seg.start
		}
	}
	return len(s.matches)
}

// textLineOf 返回正文第 position 个字所在的行。
func (s browserRenderSequence) textLineOf(position int) int {
	return max(sort.SearchInts(s.textLineStarts, position+1)-1, 0)
}

func browserRenderOutput(page RenderedPage, find string, offset, budget int) (string, error) {
	return newBrowserRenderSequence(page, find).render(offset, budget)
}

// payload 是只装 [offset, end) 这一段时的输出。
func (s browserRenderSequence) payload(offset, end int) browserRenderPayload {
	page := s.page
	page.Text = ""
	page.Images = nil
	page.PreviousPages = nil
	out := browserRenderPayload{RenderedPage: page, FindNote: s.findNote, LinksNote: s.linksNote(), Offset: offset, TotalPositions: s.total(), LinksTotal: s.linksTotal}
	textUnfinished := false
	for _, seg := range s.segments {
		lo, hi := max(offset, seg.start)-seg.start, min(end, seg.end())-seg.start
		if seg.kind == segmentText && hi < seg.size() {
			textUnfinished = true
		}
		if lo >= hi {
			continue
		}
		switch seg.kind {
		case segmentMatches:
			for _, match := range s.matches[lo:hi] {
				out.FindMatches = append(out.FindMatches, match.excerpt)
				out.FindOffsets = append(out.FindOffsets, s.textStart()+s.textLineOf(match.start))
			}
		case segmentText:
			out.Text = strings.TrimRight(strings.Join(seg.lines[lo:hi], ""), "\n")
		case segmentLinks:
			out.Links = seg.lines[lo:hi]
		case segmentImages:
			out.Images = s.page.Images[lo:hi]
		case segmentPreviousHeader:
			previous := s.page.PreviousPages[seg.index]
			out.PreviousPages = append(out.PreviousPages, RenderedPageSnapshot{URL: previous.URL, Title: previous.Title, Description: previous.Description})
		case segmentPreviousText:
			chunk := strings.TrimRight(strings.Join(seg.lines[lo:hi], ""), "\n")
			last := len(out.PreviousPages) - 1
			if last >= 0 && out.PreviousPages[last].URL == s.page.PreviousPages[seg.index].URL && lo == 0 {
				out.PreviousPages[last].Text = chunk
			} else {
				out.PreviousPages = append(out.PreviousPages, RenderedPageSnapshot{URL: s.page.PreviousPages[seg.index].URL, Text: chunk, TextOffset: lo})
			}
		}
	}
	// 正文没在这一页读完（或者 HTML 本身超过了下载上限）就算部分读取。
	out.Truncated = s.page.Truncated || textUnfinished
	if end < s.total() {
		out.NextOffset = end
		out.ReadNotice = s.readNotice(offset, end)
	}
	out.SourceStage = browserPayloadSourceStage(out)
	return out
}

// readNotice 照 Pi 的写法一句话说清给到哪、还剩什么、怎么接着读。
func (s browserRenderSequence) readNotice(offset, next int) string {
	names := map[browserRenderSegmentKind]string{segmentMatches: "查找命中 %d 条", segmentText: "正文 %d 行", segmentImages: "图片 %d 张", segmentPreviousText: "跳转前页面正文 %d 行", segmentLinks: "链接 %d 条"}
	var left []string
	for _, seg := range s.segments {
		if rest := seg.end() - max(next, seg.start); rest > 0 && names[seg.kind] != "" {
			left = append(left, fmt.Sprintf(names[seg.kind], rest))
		}
	}
	return fmt.Sprintf("给了位置 %d-%d，共 %d；还剩%s。用 offset=%d 接着读，其他参数不变。", offset, next-1, s.total(), strings.Join(left, "、"), next)
}

func (s browserRenderSequence) fits(offset, end, budget int) (string, bool, error) {
	data, err := json.MarshalIndent(s.payload(offset, end), "", "  ")
	if err != nil {
		return "", false, err
	}
	return string(data), utf8.RuneCount(data) <= budget, nil
}

// render 从 offset 起尽量多装整条（行），至少装一条，保证续读一定往前走。
func (s browserRenderSequence) render(offset, budget int) (string, error) {
	total := s.total()
	offset = min(max(offset, 0), total)
	if budget <= 0 {
		budget = ToolOutputMaxChars
	}
	if offset >= total {
		out, _, err := s.fits(offset, offset, budget)
		return out, err
	}
	// 带 find 且有命中时只回命中段：命中段自带上下文，多数时候读一次就能回答，
	// 不再附正文、也不引着模型往下翻，省掉续读的那几轮。要看某段上下文就把
	// find_offsets 里的值填进 offset，那时才按整页分页。
	// 整页一次装得下就整页给，短页不用为了省字而少给。
	hits := len(s.matches) > 0 && offset < len(s.matches)
	if hits && offset == 0 {
		if out, ok, err := s.fits(0, total, budget); err != nil || ok {
			return out, err
		}
	}
	fits := s.fits
	if hits {
		total = len(s.matches)
		fits = s.fitsHits
	}
	// 装得越多输出越长，二分找装得下的最后一条。
	low, high := offset+1, total
	for low < high {
		mid := low + (high-low+1)/2
		if _, ok, err := fits(offset, mid, budget); err != nil {
			return "", err
		} else if ok {
			low = mid
		} else {
			high = mid - 1
		}
	}
	out, _, err := fits(offset, low, budget)
	return out, err
}

// fitsHits 是只装命中段 [offset, end) 时的输出：命中关键词的链接放在第一页，
// 不附正文、图片和跳转前页面。
func (s browserRenderSequence) fitsHits(offset, end, budget int) (string, bool, error) {
	page := s.page
	page.Text = ""
	page.Images = nil
	page.PreviousPages = nil
	out := browserRenderPayload{RenderedPage: page, Offset: offset, TotalPositions: s.total(), LinksTotal: s.linksTotal, LinksNote: s.linksNote()}
	for _, match := range s.matches[offset:end] {
		out.FindMatches = append(out.FindMatches, match.excerpt)
		out.FindOffsets = append(out.FindOffsets, s.textStart()+s.textLineOf(match.start))
	}
	if offset == 0 {
		for _, seg := range s.segments {
			if seg.kind == segmentLinks {
				out.Links = seg.lines
			}
		}
	}
	out.FindNote = "这里只给了命中段；要看某段前后的正文，把它的 find_offsets 填进 offset。"
	if end < len(s.matches) {
		out.NextOffset = end
		out.ReadNotice = fmt.Sprintf("命中共 %d 段，给了第 %d-%d 段。用 offset=%d 看后面的命中，其他参数不变。", len(s.matches), offset+1, end, end)
	}
	out.Truncated = true
	out.SourceStage = browserPayloadSourceStage(out)
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", false, err
	}
	return string(data), utf8.RuneCount(data) <= budget, nil
}

func browserRenderFindTerms(find string) []string {
	var terms []string
	seen := map[string]bool{}
	for _, term := range strings.Split(find, "|") {
		term = strings.TrimSpace(term)
		key := strings.ToLower(term)
		if term == "" || seen[key] {
			continue
		}
		seen[key] = true
		terms = append(terms, term)
		if len(terms) >= browserRenderMaxFindTerm {
			break
		}
	}
	return terms
}

// browserRenderLinks 按「命中 find 的、同站的、其余的」排序，去掉页内锚点和重复地址，
// 每条写成「文字 | 网址」。
func browserRenderLinks(page RenderedPage, terms []string) []string {
	if len(page.Links) == 0 {
		return nil
	}
	pageURL := strings.TrimSpace(page.URL)
	if pageURL == "" {
		pageURL = page.RequestedURL
	}
	base, _ := url.Parse(pageURL)
	type candidate struct {
		line  string
		rank  int
		order int
	}
	var candidates []candidate
	seen := map[string]bool{}
	if base != nil {
		seen[withoutFragment(base)] = true
	}
	for index, link := range page.Links {
		target, err := url.Parse(link.URL)
		if err != nil || (target.Scheme != "http" && target.Scheme != "https") {
			continue
		}
		key := withoutFragment(target)
		if seen[key] {
			continue
		}
		seen[key] = true
		rank := 2
		if base != nil && sameSite(base.Hostname(), target.Hostname()) {
			rank = 1
		}
		if containsAnyFold(link.Text+" "+link.URL, terms) {
			rank = 0
		}
		// 链接每条只占一个位置、不能从中间切，文字截到上限；网址照原样给，打开就能看全。
		text := strings.Join(strings.Fields(link.Text), " ")
		if runes := []rune(text); len(runes) > browserRenderLinkTextChars {
			text = string(runes[:browserRenderLinkTextChars]) + "…"
		}
		candidates = append(candidates, candidate{line: text + " | " + key, rank: rank, order: index})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].rank != candidates[j].rank {
			return candidates[i].rank < candidates[j].rank
		}
		return candidates[i].order < candidates[j].order
	})
	lines := make([]string, len(candidates))
	for index, item := range candidates {
		lines[index] = item.line
	}
	return lines
}

// browserFindMatch 是一段查找命中：摘录和它在正文里的起点（字位置）。
type browserFindMatch struct {
	excerpt string
	start   int
}

// browserRenderFindMatchChars 是一段命中摘录的长度上限。定价表这类页面一行挨一行都
// 是命中，按「相邻就合并」会并成一整张表、单条撑破一页；超过上限就不再合并，一段
// 本身还超长时只给命中所在的行，行也超长时取命中前后各一半。摘录只是定位用的，完整
// 内容照 find_offsets 从正文读，不会因此丢字。
const browserRenderFindMatchChars = 1500

// browserRenderFindMatches 在正文里找关键词，取命中所在的整行连同前后各
// browserRenderMatchContext 行；相邻的命中在不超过上限时合并成一段。
func browserRenderFindMatches(text string, terms []string) []browserFindMatch {
	runes := []rune(text)
	lower := []rune(strings.ToLower(text))
	if len(lower) != len(runes) {
		// 大小写转换改变了长度（极少数字符），退回按原文匹配，下标才对得上。
		lower = runes
	}
	lineStart := func(index int) int {
		for index > 0 && runes[index-1] != '\n' {
			index--
		}
		return index
	}
	lineEnd := func(index int) int {
		for index < len(runes) && runes[index] != '\n' {
			index++
		}
		return index
	}
	type span struct{ start, end, hit, hitEnd int }
	var spans []span
	for _, term := range terms {
		needle := []rune(strings.ToLower(term))
		if len(needle) == 0 {
			continue
		}
		for index := 0; index+len(needle) <= len(lower); index++ {
			if !runesEqualAt(lower, needle, index) {
				continue
			}
			start, end := lineStart(index), lineEnd(index+len(needle))
			for range browserRenderMatchContext {
				if start > 0 {
					start = lineStart(start - 1)
				}
				if end < len(runes) {
					end = lineEnd(end + 1)
				}
			}
			spans = append(spans, span{start, end, index, index + len(needle)})
			index += len(needle) - 1
		}
	}
	if len(spans) == 0 {
		return nil
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	merged := []span{spans[0]}
	for _, item := range spans[1:] {
		last := &merged[len(merged)-1]
		if item.start <= last.end+1 && max(last.end, item.end)-last.start <= browserRenderFindMatchChars {
			last.end = max(last.end, item.end)
			continue
		}
		merged = append(merged, item)
	}
	out := make([]browserFindMatch, 0, len(merged))
	for _, item := range merged {
		start, end := item.start, item.end
		if end-start > browserRenderFindMatchChars {
			start, end = lineStart(item.hit), lineEnd(item.hitEnd)
		}
		if end-start > browserRenderFindMatchChars {
			half := max(0, browserRenderFindMatchChars-(item.hitEnd-item.hit)) / 2
			start, end = max(start, item.hit-half), min(end, item.hitEnd+half)
		}
		out = append(out, browserFindMatch{excerpt: strings.TrimSpace(string(runes[start:end])), start: start})
	}
	return out
}

func runesEqualAt(haystack, needle []rune, at int) bool {
	for offset, char := range needle {
		if haystack[at+offset] != char {
			return false
		}
	}
	return true
}

func containsAnyFold(text string, terms []string) bool {
	lower := strings.ToLower(text)
	for _, term := range terms {
		if strings.Contains(lower, strings.ToLower(term)) {
			return true
		}
	}
	return false
}

func withoutFragment(target *url.URL) string {
	copied := *target
	copied.Fragment = ""
	copied.RawFragment = ""
	return copied.String()
}

// sameSite 粗略判断同站：主机名相同，或末两段相同（docs.example.com 和 example.com）。
func sameSite(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	if a == b {
		return true
	}
	return lastLabels(a, 2) != "" && lastLabels(a, 2) == lastLabels(b, 2)
}

func lastLabels(host string, count int) string {
	parts := strings.Split(host, ".")
	if len(parts) < count {
		return ""
	}
	return strings.Join(parts[len(parts)-count:], ".")
}

// pageByLines 从 offset 起按整行取 text 的一段，让 build(这一段, 下一段起点) 编出的
// JSON 不超过 budget；第一行就装不下才从行内切，下一页从切口接上。browser_text 和
// browser_eval 这类只有一段正文的结果都用它分页。
func pageByLines(text []rune, offset, budget int, build func(chunk string, end int) any) (string, error) {
	offset = min(max(offset, 0), len(text))
	if budget <= 0 {
		budget = ToolOutputMaxChars
	}
	encode := func(end int) (string, bool, error) {
		data, err := json.Marshal(build(string(text[offset:end]), end))
		return string(data), utf8.RuneCount(data) <= budget, err
	}
	var bounds []int
	for position := offset; position < len(text); {
		for position < len(text) && text[position] != '\n' {
			position++
		}
		if position < len(text) {
			position++
		}
		bounds = append(bounds, position)
	}
	if len(bounds) == 0 {
		out, _, err := encode(offset)
		return out, err
	}
	lo, hi := -1, len(bounds)-1
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		if _, ok, err := encode(bounds[mid]); err != nil {
			return "", err
		} else if ok {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	end := offset
	if lo >= 0 {
		end = bounds[lo]
	} else {
		low, high := offset+1, bounds[0]
		for low < high {
			mid := low + (high-low+1)/2
			if _, ok, err := encode(mid); err != nil {
				return "", err
			} else if ok {
				low = mid
			} else {
				high = mid - 1
			}
		}
		end = low
	}
	out, _, err := encode(end)
	return out, err
}

// FirstTextPage 按整行取 text 开头不超过 limit 字的一段（至少一行），行的切法和
// browser_render 相同；返回这一段、后面的起点和总行数。起点是行号，等于 browser_render
// 不带 find 时的 offset。给不经过工具、直接把网页放进上下文的地方用：放第一页，并照
// 这个起点写明怎么续读。
func FirstTextPage(text string, limit int) (string, int, int) {
	lines, _ := browserRenderTextLines(text)
	end, chars := 0, 0
	for end < len(lines) {
		size := utf8.RuneCountInString(lines[end])
		if end > 0 && chars+size > limit {
			break
		}
		chars += size
		end++
	}
	return strings.TrimRight(strings.Join(lines[:end], ""), "\n"), end, len(lines)
}
