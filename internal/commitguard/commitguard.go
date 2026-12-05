// Package commitguard matches the owner's prohibited-substring patterns against what an agent is about to commit: the commit message, and the
// lines a staged diff adds. The server runs it for the agents' commit hooks (docs/adapter.md, "Commit guard"), so the matching is one
// implementation on every platform, and the pattern file never leaves the machine the server runs on.
package commitguard

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/configroot"
)

// EnvPatterns names the variable that overrides the pattern file's path.
const EnvPatterns = "AIMEBU_COMMIT_GUARD_PATTERNS"

// File is the pattern file's name in the config directory.
const File = "commit-guard-patterns"

// ErrDoesNotCompile and ErrUnreadable are the two ways a pattern file that exists cannot be used. Neither error names a pattern or a line of the
// file: an answer built from them must never print the list.
var (
	ErrDoesNotCompile = errors.New("the pattern file does not compile")
	ErrUnreadable     = errors.New("the pattern file cannot be read")
)

// PatternsPath is where the owner's pattern file is on the machine the server runs on: the path in AIMEBU_COMMIT_GUARD_PATTERNS, else
// commit-guard-patterns in the config directory (AIMEBU_CONFIG_DIR, default ~/.aimebu). Empty when no config directory can be resolved.
func PatternsPath() string {
	if p := os.Getenv(EnvPatterns); p != "" {
		return p
	}
	root, err := configroot.FromEnv()
	if err != nil {
		return ""
	}
	return filepath.Join(root, File)
}

// Patterns is a compiled list. A nil *Patterns holds no pattern and matches nothing.
type Patterns struct{ list []pattern }

// pattern is one compiled expression and the place it came from: Source names the list ("server file", "project setting") and Line is its
// line there, so a refusal can say which pattern fired without printing it.
type pattern struct {
	re     *regexp.Regexp
	source string
	line   int
}

// Hit is one refusal: where the text is (message, or file:line of an added line), the substring that matched, and Pattern, the place of the
// pattern that matched ("project setting line 2"; never the pattern itself).
type Hit struct{ Where, Match, Pattern string }

// MaxSettingBytes bounds a project's pattern setting, so a save cannot make every commit check slow.
const MaxSettingBytes = 32 << 10

// ErrSettingTooLarge is the refusal of a setting over MaxSettingBytes.
var ErrSettingTooLarge = errors.New("the patterns are too large")

// LineError is the refusal of a pattern setting that holds an expression that does not compile; Line counts from 1 in the text as the person wrote it.
type LineError struct {
	Line int
	Err  error
}

func (e *LineError) Error() string {
	return "line " + strconv.Itoa(e.Line) + " is not a valid regular expression: " + e.Err.Error()
}
func (e *LineError) Unwrap() error { return e.Err }

// Load reads the pattern file at path: one case-insensitive regular expression per line (Go's regexp syntax, a superset of what an extended
// expression needs), `#` comment lines and blank lines ignored, white space around a line trimmed. A missing file, an empty one or one of only
// comments and blanks gives nil and no error: nothing is checked. A file that exists and cannot be read, or holds an expression that does not
// compile, is an error (the callers refuse, they do not pass).
func Load(path string) (*Patterns, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrUnreadable
	}
	p, err := Parse(string(data), "server file")
	if err != nil {
		var lineErr *LineError
		if errors.As(err, &lineErr) {
			return nil, ErrDoesNotCompile
		}
		return nil, ErrUnreadable
	}
	return p, nil
}

// Parse compiles a pattern text of the same format as the file (one case-insensitive expression per line, `#` comment lines and blank lines
// ignored, white space around a line trimmed); source names the list in a Hit. An empty text, or one of comments and blanks, gives nil and no
// error. An expression that does not compile is a *LineError naming its line, so a settings form can tell the person which line to fix.
func Parse(text, source string) (*Patterns, error) {
	var p Patterns
	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		re, err := regexp.Compile("(?i)(?:" + line + ")")
		if err != nil {
			return nil, &LineError{Line: n, Err: err}
		}
		p.list = append(p.list, pattern{re: re, source: source, line: n})
	}
	if scanner.Err() != nil {
		return nil, ErrUnreadable
	}
	if len(p.list) == 0 {
		return nil, nil
	}
	return &p, nil
}

// ParseSetting is Parse for a project's pattern setting ("project setting" in a Hit), refusing a text over MaxSettingBytes.
func ParseSetting(text string) (*Patterns, error) {
	if len(text) > MaxSettingBytes {
		return nil, ErrSettingTooLarge
	}
	return Parse(text, "project setting")
}

// Union holds the patterns of both lists, a's first; a nil list adds nothing.
func Union(a, b *Patterns) *Patterns {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	return &Patterns{list: append(append([]pattern(nil), a.list...), b.list...)}
}

// find is the first non-empty match of any pattern in one line. A match of the empty string names nothing to refuse for, so it never counts:
// a pattern such as `a*` that only matches nothing is a no-op, knowingly, and one such as `x|` still refuses on `x` (docs/adapter.md).
func (p *Patterns) find(line string) (match, from string, found bool) {
	if p == nil {
		return "", "", false
	}
	for _, pt := range p.list {
		for _, m := range pt.re.FindAllString(line, -1) {
			if m != "" {
				return m, pt.source + " line " + strconv.Itoa(pt.line), true
			}
		}
	}
	return "", "", false
}

// Message checks a commit message as the commit-msg hook gets it: the editor's `#` comment lines and everything from a scissors line on are not
// the message.
func (p *Patterns) Message(text string) (Hit, bool) {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if strings.HasPrefix(line, "# ") && strings.Contains(line, ">8") && strings.HasPrefix(strings.TrimLeft(line, "# "), "-") {
			break
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if m, from, ok := p.find(line); ok {
			return Hit{Where: "message", Match: m, Pattern: from}, true
		}
	}
	return Hit{}, false
}

// Added checks the lines a staged diff adds, and only those: neither context nor removed lines, and never a file name. diff is the output of
// `git diff --cached -U0` (without colour); the hit's Where is file:line of the added line in the new file.
func (p *Patterns) Added(diff string) (Hit, bool) {
	header, file, next := false, "", 0
	for _, line := range strings.Split(strings.ReplaceAll(diff, "\r", ""), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			header = true
		case header && strings.HasPrefix(line, "+++ "):
			file = strings.TrimPrefix(line[len("+++ "):], "b/")
			if i := strings.IndexByte(file, '\t'); i >= 0 {
				file = file[:i]
			}
		case strings.HasPrefix(line, "@@ "):
			header, next = false, hunkStart(line)
		case !header && strings.HasPrefix(line, " "):
			next++ // a context line (git gives none with -U0): it is on the new side too
		case !header && strings.HasPrefix(line, "+"):
			if m, from, ok := p.find(line[1:]); ok {
				return Hit{Where: file + ":" + strconv.Itoa(next), Match: m, Pattern: from}, true
			}
			next++
		}
	}
	return Hit{}, false
}

// hunkStart is the first line of the new side of a hunk header ("@@ -3,2 +10,4 @@" gives 10).
func hunkStart(header string) int {
	i := strings.Index(header, " +")
	if i < 0 {
		return 0
	}
	rest := header[i+2:]
	if j := strings.IndexAny(rest, ", "); j >= 0 {
		rest = rest[:j]
	}
	n, _ := strconv.Atoi(rest)
	return n
}
