package miraserver

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestAntigravityModelPricing(t *testing.T) {
	cases := []struct {
		model     string
		wantOK    bool
		wantIn    int64
		wantCache int64
		wantOut   int64
		source    string
	}{
		{"gemini-4-carbon-xhigh", true, 4_000, 200, 20_000, geminiPricingSource},
		{"gemini-4-argon-high", true, 4_000, 200, 20_000, geminiPricingSource},
		{"gemini-4-neon-xhigh", true, 3_000, 150, 15_000, geminiPricingSource},
		{"models/gemini-4-neon", true, 3_000, 150, 15_000, geminiPricingSource},
		{"gemini-4-hydrogen-medium", true, 1_500, 75, 7_500, geminiPricingSource},
		{"gemini-3.8-flash-high", true, 750, 75, 3_750, geminiPricingSource},
		{"gemini-3.7-flash-low", true, 750, 75, 3_750, geminiPricingSource},
		{"gemini-3.6-flash-medium", true, 750, 75, 3_750, geminiPricingSource},
		{"gemini-3.5-flash-extra-low", true, 1_500, 150, 9_000, geminiPricingSource},
		{"gemini-3.1-pro-high", true, 2_000, 200, 12_000, geminiPricingSource},
		{"gemini-3-flash-preview", true, 500, 50, 3_000, geminiPricingSource},
		{"gemini-2.5-pro", true, 1_250, 125, 10_000, geminiPricingSource},
		{"gemini-2.5-flash-lite", true, 100, 10, 400, geminiPricingSource},
		{"gemini-2.5-flash", true, 300, 30, 2_500, geminiPricingSource},
		{"claude-opus-5-5-high", true, 4_000, 200, 20_000, claudePricingSource},
		{"claude-sonnet-5-5-medium", true, 2_000, 200, 10_000, claudePricingSource},
		// Specialized variants and unknown models must never be mispriced.
		{"gemini-3.5-flash-lite", false, 0, 0, 0, ""},
		{"gemini-3.8-flash-tts", false, 0, 0, 0, ""},
		{"gemini-2.5-flash-image-preview", false, 0, 0, 0, ""},
		{"gpt-oss-120b-maas", false, 0, 0, 0, ""},
		{"", false, 0, 0, 0, ""},
	}
	for _, tc := range cases {
		price, ok := agyModelPrice(tc.model)
		if ok != tc.wantOK {
			t.Errorf("agyModelPrice(%q) ok=%v, want %v", tc.model, ok, tc.wantOK)
			continue
		}
		if !ok {
			continue
		}
		if price.input != tc.wantIn || price.cached != tc.wantCache || price.output != tc.wantOut || price.source != tc.source {
			t.Errorf("agyModelPrice(%q) = %+v, want in=%d cached=%d out=%d source=%s",
				tc.model, price, tc.wantIn, tc.wantCache, tc.wantOut, tc.source)
		}
	}
}

func TestAntigravityUsageCostMath(t *testing.T) {
	intPtr := func(v int64) *int64 { return &v }
	var totals agyCostTotals
	// InputTokens is uncached input; OutputTokens already includes ThoughtTokens.
	totals.applyUsage(&agyUsagePayload{
		InputTokens:      intPtr(10_000),
		CachedReadTokens: intPtr(20_000),
		OutputTokens:     intPtr(4_000),
		ThoughtTokens:    intPtr(1_500),
		TotalTokens:      intPtr(34_000),
	}, "gemini-4-neon-xhigh")
	est := totals.estimateMap()
	// (10_000*3000 + 20_000*150 + 4_000*15000) / 1e9 = (30e6 + 3e6 + 60e6)/1e9 = $0.093
	got, _ := est["amount"].(float64)
	if math.Abs(got-0.093) > 1e-9 || est["status"] != "complete" || est["pricingSource"] != geminiPricingSource {
		t.Fatalf("unexpected estimate: %+v", est)
	}
	usage := totals.tokenUsageMap()
	if usage["inputTokens"] != int64(30_000) || usage["cachedInputTokens"] != int64(20_000) || usage["outputTokens"] != int64(4_000) {
		t.Fatalf("unexpected token usage: %+v", usage)
	}
}

func TestAntigravityActiveMillis(t *testing.T) {
	if got := agyActiveMillis(1000, 11000, nil); got != 10000 {
		t.Fatalf("empty intervals: %d", got)
	}
	// Overlapping parallel intervals [2000,6000] and [4000,8000] cover 6000ms; clamped interval [0,2500] extends down to 1000.
	got := agyActiveMillis(1000, 11000, [][2]int64{{4000, 8000}, {2000, 6000}, {9000, 15000}})
	// Covered: [2000,8000]=6000 + [9000,11000]=2000 => 8000 covered => 2000 active.
	if got != 2000 {
		t.Fatalf("overlapping/clamped intervals: got %d, want 2000", got)
	}
}

func TestAntigravityExtractEventImages(t *testing.T) {
	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	raw := []byte(`{"type":"acp","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"Showing binary file"}},{"type":"content","content":{"type":"image","mimeType":"image/jpg","data":"` + png + `"}},{"type":"image","mimeType":"image/png","data":"` + png + `"},{"type":"image","mimeType":"image/svg+xml","data":"` + png + `"}]}}`)
	rewritten, urls, changed := agyExtractEventImages(raw, func(index int) string {
		return "/v1/antigravity/sessions/s1/image?seq=9&index=" + string(rune('0'+index))
	})
	if !changed || len(urls) != 2 {
		t.Fatalf("changed=%v urls=%d", changed, len(urls))
	}
	if !strings.HasPrefix(urls[0], "data:image/jpeg;base64,") || !strings.HasPrefix(urls[1], "data:image/png;base64,") {
		t.Fatalf("unexpected urls: %v", urls)
	}
	var doc map[string]any
	if err := json.Unmarshal(rewritten, &doc); err != nil {
		t.Fatal(err)
	}
	parts := doc["update"].(map[string]any)["content"].([]any)
	first := parts[1].(map[string]any)["content"].(map[string]any)
	if first["href"] != "/v1/antigravity/sessions/s1/image?seq=9&index=0" || first["data"] != nil {
		t.Fatalf("nested image not rewritten cleanly: %+v", first)
	}
	second := parts[2].(map[string]any)
	if second["href"] != "/v1/antigravity/sessions/s1/image?seq=9&index=1" || second["data"] != nil {
		t.Fatalf("direct image not rewritten cleanly: %+v", second)
	}
}

func TestAntigravityUsageProjectionHelpers(t *testing.T) {
	if len(agyUsageProjectionRevision) != 16 {
		t.Fatalf("unexpected pricing revision length: %q", agyUsageProjectionRevision)
	}
	intPtr := func(v int64) *int64 { return &v }
	var totals agyCostTotals
	totals.applyUsage(&agyUsagePayload{
		InputTokens:  intPtr(1000),
		OutputTokens: intPtr(200),
	}, "gemini-4-neon-\x00xhigh")
	est := totals.estimateMap()
	models := est["models"].([]string)
	if len(models) != 1 || strings.Contains(models[0], "\x00") {
		t.Fatalf("expected NUL-sanitized model name for JSONB safety, got %+v", models)
	}
	if _, ok := agyDecodeUsagePayload([]byte(`{}`)); ok {
		t.Fatal("empty payload should be rejected as stale")
	}
	decoded, ok := agyDecodeUsagePayload([]byte(`{"costEstimate":{"status":"complete"},"tokenUsage":{"status":"complete"},"tokenUsageSummary":{"scope":"antigravity_session"}}`))
	if !ok || len(decoded) != 3 {
		t.Fatalf("valid projection payload failed decode: ok=%v decoded=%+v", ok, decoded)
	}
}
