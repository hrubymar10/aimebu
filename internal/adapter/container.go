package adapter

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sync"
	"time"
)

// ContainerSession is implemented by a warm session that runs through a Docker launcher and can say which container its process was started
// in. The supervisor asks it when the launcher did not confirm the end of the process: a process is gone once its container is.
type ContainerSession interface {
	// Container is what the launcher said at the start. id is the ID of the container the process was started in, "" when it is not known
	// (the launcher has not said yet, cannot say, or printed something that is not an ID). neverStarted says the launcher was asked, can say,
	// and ended without saying: it ended before its `docker exec`, so nothing of it ever ran in a container.
	Container() (id string, neverStarted bool)
}

// dockerContainerID is the shape of a container ID as Docker prints it: 12 hexadecimal digits when shortened, 64 in full. A name is refused:
// a container that is made again keeps its name, so a name says nothing about whether the old one is gone.
var dockerContainerID = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

// ValidDockerContainerID says whether text has the shape of a container ID (not of a name).
func ValidDockerContainerID(text string) bool { return dockerContainerID.MatchString(text) }

// ContainerIdentity records which container a launch runs in, from the exec ID line a launcher with turn_activity prints on stderr before
// its `docker exec` starts (DockerReportExecIDEnv asks for it). The launcher resolves the container once, to an ID, and that ID is what its
// process runs in for as long as it lives.
type ContainerIdentity struct {
	mu           sync.Mutex
	id           string
	token        string
	reportEnd    bool
	confirmed    bool
	ended        chan struct{}
	reportDone   chan struct{}
	reportToken  string
	neverStarted bool
	// startKnown says the start question is answered: the launcher printed its exec ID, its stderr ended without one, or its filter could
	// not read the whole stream. startResolved is closed when startKnown becomes true and is what AwaitLauncherStarted waits on.
	startKnown    bool
	startResolved chan struct{}
	// stderr keeps what the launcher wrote to stderr, minus the exec ID line, so an early exit can carry the
	// launcher's own reason (for example that its harness container is being replaced) to the supervisor.
	stderr StderrTail
}

// Stderr returns the launcher's sanitized stderr seen so far (the exec ID line excluded).
func (c *ContainerIdentity) Stderr() string {
	if c == nil {
		return ""
	}
	return c.stderr.String()
}

// NeverStartedError is the start failure for a launcher that ended before its docker exec, carrying its sanitized stderr
// so the supervisor can recognize a transient container replacement instead of failing at once.
func (c *ContainerIdentity) NeverStartedError() error {
	stderr := c.Stderr()
	if stderr == "" {
		return ErrLauncherNeverStarted
	}
	return &LauncherNeverStartedError{Stderr: stderr}
}

// LauncherNeverStartedError is ErrLauncherNeverStarted with the launcher's sanitized stderr preserved.
type LauncherNeverStartedError struct {
	Stderr string
}

func (e *LauncherNeverStartedError) Error() string {
	if e == nil || e.Stderr == "" {
		return ErrLauncherNeverStarted.Error()
	}
	return ErrLauncherNeverStarted.Error() + ": " + e.Stderr
}

func (e *LauncherNeverStartedError) Unwrap() error { return ErrLauncherNeverStarted }

// LauncherStderr returns the sanitized launcher stderr for a start failure.
func (e *LauncherNeverStartedError) LauncherStderr() string {
	if e == nil {
		return ""
	}
	return e.Stderr
}

type identityStderrWriter struct {
	dst  io.Writer
	tail *StderrTail
}

func (w identityStderrWriter) Write(p []byte) (int, error) {
	_, _ = w.tail.Write(p)
	if w.dst != nil {
		return w.dst.Write(p)
	}
	return len(p), nil
}

// AwaitLauncherStarted waits a bounded time, or until ctx ends, for the launcher's start answer: its exec ID line, or the end of its
// stderr with no such line. A launcher that printed its exec ID, or whose stderr ended without one, answers at once; a launcher that
// neither has exited nor printed it by these limits is left to the turn's first-event deadline instead of holding the start here.
func (c *ContainerIdentity) AwaitLauncherStarted(ctx context.Context, limit time.Duration) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	if c.startResolved == nil {
		c.startResolved = make(chan struct{})
		if c.startKnown {
			close(c.startResolved)
		}
	}
	ready := c.startResolved
	c.mu.Unlock()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-ready:
		return nil
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ErrLauncherNeverStarted says the launcher was asked to report its container and ended without reporting one: it ended before its
// `docker exec`, so nothing of the harness ever ran in a container. A start that returns this is a start failure, never a live turn.
var ErrLauncherNeverStarted = errors.New("the harness launcher ended before it started the harness process")

// markStart records the launcher's exec ID and closes its start answer. The first answer is final.
func (c *ContainerIdentity) markStart(token, container string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.startKnown {
		return
	}
	c.token = token
	c.confirmEndLocked()
	if ValidDockerContainerID(container) {
		c.id = container
	}
	c.startKnown = true
	if c.startResolved != nil {
		close(c.startResolved)
	}
}

// markStartNeverStarted records that the launcher was asked and ended without an exec ID: it ended before its `docker exec`.
func (c *ContainerIdentity) markStartNeverStarted() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.startKnown {
		return
	}
	c.neverStarted = true
	c.startKnown = true
	if c.startResolved != nil {
		close(c.startResolved)
	}
}

// markStartUnstated records that the stream ended without proving either answer (too much output, an overlong line, a cut-off exec ID):
// the caller cannot say the launcher never started anything.
func (c *ContainerIdentity) markStartUnstated() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.startKnown {
		return
	}
	c.startKnown = true
	if c.startResolved != nil {
		close(c.startResolved)
	}
}

// EnableEndReport opts a warm launch into session-scoped end evidence.
func (c *ContainerIdentity) EnableEndReport() {
	c.mu.Lock()
	c.reportEnd = true
	c.ended = make(chan struct{})
	c.reportDone = make(chan struct{})
	c.mu.Unlock()
}

// AttachEndReport gives the launcher a private fd 3, separate from docker
// exec stderr. The caller closes write immediately after cmd.Start and runs
// ReadEndReport on read. No other child may inherit fd 3.
func (c *ContainerIdentity) AttachEndReport(cmd *exec.Cmd) (read, write *os.File, err error) {
	if len(cmd.ExtraFiles) != 0 {
		return nil, nil, fmt.Errorf("session end fd 3 is occupied")
	}
	read, write, err = os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	c.EnableEndReport()
	cmd.ExtraFiles = []*os.File{write}
	cmd.Env = append(cmd.Env, DockerSessionEndFDEnv+"=3")
	return read, write, nil
}

// ReadEndReport accepts at most one complete line, and only after EOF. This
// ensures a second record cannot invalidate a release that already happened.
func (c *ContainerIdentity) ReadEndReport(read *os.File) {
	defer read.Close()
	defer close(c.reportDone)
	scanner := bufio.NewScanner(read)
	scanner.Buffer(make([]byte, 128), 4096)
	count := 0
	var token, how string
	for scanner.Scan() {
		count++
		if count > 1 {
			return
		}
		kind, value, reason := parseDockerReportLine(scanner.Bytes())
		if kind == "end" {
			token, how = value, reason
		}
	}
	if scanner.Err() == nil && count == 1 {
		c.trustEndReport(token, how)
	}
}

// WaitEndReport lets a reaped launcher finish its private-fd read before the
// caller classifies a missing report. A leaked writer cannot hold close forever.
func (c *ContainerIdentity) WaitEndReport(limit time.Duration) {
	if c == nil {
		return
	}
	c.mu.Lock()
	done := c.reportDone
	c.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(limit):
	}
}

func (c *ContainerIdentity) Token() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

func (c *ContainerIdentity) EndConfirmed() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.confirmed
}

func (c *ContainerIdentity) Ended() <-chan struct{} {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ended
}

func (c *ContainerIdentity) ReportEnabled() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reportEnd
}

// trustEndReport is the one place that accepts a private-fd record. Stderr
// records never call it; they may come from the untrusted container process.
func (c *ContainerIdentity) trustEndReport(token, how string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	validHow := how == "exited" || how == "stopped" || how == "killed" || how == "cancelled"
	if validHow {
		c.reportToken = token
	}
	c.confirmEndLocked()
}

func (c *ContainerIdentity) confirmEndLocked() {
	if c.reportEnd && c.token != "" && c.reportToken == c.token && !c.confirmed {
		c.confirmed = true
		close(c.ended)
	}
}

// Container implements ContainerSession for the session that owns the identity. A nil identity knows nothing.
func (c *ContainerIdentity) Container() (id string, neverStarted bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.id, c.neverStarted
}

// Filter wraps dst so the exec ID line is taken out of the launcher's stderr and its container ID kept. Close it when the stderr has been
// read to its end: only then can the identity say the launcher never started anything. A nil identity returns dst unchanged.
func (c *ContainerIdentity) Filter(dst io.Writer) io.WriteCloser {
	if c == nil {
		return nopWriteCloser{dst}
	}
	return c.FilterWithActivity(dst, &DockerActivity{})
}

// FilterWithActivity is Filter sharing the activity's exec ID token: a cold turn whose launcher has turn_activity asks for the exec ID
// once, and both the identity (which container the process runs in, and whether the launcher ended before starting it) and the turn
// activity probe use that one line.
func (c *ContainerIdentity) FilterWithActivity(dst io.Writer, activity *DockerActivity) io.WriteCloser {
	if c == nil {
		if activity == nil {
			return nopWriteCloser{dst}
		}
		return activity.Filter(dst)
	}
	return &containerIdentityFilter{ExecIDFilter: ExecIDFilter{dst: identityStderrWriter{dst: dst, tail: &c.stderr}, activity: activity, identity: c}, identity: c, activity: activity}
}

type containerIdentityFilter struct {
	ExecIDFilter
	identity *ContainerIdentity
	activity *DockerActivity
	noted    bool
}

func (f *containerIdentityFilter) Write(p []byte) (int, error) {
	n, err := f.ExecIDFilter.Write(p)
	f.note()
	return n, err
}

func (f *containerIdentityFilter) note() {
	if f.noted {
		return
	}
	if f.activity.Token() != "" {
		f.noted = true
	}
}

// Close ends the stream. A stream that ended with every line read and no exec ID line among them is a launcher that never reached its
// `docker exec`; one the filter gave up on (too much output, an overlong line) or that ends in a cut-off exec ID line says nothing.
func (f *containerIdentityFilter) Close() error {
	gaveUp := f.done
	cutOff := bytes.HasPrefix(f.buf, []byte(DockerExecIDPrefix))
	err := f.ExecIDFilter.Close()
	f.note()
	if !f.noted {
		if !gaveUp && !cutOff {
			f.identity.markStartNeverStarted()
		} else {
			f.identity.markStartUnstated()
		}
	}
	return err
}
