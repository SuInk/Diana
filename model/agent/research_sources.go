// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"encoding/json"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

// Source stages describe retrieval, not factual support. A read page can still
// be outdated, unofficial, or silent about the condition the user asked about.
const (
	sourceStageSearchCandidates = "search_candidates"
	sourceStageNoSources        = "no_sources"
	sourceStagePageRead         = "page_read"
	sourceStagePagePartial      = "page_partial"
	sourceStagePageEmpty        = "page_empty"
	sourceStageVerification     = "page_verification"
)

func searchSourceStage(result webSearchResult) string {
	if result.SourceStage != "" {
		return result.SourceStage
	}
	if len(result.Sources) == 0 && len(result.Results) == 0 {
		return sourceStageNoSources
	}
	return sourceStageSearchCandidates
}

func renderedPageSourceStage(page RenderedPage) string {
	if strings.TrimSpace(page.Text) == "" {
		return sourceStagePageEmpty
	}
	if page.Truncated {
		return sourceStagePagePartial
	}
	return sourceStagePageRead
}

// This guidance also applies to single questions that do not declare claims.
// Use the untruncated output to distinguish an empty result from lost metadata.
func researchObservationGuidance(tool, rawOutput string, remaining int) string {
	var guidance string
	switch tool {
	case WebSearchToolName:
		var result webSearchResult
		if json.Unmarshal([]byte(rawOutput), &result) != nil {
			guidance = "搜索返回未能解析为来源记录；依据实际可见内容判断，不要把执行成功当成事实核验成功。"
		} else if searchSourceStage(result) == sourceStageNoSources {
			guidance = "本次未取得候选来源，不证明所问事实不存在，也不足以推断提问者弄错了或消息只是传闻。根据查询结果和错误判断检索缺口，尝试不同实体名、范围或原始页面；不要只重复原查询。最终仍无证据时说明查了什么、什么尚未确认，不猜缺少结果的事实原因。"
		} else {
			guidance = "本次找到的是候选来源。比较前核对对象、规格和时间是否一致。个别案例不能代表普遍差异，整体统计不能套给子类；不同条件的数字不要拼成一个结论。只问大致感受时，说明影响判断的主要条件即可，缺乏同口径证据就省去数字。对当前状态或有争议的事实，核对原始来源的主体、发布或修订日期和正文覆盖的条件；摘要、转载和查询时间不能代替这些证据。来源之间日期或条件冲突时，不能只选一条摘要收尾。仍有缺口时读取相关原始页面或调整查询，尤其区分事件已发生与特定对象、地点或渠道可用；已有来源直接支持所问条件时即可结束。"
		}
	case "browser_render":
		pages := browserRenderPages(rawOutput)
		if len(pages) == 0 {
			guidance = "依据实际可见的页面内容判断；页面读取成功本身不表示所问事实成立。"
		} else {
			switch browserPagesSourceStage(pages) {
			case sourceStageVerification:
				guidance = "网页只返回了人机验证页，尚未读到正文。不要重复读取同一份验证页快照。"
			case sourceStagePageEmpty:
				guidance = "没有读到页面正文，标题或空页面不能确认或否定所问事实。根据错误、跳转和来源地址选择其他原始来源。"
			case sourceStagePagePartial:
				guidance = "正文已读取但被截断；只使用可见内容支持的条件，缺失段落不能当成否定证据。需要的条件不在可见部分时，读取更具体的来源或调整查询。某来源只讨论一个范围时，不能据此断言其他范围尚未开放或全部不支持。"
			default:
				guidance = "已读到页面正文；这不自动表示官方、最新或所问条件已被证实。将正文的主体、日期和适用条件与原说法逐项对应；原文未显示的发布日期不从摘要、旧印象或相关链接补出，未被问到的日期省略即可。公开提供与免费、无门槛、覆盖所有对象是不同命题，收费或范围限制不能作为未公开的证据。也不要替原说法添加条件来表示赞同。直接支持的部分可以确认，冲突或未覆盖的部分继续核对或限定表达。证据足够时即可结束。"
			}
		}
	default:
		return ""
	}
	guidance += " 比较最新时，只能在已核对的对象和范围内下结论；还有候选未读取或读取失败，不能把已读记录称为全局最新。只读到标题或列表时，不据此补写故障根因、实现细节，也不拿其他机器人的答复补证。"
	if remaining == 0 {
		return guidance + " 工具预算已耗尽，按已有证据回答，明确仍未确认的部分，不要承诺继续查询。"
	}
	return guidance + " 保留来源的产品名称和范围限定；尚未提供不能改写成正在分批提供，某子产品可用也不能扩写为全部渠道可用。需要核对时直接调用工具；信息足够时就回复。"
}

// researchGuidanceMessage 把检索提示和调研进度包进 <research_guidance>，跟前后的工具结果分开。
func researchGuidanceMessage(guidance string) llm.Message {
	return llm.Message{Role: llm.RoleSystem, Priority: llm.MessagePrioritySystem, Content: "<research_guidance>\n" + guidance + "\n</research_guidance>"}
}

// browserPagesSourceStage 取一批页面里读得最完整的一页，批量里有页面打不开不影响其他页。
func browserPagesSourceStage(pages []browserRenderPayload) string {
	best := sourceStagePageEmpty
	for _, page := range pages {
		switch stage := browserPayloadSourceStage(page); stage {
		case sourceStagePageEmpty:
		case sourceStageVerification:
			if best == sourceStagePageEmpty {
				best = stage
			}
		case sourceStagePagePartial:
			best = stage
		default:
			return stage
		}
	}
	return best
}

func browserPayloadSourceStage(page browserRenderPayload) string {
	if page.SourceStage == sourceStageVerification {
		return sourceStageVerification
	}
	if strings.TrimSpace(page.Text) == "" && len(page.FindMatches) > 0 {
		return sourceStagePagePartial
	}
	return renderedPageSourceStage(page.RenderedPage)
}
