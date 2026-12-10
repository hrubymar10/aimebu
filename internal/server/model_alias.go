package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

type ambiguousModelError struct{ slugs []string }

type unlistedModelError struct{ slugs []string }

// errModelRequired says a spawn or switch named no model. There is no default model to fill in: every request names one.
var errModelRequired = errors.New("model required: with no default model, every spawn and switch names one")

func (e unlistedModelError) Error() string {
	return "model is not offered by this harness; listed slugs: " + strings.Join(e.slugs, ", ") + "; add it under Settings → Harnesses & models"
}

func (e ambiguousModelError) Error() string {
	return "model name matches several harness models: " + strings.Join(e.slugs, ", ")
}

var claudeVersionAfter = regexp.MustCompile(`^[-_ ]?(\d{1,2})(?:[-._](\d{1,2}))?(?:\D|$)`)
var claudeVersionBefore = regexp.MustCompile(`(\d{1,2})[-._](\d{1,2})[-_ ]?$`)

func claudeFamily(name string) string {
	name = strings.ToLower(name)
	for _, family := range []string{"opus", "sonnet", "haiku"} {
		if strings.Contains(name, family) {
			return family
		}
	}
	return ""
}

func claudeVersion(name string) string {
	name = strings.ToLower(name)
	family := claudeFamily(name)
	if family == "" {
		return ""
	}
	index := strings.Index(name, family)
	if match := claudeVersionAfter.FindStringSubmatch(name[index+len(family):]); match != nil {
		if match[2] != "" {
			return match[1] + "." + match[2]
		}
		return match[1]
	}
	if match := claudeVersionBefore.FindStringSubmatch(name[:index]); match != nil {
		return match[1] + "." + match[2]
	}
	return ""
}

// resolveHarnessModel gives exact harness slugs precedence, then requires a unique label or Claude family/version match.
func resolveHarnessModel(models []store.HarnessModel, wanted string) (string, bool, error) {
	if wanted == "" {
		// The harness default is gone: an omitted model is the caller's mistake, not a pick.
		return "", false, errModelRequired
	}
	for _, model := range models {
		if model.Slug == wanted {
			return model.Slug, true, nil
		}
	}
	// A name that is one entry's slug or label, ignoring case, settles it before any family guess (the browser's matchModel does the same):
	// "Opus" is the entry "opus", not also every other Claude Opus the list has.
	var loose []string
	for _, model := range models {
		if strings.EqualFold(model.Slug, wanted) || strings.EqualFold(model.Label, wanted) {
			loose = append(loose, model.Slug)
		}
	}
	if len(loose) == 1 {
		return loose[0], true, nil
	}
	wantedFamily, wantedVersion := claudeFamily(wanted), claudeVersion(wanted)
	var matches, familyMatches, aliasMatches []string
	for _, model := range models {
		if strings.EqualFold(model.Slug, wanted) || strings.EqualFold(model.Label, wanted) {
			matches = append(matches, model.Slug)
			continue
		}
		if wantedFamily == "" || (claudeFamily(model.Slug) != wantedFamily && claudeFamily(model.Label) != wantedFamily) {
			continue
		}
		version := claudeVersion(model.Slug)
		if version == "" {
			version = claudeVersion(model.Label)
		}
		if wantedVersion == "" || version == wantedVersion {
			familyMatches = append(familyMatches, model.Slug)
		} else if version == "" {
			aliasMatches = append(aliasMatches, model.Slug)
		}
	}
	if len(familyMatches) > 0 {
		matches = append(matches, familyMatches...)
	} else {
		matches = append(matches, aliasMatches...)
	}
	if len(matches) == 1 {
		return matches[0], true, nil
	}
	if len(matches) > 1 {
		sort.Strings(matches)
		return "", false, ambiguousModelError{matches}
	}
	return "", false, nil
}

func (s *Server) writeSpawnModelRefusal(w http.ResponseWriter, ctx context.Context, launcherID string, err error, agentCaller bool) {
	if errors.Is(err, errModelRequired) {
		apiError(w, 400, "model_required", err.Error())
		return
	}
	if ambiguous, ok := err.(ambiguousModelError); ok {
		apiError(w, 400, "ambiguous_model", ambiguous.Error())
		return
	}
	models, listErr := s.Store.HarnessModels(ctx, launcherID)
	if listErr != nil {
		fail(w, fmt.Errorf("list harness models: %w", listErr))
		return
	}
	slugs := make([]string, 0, len(models))
	for _, model := range models {
		slugs = append(slugs, model.Slug)
	}
	message := "model is not offered by this harness; listed slugs: " + strings.Join(slugs, ", ")
	if agentCaller {
		message = "model is not offered by this harness; pass one of these slugs: " + strings.Join(slugs, ", ")
	} else {
		message += "; add it under Settings → Harnesses & models"
	}
	apiError(w, 400, "model_unlisted", message)
}
