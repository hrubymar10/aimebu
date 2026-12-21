package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/agentlog"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

const (
	// outputReadsPerMinute bounds how often one person may read agent output: it can carry secrets, and a script has no reason to poll it.
	outputReadsPerMinute = 30
	// outputWait is how long the machine has to answer.
	outputWait = 15 * time.Second
	// sizeWait bounds the Health size question, which sits in a report that waits for every machine: a silent one adds at most this long.
	sizeWait = 5 * time.Second
)

// agentOutputView is what the route returns: a bounded tail of one of an agent's two logs (what its harness wrote to stderr, or its
// conversation), kept on the machine that ran it.
type agentOutputView struct {
	AgentID   string    `json:"agent_id"`
	Machine   string    `json:"machine_id"`
	Stream    string    `json:"stream"`
	Text      string    `json:"text"`
	Bytes     int64     `json:"bytes"`
	Files     int       `json:"files"`
	Truncated bool      `json:"truncated"`
	UpdatedAt time.Time `json:"updated_at"`
	// Withheld is how many turns of a conversation were replaced by one line each, because the reader may not see what they said.
	Withheld int `json:"withheld,omitempty"`
}

// agentOutput is GET /api/rooms/{room}/agents/{agent}/output?lines=N&stream=stderr|conversation: the end of an agent's captured stderr
// (the default, which is what a client that predates streams gets) or of its conversation log, for a project's owner or an admin. The
// output is whatever the harness printed (its tools' too), and the conversation is everything the model was asked, said and ran, so
// neither is ever offered to anyone else, neither is cached, and every read is logged with who asked. The text is read from the machine
// on demand; it is not stored on the server.
func (s *Server) agentOutput(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomAccess(w, r, r.PathValue("room"))
	if !ok {
		return
	}
	if allowed, _ := s.projectOwnerOrAdmin(w, r, room.ProjectID); !allowed {
		return
	}
	agentID := r.PathValue("agent")
	// The agent must belong to this room's project. It need not be a member now: an agent that left its room, or was stopped there, still
	// has output on its machine, and the person asking is already this project's owner or an admin.
	machineID, projectID, err := s.Store.AgentPlacement(r.Context(), agentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 404, "not_found", "no such agent in this project")
			return
		}
		fail(w, err)
		return
	}
	if projectID != room.ProjectID {
		apiError(w, 404, "not_found", "no such agent in this project")
		return
	}
	lines := 0
	if raw := r.URL.Query().Get("lines"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			apiError(w, 400, "invalid_request", "lines must be a positive number")
			return
		}
		lines = n
	}
	stream, err := agentlog.ParseStream(r.URL.Query().Get("stream"))
	if err != nil {
		apiError(w, 400, "invalid_request", "stream must be stderr or conversation")
		return
	}
	if !s.allowOutputRead(userID(r)) {
		w.Header().Set("Retry-After", "60")
		apiError(w, 429, "rate_limited", "agent output was read too often; try again in a minute")
		return
	}
	page, err := s.machineAgentLog(r.Context(), machineID, agentID, stream, lines)
	switch {
	case errors.Is(err, ErrMachineUnavailable):
		apiError(w, 409, "machine_offline", "the machine this agent runs on is not connected, and its output is kept there")
		return
	case errors.Is(err, errAgentLogsUnsupported):
		apiError(w, 409, "supervisor_outdated", "this machine's supervisor predates agent output: update the supervisor")
		return
	case errors.Is(err, errAgentConversationUnsupported):
		apiError(w, 409, "supervisor_outdated", "this machine's supervisor predates the conversation log: update the supervisor")
		return
	case errors.Is(err, agentlog.ErrNoLog):
		apiError(w, 404, "no_output", "no output has been captured for this agent")
		return
	case err != nil:
		apiError(w, 502, "output_unavailable", "the machine could not read the agent's output")
		return
	}
	page.Text = redactOutput(page.Text)
	withheld := 0
	if stream == agentlog.StreamConversation {
		// The log is one per agent, whichever room a turn served, and this route checks only the room it was asked through. A turn that
		// served a private chat is its members' to read, so what it said is taken out here for anyone else.
		page.Text, withheld, err = s.withholdPrivateTurns(r.Context(), agentID, userID(r), page)
		if err != nil {
			fail(w, err)
			return
		}
	}
	log.Printf("agent output: %s read %d bytes of %s %s (room %s, %d turns withheld)", userID(r), len(page.Text), agentID, stream, room.ID, withheld)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, agentOutputView{AgentID: agentID, Machine: machineID, Stream: string(stream), Text: page.Text, Bytes: page.Bytes, Files: page.Files, Truncated: page.Truncated, UpdatedAt: page.UpdatedAt, Withheld: withheld})
}

// allowOutputRead records a read by a person and says whether they are within the limit.
func (s *Server) allowOutputRead(user string) bool {
	s.outputMu.Lock()
	defer s.outputMu.Unlock()
	if s.outputReads == nil {
		s.outputReads = map[string][]time.Time{}
	}
	now := time.Now()
	recent := s.outputReads[user][:0]
	for _, at := range s.outputReads[user] {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	if len(recent) >= outputReadsPerMinute {
		s.outputReads[user] = recent
		return false
	}
	s.outputReads[user] = append(recent, now)
	// Whoever has not read for a minute is forgotten, so the map does not grow with every person who ever did.
	for other, times := range s.outputReads {
		if other != user && (len(times) == 0 || now.Sub(times[len(times)-1]) >= time.Minute) {
			delete(s.outputReads, other)
		}
	}
	return true
}

var errAgentLogsUnsupported = errors.New("supervisor does not keep agent output")

// errAgentConversationUnsupported: the supervisor keeps stderr but predates the conversation log. It would ignore the stream a read names
// and answer with stderr, so it is never asked.
var errAgentConversationUnsupported = errors.New("supervisor does not keep the conversation log")

var errAgentLogTurnUnsupported = errors.New("supervisor does not support exact-turn reads")

// machineAgentLog asks the machine for the end of one of an agent's logs and waits for its answer.
func (s *Server) machineAgentLog(ctx context.Context, machineID, agentID string, stream agentlog.Stream, lines int) (agentlog.Page, error) {
	conn, err := s.machineForID(machineID)
	if err != nil {
		return agentlog.Page{}, err
	}
	if !conn.supportsAgentLogs {
		return agentlog.Page{}, errAgentLogsUnsupported
	}
	wire := ""
	if stream == agentlog.StreamConversation {
		if !conn.supportsAgentConversation {
			return agentlog.Page{}, errAgentConversationUnsupported
		}
		wire = string(stream) // stderr stays unnamed, so the frame is the one an older supervisor has always been sent
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return agentlog.Page{}, err
	}
	id := hex.EncodeToString(nonce[:])
	channel := make(chan protocol.Frame, 1)
	conn.harnessMu.Lock()
	if conn.pathPending == nil {
		conn.pathPending = make(map[string]chan protocol.Frame)
	}
	conn.pathPending[id] = channel
	conn.harnessMu.Unlock()
	defer func() { conn.harnessMu.Lock(); delete(conn.pathPending, id); conn.harnessMu.Unlock() }()
	if err := conn.send(protocol.Frame{V: protocol.Version, Type: protocol.AgentLogRead, ReqID: id, AgentID: agentID, LogLines: lines, LogMaxBytes: agentlog.MaxTailBytes, LogStream: wire}); err != nil {
		return agentlog.Page{}, err
	}
	timer := time.NewTimer(outputWait)
	defer timer.Stop()
	select {
	case frame := <-channel:
		if frame.Code == "no_log" {
			return agentlog.Page{}, agentlog.ErrNoLog
		}
		if frame.Code != "" {
			return agentlog.Page{}, errors.New(frame.Message)
		}
		var page agentlog.Page
		if err := json.Unmarshal(frame.Details, &page); err != nil {
			return page, err
		}
		if stream == agentlog.StreamConversation && !conn.supportsAgentLogTurn {
			page.Turn = ""
		}
		return page, nil
	case <-conn.done:
		return agentlog.Page{}, ErrMachineUnavailable
	case <-ctx.Done():
		return agentlog.Page{}, ctx.Err()
	case <-timer.C:
		return agentlog.Page{}, errors.New("the machine did not answer")
	}
}

func (s *Server) machineAgentLogTurn(ctx context.Context, machineID, agentID, turnID string, lines int) (agentlog.Page, error) {
	conn, err := s.machineForID(machineID)
	if err != nil {
		return agentlog.Page{}, err
	}
	if !conn.supportsAgentLogs || !conn.supportsAgentConversation {
		return agentlog.Page{}, errAgentLogTurnUnsupported
	}
	if !conn.supportsAgentLogTurn {
		return agentlog.Page{}, errAgentLogTurnUnsupported
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return agentlog.Page{}, err
	}
	id := hex.EncodeToString(nonce[:])
	channel := make(chan protocol.Frame, 1)
	conn.harnessMu.Lock()
	if conn.pathPending == nil {
		conn.pathPending = make(map[string]chan protocol.Frame)
	}
	conn.pathPending[id] = channel
	conn.harnessMu.Unlock()
	defer func() { conn.harnessMu.Lock(); delete(conn.pathPending, id); conn.harnessMu.Unlock() }()
	if err := conn.send(protocol.Frame{V: protocol.Version, Type: protocol.AgentLogRead, ReqID: id, AgentID: agentID, LogLines: lines, LogMaxBytes: agentlog.MaxTailBytes, LogStream: string(agentlog.StreamConversation), LogTurnID: turnID}); err != nil {
		return agentlog.Page{}, err
	}
	timer := time.NewTimer(outputWait)
	defer timer.Stop()
	select {
	case frame := <-channel:
		switch frame.Code {
		case "no_log":
			return agentlog.Page{}, agentlog.ErrNoLog
		case "turn_not_found":
			return agentlog.Page{}, agentlog.ErrTurnNotFound
		case "":
		default:
			if frame.Message != "" {
				return agentlog.Page{}, errors.New(frame.Message)
			}
			return agentlog.Page{}, errors.New(frame.Code)
		}
		var page agentlog.Page
		if err := json.Unmarshal(frame.Details, &page); err != nil {
			return page, err
		}
		return page, nil
	case <-conn.done:
		return agentlog.Page{}, ErrMachineUnavailable
	case <-ctx.Done():
		return agentlog.Page{}, ctx.Err()
	case <-timer.C:
		return agentlog.Page{}, errors.New("the machine did not answer")
	}
}

// machineAgentLogSize asks a machine how much its agent output logs hold, for the Health disk report. Only the size crosses the wire.
func (s *Server) machineAgentLogSize(ctx context.Context, machineID string) (agentlog.Size, error) {
	conn, err := s.machineForID(machineID)
	if err != nil {
		return agentlog.Size{}, err
	}
	if !conn.supportsAgentLogSize {
		return agentlog.Size{}, errAgentLogsUnsupported
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return agentlog.Size{}, err
	}
	id := hex.EncodeToString(nonce[:])
	channel := make(chan protocol.Frame, 1)
	conn.harnessMu.Lock()
	if conn.pathPending == nil {
		conn.pathPending = make(map[string]chan protocol.Frame)
	}
	conn.pathPending[id] = channel
	conn.harnessMu.Unlock()
	defer func() { conn.harnessMu.Lock(); delete(conn.pathPending, id); conn.harnessMu.Unlock() }()
	if err := conn.send(protocol.Frame{V: protocol.Version, Type: protocol.AgentLogUsage, ReqID: id}); err != nil {
		return agentlog.Size{}, err
	}
	timer := time.NewTimer(sizeWait)
	defer timer.Stop()
	select {
	case frame := <-channel:
		if frame.Code != "" {
			return agentlog.Size{}, errors.New(frame.Message)
		}
		var size agentlog.Size
		if err := json.Unmarshal(frame.Details, &size); err != nil {
			return size, err
		}
		return size, nil
	case <-conn.done:
		return agentlog.Size{}, ErrMachineUnavailable
	case <-ctx.Done():
		return agentlog.Size{}, ctx.Err()
	case <-timer.C:
		return agentlog.Size{}, errors.New("the machine did not answer")
	}
}

const (
	// withheldKind is the kind of the one line that stands for a turn whose records the reader may not see.
	withheldKind = "withheld"
	// privateTurnText and unknownTurnText are what that line says.
	privateTurnText    = "private chat turn: content withheld"
	restrictedTurnText = "restricted room turn: content withheld"
	unknownTurnText    = "turn the server cannot place in a room: content withheld"
)

// withholdPrivateTurns returns a conversation page's text with every turn the reader may not see replaced by one line. A turn that
// served a private chat is shown only to an active member of that chat, and one that served a restricted room (routing, advice) only to a
// person who can read that room (the project's owner or operator, or a person seated in it; a global admin is not one by being admin).
// A turn the server cannot place (its room was removed, the
// supervisor did not say which turn the page begins in, the line is not in the log's format) is withheld too: what cannot be shown to
// be open is not shown. The turn of a record is the last turn_start before it, which the supervisor writes and a tool's output cannot
// forge (its lines start with a tab); for the records before the page's first turn_start it is the turn the machine named.
func (s *Server) withholdPrivateTurns(ctx context.Context, agentID, reader string, page agentlog.Page) (string, int, error) {
	verdicts := map[string]string{} // turn id to the text of its placeholder; "" shows the turn
	verdict := func(turnID string) (string, error) {
		if turnID == "" {
			return unknownTurnText, nil
		}
		if text, seen := verdicts[turnID]; seen {
			return text, nil
		}
		known, private, restricted, err := s.Store.TurnWithheldFrom(ctx, turnID, agentID, reader)
		if err != nil {
			return "", err
		}
		text := ""
		switch {
		case !known:
			text = unknownTurnText
		case private:
			text = privateTurnText
		case restricted:
			text = restrictedTurnText
		}
		verdicts[turnID] = text
		return text, nil
	}
	var out strings.Builder
	out.Grow(len(page.Text))
	withheld := 0
	hide, err := verdict(page.Turn)
	if err != nil {
		return "", 0, err
	}
	placed := false // the placeholder of the turn being hidden is written
	for _, line := range strings.SplitAfter(page.Text, "\n") {
		if line == "" {
			continue
		}
		stamp, kind, text := recordHeader(line)
		if kind == string(adapter.ConversationTurnStart) {
			if hide, err = verdict(agentlog.TurnOfStart(text)); err != nil {
				return "", 0, err
			}
			placed = false
		}
		if hide == "" {
			out.WriteString(line)
			continue
		}
		if !placed {
			if stamp == "" {
				// The page begins inside a record of the hidden turn: the line takes the time of the read's newest write.
				stamp = page.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")
			}
			out.WriteString(stamp + " " + withheldKind + " " + hide + "\n")
			placed = true
			withheld++
		}
	}
	return out.String(), withheld, nil
}

// recordHeader reads the first line of a conversation record, `<UTC time> <kind> <text>`. kind is "" for any other line: a line of a
// record's body (it starts with a tab), the marker of a cut record, or a line that is not in the format.
func recordHeader(line string) (stamp, kind, text string) {
	line = strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(line, "\t") || line == agentlog.CutMarker {
		return "", "", ""
	}
	stamp, rest, ok := strings.Cut(line, " ")
	if !ok {
		return "", "", ""
	}
	if _, err := time.Parse("2006-01-02T15:04:05Z", stamp); err != nil {
		return "", "", ""
	}
	kind, text, _ = strings.Cut(rest, " ")
	return stamp, kind, text
}
