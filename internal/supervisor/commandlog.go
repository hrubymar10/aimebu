package supervisor

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
	"github.com/hrubymar10/aimebu/v2/internal/secretpattern"
)

// commandLog is one job's output log: what the command printed, redacted line by line before it is written, capped, with the end kept for
// the wake note. It lives in the agent's own checkout (.aimebu/commands, git-excluded), so the path the note quotes is one the agent can
// open from its own Bash, native or in a container.
type commandLog struct {
	mu        sync.Mutex
	file      *os.File
	written   int64
	received  int64
	truncated bool
	discarded bool
	line      []byte
	tail      []byte
	keyLines  adapter.PrivateKeyLines
}

func openCommandLog(path string) (*commandLog, error) {
	file, err := openCommandsFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, true)
	if err != nil {
		return nil, err
	}
	return &commandLog{file: file}, nil
}

// createCommandLog makes the empty log of a job whose output a log writer of its own will fill (CommandLogMain): the start fails here, in the
// supervisor, when the log cannot be made.
func createCommandLog(path string) error {
	file, err := openCommandsFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, true)
	if err != nil {
		return err
	}
	return file.Close()
}

// commandLogTruncatedLine ends a log that reached its cap, so whoever reads the file knows the rest was dropped.
const commandLogTruncatedLine = "[aimebu: the output passed 10 MiB; the rest was dropped]\n"

// CommandLogMain is `aimebu command-log <log> [<main-exited-marker>]`: the log writer of a long command, a process in the command's own
// session that reads the command's output on stdin and writes it to the log the supervisor made, redacted line by line and capped like
// an in-process log. The command's output then never passes through the supervisor, so the command survives the supervisor's exit (a
// swap) and its replacement adopts it. It outlives a SIGTERM to the command's group (a cancel), to write the last of the output, and
// ends when its input does; with the marker the wrapper writes when the main process exits, it gives output left on the pipes by a
// descendant the same 5 seconds a job this process waits for gets, flushes and returns. The marker argument is optional so a job
// adopted from an older wrapper still finds its writer.
func CommandLogMain(args []string, in io.Reader) int {
	if len(args) < 1 || len(args) > 2 {
		return 2
	}
	signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	file, err := os.OpenFile(args[0], os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		_, _ = io.Copy(io.Discard, in) // the command must not die of a closed pipe for want of its log
		return 1
	}
	log := &commandLog{file: file}
	if len(args) == 2 {
		copyCommandLogWithGrace(log, in, args[1])
	} else {
		_, _ = io.Copy(log, in)
	}
	log.mu.Lock()
	log.flushLine()
	if log.truncated {
		_, _ = file.WriteString(commandLogTruncatedLine)
	}
	log.mu.Unlock()
	if err := file.Close(); err != nil {
		return 1
	}
	return 0
}

// copyCommandLogWithGrace reads stdin until it closes, or until commandOutputGrace after marker exists: a descendant that escaped the
// main process's group may still hold the pipe, and must not hold the job to its timeout. It closes a closable reader on the way out so
// the reading goroutine does not outlive the writer in a test or another embedding.
func copyCommandLogWithGrace(log *commandLog, in io.Reader, marker string) {
	type chunk struct {
		data []byte
		err  error
	}
	chunks := make(chan chunk)
	done := make(chan struct{})
	defer close(done)
	if closer, ok := in.(io.Closer); ok {
		defer closer.Close()
	}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := in.Read(buf)
			if n > 0 {
				data := append([]byte(nil), buf[:n]...)
				select {
				case chunks <- chunk{data: data}:
				case <-done:
					return
				}
			}
			if err != nil {
				select {
				case chunks <- chunk{err: err}:
				case <-done:
				}
				return
			}
		}
	}()
	ticker := time.NewTicker(commandMarkerPoll)
	defer ticker.Stop()
	var grace <-chan time.Time
	var timer *time.Timer
	for {
		select {
		case got := <-chunks:
			if len(got.data) > 0 {
				_, _ = log.Write(got.data)
			}
			if got.err != nil {
				return
			}
		case <-ticker.C:
			if timer != nil {
				continue
			}
			if _, err := os.Stat(marker); err == nil {
				timer = time.NewTimer(commandOutputGrace)
				grace = timer.C
			}
		case <-grace:
			return
		}
	}
}

// Write takes the process's output as it comes, and keeps it whole only in the tail: a line is redacted before it reaches the file.
func (l *commandLog) Write(p []byte) (int, error) {
	total := len(p)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.received += int64(total)
	if l.discarded {
		return total, nil
	}
	for len(p) > 0 {
		if index := bytes.IndexByte(p, '\n'); index >= 0 {
			if len(l.line)+index+1 > commandLogMaxBytes {
				l.discardLongLine()
				break
			}
			l.line = append(l.line, p[:index+1]...)
			p = p[index+1:]
			l.flushLine()
			continue
		}
		if len(l.line)+len(p) > commandLogMaxBytes {
			l.discardLongLine()
			break
		}
		l.line = append(l.line, p...)
		p = nil
	}
	return total, nil
}

func (l *commandLog) discardLongLine() {
	// Splitting an unbounded line can expose a token at the split. Once the cap is reached, fail closed for this job's remaining output.
	l.line = nil
	l.tail = []byte("[aimebu: long output line omitted]\n")
	l.discarded, l.truncated = true, true
}

func (l *commandLog) flushLine() {
	if len(l.line) == 0 {
		return
	}
	clean := string(l.line)
	if l.keyLines.Skip(clean) {
		l.line = l.line[:0]
		return
	}
	if needsRedaction(clean) {
		clean = adapter.RedactSecrets(clean)
	}
	l.line = l.line[:0]
	l.keepTail(clean)
	if l.written >= commandLogMaxBytes {
		l.truncated = true
		return
	}
	chunk := []byte(clean)
	if rest := commandLogMaxBytes - l.written; int64(len(chunk)) > rest {
		chunk = chunk[:rest]
		l.truncated = true
	}
	if n, err := l.file.Write(chunk); err == nil {
		l.written += int64(n)
	}
}

func (l *commandLog) keepTail(line string) {
	l.tail = append(l.tail, line...)
	if len(l.tail) > commandTailBytes {
		l.tail = l.tail[len(l.tail)-commandTailBytes:]
	}
}

// redactionMarkers are what every pattern RedactSecrets applies needs somewhere in the text: a name that says what the value is or a scheme
// word (the first list), or a key prefix (taken from internal/secretpattern, so a prefix added there is covered here). A line with none of
// them cannot hold a recognised secret, and is written as it came (the scan is not free).
var redactionMarkers = append([]string{"bearer", "basic", "cookie", "key", "token", "secret", "passw"}, secretpattern.Prefixes()...)

func needsRedaction(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range redactionMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// watchSignature is the growth signature the stall watchdog compares between polls: how many bytes the log has received, the end of the
// tail, and the size and end of the partial line still waiting for its newline. A log that reached its cap stops growing in size, and
// repeated output leaves its tail and partial line unchanged, but received keeps moving while the job prints, so these together tell
// silence from work. It never flushes the partial line: redaction judges a whole line, and writing half of one (a name now, its value at
// the next poll) would put the value in the log unredacted.
func (l *commandLog) watchSignature() (received int64, tailEnd string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	end := l.tail
	if len(end) > 64 {
		end = end[len(end)-64:]
	}
	pending := l.line
	if len(pending) > 16 {
		pending = pending[len(pending)-16:]
	}
	return l.received, fmt.Sprintf("%s\x00%d\x00%s", end, len(l.line), pending)
}

// watchTail is the tail the stall note carries, without closing the log the way CloseTail does: the job keeps running. A partial line
// joins it as a redacted copy only (nothing of it is written to the file or the tail), and one that opens a key block is left out.
func (l *commandLog) watchTail() (tail string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := string(l.tail)
	if len(l.line) > 0 {
		pending := string(l.line)
		if !strings.Contains(strings.ToUpper(pending), "-----BEGIN") {
			if needsRedaction(pending) {
				pending = adapter.RedactSecrets(pending)
			}
			text += pending
		}
	}
	return strings.ToValidUTF8(text, "\uFFFD")
}

// CloseTail flushes what is left of a partial line, closes the file and returns the tail the wake note shows.
func (l *commandLog) CloseTail() (tail string, written int64, truncated bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flushLine()
	_ = l.file.Close()
	return strings.ToValidUTF8(string(l.tail), "�"), l.written, l.truncated
}

// afterJobLogDirOpened runs once the shared .aimebu/commands walk has opened a directory on the way down and before it checks that
// directory; tests swap the directory for a link here to prove the check and the open cannot be split. It fires for the read (openJobLog)
// and the write (the job log, its exit marker) alike.
var afterJobLogDirOpened = func(dir string) {}

// commandLogFile splits a job log or exit-marker path into the checkout its .aimebu/commands lives under and the file's own name, and
// refuses any path whose .aimebu/commands is not two directories under that checkout: the same shape openJobLog has always required of a
// read. The supervisor creates, writes, removes and reads around a job's log only through this shape, so a path anywhere else is refused
// with a clear error before anything is touched.
func commandLogFile(path string) (checkout, name string, err error) {
	clean := filepath.Clean(path)
	commands := filepath.Dir(clean)
	aimebu := filepath.Dir(commands)
	if filepath.Base(commands) != "commands" || filepath.Base(aimebu) != ".aimebu" {
		return "", "", errors.New("not a job log: it must live in the checkout's .aimebu/commands")
	}
	return filepath.Dir(aimebu), filepath.Base(clean), nil
}

// openCommandsRoot opens the checkout's .aimebu/commands through os.Root, walking the checkout, .aimebu and commands one level at a time,
// the one walk every side of a job log goes through: every open is relative to a descriptor and none can leave the checkout. Each level is
// refused when it is a symlink before it is opened, and checked after it is opened — the name must be a real directory (Lstat on the
// parent's descriptor) and the same one that was opened — so a link swapped in while this runs is refused, not followed. create makes a
// missing level (the log directory of an agent's first job); nothing is ever created inside a symlinked level. The returned function
// closes every root the walk opened.
func openCommandsRoot(checkout string, create bool) (*os.Root, func(), error) {
	parent, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, nil, err
	}
	closes := []func(){func() { _ = parent.Close() }}
	closeAll := func() {
		for i := len(closes) - 1; i >= 0; i-- {
			closes[i]()
		}
	}
	for _, name := range runtimeignore.RuntimeComponents("commands") {
		if info, err := parent.Lstat(name); err == nil && info.Mode()&os.ModeSymlink != 0 {
			closeAll()
			return nil, nil, errors.New("not a job log: " + name + " is not a plain directory")
		}
		if create {
			if err := parent.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				closeAll()
				return nil, nil, err
			}
		}
		child, err := parent.OpenRoot(name)
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		afterJobLogDirOpened(filepath.Join(parent.Name(), name))
		named, lerr := parent.Lstat(name)
		opened, serr := child.Stat(".")
		if lerr != nil || serr != nil || !named.IsDir() || !os.SameFile(named, opened) {
			_ = child.Close()
			closeAll()
			return nil, nil, errors.New("not a job log: " + name + " is not a plain directory")
		}
		closes = append(closes, func() { _ = child.Close() })
		parent = child
	}
	return parent, closeAll, nil
}

// openCommandsFile opens one file of a job log path — the log itself, or its exit marker — inside the walked .aimebu/commands, with
// O_NOFOLLOW so a link at the file's own path is refused too. The roots are closed before it returns: the file's descriptor stands on its
// own.
func openCommandsFile(path string, flags int, create bool) (*os.File, error) {
	checkout, name, err := commandLogFile(path)
	if err != nil {
		return nil, err
	}
	root, closeRoot, err := openCommandsRoot(checkout, create)
	if err != nil {
		return nil, err
	}
	defer closeRoot()
	return root.OpenFile(name, flags|syscall.O_NOFOLLOW, 0600)
}

// openJobLog opens one job log for reading, and only a job log: a regular file directly inside <checkout>/.aimebu/commands, where neither
// that directory, its parent nor the file is a symlink. The path comes from a server frame (CommandLogRead) or the journal, so it is not
// trusted to name a log: a link or a path elsewhere would otherwise make the supervisor read any file its user can, and send it back.
//
// It walks through openCommandsRoot, the one walk every side of a job log shares.
func openJobLog(path string) (*os.File, error) {
	file, err := openCommandsFile(path, os.O_RDONLY|syscall.O_NONBLOCK, false)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, errors.New("not a job log: not a regular file")
	}
	return file, nil
}

// removeCommandExitMarker clears a stale exit marker beside a job's log, through the same walk the log itself goes through: a marker the
// checkout's .aimebu/commands does not hold is not removed anywhere else, and a link at the marker's own path is unlinked, never followed.
func removeCommandExitMarker(path string) error {
	checkout, name, err := commandLogFile(path)
	if err != nil {
		return err
	}
	root, closeRoot, err := openCommandsRoot(checkout, false)
	if err != nil {
		return err
	}
	defer closeRoot()
	return root.Remove(name)
}

// tailFile reads the end of one job's log, bounded: what a wake note shows for a job this supervisor found running after a restart, and
// what a command_log read returns. It returns the text, the file's size, and whether the read was cut.
func tailFile(path string, maxBytes int) (string, int64, bool, error) {
	if maxBytes < 1 {
		maxBytes = commandTailBytes
	}
	file, err := openJobLog(path)
	if err != nil {
		return "", 0, false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", 0, false, err
	}
	size := info.Size()
	truncated := false
	if size > int64(maxBytes) {
		truncated = true
		if _, err := file.Seek(size-int64(maxBytes), 0); err != nil {
			return "", size, truncated, err
		}
	}
	data := make([]byte, 0, maxBytes)
	buffer := make([]byte, 32<<10)
	for len(data) < maxBytes {
		n, err := file.Read(buffer)
		if n > 0 {
			room := maxBytes - len(data)
			if n > room {
				n = room
			}
			data = append(data, buffer[:n]...)
		}
		if err != nil {
			break
		}
	}
	// Cut at the first whole line of the read window, so the note never shows half a line as its first one.
	if truncated {
		if index := bytes.IndexByte(data, '\n'); index >= 0 && index+1 < len(data) {
			data = data[index+1:]
		}
	}
	text := strings.ToValidUTF8(string(data), "�")
	text = strings.TrimRight(text, "\n")
	return text, size, truncated, nil
}
