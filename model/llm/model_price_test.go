// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import "testing"

// 原厂登记了就用原厂价，不管中转标得多便宜。
func TestPriceLookupPrefersFirstParty(t *testing.T) {
	index, err := decodeModelPrices([]byte(`{
		"cheap-relay": {"models": {"gpt-x": {"cost": {"input": 0.1, "output": 0.1}}}},
		"openai": {"models": {"gpt-x": {"cost": {"input": 2, "output": 8, "cache_read": 0.5}}}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	chosen := pickPriceCandidate(index["gpt-x"])
	if chosen.provider != "openai" || chosen.price.Input != 2 {
		t.Fatalf("chosen = %#v", chosen)
	}
}

// 没有原厂时取出现最多的标价，票数相同按服务商字母序，结果固定。
func TestPriceLookupMajorityWithoutFirstParty(t *testing.T) {
	index, _ := decodeModelPrices([]byte(`{
		"b": {"models": {"m": {"cost": {"input": 1, "output": 2}}}},
		"c": {"models": {"m": {"cost": {"input": 1, "output": 2}}}},
		"a": {"models": {"m": {"cost": {"input": 9, "output": 9}}}},
		"z": {"models": {"m": {"cost": {"input": 0, "output": 0}}}}
	}`))
	chosen := pickPriceCandidate(index["m"])
	if chosen.provider != "b" || chosen.price.Input != 1 {
		t.Fatalf("chosen = %#v", chosen)
	}
	if len(index["m"]) != 3 {
		t.Fatalf("全 0 标价不该收进索引：%d", len(index["m"]))
	}
}

// 大小写不敏感；OpenRouter 风格的「厂商/模型」查不到时去掉前缀再查。
func TestPriceLookupNormalizesModelID(t *testing.T) {
	var index modelPriceIndex
	index.once.Do(func() {
		index.byID, _ = decodeModelPrices([]byte(`{"openai": {"models": {"gpt-x": {"cost": {"input": 2, "output": 8}}}}}`))
	})
	for _, id := range []string{"GPT-X", "openai/gpt-x", " gpt-x "} {
		if _, provider, ok := index.lookup(nil, id); !ok || provider != "openai" {
			t.Errorf("%q: ok=%v provider=%q", id, ok, provider)
		}
	}
	if _, _, ok := index.lookup(nil, "nope"); ok {
		t.Fatal("没有的模型不该查到")
	}
}

// 打包的快照里要真的带单价，生成器漏字段时这里先报。
func TestBundledSnapshotHasPrices(t *testing.T) {
	price, provider, ok := LookupModelPrice("gpt-4o")
	if !ok || provider != "openai" || price.Input <= 0 || price.Output <= 0 {
		t.Fatalf("gpt-4o: %#v %q %v", price, provider, ok)
	}
}
