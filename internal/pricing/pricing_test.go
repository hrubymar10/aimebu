package pricing

import (
	"math"
	"net/url"
	"sort"
	"testing"
	"time"
)

func TestPriceListAndEstimate(t *testing.T) {
	if _, err := time.Parse("2006-01-02", AsOf()); err != nil {
		t.Fatalf("invalid pricing_as_of %q: %v", AsOf(), err)
	}
	for model, rate := range list {
		if model == "" || rate.Input <= 0 || rate.Output <= 0 || rate.CacheRead <= 0 || rate.CacheWrite <= 0 {
			t.Fatalf("invalid rate for %q: %+v", model, rate)
		}
		if source, err := url.Parse(rate.Source); err != nil || source.Scheme != "https" || source.Host == "" {
			t.Fatalf("invalid price source for %q: %q", model, rate.Source)
		}
		if rate.LongPrompt != nil && (rate.LongPrompt.ThresholdInputTokens <= 0 || rate.LongPrompt.Input <= 0 || rate.LongPrompt.Output <= 0) {
			t.Fatalf("invalid long-prompt tier for %q: %+v", model, rate.LongPrompt)
		}
	}
	input, output, read, write := int64(20), int64(7), int64(80), int64(5)
	got := Estimate("gpt-6-sol", &input, &output, &read, &write)
	want := (20*2.0 + 7*10.0 + 80*0.2 + 5*2.5) / 1_000_000
	if got == nil || math.Abs(*got-want) > 1e-12 {
		t.Fatalf("estimate = %v, want %g", got, want)
	}
	for model, rates := range map[string][4]float64{
		"gpt-6.1-terra": {1.0, 5.0, 0.05, 1.25},
		"gpt-6.2-sol":   {2.0, 10.0, 0.10, 2.5},
		"gpt-6.2-astra": {8.0, 40.0, 0.40, 10.0},
		"gpt-6.3-astra": {8.0, 40.0, 0.40, 10.0},
	} {
		got = Estimate(model, &input, &output, &read, &write)
		want = (20*rates[0] + 7*rates[1] + 80*rates[2] + 5*rates[3]) / 1_000_000
		if got == nil || math.Abs(*got-want) > 1e-12 {
			t.Fatalf("%s estimate = %v, want %g", model, got, want)
		}
	}
	if Estimate("unlisted-model", &input, &output, &read, &write) != nil || Estimate("gpt-6-sol", nil, &output, nil, nil) != nil {
		t.Fatal("an unlisted model or incomplete usage was priced")
	}
	if models := Models(); len(models) != len(list) || !sort.StringsAreSorted(models) {
		t.Fatalf("Models() = %v, want every model sorted", models)
	}
	if !Priced("gpt-6.3-astra") || Priced("unlisted-model") {
		t.Fatal("Priced disagrees with the list")
	}
}

// A turn above the model's long-prompt threshold is priced with the long
// input and output rates; one at the threshold is still short context.
func TestEstimateUsesTheLongPromptTier(t *testing.T) {
	output := int64(10)
	shortInput, longInput := int64(272000), int64(272001)
	short := Estimate("gpt-6.3-astra", &shortInput, &output, nil, nil)
	long := Estimate("gpt-6.3-astra", &longInput, &output, nil, nil)
	if short == nil || long == nil {
		t.Fatal("a priced model was not estimated")
	}
	wantShort := float64(272000*8+10*40) / 1_000_000
	wantLong := float64(272001*16+10*60) / 1_000_000
	if math.Abs(*short-wantShort) > 1e-12 || math.Abs(*long-wantLong) > 1e-12 {
		t.Fatalf("short = %v (%v), long = %v (%v)", *short, wantShort, *long, wantLong)
	}
	if model, ok := list["gpt-6.3-astra"]; !ok || model.LongPrompt == nil {
		t.Fatal("gpt-6.3-astra has no long-prompt tier")
	}
}

// The committed file has the current shape: a valid date and a first-party
// source for every priced model.
func TestCommittedPriceListIsValid(t *testing.T) {
	if AsOf() == "" || len(list) == 0 {
		t.Fatal("the committed list is empty")
	}
	for model, rate := range list {
		if rate.Source == "" {
			t.Fatalf("%s has no source", model)
		}
	}
}

func TestLoadRejectsInvalidLists(t *testing.T) {
	const good = `{"pricing_as_of":"2026-12-13","models":{"m":{"input":1,"output":2,"cache_read":0.1,"cache_write":1.5,"source":"https://example.invalid/pricing"}}}`
	if _, asOf := load([]byte(good)); asOf != "2026-12-13" {
		t.Fatalf("a valid list loaded as %q", asOf)
	}
	for name, data := range map[string]string{
		"missing date":    `{"models":{}}`,
		"bad date":        `{"pricing_as_of":"13/12/2026","models":{}}`,
		"unknown top":     `{"pricing_as_of":"2026-12-13","models":{},"extra":1}`,
		"unknown model":   `{"pricing_as_of":"2026-12-13","models":{"m":{"input":1,"output":2,"cache_read":0.1,"cache_write":1.5,"source":"https://example.invalid/pricing","extra":1}}}`,
		"missing rate":    `{"pricing_as_of":"2026-12-13","models":{"m":{"input":1,"output":2,"cache_read":0.1,"source":"https://example.invalid/pricing"}}}`,
		"negative rate":   `{"pricing_as_of":"2026-12-13","models":{"m":{"input":-1,"output":2,"cache_read":0.1,"cache_write":1.5,"source":"https://example.invalid/pricing"}}}`,
		"missing source":  `{"pricing_as_of":"2026-12-13","models":{"m":{"input":1,"output":2,"cache_read":0.1,"cache_write":1.5}}}`,
		"bad long prompt": `{"pricing_as_of":"2026-12-13","models":{"m":{"input":1,"output":2,"cache_read":0.1,"cache_write":1.5,"source":"https://example.invalid/pricing","long_prompt":{"input":2,"output":3}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s loaded without failing", name)
				}
			}()
			load([]byte(data))
		})
	}
}
