// Package pricing estimates token cost from a dated, reviewed price list.
package pricing

import (
	"bytes"
	_ "embed"
	"fmt"
	"net/url"
	"sort"
	"time"

	"github.com/goccy/go-json"
)

// LongPrompt is a model's long-context tier: turns whose fresh input exceeds
// ThresholdInputTokens are priced with these input and output rates instead
// of the standard ones. The cache rates stay the standard ones.
type LongPrompt struct {
	ThresholdInputTokens int64   `json:"threshold_input_tokens"`
	Input                float64 `json:"input"`
	Output               float64 `json:"output"`
}

// Rate is one model's Standard short-context price, in US dollars per million
// tokens, plus the optional long-context tier.
type Rate struct {
	Input      float64     `json:"input"`
	Output     float64     `json:"output"`
	CacheRead  float64     `json:"cache_read"`
	CacheWrite float64     `json:"cache_write"`
	Source     string      `json:"source"`
	LongPrompt *LongPrompt `json:"long_prompt,omitempty"`
}

//go:embed models.json
var listJSON []byte

var list, asOf = load(listJSON)

// AsOf is the date the shipped price list was checked.
func AsOf() string { return asOf }

// load reads and validates the committed price list. A malformed list is a
// build-time mistake, so it panics instead of serving wrong costs: an unknown
// field, a missing or negative rate, or a priced model without a first-party
// source URL all fail here.
func load(data []byte) (map[string]Rate, string) {
	var top struct {
		PricingAsOf *string                    `json:"pricing_as_of"`
		Models      map[string]json.RawMessage `json:"models"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&top); err != nil {
		panic(fmt.Errorf("pricing: %w", err))
	}
	if top.PricingAsOf == nil {
		panic("pricing: pricing_as_of is missing")
	}
	if _, err := time.Parse("2006-01-02", *top.PricingAsOf); err != nil {
		panic(fmt.Errorf("pricing: pricing_as_of: %w", err))
	}
	rates := make(map[string]Rate, len(top.Models))
	for model, raw := range top.Models {
		rate, err := loadRate(raw)
		if err != nil {
			panic(fmt.Errorf("pricing: %s: %w", model, err))
		}
		rates[model] = rate
	}
	return rates, *top.PricingAsOf
}

func loadRate(raw json.RawMessage) (Rate, error) {
	var wire struct {
		Input      *float64 `json:"input"`
		Output     *float64 `json:"output"`
		CacheRead  *float64 `json:"cache_read"`
		CacheWrite *float64 `json:"cache_write"`
		Source     *string  `json:"source"`
		LongPrompt *struct {
			ThresholdInputTokens *int64   `json:"threshold_input_tokens"`
			Input                *float64 `json:"input"`
			Output               *float64 `json:"output"`
		} `json:"long_prompt"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return Rate{}, err
	}
	values := []struct {
		name  string
		value *float64
	}{{"input", wire.Input}, {"output", wire.Output}, {"cache_read", wire.CacheRead}, {"cache_write", wire.CacheWrite}}
	rate := Rate{}
	nonzero := false
	for _, item := range values {
		if item.value == nil {
			return Rate{}, fmt.Errorf("%s rate is missing", item.name)
		}
		if *item.value < 0 {
			return Rate{}, fmt.Errorf("%s rate is negative", item.name)
		}
		nonzero = nonzero || *item.value > 0
	}
	rate.Input, rate.Output, rate.CacheRead, rate.CacheWrite = *wire.Input, *wire.Output, *wire.CacheRead, *wire.CacheWrite
	if wire.Source != nil {
		rate.Source = *wire.Source
	}
	if nonzero {
		source, err := url.Parse(rate.Source)
		if err != nil || source.Scheme != "https" || source.Host == "" {
			return Rate{}, fmt.Errorf("source is not an https page: %q", rate.Source)
		}
	}
	if wire.LongPrompt != nil {
		long := wire.LongPrompt
		if long.ThresholdInputTokens == nil || *long.ThresholdInputTokens <= 0 {
			return Rate{}, fmt.Errorf("long_prompt threshold_input_tokens is missing or not positive")
		}
		if long.Input == nil || long.Output == nil || *long.Input < 0 || *long.Output < 0 {
			return Rate{}, fmt.Errorf("long_prompt input or output is missing or negative")
		}
		rate.LongPrompt = &LongPrompt{ThresholdInputTokens: *long.ThresholdInputTokens, Input: *long.Input, Output: *long.Output}
	}
	return rate, nil
}

// Models lists the priced model names in sorted order, for the startup backfill
// that only fills a turn whose model the list currently prices.
func Models() []string {
	names := make([]string, 0, len(list))
	for name := range list {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Priced says whether the list carries a rate for the model.
func Priced(model string) bool {
	_, ok := list[model]
	return ok
}

// Estimate returns nil for a model without a rate or a turn without both
// input and output counts. The counts must be disjoint: fresh input, cache
// reads, and cache writes are priced separately. A long-prompt tier prices
// the whole turn's fresh input and output when the fresh input exceeds its
// threshold.
func Estimate(model string, input, output, cacheRead, cacheWrite *int64) *float64 {
	return estimate(model, input, output, cacheRead, cacheWrite, true)
}

// EstimateAtBaseRate prices a report whose token counts are a harness
// session's running totals rather than one request's own (a cold Codex
// thread's turn.completed): whether that request crossed the model's
// long-prompt threshold is unknown, so the base rate prices it and the
// result stays an estimate.
func EstimateAtBaseRate(model string, input, output, cacheRead, cacheWrite *int64) *float64 {
	return estimate(model, input, output, cacheRead, cacheWrite, false)
}

func estimate(model string, input, output, cacheRead, cacheWrite *int64, longTier bool) *float64 {
	rate, ok := list[model]
	if !ok || input == nil || output == nil || *input < 0 || *output < 0 {
		return nil
	}
	read, write := int64(0), int64(0)
	if cacheRead != nil {
		if *cacheRead < 0 {
			return nil
		}
		read = *cacheRead
	}
	if cacheWrite != nil {
		if *cacheWrite < 0 {
			return nil
		}
		write = *cacheWrite
	}
	inputRate, outputRate := rate.Input, rate.Output
	if longTier && rate.LongPrompt != nil && *input > rate.LongPrompt.ThresholdInputTokens {
		inputRate, outputRate = rate.LongPrompt.Input, rate.LongPrompt.Output
	}
	cost := (float64(*input)*inputRate + float64(*output)*outputRate +
		float64(read)*rate.CacheRead + float64(write)*rate.CacheWrite) / 1_000_000
	return &cost
}
