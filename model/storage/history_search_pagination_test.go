package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

func TestHistorySearchChronologicalPagesKeepTimestampTiesAndScope(t *testing.T) {
	ctx := context.Background()
	s, err := NewSQLiteStore(filepath.Join(t.TempDir(), "pages.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, at := range []int64{10, 20, 20, 20, 30} {
		e := historySearchEvent(at, "one", fmt.Sprint(i), "sender", "快递待取件")
		if err := s.AppendMessageEvent(ctx, "bot:group:one", e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AppendMessageEvent(ctx, "other:group:one", historySearchEvent(1, "one", "foreign", "sender", "快递")); err != nil {
		t.Fatal(err)
	}
	ftsAvailable := s.historyFTS
	s.stopWALMaintenance() // 巡检 goroutine 会读 historyFTS，下面切换之前先停
	for _, useFTS := range []bool{false, true} {
		if useFTS && !ftsAvailable {
			continue
		}
		s.historyFTS = useFTS
		for _, order := range []string{"oldest", "newest"} {
			q := assistant.MessageHistorySearchQuery{Session: "bot:group:one", Text: "快递", ThroughTime: 100, Limit: 2, Sort: order}
			seen := map[string]bool{}
			var times []int64
			for q.Offset < 5 {
				rows, total, err := s.SearchMessageEvents(ctx, q)
				if err != nil || total != 5 || len(rows) == 0 {
					t.Fatalf("fts=%v order=%s rows=%v total=%d err=%v", useFTS, order, rows, total, err)
				}
				for _, row := range rows {
					if seen[row.MessageID] || row.MessageID == "foreign" {
						t.Fatal("duplicate or foreign match")
					}
					seen[row.MessageID] = true
					times = append(times, row.Time)
				}
				q.Offset += len(rows)
			}
			for i := 1; i < len(times); i++ {
				if order == "oldest" && times[i] < times[i-1] || order == "newest" && times[i] > times[i-1] {
					t.Fatalf("wrong order: %v", times)
				}
			}
		}
	}
}

// 单个词带着拆出的子词（工具层 Terms）时，按时间排也先给整词命中的：生产上「ai味」
// 拆出「ai」，只按时间排时几千条只带 ai 的新消息把说「AI 味」的那条埋没了。
func TestHistorySearchChronologicalRanksWholeTermBeforeSubterms(t *testing.T) {
	ctx := context.Background()
	s, err := NewSQLiteStore(filepath.Join(t.TempDir(), "subterms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	events := []assistant.MessageEvent{historySearchEvent(10, "one", "target", "bot", "那个去AI味的 skill 地址发你了")}
	for i := 0; i < 8; i++ {
		events = append(events, historySearchEvent(int64(20+i), "one", fmt.Sprint("ai-", i), "sender", "AI 今天又降价了"))
	}
	for _, event := range events {
		if err := s.AppendMessageEvent(ctx, "bot:group:one", event); err != nil {
			t.Fatal(err)
		}
	}
	ftsAvailable := s.historyFTS
	s.stopWALMaintenance()
	for _, useFTS := range []bool{false, true} {
		if useFTS && !ftsAvailable {
			continue
		}
		s.historyFTS = useFTS
		rows, total, err := s.SearchMessageEvents(ctx, assistant.MessageHistorySearchQuery{
			Session: "bot:group:one", Text: "ai味", Terms: []string{"ai"}, ThroughTime: 100, Limit: 3, Sort: "newest",
		})
		if err != nil || total != len(events) || len(rows) == 0 || rows[0].MessageID != "target" {
			t.Fatalf("fts=%v total=%d rows=%v err=%v, want target first", useFTS, total, rows, err)
		}
	}
}

func TestHistorySearchChronologicalRanksAllWordMatchesFirst(t *testing.T) {
	ctx := context.Background()
	s, err := NewSQLiteStore(filepath.Join(t.TempDir(), "tiers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// 目标消息最早，后面一串只提到 deepseek 或只提到 harness 的消息更新。
	events := []assistant.MessageEvent{historySearchEvent(10, "one", "target", "bot", "Deepseek Harness 发布了官方客户端 下载地址")}
	for i := 0; i < 6; i++ {
		events = append(events, historySearchEvent(int64(20+i), "one", fmt.Sprint("deepseek-", i), "sender", "deepseek 今天又降价了"))
		events = append(events, historySearchEvent(int64(40+i), "one", fmt.Sprint("harness-", i), "sender", "这个 harness 怎么设计"))
	}
	for _, event := range events {
		if err := s.AppendMessageEvent(ctx, "bot:group:one", event); err != nil {
			t.Fatal(err)
		}
	}
	ftsAvailable := s.historyFTS
	s.stopWALMaintenance() // 巡检 goroutine 会读 historyFTS，下面切换之前先停
	for _, useFTS := range []bool{false, true} {
		if useFTS && !ftsAvailable {
			continue
		}
		s.historyFTS = useFTS
		for _, order := range []string{"newest", "oldest"} {
			q := assistant.MessageHistorySearchQuery{Session: "bot:group:one", Text: "DeepSeek harness", ThroughTime: 100, Limit: 5, Sort: order}
			var ids []string
			for q.Offset < len(events) {
				rows, total, err := s.SearchMessageEvents(ctx, q)
				if err != nil || total != len(events) || len(rows) == 0 {
					t.Fatalf("fts=%v order=%s rows=%d total=%d err=%v", useFTS, order, len(rows), total, err)
				}
				for _, row := range rows {
					ids = append(ids, row.MessageID)
				}
				q.Offset += len(rows)
			}
			if len(ids) != len(events) || ids[0] != "target" {
				t.Fatalf("fts=%v order=%s ids=%v, want target first and every match once", useFTS, order, ids)
			}
			seen := map[string]bool{}
			for _, id := range ids {
				if seen[id] {
					t.Fatalf("fts=%v order=%s duplicate %s in %v", useFTS, order, id, ids)
				}
				seen[id] = true
			}
		}
		// 单个词不分档，仍是纯时间顺序。
		rows, _, err := s.SearchMessageEvents(ctx, assistant.MessageHistorySearchQuery{Session: "bot:group:one", Text: "deepseek", ThroughTime: 100, Limit: 1, Sort: "newest"})
		if err != nil || len(rows) != 1 || rows[0].MessageID != "deepseek-5" {
			t.Fatalf("fts=%v single word newest=%v err=%v", useFTS, rows, err)
		}
	}
}

// 同档（都只命中一个词）时先给命中稀有词的：生产 2026-12-16 找群友 11/6 发的
// nhentai 链接，「链接」在截图摘要里命中几百条、比链接那条新，只按时间排时第一页
// 全是截图，模型据此断定「没发过」。
func TestHistorySearchChronologicalRanksRareWordWithinTier(t *testing.T) {
	ctx := context.Background()
	s, err := NewSQLiteStore(filepath.Join(t.TempDir(), "rarity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	events := []assistant.MessageEvent{historySearchEvent(10, "one", "target", "rain", "https://nhentai.net/g/361907/")}
	for i := 0; i < 8; i++ {
		events = append(events, historySearchEvent(int64(20+i), "one", fmt.Sprint("link-", i), "rain", "截图里有一个下载链接"))
	}
	for _, event := range events {
		if err := s.AppendMessageEvent(ctx, "bot:group:one", event); err != nil {
			t.Fatal(err)
		}
	}
	ftsAvailable := s.historyFTS
	s.stopWALMaintenance()
	for _, useFTS := range []bool{false, true} {
		if useFTS && !ftsAvailable {
			continue
		}
		s.historyFTS = useFTS
		for _, order := range []string{"newest", "oldest"} {
			rows, total, err := s.SearchMessageEvents(ctx, assistant.MessageHistorySearchQuery{
				Session: "bot:group:one", Text: "链接 nhentai", ThroughTime: 100, Limit: 3, Sort: order,
			})
			if err != nil || total != len(events) || len(rows) == 0 || rows[0].MessageID != "target" {
				t.Fatalf("fts=%v order=%s total=%d rows=%v err=%v, want rare-word match first", useFTS, order, total, rows, err)
			}
		}
	}
}

func TestHistoryTierRarityWeights(t *testing.T) {
	got := historyTierRarityWeights([]int{327, 13, 13, 0})
	want := []int{1, 3, 3, 4}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("weights = %v, want %v", got, want)
		}
	}
}
