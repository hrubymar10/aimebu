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
	return &protocol.DiskWatchSettings{Roots: roots, NoticeUsedPercent: settings.NoticeUsedPercent, NoticeFreeBytes: settings.NoticeFreeBytes}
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
		item := store.DiskWatchVolume{Volume: volume.Volume, FreeBytes: volume.FreeBytes, TotalBytes: volume.TotalBytes,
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
}

// diskSettings handles GET and PUT /api/disk/settings: the global notice and refusal levels.
func (s *Server) diskSettings(w http.ResponseWriter, r *http.Request) {
	if !s.adminMachine(w, r) {
		return
	}
	current, err := s.Store.DiskSettings(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, current)
		return
	}
	var req struct {
		NoticeUsedPercent  *int   `json:"notice_used_percent"`
		NoticeFreeBytes    *int64 `json:"notice_free_bytes"`
		RefusalUsedPercent *int   `json:"refusal_used_percent"`
		RefusalFreeBytes   *int64 `json:"refusal_free_bytes"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.NoticeUsedPercent == nil && req.NoticeFreeBytes == nil && req.RefusalUsedPercent == nil && req.RefusalFreeBytes == nil {
		apiError(w, 400, "invalid_request", "one of notice_used_percent, notice_free_bytes, refusal_used_percent or refusal_free_bytes is required")
		return
	}
	if req.NoticeUsedPercent != nil {
		current.NoticeUsedPercent = *req.NoticeUsedPercent
	}
	if req.NoticeFreeBytes != nil {
		current.NoticeFreeBytes = *req.NoticeFreeBytes
	}
	if req.RefusalUsedPercent != nil {
		current.RefusalUsedPercent = *req.RefusalUsedPercent
	}
	if req.RefusalFreeBytes != nil {
		current.RefusalFreeBytes = *req.RefusalFreeBytes
	}
	if !store.ValidDiskSettings(current) {
		apiError(w, 400, "invalid_request", "used percentages must be 1-100, free bytes positive, and the notice level no stricter than the refusal level")
		return
	}
	if err := s.Store.SetDiskSettings(r.Context(), current); err != nil {
		if errors.Is(err, store.ErrInvalidDiskSettings) {
			apiError(w, 400, "invalid_request", err.Error())
			return
		}
		fail(w, err)
		return
	}
	s.pushDiskWatchConfigAll(r.Context())
	writeJSON(w, 200, current)
}

// diskAdmissionRefusal returns the refusal message when a fresh reading of the machine's data-root volume or the volume holding
// path is at or above the refusal level. A machine with no fresh reading (unsupported, never reported, or reported over 15 minutes
// ago) never blocks admission.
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
			if !freespace.AtOrAbove(usage, settings.RefusalUsedPercent, settings.RefusalFreeBytes) {
				continue
			}
			return fmt.Sprintf("the volume %s on machine %s is too full to start new work: %s free (%d%% used), at or above the refusal level (%d%% used or at most %s free). Free space first (the Health page shows the figures).",
				row.Volume, row.MachineName, freespace.FormatBytes(row.FreeBytes), freespace.PercentUsed(usage),
				settings.RefusalUsedPercent, freespace.FormatBytes(settings.RefusalFreeBytes))
		}
	}
	return ""
}
