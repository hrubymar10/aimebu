package pi

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

func overrideTestCatalog(window int64) []byte {
	return []byte(`{"providers":{"prov-a":{"models":[{"id":"small","contextWindow":262144},{"id":"big","contextWindow":` +
		itoa(window) + `}]},"prov-b":{"models":[{"id":"big","contextWindow":1000}]}}}`)
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestTurnCompactionSettingWritesResolvedReserve(t *testing.T) {
	setting := &adapter.CompactionSetting{Percent: 60, CapTokens: 730000, Source: "model"}
	raw, ok, applied := compactionOverrideWithSetting(overrideTestCatalog(1000000), nil, "prov-a/big", setting)
	if !ok || applied != 600000 {
		t.Fatalf("applied=%d ok=%v", applied, ok)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	reserve := doc["compaction"].(map[string]any)["modelOverrides"].(map[string]any)["prov-a/big"].(map[string]any)["reserveTokens"]
	if reserve != float64(400000) {
		t.Fatalf("reserve=%v", reserve)
	}
}

// The override is computed from the model's declared window: an exact provider/model match wins over a bare id match, and the base
// settings survive the merge.
func TestCompactionOverride(t *testing.T) {
	settings, ok := compactionOverride(overrideTestCatalog(1048576), nil, "prov-a/big")
	if !ok {
		t.Fatal("no override for the exact match")
	}
	var doc map[string]any
	if json.Unmarshal(settings, &doc) != nil {
		t.Fatal("the settings are not JSON")
	}
	compaction := doc["compaction"].(map[string]any)
	overrides := compaction["modelOverrides"].(map[string]any)
	entry := overrides["prov-a/big"].(map[string]any)
	if entry["reserveTokens"] != float64(1048576-adapter.CompactionTriggerFor(1048576)) {
		t.Fatalf("reserveTokens: %+v", entry)
	}
	// A bare id match only fills in when no exact match exists, and takes the first provider's entry in sorted order.
	settings, ok = compactionOverride(overrideTestCatalog(1048576), nil, "big")
	if !ok {
		t.Fatal("no override for the bare id match")
	}
	if json.Unmarshal(settings, &doc) != nil || doc["compaction"].(map[string]any)["modelOverrides"].(map[string]any)["prov-a/big"] == nil {
		t.Fatalf("the override names the wrong model: %s", settings)
	}
	// Each model gets 80% of its own window, capped at the incident-based trigger (reserveTokens is the rest); a
	// model with no declared window, and a catalog without the model, write nothing.
	settings, ok = compactionOverride(overrideTestCatalog(262144), nil, "prov-a/small")
	if !ok {
		t.Fatal("no override for a window below the trigger constant")
	}
	if json.Unmarshal(settings, &doc) != nil {
		t.Fatal("the settings are not JSON")
	}
	entry = doc["compaction"].(map[string]any)["modelOverrides"].(map[string]any)["prov-a/small"].(map[string]any)
	if entry["reserveTokens"] != float64(262144-262144*80/100) {
		t.Fatalf("reserveTokens for a small window: %+v", entry)
	}
	if _, ok := compactionOverride(overrideTestCatalog(0), nil, "prov-a/big"); ok {
		t.Fatal("an override was written for a model with no declared window")
	}
	// A window whose 80% reserve would fall below Pi's own default reserve (piDefaultReserveTokens, 16384) writes no override: the
	// default reserves more, so Pi then compacts earlier than the derived threshold would, never later.
	if _, ok := compactionOverride([]byte(`{"providers":{"p":{"models":[{"id":"tiny","contextWindow":32768}]}}}`), nil, "p/tiny"); ok {
		t.Fatal("an override was written whose reserve is below Pi's default")
	}
	// At the boundary the derived reserve equals Pi's default (16384, the value of piDefaultReserveTokens) and the override is still
	// written.
	settings, ok = compactionOverride([]byte(`{"providers":{"p":{"models":[{"id":"edge","contextWindow":81920}]}}}`), nil, "p/edge")
	if !ok {
		t.Fatal("no override at the reserve boundary")
	}
	if json.Unmarshal(settings, &doc) != nil {
		t.Fatal("the settings are not JSON")
	}
	entry = doc["compaction"].(map[string]any)["modelOverrides"].(map[string]any)["p/edge"].(map[string]any)
	if entry["reserveTokens"] != float64(16384) {
		t.Fatalf("reserveTokens at the boundary: %+v", entry)
	}
	if _, ok := compactionOverride(overrideTestCatalog(1048576), nil, "prov-a/absent"); ok {
		t.Fatal("an override was written for an unknown model")
	}
	// The base settings survive.
	base := []byte(`{"theme":"dark","compaction":{"enabled":false}}`)
	settings, ok = compactionOverride(overrideTestCatalog(1048576), base, "prov-a/big")
	if !ok {
		t.Fatal("no override with a base")
	}
	if json.Unmarshal(settings, &doc) != nil || doc["theme"] != "dark" {
		t.Fatalf("the base settings were lost: %s", settings)
	}
	if doc["compaction"].(map[string]any)["enabled"] != false {
		t.Fatalf("the base's compaction.enabled was overwritten: %s", settings)
	}
	if _, ok := compactionOverride([]byte(`not json`), nil, "prov-a/big"); ok {
		t.Fatal("an unreadable catalog wrote an override")
	}
}

// A native turn writes the override into its private agent directory from the person's models.json, and never copies the person's
// settings in; a real settings.json already in the private directory is merged in place.
func TestApplyCompactionConfigNative(t *testing.T) {
	agentDir, userDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(userDir, "models.json"), overrideTestCatalog(1048576), 0600); err != nil {
		t.Fatal(err)
	}
	applyCompactionConfig(agentDir, userDir, "prov-a/big")
	raw, err := os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err != nil {
		t.Fatalf("no settings written: %v", err)
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc["compaction"] == nil {
		t.Fatalf("settings: %s", raw)
	}
	if _, ok := doc["theme"]; ok {
		t.Fatalf("the person's settings were copied in: %s", raw)
	}
	// An existing real settings.json is merged, not replaced.
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"quietStartup":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	applyCompactionConfig(agentDir, userDir, "prov-a/big")
	raw, err = os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(raw, &doc) != nil || doc["quietStartup"] != true || doc["compaction"] == nil {
		t.Fatalf("the merge lost the existing settings: %s", raw)
	}
	// A model the catalog does not name writes nothing.
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"quietStartup":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	applyCompactionConfig(agentDir, userDir, "prov-a/absent")
	raw, _ = os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if string(raw) != `{"quietStartup":true}` {
		t.Fatalf("an override was written for an unknown model: %s", raw)
	}
	// A dangling models.json link in the agent directory is no source: the user directory's file is.
	if err := os.WriteFile(filepath.Join(userDir, "models.json"), []byte(`{"providers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	applyCompactionConfig(agentDir, userDir, "prov-a/big")
	raw, _ = os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if string(raw) != `{"quietStartup":true}` {
		t.Fatalf("an override was written without a catalog entry: %s", raw)
	}
}

// A Docker turn merges the copy the layer script made of the container's own settings and models: the linked-in settings.json is replaced
// by the merged copy for the turn, the person's settings ride along, and the probe directory is removed. A model at or below the trigger
// leaves the link untouched.
func TestApplyCompactionConfigFromProbe(t *testing.T) {
	agentDir := t.TempDir()
	probe := filepath.Join(agentDir, ".aimebu-probe")
	if err := os.MkdirAll(probe, 0700); err != nil {
		t.Fatal(err)
	}
	personalSettings := `{"theme":"dark","packages":["git:example.com/pkg"]}`
	if err := os.WriteFile(filepath.Join(probe, "settings.json"), []byte(personalSettings), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(probe, "models.json"), overrideTestCatalog(1048576), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(agentDir, "elsewhere", "settings.json")
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(personalSettings), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(agentDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	applyCompactionConfigFromProbe(agentDir, "prov-a/big")
	raw, err := os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err != nil {
		t.Fatalf("no merged settings: %v", err)
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc["theme"] != "dark" {
		t.Fatalf("the merged settings lost the person's settings: %s", raw)
	}
	if info, err := os.Lstat(filepath.Join(agentDir, "settings.json")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the merged settings are not a real file: %v", err)
	}
	if _, err := os.Stat(probe); !os.IsNotExist(err) {
		t.Fatalf("the probe directory survived: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("the link target was touched: %v", err)
	}
	// A model with no declared window leaves the link (and everything else) alone.
	if err := os.Remove(filepath.Join(agentDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(agentDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(probe, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(probe, "models.json"), overrideTestCatalog(0), 0600); err != nil {
		t.Fatal(err)
	}
	applyCompactionConfigFromProbe(agentDir, "prov-a/big")
	if info, err := os.Lstat(filepath.Join(agentDir, "settings.json")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced without an override: %v", err)
	}
	if _, err := os.Stat(probe); !os.IsNotExist(err) {
		t.Fatalf("the probe directory survived: %v", err)
	}
}
