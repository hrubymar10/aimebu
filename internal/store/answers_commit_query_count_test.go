package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"modernc.org/sqlite"
)

// commitQueryLog collects the statements one ApplyAnswer runs. The counting
// driver only records a statement whose context carries the log, so the
// fixture's setup and the checks around the answer are never counted.
type commitQueryLog struct {
	mu         sync.Mutex
	statements []string
}

type commitQueryLogKey struct{}

func (l *commitQueryLog) add(query string) {
	l.mu.Lock()
	l.statements = append(l.statements, query)
	l.mu.Unlock()
}

func (l *commitQueryLog) count(contains string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for _, statement := range l.statements {
		if strings.Contains(statement, contains) {
			total++
		}
	}
	return total
}

var commitDriverSeq atomic.Int64

type commitCountingDriver struct{ inner driver.Driver }

func (d commitCountingDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &commitCountingConn{Conn: conn}, nil
}

type commitCountingConn struct{ driver.Conn }

func (c *commitCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if l, ok := ctx.Value(commitQueryLogKey{}).(*commitQueryLog); ok {
		l.add(query)
	}
	return queryer.QueryContext(ctx, query, args)
}

func (c *commitCountingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	execer, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if l, ok := ctx.Value(commitQueryLogKey{}).(*commitQueryLog); ok {
		l.add(query)
	}
	return execer.ExecContext(ctx, query, args)
}

func (c *commitCountingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if preparer, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *commitCountingConn) Begin() (driver.Tx, error) { return c.Conn.Begin() } //nolint:staticcheck

func (c *commitCountingConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := c.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, options)
	}
	return c.Conn.Begin() //nolint:staticcheck
}

func (c *commitCountingConn) Ping(ctx context.Context) error {
	if pinger, ok := c.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (c *commitCountingConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *commitCountingConn) IsValid() bool {
	if validator, ok := c.Conn.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

func (c *commitCountingConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func registerCommitCountingDriver() string {
	name := fmt.Sprintf("aimebu-commit-counting-%d", commitDriverSeq.Add(1))
	sql.Register(name, commitCountingDriver{inner: &sqlite.Driver{}})
	return name
}

// answerFixtureLike is answerFixture on a store the caller opened itself, so a
// test can pass a counting or failing driver.
func answerFixtureLike(t *testing.T, s *Store) executionFixture {
	t.Helper()
	f := seedExecution(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_answers','owner','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_answers','owner')`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

// applyCandidateOn runs one answer on a context the caller chose, so the
// counting driver sees exactly the answer's statements.
func applyCandidateOn(t *testing.T, ctx context.Context, s *Store, turn Turn, agentID string, rev int, raw string) (AnswerReceipt, error) {
	t.Helper()
	parsed, parseErr := answer.Parse([]byte(raw), turn.Mode == "diagnostic")
	sum := sha256.Sum256([]byte(raw))
	input := AnswerInput{TurnID: turn.ID, AgentID: agentID, Generation: turn.Generation,
		AnswerRev: rev, Digest: hex.EncodeToString(sum[:]), Candidate: []byte(raw)}
	if parseErr != nil {
		input.ParseError = parseErr.Error()
	} else {
		input.Parsed = &parsed
	}
	return s.ApplyAnswer(ctx, input)
}

// answerMetadataStatements are the per-room and per-agent reads the commit
// path repeats per message without the cache: the room's members (agents and
// people), the room's row, the room's project name, the room's kind as the
// wake resolver reads it, the author's harness and model, the author's role
// and team-flow key, the turn author's project as the inbox writer, the note
// writer and the reply-default event read it, and the three reads the note
// writer runs per woken recipient (the message's room, the room's project,
// the agent's project). The composite silent-message read (room kind, the
// room's explicit human membership and the author's lead capability in one
// row) is listed too: on the cached path it must not run at all, and a
// regression back to it repeats per message, so either way the flat
// comparison catches it. None of them may grow with the message count.
var answerMetadataStatements = []string{
	"FROM room_member m JOIN agent a ON a.id=m.member_id",
	"SELECT u.id,u.login,0 FROM room_member m JOIN user u",
	"SELECT project_id,kind,lifecycle FROM room WHERE id=?",
	"SELECT p.id,p.name FROM room r JOIN project p ON p.id=r.project_id WHERE r.id=?",
	"SELECT kind FROM room WHERE id=?",
	"SELECT tool,model FROM agent WHERE id=?",
	"SELECT r.role_key,p.team_flow_key",
	"SELECT room_id FROM message WHERE id=?",
	"SELECT project_id FROM room WHERE id=?",
	"SELECT project_id FROM agent WHERE id=?",
	"EXISTS(SELECT 1 FROM room_member m WHERE m.room_id=r.id AND m.member_kind='user'",
	"SELECT 1 FROM room WHERE id=?",
	"SELECT project_id,lifecycle,kind FROM room WHERE id=?",
	"SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL",
}

// answerPerMessageStatements are reads that stay per message by design: they
// carry a value of that very message (here, the count of the notes bound to
// it inside messageWokeNobody), so no per-room or per-agent cache can serve
// them. They are asserted to run at all — so a fixture change cannot silently
// stop exercising the path — but are deliberately kept out of the flat
// 1-vs-10 comparison above. (The substring also occurs inside the composite
// metadata read; that one is counted on its own, longer form, so a
// regression shows there.)
var answerPerMessageStatements = []string{
	"SELECT COUNT(*) FROM note WHERE message_id=?",
}

// countingFixture turns the seeded room into the shapes the counting test
// must exercise, all outside the counted context: the waking message becomes
// a person's, and a second turn carries that person's note so its single
// answer defaults its reply (recordReplyDefault). The ask and attention-card
// pass is per run, sized with the message count below, so a per-message
// metadata read in the ask/attention path (insertAnswerItem's agent project)
// grows between the 1-message and 10-message runs instead of cancelling.
// The plain messages of the counting turn run messageWokeNobody in a room
// whose only member is the author.
type countingFixture struct {
	executionFixture
	defaultedTurn Turn
}

func countingFixtureLike(t *testing.T, s *Store) countingFixture {
	t.Helper()
	f := answerFixtureLike(t, s)
	if _, err := s.db.Exec(`UPDATE message SET author_kind='user',author_id='usr_answers' WHERE id=?`, f.message.ID); err != nil {
		t.Fatal(err)
	}
	turn := func(attempt int) Turn {
		t.Helper()
		// exec exited keeps the turns outside the one-active-turn-per-agent
		// index beside the fixture's own pending turn; the normal-mode answer
		// path does not check exec.
		turn, err := s.RecordTurn(context.Background(), Turn{AgentID: f.agent.ID, SessionID: "ses_test",
			Generation: 0, RoomID: f.room.ID, Attempt: attempt, Mode: "normal", Exec: "exited"})
		if err != nil {
			t.Fatal(err)
		}
		return turn
	}
	defaultedTurn := turn(2)
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, defaultedTurn.ID, f.note.ID); err != nil {
		t.Fatal(err)
	}
	return countingFixture{executionFixture: f, defaultedTurn: defaultedTurn}
}

// The commit's per-room and per-agent metadata reads run once per distinct
// room and agent, not once per message: ten messages cost what one costs.
// Every run answers four turns under the same counted context — the counting
// turn with the varying number of plain messages, a one-message turn that
// defaults its reply (the constant probe: one reply_defaulted event), and
// ask and attention-card turns whose card counts grow 1→5 with the message
// count, so a per-message read in the ask or attention path grows between
// the two runs instead of cancelling.
func TestAnswerCommitMetadataReadsDoNotGrowWithMessages(t *testing.T) {
	t.Parallel()
	counts := make([]map[string]int, 0, 2)
	for _, count := range []int{1, 10} {
		s, _ := testStore(t, Options{DriverName: registerCommitCountingDriver()})
		f := countingFixtureLike(t, s)
		messages := make([]string, count)
		for i := range messages {
			messages[i] = fmt.Sprintf(`{"room":%q,"body":"message %d"}`, f.room.ID, i)
		}
		log := &commitQueryLog{}
		ctx := context.WithValue(context.Background(), commitQueryLogKey{}, log)
		receipt, err := applyCandidateOn(t, ctx, s, f.turn, f.agent.ID, 0, fmt.Sprintf(`{"messages":[%s]}`, strings.Join(messages, ",")))
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != count {
			t.Fatalf("%d messages: receipt=%+v error=%v", count, receipt, err)
		}
		defaulted, err := applyCandidateOn(t, ctx, s, f.defaultedTurn, f.agent.ID, 0,
			fmt.Sprintf(`{"messages":[{"room":%q,"body":"done"}]}`, f.room.ID))
		if err != nil || defaulted.Result != "committed" || len(defaulted.MessageIDs) != 1 {
			t.Fatalf("defaulted: receipt=%+v error=%v", defaulted, err)
		}
		// An answer holds at ten messages, so the ask and attention paths are
		// two turns of at most five cards each: both grow 1→5 between the runs,
		// enough for a per-message read there to show.
		cards := count
		if cards > 5 {
			cards = 5
		}
		cardTurn := func(attempt int) Turn {
			t.Helper()
			turn, err := s.RecordTurn(context.Background(), Turn{AgentID: f.agent.ID, SessionID: "ses_test",
				Generation: 0, RoomID: f.room.ID, Attempt: attempt, Mode: "normal", Exec: "exited"})
			if err != nil {
				t.Fatal(err)
			}
			return turn
		}
		asksTurn := cardTurn(3)
		asks := make([]string, cards)
		for i := range asks {
			asks[i] = fmt.Sprintf(`{"room":%q,"body":"choose %d","ask":{"kind":"question","text":"Which?","options":["A","B"],"free_text":true}}`, f.room.ID, i)
		}
		asked, err := applyCandidateOn(t, ctx, s, asksTurn, f.agent.ID, 0, fmt.Sprintf(`{"messages":[%s]}`, strings.Join(asks, ",")))
		if err != nil || asked.Result != "committed" || len(asked.MessageIDs) != cards {
			t.Fatalf("asks: receipt=%+v error=%v", asked, err)
		}
		attentionTurn := cardTurn(4)
		attention := make([]string, cards)
		for i := range attention {
			attention[i] = fmt.Sprintf(`{"room":%q,"body":"look %d","needs_attention":true}`, f.room.ID, i)
		}
		flagged, err := applyCandidateOn(t, ctx, s, attentionTurn, f.agent.ID, 0, fmt.Sprintf(`{"messages":[%s]}`, strings.Join(attention, ",")))
		if err != nil || flagged.Result != "committed" || len(flagged.MessageIDs) != cards {
			t.Fatalf("attention: receipt=%+v error=%v", flagged, err)
		}
		var defaultedEvents, inboxItems int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='reply_defaulted' AND turn_id=?`, f.defaultedTurn.ID).Scan(&defaultedEvents); err != nil {
			t.Fatal(err)
		}
		if defaultedEvents != 1 {
			t.Fatalf("reply_defaulted events=%d, want 1", defaultedEvents)
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE turn_id=? AND kind='question'`, asksTurn.ID).Scan(&inboxItems); err != nil {
			t.Fatal(err)
		}
		if inboxItems != cards {
			t.Fatalf("ask inbox items=%d, want one per ask message (%d)", inboxItems, cards)
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE turn_id=? AND kind='question'`, attentionTurn.ID).Scan(&inboxItems); err != nil {
			t.Fatal(err)
		}
		if inboxItems != cards {
			t.Fatalf("attention inbox items=%d, want one per attention message (%d)", inboxItems, cards)
		}
		counted := map[string]int{}
		for _, statement := range answerMetadataStatements {
			counted[statement] = log.count(statement)
		}
		counts = append(counts, counted)
		for _, statement := range answerPerMessageStatements {
			if log.count(statement) == 0 {
				t.Fatalf("%s never ran; the fixture stopped exercising the per-message path", statement)
			}
		}
	}
	for _, statement := range answerMetadataStatements {
		if counts[1][statement] != counts[0][statement] {
			t.Fatalf("%s: one message runs it %d times, ten messages %d", statement, counts[0][statement], counts[1][statement])
		}
	}
}

// A competing writer stays blocked for the whole answer commit: the answer's
// transaction holds the single writer connection from its first read to its
// commit, and a write that waits behind it cannot complete before the answer
// does.
func TestCompetingWriterStaysBlockedUntilTheAnswerCommits(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"first"},{"room":%q,"body":"second"}]}`, f.room.ID, f.room.ID)
	held, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback()
	if _, err := held.Exec(`UPDATE room SET lifecycle='open' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan AnswerReceipt, 1)
	failure := make(chan error, 1)
	go func() {
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil {
			failure <- err
			return
		}
		done <- receipt
	}()
	select {
	case receipt := <-done:
		t.Fatalf("the answer committed while the writer was held: %+v", receipt)
	case err := <-failure:
		t.Fatalf("the answer failed while the writer was held: %v", err)
	case <-time.After(250 * time.Millisecond):
	}
	if err := held.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case receipt := <-done:
		if receipt.Result != "committed" || len(receipt.MessageIDs) != 2 {
			t.Fatalf("receipt after release=%+v", receipt)
		}
	case err := <-failure:
		t.Fatalf("answer after release=%v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the answer did not commit after the writer was released")
	}
}

// failOnDriver fails one chosen occurrence of one statement, so a test can
// break the commit midway and prove the whole answer rolled back.
type failOnDriver struct {
	inner  driver.Driver
	match  string
	failOn int64
	calls  atomic.Int64
}

func (d *failOnDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &failOnConn{Conn: conn, drv: d}, nil
}

type failOnConn struct {
	driver.Conn
	drv *failOnDriver
}

func (c *failOnConn) hit(query string) error {
	if strings.Contains(query, c.drv.match) && c.drv.calls.Add(1) == c.drv.failOn {
		return errors.New("injected failure")
	}
	return nil
}

func (c *failOnConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if err := c.hit(query); err != nil {
		return nil, err
	}
	return queryer.QueryContext(ctx, query, args)
}

func (c *failOnConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	execer, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if err := c.hit(query); err != nil {
		return nil, err
	}
	return execer.ExecContext(ctx, query, args)
}

func (c *failOnConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if preparer, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *failOnConn) Begin() (driver.Tx, error) { return c.Conn.Begin() } //nolint:staticcheck

func (c *failOnConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := c.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, options)
	}
	return c.Conn.Begin() //nolint:staticcheck
}

func (c *failOnConn) Ping(ctx context.Context) error {
	if pinger, ok := c.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (c *failOnConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *failOnConn) IsValid() bool {
	if validator, ok := c.Conn.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

func (c *failOnConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

// A multi-message answer stays all-or-none: a failure in the middle of the
// per-message commit leaves no message, outbox row, note, receipt or
// settlement behind.
func TestMultiMessageAnswerRollsBackWhole(t *testing.T) {
	t.Parallel()
	match := fmt.Sprintf("aimebu-failing-%d", commitDriverSeq.Add(1))
	drv := &failOnDriver{inner: &sqlite.Driver{}, match: "INSERT INTO message", failOn: 2}
	sql.Register(match, drv)
	s, _ := testStore(t, Options{DriverName: match})
	f := answerFixtureLike(t, s)
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"first"},{"room":%q,"body":"second"}]}`, f.room.ID, f.room.ID)
	if _, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw); err == nil {
		t.Fatal("the injected mid-commit failure did not fail the answer")
	}
	var messages, outbox, notes, receipts int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE body IN ('first','second')`).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM outbox WHERE turn_id=?`, f.turn.ID).Scan(&outbox); err != nil {
		t.Fatal(err)
	}
	// The fixture seeds one note of its own (the waking note); count only
	// notes the answer could have added, so the rollback assertion is not
	// about the fixture.
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE room_id=? AND id<>?`, f.room.ID, f.note.ID).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM receipt WHERE turn_id=?`, f.turn.ID).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if messages != 0 || outbox != 0 || notes != 0 || receipts != 0 {
		t.Fatalf("a failed answer left rows behind: messages=%d outbox=%d notes=%d receipts=%d", messages, outbox, notes, receipts)
	}
	var exec string
	if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, f.turn.ID).Scan(&exec); err != nil || exec != "pending" {
		t.Fatalf("turn after failed answer exec=%q error=%v", exec, err)
	}
	// The same answer commits once the failure is gone.
	drv.failOn = 0
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 2 {
		t.Fatalf("retry receipt=%+v error=%v", receipt, err)
	}
}

// The attachment guard fails closed: an attachment another message already
// holds is never re-bound by an answer, and the answer that names it does not
// commit.
func TestAttachmentGuardFailsClosed(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	ctx := context.Background()
	other, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "system", AuthorID: "system", Body: "holder"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO attachment(id,project_id,sha256,mime,size,path,created_by,created_at) VALUES ('att_guard',?,'hash','image/png',1,'p',?,'now')`, f.project.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE attachment SET message_id=? WHERE id='att_guard'`, other.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"with the held file","attachments":["att_guard"]}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Result == "committed" {
		t.Fatalf("an already-bound attachment let the answer commit: %+v", receipt)
	}
	var bound int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM attachment WHERE id='att_guard' AND message_id=?`, other.ID).Scan(&bound); err != nil || bound != 1 {
		t.Fatalf("the earlier binding moved: bound=%d error=%v", bound, err)
	}
}

// A message whose target room does not exist holds the answer whole, and its
// recorded outbox row keeps the turn's own room: the outbox room_id foreign
// key cannot point at a room that is not there, and the malformed target is
// retained privately in the receipt, not in a row that names a phantom room.
// A message to a room that exists keeps that room on its outbox row.
func TestHeldUnknownRoomOutboxKeepsTurnRoom(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, `{"messages":[{"room":"room_unknown","body":"gone"}]}`)
	if err != nil || receipt.Result != "held" {
		t.Fatalf("receipt=%+v error=%v", receipt, err)
	}
	var roomID string
	if err := s.db.QueryRow(`SELECT room_id FROM outbox WHERE turn_id=? AND answer_rev=0 AND idx=0`, f.turn.ID).Scan(&roomID); err != nil {
		t.Fatal(err)
	}
	if roomID != f.room.ID {
		t.Fatalf("outbox room_id=%q, want the turn's room %q", roomID, f.room.ID)
	}
	// The held answer settles its turn, so the re-check of an existing target
	// runs through a fresh turn of the same shape.
	second, err := s.RecordTurn(context.Background(), Turn{AgentID: f.agent.ID, SessionID: "ses_test",
		Generation: 0, RoomID: f.room.ID, Attempt: 2, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	committed, err := applyCandidate(t, s, second, f.agent.ID, 0, fmt.Sprintf(`{"messages":[{"room":%q,"body":"present"}]}`, f.room.ID))
	if err != nil || committed.Result != "committed" || len(committed.MessageIDs) != 1 {
		t.Fatalf("committed receipt=%+v error=%v", committed, err)
	}
	if err := s.db.QueryRow(`SELECT room_id FROM outbox WHERE turn_id=? AND answer_rev=0 AND idx=0`, second.ID).Scan(&roomID); err != nil {
		t.Fatal(err)
	}
	if roomID != f.room.ID {
		t.Fatalf("committed outbox room_id=%q, want %q", roomID, f.room.ID)
	}
}

// A missing room is cached as a missing sentinel, never as a success: the
// first existence read runs one query, every later read of the same missing
// room (through roomExists or room) answers from the sentinel without
// touching the database, and room keeps returning the not-found error the
// direct read produced.
func TestAnswerMetaMissingRoomIsCachedAsMissing(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{DriverName: registerCommitCountingDriver()})
	f := answerFixtureLike(t, s)
	log := &commitQueryLog{}
	ctx := context.WithValue(context.Background(), commitQueryLogKey{}, log)
	if err := s.Tx(ctx, func(tx *Tx) error {
		meta := newAnswerMeta()
		if exists, err := meta.roomExists(tx, "room_unknown"); err != nil || exists {
			t.Fatalf("missing room exists=%v error=%v", exists, err)
		}
		if _, err := meta.room(tx, "room_unknown"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("missing room error=%v, want sql.ErrNoRows", err)
		}
		if exists, err := meta.roomExists(tx, "room_unknown"); err != nil || exists {
			t.Fatalf("cached missing room exists=%v error=%v", exists, err)
		}
		if _, err := meta.room(tx, "room_unknown"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("cached missing room error=%v, want sql.ErrNoRows", err)
		}
		if got := log.count("SELECT 1 FROM room WHERE id=?"); got != 1 {
			t.Fatalf("existence reads=%d, want 1 (the sentinel answers the repeats)", got)
		}
		if got := log.count("SELECT project_id,kind,lifecycle FROM room WHERE id=?"); got != 0 {
			t.Fatalf("room-row reads for the missing room=%d, want 0", got)
		}
		if exists, err := meta.roomExists(tx, f.room.ID); err != nil || !exists {
			t.Fatalf("existing room exists=%v error=%v", exists, err)
		}
		if _, err := meta.room(tx, f.room.ID); err != nil {
			t.Fatalf("existing room error=%v", err)
		}
		if got := log.count("SELECT 1 FROM room WHERE id=?"); got != 2 {
			t.Fatalf("existence reads=%d, want 2 (one per distinct room)", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// dispatcherCountingFixture seeds the dispatcher and lead roles, the machine,
// the checkout and two agents the dispatcher commit path needs, on a store the
// caller opened itself (so it can pass the counting driver), and makes both
// agents members of the fixture room.
func dispatcherCountingFixture(t *testing.T, s *Store) (Project, Room, Agent) {
	t.Helper()
	project, room, _ := fixture(t, s)
	ctx := context.Background()
	for _, statement := range []string{
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_test','worker','Worker','body','worker')`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn) VALUES ('role_count_lead','count-lead','Lead','body','leader',1,1)`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn) VALUES ('role_count_disp','count-dispatcher','Dispatcher','body','dispatcher',0,1)`,
		`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_count','host','hash',1,1,'` + timestamp() + `')`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path)
		VALUES ('chk_count',?,'mch_count',?)`, project.ID, filepath.Join(project.Folder, "checkout")); err != nil {
		t.Fatal(err)
	}
	mk := func(slug, roleID string) Agent {
		t.Helper()
		agent, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: project.ID, RoleID: roleID, Tool: "codex",
			Variant: "native", Model: "test", Provider: "test", MachineID: "mch_count", CheckoutID: "chk_count",
			KeyHash: "hash-" + slug, CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, room.ID, "agent", agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=0,revoked_at=NULL WHERE id=?`, agent.ID); err != nil {
			t.Fatal(err)
		}
		return agent
	}
	dispatcher := mk("count-dispatcher", "role_count_disp")
	mk("count-lead", "role_count_lead")
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_count',?,0,'fresh_with_history',?)`, dispatcher.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	return project, room, dispatcher
}

// The dispatcher commit path's per-project lead directory runs once per
// answer, not once per dispatcher message: the directory a report or
// escalation mention is checked against is the same for every message of the
// answer, so ten dispatcher messages cost what one costs. The room's project
// read advances the same way once it comes from the answer's cached room
// metadata instead of a fresh read per message.
func TestDispatcherCommitLeadDirectoryReadsDoNotGrowWithMessages(t *testing.T) {
	t.Parallel()
	const directoryQuery = "SELECT a.id,a.slug,p.name,r.role_key FROM agent a JOIN role r"
	const roomProjectQuery = "SELECT project_id FROM room WHERE id=?"
	counts := make([]map[string]int, 0, 2)
	for _, count := range []int{1, 10} {
		s, _ := testStore(t, Options{DriverName: registerCommitCountingDriver()})
		_, room, dispatcher := dispatcherCountingFixture(t, s)
		messages := make([]string, count)
		for i := range messages {
			messages[i] = fmt.Sprintf(`{"room":%q,"body":"dispatcher message %d"}`, room.ID, i)
		}
		turn, err := s.RecordTurn(context.Background(), Turn{AgentID: dispatcher.ID, SessionID: "ses_count",
			Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
		if err != nil {
			t.Fatal(err)
		}
		log := &commitQueryLog{}
		ctx := context.WithValue(context.Background(), commitQueryLogKey{}, log)
		receipt, err := applyCandidateOn(t, ctx, s, turn, dispatcher.ID, 0, fmt.Sprintf(`{"messages":[%s]}`, strings.Join(messages, ",")))
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != count {
			t.Fatalf("%d messages: receipt=%+v error=%v", count, receipt, err)
		}
		counts = append(counts, map[string]int{
			directoryQuery:   log.count(directoryQuery),
			roomProjectQuery: log.count(roomProjectQuery),
		})
	}
	for _, statement := range []string{directoryQuery, roomProjectQuery} {
		if counts[1][statement] != counts[0][statement] {
			t.Fatalf("%s: one message runs it %d times, ten messages %d", statement, counts[0][statement], counts[1][statement])
		}
	}
}
