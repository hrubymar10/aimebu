package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	HarnessModelsMax     = 1000
	harnessModelLabelMax = 80
	harnessModelNoteMax  = 280
)

var harnessModelSlugPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)

func modelSource(source string) string {
	if source == "detected" {
		return source
	}
	return "manual"
}

// HarnessModelFamilies are the harness families whose models the owner edits. The fake test adapter has no harness.
var HarnessModelFamilies = []string{"claude", "codex", "pi", "opencode", "vibe"}

// ErrInvalidHarnessModels wraps the reason a model list was refused.
var ErrInvalidHarnessModels = errors.New("invalid_harness_models")

// HarnessModel is one model a harness offers to spawn. The slug is the exact id the harness is started with, never an alias; the
// note is free text for the owner (a context size, a price class). Source tracks whether sync may remove the model. There is no
// default model: pickers preselect the first model of the role's pool (or the agent's own), and every spawn names its model.
type HarnessModel struct {
	Slug  string `json:"slug"`
	Label string `json:"label"`
	Note  string `json:"note"`
	// Default is read for payload compatibility and always stored as 0: the flag drove the removed default preselect.
	Default bool   `json:"default"`
	Source  string `json:"source,omitempty"`
}

// ErrStaleHarnessModels is a replace that was based on a list which has changed since.
var ErrStaleHarnessModels = errors.New("stale_harness_models")

// HarnessModelsRev names one version of a harness's list: a short digest of every model's id, label, note and default flag in order. A
// client that read a list keeps its revision and sends it back with its edit, so an edit based on a list someone else has changed in the
// meantime is refused instead of overwriting that change.
func HarnessModelsRev(models []HarnessModel) string {
	digest := sha256.New()
	for _, model := range models {
		fmt.Fprintf(digest, "%d:%s|%d:%s|%d:%s|%s\n", len(model.Slug), model.Slug, len(model.Label), model.Label, len(model.Note), model.Note, modelSource(model.Source))
	}
	return hex.EncodeToString(digest.Sum(nil))[:16]
}

// ValidateHarnessModels checks a harness's complete list. An empty list is allowed: the harness then offers nothing to spawn until a
// model is added.
func ValidateHarnessModels(family string, models []HarnessModel) error {
	known := false
	for _, name := range HarnessModelFamilies {
		known = known || name == family
	}
	if !known {
		return fmt.Errorf("unknown harness family %q", family)
	}
	if len(models) > HarnessModelsMax {
		return fmt.Errorf("at most %d models are allowed per harness", HarnessModelsMax)
	}
	seen := map[string]bool{}
	for _, model := range models {
		if model.Source != "" && model.Source != "manual" && model.Source != "detected" {
			return fmt.Errorf("invalid source for model %q", model.Slug)
		}
		if family == "opencode" && !strings.Contains(model.Slug, "/") {
			return fmt.Errorf("OpenCode model %q must be provider/model", model.Slug)
		}
		if !harnessModelSlugPattern.MatchString(model.Slug) {
			return fmt.Errorf("invalid model id %q", model.Slug)
		}
		if seen[model.Slug] {
			return fmt.Errorf("duplicate model id %q", model.Slug)
		}
		seen[model.Slug] = true
		if model.Label == "" || utf8.RuneCountInString(model.Label) > harnessModelLabelMax {
			return fmt.Errorf("model %q needs a label of at most %d characters", model.Slug, harnessModelLabelMax)
		}
		if utf8.RuneCountInString(model.Note) > harnessModelNoteMax {
			return fmt.Errorf("the note of model %q is longer than %d characters", model.Slug, harnessModelNoteMax)
		}
	}
	return nil
}

// ValidHarnessModelSlug says whether a model id is acceptable as a command-line value.
func ValidHarnessModelSlug(slug string) bool { return harnessModelSlugPattern.MatchString(slug) }

// HarnessModels returns a harness's models in the owner's order.
func (s *Store) HarnessModels(ctx context.Context, launcherID string) ([]HarnessModel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT slug,label,note,is_default,source FROM harness_model WHERE launcher_id=? AND available=1 ORDER BY position`, launcherID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	models := []HarnessModel{}
	for rows.Next() {
		var model HarnessModel
		if err := rows.Scan(&model.Slug, &model.Label, &model.Note, &model.Default, &model.Source); err != nil {
			return nil, err
		}
		models = append(models, model)
	}
	return models, rows.Err()
}

// SpawnModelLabels finds labels for the requested model on matching launchers.
// The slug remains valid even when a launcher has not listed that model.
func (s *Store) SpawnModelLabels(ctx context.Context, tool, variant, model string) ([]string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT m.label FROM harness_model m
		JOIN machine_launcher l ON l.id=m.launcher_id
		WHERE l.tool=? AND (l.name=? OR (?='docker' AND l.name='harness-docker')) AND m.slug=?`, tool, variant, variant, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var labels []string
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			return nil, err
		}
		labels = append(labels, label)
	}
	return labels, rows.Err()
}

// MachineHarnessModels returns the models of every harness of a machine, by launcher id.
func (s *Store) MachineHarnessModels(ctx context.Context, machineID string) (map[string][]HarnessModel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.launcher_id,m.slug,m.label,m.note,m.is_default,m.source FROM harness_model m JOIN machine_launcher l ON l.id=m.launcher_id
		WHERE l.machine_id=? AND m.available=1 ORDER BY m.launcher_id,m.position`, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	models := map[string][]HarnessModel{}
	for rows.Next() {
		var id string
		var model HarnessModel
		if err := rows.Scan(&id, &model.Slug, &model.Label, &model.Note, &model.Default, &model.Source); err != nil {
			return nil, err
		}
		models[id] = append(models[id], model)
	}
	return models, rows.Err()
}

// ReplaceHarnessModels replaces a harness's whole list atomically and records the change in the machine's launcher activity. The list is
// validated against the harness's family; sql.ErrNoRows when the harness is not on that machine.
func (s *Store) ReplaceHarnessModels(ctx context.Context, actor, machineID, launcherID string, models []HarnessModel) error {
	return s.ReplaceHarnessModelsIfRev(ctx, actor, machineID, launcherID, models, "")
}

// ReplaceHarnessModelsIfRev is ReplaceHarnessModels for an edit based on the list with revision expectedRev (see HarnessModelsRev): when the
// stored list is no longer that one it changes nothing and answers ErrStaleHarnessModels. An empty expectedRev replaces unconditionally.
func (s *Store) ReplaceHarnessModelsIfRev(ctx context.Context, actor, machineID, launcherID string, models []HarnessModel, expectedRev string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var family string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT tool FROM machine_launcher WHERE id=? AND machine_id=?`, launcherID, machineID).Scan(&family); err != nil {
			return err
		}
		if expectedRev != "" {
			current, err := tx.harnessModelList(launcherID)
			if err != nil {
				return err
			}
			if HarnessModelsRev(current) != expectedRev {
				return ErrStaleHarnessModels
			}
		}
		if err := ValidateHarnessModels(family, models); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalidHarnessModels, err.Error())
		}
		before, err := tx.harnessModelSlugs(launcherID)
		if err != nil {
			return err
		}
		// An agent keeps its configured model when detection stops offering it.
		// Keep such a row hidden from the harness list and new spawns.
		incoming := make(map[string]bool, len(models))
		for _, model := range models {
			incoming[model.Slug] = true
		}
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT slug,label,note,source FROM harness_model WHERE launcher_id=? AND (source='detected' OR available=0)`, launcherID)
		if err != nil {
			return err
		}
		tombstones := []HarnessModel{}
		for rows.Next() {
			var model HarnessModel
			if err := rows.Scan(&model.Slug, &model.Label, &model.Note, &model.Source); err != nil {
				rows.Close()
				return err
			}
			if incoming[model.Slug] {
				continue
			}
			var used bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent WHERE launcher_id=? AND model=?)`, launcherID, model.Slug).Scan(&used); err != nil {
				rows.Close()
				return err
			}
			if used {
				tombstones = append(tombstones, model)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM harness_model WHERE launcher_id=?`, launcherID); err != nil {
			return err
		}
		for i, model := range models {
			if _, err := tx.Exec(`INSERT INTO harness_model(launcher_id,slug,label,note,is_default,position,source) VALUES (?,?,?,?,0,?,?)`, launcherID, model.Slug, model.Label, model.Note, i, modelSource(model.Source)); err != nil {
				return err
			}
		}
		for i, model := range tombstones {
			if _, err := tx.Exec(`INSERT INTO harness_model(launcher_id,slug,label,note,is_default,position,source,available) VALUES (?,?,?,?,0,?,?,0)`, launcherID, model.Slug, model.Label, model.Note, len(models)+i, modelSource(model.Source)); err != nil {
				return err
			}
		}
		id, err := newID("mla")
		if err != nil {
			return err
		}
		after := make([]string, 0, len(models))
		for _, model := range models {
			after = append(after, model.Slug)
		}
		_, err = tx.Exec(`INSERT INTO machine_launcher_activity(id,machine_id,launcher_id,actor,action,before_json,after_json,created_at) VALUES (?,?,?,?,?,?,?,?)`,
			id, machineID, launcherID, actor, "models", before, jsonList(after), timestamp())
		return err
	})
}

func (tx *Tx) harnessModelList(launcherID string) ([]HarnessModel, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT slug,label,note,is_default,source FROM harness_model WHERE launcher_id=? AND available=1 ORDER BY position`, launcherID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	models := []HarnessModel{}
	for rows.Next() {
		var model HarnessModel
		if err := rows.Scan(&model.Slug, &model.Label, &model.Note, &model.Default, &model.Source); err != nil {
			return nil, err
		}
		models = append(models, model)
	}
	return models, rows.Err()
}

func (tx *Tx) harnessModelSlugs(launcherID string) (string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT slug FROM harness_model WHERE launcher_id=? AND available=1 ORDER BY position`, launcherID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var slugs []string
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return "", err
		}
		slugs = append(slugs, slug)
	}
	return jsonList(slugs), rows.Err()
}
