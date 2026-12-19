package updatecheck

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/configroot"
)

const homebrewReleasesURL = "https://api.github.com/repos/hrubymar10/aimebu/releases?per_page=30"

// HomebrewExecutable reports whether the resolved binary is inside a formula's
// Cellar entry. The path is injectable so tests need no Homebrew installation.
func HomebrewExecutable(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(resolved)), "/")
	for i := 0; i+3 < len(parts); i++ {
		if parts[i] == "Cellar" && parts[i+1] == "aimebu" && parts[i+2] != "" && parts[i+3] != "" {
			return true
		}
	}
	return false
}

func RunningHomebrew() bool {
	path, err := os.Executable()
	return err == nil && HomebrewExecutable(path)
}

// CheckHomebrew compares the running formula with published releases. The tap
// follows every published tag, so it uses the same channel as a clone install.
func CheckHomebrew(ctx context.Context, client *http.Client, url, runningVersion string) (Status, error) {
	status := Status{CheckedAt: time.Now().UTC()}
	if url == "" {
		url = homebrewReleasesURL
	}
	version := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(runningVersion), "aimebu"))
	if _, ok := ParseDescribe(version); !ok {
		return status, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return status, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "aimebu-server")
	response, err := client.Do(req)
	if err != nil {
		return status, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return status, fmt.Errorf("release list: HTTP %d", response.StatusCode)
	}
	var releases []struct {
		Tag   string `json:"tag_name"`
		Draft bool   `json:"draft"`
	}
	if err := json.NewDecoder(response.Body).Decode(&releases); err != nil {
		return status, err
	}
	var tags []string
	for _, release := range releases {
		if !release.Draft {
			tags = append(tags, release.Tag)
		}
	}
	root, _ := configroot.FromEnv()
	channel := channelFromEnvironment(root)
	if channel == "" {
		channel = DefaultChannel(tags, version)
	}
	status.Channel = channel
	if channel == Edge || strings.HasPrefix(channel, Edge+":") {
		return status, nil
	}
	target, ok := SelectTag(tags, version, channel)
	if !ok {
		return status, nil
	}
	if newer, comparable := IsNewer(target, version); comparable && newer {
		status.State, status.Version = "available", target
	}
	return status, nil
}
