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

// 目录里没有的「型号-思考档位」去掉档位后缀按原型号近似，可叠加多段，也接在去前缀
// 后面；原名查得到的不近似；max、priority 这类后缀不去。
func TestPriceLookupApproximatesReasoningSuffix(t *testing.T) {
	var index modelPriceIndex
	index.once.Do(func() {
		index.byID, _ = decodeModelPrices([]byte(`{
			"google": {"models": {"gemini-x": {"cost": {"input": 1, "output": 2}}, "gemini-x-high": {"cost": {"input": 9, "output": 9}}}},
			"openai": {"models": {"gpt-y": {"cost": {"input": 3, "output": 4}}}}
		}`))
	})
	for id, want := range map[string]string{"gemini-x-low": "gemini-x", "relay/GEMINI-X-medium": "gemini-x", "gpt-y-xhigh-thinking": "gpt-y"} {
		price, _, ok := index.lookup(nil, id)
		if !ok || price.ApproximatedBy != want {
			t.Errorf("%s: %#v %v", id, price, ok)
		}
	}
	if price, _, ok := index.lookup(nil, "gemini-x-high"); !ok || price.ApproximatedBy != "" || price.Input != 9 {
		t.Fatalf("原名查得到时不该近似：%#v", price)
	}
	for _, id := range []string{"gpt-y-max", "gpt-y-priority", "-low"} {
		if _, _, ok := index.lookup(nil, id); ok {
			t.Errorf("%s 不该近似查到", id)
		}
	}
}

// 打包的快照里要真的带单价，生成器漏字段时这里先报。
func TestBundledSnapshotHasPrices(t *testing.T) {
	price, provider, ok := LookupModelPrice("gpt-4o")
	if !ok || provider != "openai" || price.Input <= 0 || price.Output <= 0 {
		t.Fatalf("gpt-4o: %#v %q %v", price, provider, ok)
	}
}

// 按 API 地址认套餐：路径对得上的套餐服务商优先于同主机的开放平台；套餐里标了价的
// 模型、或第一家登记它的不是套餐，都不算套餐调用。
func TestLookupPlanModelByBaseURL(t *testing.T) {
	catalog := newModelsDevCatalogFromJSON([]byte(`{
		"zhipuai": {"api": "https://open.bigmodel.cn/api/paas/v4", "models": {"glm-5.3": {}}},
		"zhipuai-coding-plan": {"api": "https://open.bigmodel.cn/api/coding/paas/v4", "models": {"glm-5.3": {"canonical_model_id": "zhipuai/glm-5.3"}}},
		"kimi-code-plan-cn": {"api": "https://api.kimi.com/coding/v1", "models": {"k3": {"canonical_model_id": "moonshotai/kimi-k3"}, "priced": {}}}
	}`))
	priced := func(provider, model string) bool { return provider == "kimi-code-plan-cn" && model == "priced" }
	kimi := ProviderConfig{Provider: ProviderOpenAICompatible, BaseURL: "https://api.kimi.com/coding/v1/"}
	plan, ok := catalog.lookupPlanModel(kimi, "K3", priced)
	if !ok || plan.Provider != "kimi-code-plan-cn" || plan.Canonical != "moonshotai/kimi-k3" {
		t.Fatalf("kimi plan = %#v %v", plan, ok)
	}
	if _, ok := catalog.lookupPlanModel(kimi, "priced", priced); ok {
		t.Fatal("套餐里标了价的模型按量计费，不算套餐")
	}
	coding := ProviderConfig{Provider: ProviderOpenAICompatible, BaseURL: "https://open.bigmodel.cn/api/coding/paas/v4"}
	if plan, ok := catalog.lookupPlanModel(coding, "glm-5.3", priced); !ok || plan.Provider != "zhipuai-coding-plan" {
		t.Fatalf("coding plan = %#v %v", plan, ok)
	}
	open := ProviderConfig{Provider: ProviderOpenAICompatible, BaseURL: "https://open.bigmodel.cn/api/paas/v4"}
	if _, ok := catalog.lookupPlanModel(open, "glm-5.3", priced); ok {
		t.Fatal("开放平台地址不该认成套餐")
	}
	if _, ok := catalog.lookupPlanModel(ProviderConfig{Provider: ProviderOpenAICompatible, BaseURL: "https://relay.example.com/v1"}, "k3", priced); ok {
		t.Fatal("不认识的地址不该认成套餐")
	}
}

// 参考价取 canonical 那家自己的标价，不取别家以同一串 ID 登记的价。
func TestLookupCanonicalPricePrefersNamedProvider(t *testing.T) {
	index, err := decodeModelPrices([]byte(`{
		"openrouter": {"models": {"moonshotai/kimi-k3": {"cost": {"input": 0.1, "output": 1}}}},
		"moonshotai": {"models": {"kimi-k3": {"cost": {"input": 3, "output": 15}}}},
		"relay": {"models": {"glm-5.3": {"cost": {"input": 1, "output": 1}}}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	x := &modelPriceIndex{byID: index}
	x.once.Do(func() {})
	if price, provider, ok := x.lookupCanonical(nil, "moonshotai/kimi-k3"); !ok || provider != "moonshotai" || price.Input != 3 {
		t.Fatalf("kimi = %#v %s %v", price, provider, ok)
	}
	// 那家没标价时按模型 ID 退回目录价。
	if price, provider, ok := x.lookupCanonical(nil, "zhipuai/glm-5.3"); !ok || provider != "relay" || price.Input != 1 {
		t.Fatalf("glm = %#v %s %v", price, provider, ok)
	}
}

// 套餐服务商按名字里独立的 plan 段认。
func TestIsPlanProvider(t *testing.T) {
	for provider, want := range map[string]bool{"kimi-code-plan-cn": true, "zai-coding-plan": true, "stepfun-step-plan": true, "planetscale": false, "moonshotai": false} {
		if got := isPlanProvider(provider); got != want {
			t.Errorf("%s = %v", provider, got)
		}
	}
}

// 真实快照里 Kimi 官方编程套餐的 k3 能认出来，参考价是开放平台的 kimi-k3。
func TestBundledKimiCodePlan(t *testing.T) {
	plan, ok := LookupPlanModel(ProviderConfig{Provider: ProviderOpenAICompatible, BaseURL: "https://api.kimi.com/coding/v1"}, "k3")
	if !ok || plan.Canonical != "moonshotai/kimi-k3" {
		t.Fatalf("plan = %#v %v", plan, ok)
	}
	if price, provider, ok := LookupCanonicalPrice(plan.Canonical); !ok || provider != "moonshotai" || price.Input <= 0 {
		t.Fatalf("reference = %#v %s %v", price, provider, ok)
	}
}
