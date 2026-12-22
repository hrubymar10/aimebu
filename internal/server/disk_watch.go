package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func (s *Server) diskWatchForMachine(ctx context.Context, c *machineConn) *protocol.DiskWatchSettings {
	if c == nil || !c.supportsDiskWatch {
		return nil
	}
	roots, err := s.Store.MachineDiskWatchRoots(ctx, c.id)
	if err != nil {
		return nil
	}
	settings, err := s.Store.DiskSettings(ctx)
	if err != nil {
		return nil
	}
	overrides, err := s.Store.DiskOverrides(ctx)
	if err != nil {
		return nil
	}
	reported, err := s.Store.MachineDiskVolumes(ctx, c.id, time.Now())
	if err != nil {
		return nil
	}
	reportedVolumes := make(map[string]bool, len(reported))
	for _, row := range reported {
		reportedVolumes[freespace.CanonicalVolume(row.Volume)] = true
	}
	volumes := []protocol.DiskWatchNotice{}
	for _, item := range overrides {
		if item.MachineID == c.id && reportedVolumes[freespace.CanonicalVolume(item.Volume)] {
			volumes = append(volumes, protocol.DiskWatchNotice{Volume: item.Volume, Notice: item.Notice})
		}
	}
	return &protocol.DiskWatchSettings{Roots: roots, Notice: settings.Notice, Volumes: volumes}
}

func diskWatchDigest(config *protocol.DiskWatchSettings) string {
	if config == nil {
		return ""
	}
	data, _ := json.Marshal(config)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *Server) rememberDiskWatchSent(c *machineConn, config *protocol.DiskWatchSettings) {
	c.diskWatchMu.Lock()
	c.diskWatchSent = diskWatchDigest(config)
	c.diskWatchMu.Unlock()
}

func (s *Server) sendDiskWatchIfChanged(ctx context.Context, c *machineConn) {
	if c == nil || !c.supportsDiskWatch {
		return
	}
	config := s.diskWatchForMachine(ctx, c)
	if config == nil {
		return
	}
	digest := diskWatchDigest(config)
	c.diskWatchMu.Lock()
	same := c.diskWatchSent == digest
	c.diskWatchMu.Unlock()
	if same {
		return
	}
	if err := c.send(protocol.Frame{V: protocol.Version, Type: protocol.DiskWatchConfig, DiskWatch: config}); err == nil {
		s.rememberDiskWatchSent(c, config)
	}
}

func (s *Server) pushDiskWatchConfig(ctx context.Context, machineID string) {
	s.machineMu.Lock()
	var connections []*machineConn
	if c := s.machines[machineID]; c != nil && c.supportsDiskWatch {
		connections = append(connections, c)
	}
	for _, c := range s.retiringMachines[machineID] {
		if c.supportsDiskWatch {
			connections = append(connections, c)
		}
	}
	s.machineMu.Unlock()
	for _, c := range connections {
		s.sendDiskWatchIfChanged(ctx, c)
	}
}

func (s *Server) pushDiskWatchConfigAll(ctx context.Context) {
	s.machineMu.Lock()
	var connections []*machineConn
	for _, c := range s.machines {
		if c.supportsDiskWatch {
			connections = append(connections, c)
		}
	}
	for _, list := range s.retiringMachines {
		for _, c := range list {
			if c.supportsDiskWatch {
				connections = append(connections, c)
			}
		}
	}
	s.machineMu.Unlock()
	for _, c := range connections {
		s.sendDiskWatchIfChanged(ctx, c)
	}
}

func (s *Server) applyDiskWatchFrame(ctx context.Context, c *machineConn, frame protocol.Frame) {
	report := store.DiskWatchReport{ObservedAt: frame.ObservedAt}
	for _, volume := range frame.Volumes {
		item := store.DiskWatchVolume{Volume: volume.Volume, Device: volume.Device, Label: volume.Label,
			FreeBytes: volume.FreeBytes, TotalBytes: volume.TotalBytes,
			Roots: append([]string(nil), volume.Roots...), DataRoot: volume.DataRoot}
		for _, wt := range volume.Worktrees {
			item.Worktrees = append(item.Worktrees, store.DiskWorktree{Name: wt.Name, Bytes: wt.Bytes})
		}
		report.Volumes = append(report.Volumes, item)
	}
	if err := s.Store.RecordMachineDiskReport(ctx, c.id, report); err != nil {
		log.Printf("machine %s: disk watch report not recorded: %v", c.id, err)
		return
	}
	s.diskMu.Lock()
	s.diskCache = nil
	s.diskMu.Unlock()
	s.sendDiskWatchIfChanged(ctx, c)
}

// diskSettings handles GET and PUT /api/disk/settings: the fixed built-in
// default notice and refusal levels (read-only; the defaults are no longer
// configurable) plus any per-machine, per-volume overrides. PUT replaces the
// whole override list atomically and refuses a body that still tries to set
// the defaults.
func (s *Server) diskSettings(w http.ResponseWriter, r *http.Request) {
	if !s.adminMachine(w, r) {
		return
	}
	current, err := s.Store.DiskSettings(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	overrides, err := s.Store.DiskOverrides(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	type response struct {
		store.DiskSettings
		Overrides []store.DiskOverride `json:"overrides"`
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, response{DiskSettings: current, Overrides: overrides})
		return
	}
	var raw map[string]json.RawMessage
	if !readJSON(w, r, &raw) {
		return
	}
	// A key present with a JSON null must be refused like a value: a nil
	// pointer field would silently accept {"notice":null} as "absent".
	if _, ok := raw["notice"]; ok {
		apiError(w, 400, "invalid_request", "the disk defaults are fixed at notice 85% used and refusal 3 GiB free and can no longer be changed; set a per-volume override instead")
		return
	}
	if _, ok := raw["refusal"]; ok {
		apiError(w, 400, "invalid_request", "the disk defaults are fixed at notice 85% used and refusal 3 GiB free and can no longer be changed; set a per-volume override instead")
		return
	}
	var req struct {
		Overrides *[]store.DiskOverride `json:"overrides"`
	}
	if value, ok := raw["overrides"]; ok {
		if err := json.Unmarshal(value, &req.Overrides); err != nil {
			apiError(w, 400, "invalid_request", "overrides must be a list of {machine_id, volume, notice, refusal}")
			return
		}
	}
	if req.Overrides == nil {
		apiError(w, 400, "invalid_request", "overrides is required")
		return
	}
	if err = s.Store.SetDiskOverrides(r.Context(), *req.Overrides); err != nil {
		if errors.Is(err, store.ErrInvalidDiskSettings) {
			apiError(w, 400, "invalid_request", err.Error())
			return
		}
		fail(w, err)
		return
	}
	s.pushDiskWatchConfigAll(r.Context())
	overrides, err = s.Store.DiskOverrides(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, response{DiskSettings: current, Overrides: overrides})
}

// diskAdmissionRefusal returns the refusal message when a fresh reading of the machine's data-root volume or the volume holding
// path is at or above the refusal level. A machine with no fresh reading (unsupported, never reported, or reported over 15 minutes
// ago) never blocks admission.
func diskVolumeDisplay(label, volume string) string {
	if label == "" {
		label = freespace.VolumeLabel(volume)
	}
	if label == "" || label == volume {
		return volume
	}
	if volume == "" {
		return label
	}
	return label + " (" + volume + ")"
}

func (s *Server) diskAdmissionRefusal(ctx context.Context, machineID, path string) string {
	settings, err := s.Store.DiskSettings(ctx)
	if err != nil {
		return ""
	}
	rows, err := s.Store.MachineDiskVolumes(ctx, machineID, time.Now())
	if err != nil || len(rows) == 0 {
		return ""
	}
	// Prefer the volume holding the target path; the machine's data-root volume is checked too.
	for _, match := range []func(store.MachineDiskVolume) bool{
		func(v store.MachineDiskVolume) bool { return v.PathOnVolume(path) },
		func(v store.MachineDiskVolume) bool { return v.DataRoot },
	} {
		for _, row := range rows {
			if row.Stale || !match(row) {
				continue
			}
			usage := row.Usage()
			effective := settings
			if resolved, resolveErr := s.Store.EffectiveDiskSettings(ctx, row.MachineID, row.Volume); resolveErr == nil {
				effective = resolved
			}
			if !effective.Refusal.AtOrAbove(usage) {
				continue
			}
			return fmt.Sprintf("the volume %s on machine %s is too full to start new work: %s free (%d%% used), at or above the refusal level (%s). Free space first (the Health page shows the figures).",
				diskVolumeDisplay(row.Label, row.Volume), row.MachineName, freespace.FormatBytes(row.FreeBytes), freespace.PercentUsed(usage),
				effective.Refusal.Describe())
		}
	}
	return ""
}
