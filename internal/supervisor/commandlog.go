package supervisor

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/secretpattern"
)

// commandLog is one job's output log: what the command printed, redacted line by line before it is written, capped, with the end kept for
// the wake note. It lives in the agent's own checkout (.aimebu/commands, git-excluded), so the path the note quotes is one the agent can
// open from its own Bash, native or in a container.
type commandLog struct {
	mu        sync.Mutex
	file      *os.File
	written   int64
	truncated bool
	line      []byte
	tail      []byte
}

func openCommandLog(path string) (*commandLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	return &commandLog{file: file}, nil
}

// createCommandLog makes the empty log of a job whose output a log writer of its own will fill (CommandLogMain): the start fails here, in the
// supervisor, when the log cannot be made.
func createCommandLog(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	return file.Close()
}

// commandLogTruncatedLine ends a log that reached its cap, so whoever reads the file knows the rest was dropped.
const commandLogTruncatedLine = "[aimebu: the output passed 10 MiB; the rest was dropped]\n"

// CommandLogMain is `aimebu command-log <log>`: the log writer of a long command, a process in the command's own session that reads the
// command's output on stdin and writes it to the log the supervisor made, redacted line by line and capped like an in-process log. The
// command's output then never passes through the supervisor, so the command survives the supervisor's exit (a swap) and its replacement
// adopts it. It outlives a SIGTERM to the command's group (a cancel), to write the last of the output, and ends when its input does.
func CommandLogMain(args []string, in io.Reader) int {
	if len(args) != 1 {
		return 2
	}
	signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	file, err := os.OpenFile(args[0], os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		_, _ = io.Copy(io.Discard, in) // the command must not die of a closed pipe for want of its log
		return 1
	}
	log := &commandLog{file: file}
	_, _ = io.Copy(log, in)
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

// Write takes the process's output as it comes, and keeps it whole only in the tail: a line is redacted before it reaches the file.
func (l *commandLog) Write(p []byte) (int, error) {
	total := len(p)
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(p) > 0 {
		if index := bytes.IndexByte(p, '\n'); index >= 0 {
			l.line = append(l.line, p[:index+1]...)
			p = p[index+1:]
			l.flushLine()
			continue
		}
		l.line = append(l.line, p...)
		p = nil
		if len(l.line) > 256<<10 {
			// A line with no newline in it is written in pieces so it cannot hold the writer hostage.
			l.flushLine()
		}
	}
	return total, nil
}

func (l *commandLog) flushLine() {
	if len(l.line) == 0 {
		return
	}
	clean := string(l.line)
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

// CloseTail flushes what is left of a partial line, closes the file and returns the tail the wake note shows.
func (l *commandLog) CloseTail() (tail string, written int64, truncated bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flushLine()
	_ = l.file.Close()
	return strings.ToValidUTF8(string(l.tail), "�"), l.written, l.truncated
}

// afterJobLogDirOpened runs once openJobLog has opened a directory on the way down and before it checks that directory; tests swap the
// directory for a link here to prove the check and the open cannot be split.
var afterJobLogDirOpened = func(dir string) {}

// openJobLog opens one job log for reading, and only a job log: a regular file directly inside <checkout>/.aimebu/commands, where neither
// that directory, its parent nor the file is a symlink. The path comes from a server frame (CommandLogRead) or the journal, so it is not
// trusted to name a log: a link or a path elsewhere would otherwise make the supervisor read any file its user can, and send it back.
//
// It walks the checkout, .aimebu and commands with os.Root, so every open is relative to a descriptor and none can leave the checkout. A
// link swapped in for a directory while this runs could still point inside the checkout, so each directory is checked after it is opened:
// the name must be a real directory (Lstat on the parent's descriptor) and the same one that was opened.
func openJobLog(path string) (*os.File, error) {
	clean := filepath.Clean(path)
	commands := filepath.Dir(clean)
	aimebu := filepath.Dir(commands)
	if filepath.Base(commands) != "commands" || filepath.Base(aimebu) != ".aimebu" {
		return nil, errors.New("not a job log: it must live in the checkout's .aimebu/commands")
	}
	parent, err := os.OpenRoot(filepath.Dir(aimebu))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	for _, name := range []string{".aimebu", "commands"} {
		child, err := parent.OpenRoot(name)
		if err != nil {
			return nil, err
		}
		afterJobLogDirOpened(filepath.Join(parent.Name(), name))
		named, lerr := parent.Lstat(name)
		opened, serr := child.Stat(".")
		if lerr != nil || serr != nil || !named.IsDir() || !os.SameFile(named, opened) {
			_ = child.Close()
			return nil, errors.New("not a job log: " + name + " is not a plain directory")
		}
		defer child.Close()
		parent = child
	}
	file, err := parent.OpenFile(filepath.Base(clean), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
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
