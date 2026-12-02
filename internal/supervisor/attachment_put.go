package supervisor

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/agenttools"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// putAttachment reads the file in the running agent's filesystem view and
// uploads through that agent's credential. For a container, the launcher's
// checkout mapping is inverted before the confined read on the host mount.
func (c *Client) putAttachment(ctx context.Context, frame protocol.Frame) protocol.Frame {
	result := protocol.Frame{V: protocol.Version, Type: protocol.AttachmentPutResult, ReqID: frame.ReqID, AgentID: frame.AgentID, TurnID: frame.TurnID, RoomID: frame.RoomID}
	fail := func(code, message string) protocol.Frame { result.Code, result.Message = code, message; return result }
	c.mu.Lock()
	active, info, key := c.active[frame.AgentID], c.activeTurns[frame.AgentID], c.agentKeys[frame.AgentID]
	c.mu.Unlock()
	if frame.AgentID == "" || frame.TurnID == "" || active != frame.TurnID || info.turnID != frame.TurnID || info.mode != adapter.ModeNormal {
		return fail("turn_not_running", "the agent runs no such turn on this machine")
	}
	if info.checkout == "" || key == "" {
		return fail("no_workspace", "the turn has no checkout or key on this machine")
	}
	path := frame.AttachmentPath
	if info.launcherID != "" {
		row := c.launcherRow(info.launcherID)
		if row.ID == "" {
			return fail("invalid_path", "the agent's launcher is unavailable")
		}
		visible, err := launcherCheckout(row.LauncherDefinition, info.checkout)
		if err != nil {
			return fail("invalid_path", err.Error())
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(visible, path)
		}
		rel, err := filepath.Rel(visible, filepath.Clean(path))
		if err != nil || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fail("invalid_path", "path is outside the agent's checkout")
		}
		path = filepath.Join(info.checkout, rel)
	}
	data, name, err := agenttools.ReadAttachmentForPut(info.checkout, info.checkout, path)
	if err != nil {
		return fail("invalid_path", err.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	answer, err := agenttools.UploadAttachmentBytes(ctx, c.ServerURL, key, frame.RoomID, name, data, c.HTTPClient)
	if err != nil {
		return fail("upload_failed", err.Error())
	}
	if !json.Valid(answer) {
		return fail("upload_failed", errors.New("server returned invalid JSON").Error())
	}
	result.Details = answer
	return result
}
