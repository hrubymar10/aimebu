// Command pricing-sync checks internal/pricing/models.json against the
// official price list and proposes the diff. It writes only when asked with
// -write or with an interactive yes, so a person confirms every price change
// before it is committed.
//
// usage: go run ./scripts/pricing-sync [-write] [-url URL] [-file PATH]
//
// It runs only by hand before a release: network access is needed, so it is
// never part of the tests or the gate. It exits nonzero when a model the app
// uses is missing from the official list or from the planned result, so a
// release cannot ship with an unpriced pool or harness model.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const defaultURL = "https://developers.openai.com/api/docs/pricing.md"

// longPromptThreshold is the boundary the official Standard table states:
// short context is up to 272K input tokens, long context is above it.
const longPromptThreshold = 272000

// requiredModels are the gpt-6 models the shipped role pools and the Codex
// harness catalog name. Every one of them must have a price: a turn on a
// model without one has no cost estimate, so its spend is missing from the
// usage totals. The catalog is also read at run time; this list covers a
// machine without the catalog command.
var requiredModels = []string{
	"gpt-6.3-astra",
	"gpt-6.2-sol",
	"gpt-6.2-astra",
	"gpt-6.1-sol",
	"gpt-6.1-terra",
	"gpt-6-sol",
	"gpt-6-luna",
	"gpt-6-astra",
}

// LongPrompt is a model's long-context tier.
type LongPrompt struct {
	ThresholdInputTokens int64   `json:"threshold_input_tokens"`
	Input                float64 `json:"input"`
	Output               float64 `json:"output"`
}

// Model is one price entry: four Standard short-context rates and a source
// URL, plus the optional long-context tier.
type Model struct {
	Input      float64     `json:"input"`
	Output     float64     `json:"output"`
	CacheRead  float64     `json:"cache_read"`
	CacheWrite float64     `json:"cache_write"`
	Source     string      `json:"source"`
	LongPrompt *LongPrompt `json:"long_prompt,omitempty"`
}

// File is the committed shape of internal/pricing/models.json.
type File struct {
	PricingAsOf string           `json:"pricing_as_of"`
	Models      map[string]Model `json:"models"`
}

func main() {
	write := flag.Bool("write", false, "write the proposed list; without it the run only prints the diff")
	url := flag.String("url", defaultURL, "official price list page")
	file := flag.String("file", "internal/pricing/models.json", "price list to check")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/pricing-sync [-write] [-url URL] [-file PATH]")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	catalog, err := catalogModels(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pricing-sync: harness catalog:", err)
		os.Exit(1)
	}
	plan, diff, changed, err := planFile(ctx, *url, *file, time.Now().UTC(), fetch, catalog)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pricing-sync:", err)
		os.Exit(1)
	}
	if diff != "" {
		fmt.Print(diff)
	}
	if !changed {
		fmt.Printf("%s is up to date\n", *file)
		return
	}
	save := *write
	if !save {
		if interactive() {
			save = confirm(os.Stdin, os.Stdout, fmt.Sprintf("Write %s? [y/N] ", *file))
		} else {
			fmt.Printf("dry run: %s is not written; pass -write to save the diff\n", *file)
		}
	}
	if !save {
		return
	}
	if err := writeModels(*file, plan); err != nil {
		fmt.Fprintln(os.Stderr, "pricing-sync:", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s\n", *file)
}

// fetch downloads the page.
func fetch(ctx context.Context, url string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "aimebu-pricing-sync")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, response.Status)
	}
	return io.ReadAll(io.LimitReader(response.Body, 8<<20))
}

// catalogModels reads the Codex model catalog when the command is installed.
// Only the listed, non-hidden gpt-6 models matter here: the app prices those,
// and a catalog model without a price would leave its turns without a cost.
func catalogModels(ctx context.Context) ([]string, error) {
	path, err := exec.LookPath("codex")
	if err != nil {
		return nil, nil
	}
	output, err := exec.CommandContext(ctx, path, "debug", "models").Output()
	if err != nil {
		return nil, fmt.Errorf("codex debug models: %w", err)
	}
	return parseCatalogModels(output)
}

func parseCatalogModels(data []byte) ([]string, error) {
	var value struct {
		Models []struct {
			Slug       string `json:"slug"`
			Visibility string `json:"visibility"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	var models []string
	for _, model := range value.Models {
		if model.Visibility == "list" && strings.HasPrefix(model.Slug, "gpt-6") {
			models = append(models, model.Slug)
		}
	}
	sort.Strings(models)
	return models, nil
}

// run is the test entry point: plan the file and write it when write is true.
func run(ctx context.Context, url, file string, now time.Time, get func(context.Context, string) ([]byte, error), write bool) (string, error) {
	plan, diff, changed, err := planFile(ctx, url, file, now, get, nil)
	if err != nil {
		return "", err
	}
	if changed && write {
		if err := writeModels(file, plan); err != nil {
			return "", err
		}
	}
	return diff, nil
}

// planFile downloads the page, checks that every model the app uses is priced,
// and returns the proposed file and its diff. It never writes.
func planFile(ctx context.Context, url, file string, now time.Time, get func(context.Context, string) ([]byte, error), catalog []string) (File, string, bool, error) {
	page, err := get(ctx, url)
	if err != nil {
		return File{}, "", false, err
	}
	rates, err := parseStandardPricing(string(page))
	if err != nil {
		return File{}, "", false, err
	}
	current, oldSchema, err := readModels(file)
	if err != nil {
		return File{}, "", false, err
	}
	required := make([]string, 0, len(requiredModels)+len(catalog)+len(current.Models))
	seen := map[string]bool{}
	for _, models := range [][]string{requiredModels, catalog} {
		for _, model := range models {
			if !seen[model] {
				required, seen[model] = append(required, model), true
			}
		}
	}
	for model := range current.Models {
		if !seen[model] {
			required, seen[model] = append(required, model), true
		}
	}
	sort.Strings(required)
	for _, model := range required {
		if _, ok := rates[model]; !ok {
			return File{}, "", false, fmt.Errorf("model %q is used by the app but missing from %s; add it to the price list by hand or stop using it", model, url)
		}
	}
	updated := File{PricingAsOf: now.Format("2006-01-02"), Models: make(map[string]Model, len(current.Models)+len(required))}
	for model, rate := range current.Models {
		updated.Models[model] = rate
	}
	var added, changed []string
	for _, model := range required {
		official := rates[model]
		official.Source = url
		before, present := updated.Models[model]
		if !present {
			updated.Models[model] = official
			added = append(added, "+ "+describe(model, official))
			continue
		}
		updated.Models[model] = official
		if line := changeLine(model, before, official); line != "" {
			changed = append(changed, line)
		}
	}
	sort.Strings(added)
	sort.Strings(changed)
	var diff strings.Builder
	if current.PricingAsOf != updated.PricingAsOf {
		fmt.Fprintf(&diff, "pricing_as_of %s -> %s\n", current.PricingAsOf, updated.PricingAsOf)
	}
	diff.WriteString(strings.Join(append(added, changed...), ""))
	return updated, diff.String(), oldSchema || len(added) > 0 || len(changed) > 0 || current.PricingAsOf != updated.PricingAsOf, nil
}

func describe(model string, rate Model) string {
	line := fmt.Sprintf("%s input=%s output=%s cache_read=%s cache_write=%s", model,
		money(rate.Input), money(rate.Output), money(rate.CacheRead), money(rate.CacheWrite))
	if rate.LongPrompt != nil {
		line += fmt.Sprintf(" long_prompt>%d input=%s output=%s", rate.LongPrompt.ThresholdInputTokens,
			money(rate.LongPrompt.Input), money(rate.LongPrompt.Output))
	}
	return line + "\n"
}

func changeLine(model string, before, after Model) string {
	if before.Input == after.Input && before.Output == after.Output && before.CacheRead == after.CacheRead &&
		before.CacheWrite == after.CacheWrite && before.Source == after.Source && sameLongPrompt(before.LongPrompt, after.LongPrompt) {
		return ""
	}
	return "~ " + describe(model, after)
}

func sameLongPrompt(a, b *LongPrompt) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// parseStandardPricing reads the Standard short-context table: input, output,
// cached input, the 30-minute cache write, and the long-context input and
// output, in dollars per million tokens. Rows with a non-numeric short rate (a
// model that has no such tier) are skipped.
func parseStandardPricing(page string) (map[string]Model, error) {
	lines := strings.Split(page, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "### Standard pricing data" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return nil, errors.New("the Standard pricing data section is missing")
	}
	header := -1
	for i := start; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		cells := tableCells(line)
		if len(cells) > 4 && cells[1] == "Short context input" {
			header = i
			break
		}
		if !strings.HasPrefix(line, "|") {
			break
		}
	}
	if header < 0 {
		return nil, errors.New("the Standard pricing table header is missing")
	}
	rates := map[string]Model{}
	for i := header + 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "|") {
			break
		}
		cells := tableCells(line)
		if len(cells) < 8 || strings.HasPrefix(cells[1], "---") {
			continue
		}
		model := strings.TrimSpace(cells[0])
		if model == "" || strings.Contains(model, "(") {
			continue
		}
		input, ok := dollars(cells[1])
		if !ok {
			continue
		}
		output, ok := dollars(cells[2])
		if !ok {
			continue
		}
		read, ok := dollars(cells[3])
		if !ok {
			continue
		}
		write, ok := dollars(cells[4])
		if !ok {
			continue
		}
		rate := Model{Input: input, Output: output, CacheRead: read, CacheWrite: write}
		// Columns: model, short input, short output, short cached, 30m write,
		// 12h write, long input, long output, ...
		if longInput, ok := dollars(cells[6]); ok {
			if longOutput, ok := dollars(cells[7]); ok {
				rate.LongPrompt = &LongPrompt{ThresholdInputTokens: longPromptThreshold, Input: longInput, Output: longOutput}
			}
		}
		rates[model] = rate
	}
	if len(rates) == 0 {
		return nil, errors.New("the Standard pricing table had no usable rows")
	}
	return rates, nil
}

// tableCells splits one Markdown table row into its trimmed cells.
func tableCells(line string) []string {
	parts := strings.Split(line, "|")
	cells := make([]string, 0, len(parts))
	for i, part := range parts {
		if i == 0 || i == len(parts)-1 {
			continue
		}
		cells = append(cells, strings.TrimSpace(part))
	}
	return cells
}

// dollars reads a "$8.00" cell.
func dollars(cell string) (float64, bool) {
	cell = strings.TrimSpace(cell)
	if !strings.HasPrefix(cell, "$") {
		return 0, false
	}
	value, err := strconv.ParseFloat(strings.TrimPrefix(cell, "$"), 64)
	if err != nil || value <= 0 {
		return 0, false
	}
	return value, true
}

// readModels reads the price list. The old shape (a per-model as_of and no
// top-level pricing_as_of) is accepted so the first run can migrate it; the
// caller then writes the current shape.
func readModels(file string) (File, bool, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return File{}, false, err
	}
	var probe struct {
		PricingAsOf *string                    `json:"pricing_as_of"`
		Models      map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return File{}, false, fmt.Errorf("%s: %w", file, err)
	}
	value := File{PricingAsOf: "", Models: map[string]Model{}}
	if probe.PricingAsOf != nil {
		value.PricingAsOf = *probe.PricingAsOf
	}
	for model, raw := range probe.Models {
		var rate Model
		if err := json.Unmarshal(raw, &rate); err != nil {
			return File{}, false, fmt.Errorf("%s: %s: %w", file, model, err)
		}
		value.Models[model] = rate
	}
	return value, probe.PricingAsOf == nil, nil
}

func money(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// writeModels writes the list with stable, readable formatting.
func writeModels(file string, list File) error {
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(file)
	temp, err := os.CreateTemp(dir, ".models-*.json")
	if err != nil {
		return err
	}
	name := temp.Name()
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		os.Remove(name)
		return err
	}
	if err := temp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, file)
}

// interactive says whether the run has a person at a terminal to ask.
func interactive() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func confirm(stdin io.Reader, stdout io.Writer, prompt string) bool {
	fmt.Fprint(stdout, prompt)
	answer, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}
