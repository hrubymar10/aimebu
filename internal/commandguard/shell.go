package commandguard

// A POSIX shell parse of one command, into every string the guard has to test: the Codex PreToolUse hook reports the raw command the model
// wrote, and a pattern over the whole raw text does not see the commands inside it — a compound chain splits into simple commands, a wrapper
// such as `env` or `sudo` hides the command it runs, an assignment prefix hides it, `bash -c '…'` and a command substitution nest a program
// of their own, and a redirection is not part of the command it follows. Candidates returns the raw text, every raw segment between
// separators and reserved words, and every parsed, unwrapped canonical simple command from all of those levels, so Match over the anchored
// glob dialect (commandguard.go) keeps its meaning on each of them.
//
// The parser is deliberately bounded: an input over MaxCommandBytes, a nesting deeper than MaxParseDepth or a command that yields more than
// MaxCandidates strings is an error, and the hook treats an error as a refusal (fail closed), so a pathological command cannot hang the
// server that asks about it. What the parser does not model is deliberate evasion, not a slip: this is still the same slip guard the other
// carriers implement (docs/adapter.md, "Command guard").

import (
	"errors"
	"strings"
)

// MaxCommandBytes bounds the raw text one parse accepts.
const MaxCommandBytes = 1 << 20

// MaxParseDepth bounds the nesting of subshells, command substitutions, quoted `-c` scripts and compound commands; deeper input is refused.
const MaxParseDepth = 32

// MaxCandidates bounds how many distinct candidate strings one command may yield; more is refused instead of matched.
const MaxCandidates = 4096

// ErrUnparseable reports input the parser refuses: unterminated quotes or substitutions, a compound command without its closing word, or a
// size, depth or candidate limit reached. A caller must treat it as a refusal. The error a parse returns carries the reason the parse
// stopped (UnparseableReason), without the command text.
var ErrUnparseable = errors.New("the command cannot be parsed as a shell command")

// The reasons a parse stops on, in the guard's own fixed vocabulary: the refusal an agent reads names one of these, never the command text.
const (
	reasonTooLong     = "the command is longer than the guard parses"
	reasonTooDeep     = "the command nests deeper than the guard parses"
	reasonTooWide     = "the command yields more candidates than the guard matches"
	reasonUnclosed    = "a quote, a substitution or a group does not close"
	reasonNotClosed   = "a compound command does not close"
	reasonUnmodelled  = "the parse runs into a construct the guard does not model"
	reasonNoRedTarget = "a redirection has no target"
)

// unparseableError is ErrUnparseable with the reason the parse stopped: it unwraps to the sentinel, so every errors.Is check keeps working,
// and the reason travels to the agent that asked.
type unparseableError struct{ reason string }

func (e *unparseableError) Error() string { return ErrUnparseable.Error() + ": " + e.reason }
func (e *unparseableError) Unwrap() error { return ErrUnparseable }

// unparseable returns ErrUnparseable carrying reason.
func unparseable(reason string) error { return &unparseableError{reason: reason} }

// UnparseableReason reports why a command was refused as unparseable, in the guard's fixed vocabulary and without the command text; an
// error that is not an unparseable-command refusal names nothing.
func UnparseableReason(err error) string {
	var parsed *unparseableError
	if errors.As(err, &parsed) {
		return parsed.reason
	}
	if errors.Is(err, ErrUnparseable) {
		return ErrUnparseable.Error()
	}
	return ""
}

// Candidates returns the strings one command must be matched against, deduplicated in a stable order: the raw full command first, then every
// raw segment and canonical simple command the parse produces, including the nested ones. An unparseable command is an error, not a best
// effort: the caller refuses it.
func Candidates(command string) ([]string, error) {
	if len(command) > MaxCommandBytes {
		return nil, unparseable(reasonTooLong)
	}
	p := &shellParser{src: command, seen: map[string]bool{}}
	p.add(strings.TrimSpace(command))
	if err := p.parseList(nil); err != nil {
		return nil, err
	}
	if p.full() {
		return nil, unparseable(reasonTooWide)
	}
	return p.list, nil
}

// MatchCommand reports the first pattern that matches the command in any form the shell could run it, and whether one does. An unparseable
// command is an error: the caller must refuse it instead of passing it (fail closed).
func MatchCommand(patterns []string, command string) (pattern string, matched bool, err error) {
	candidates, err := Candidates(command)
	if err != nil {
		return "", false, err
	}
	for _, pattern := range patterns {
		for _, candidate := range candidates {
			if GlobMatch(pattern, candidate) {
				return pattern, true, nil
			}
		}
	}
	return "", false, nil
}

// shellParser walks one program text. A nested program (a subshell, a command substitution, a quoted `-c` script) is parsed by a child parser
// over its own text; the candidate list is shared, so every level lands in one result.
type shellParser struct {
	src          string
	pos          int
	depth        int
	list         []string
	seen         map[string]bool
	heredocs     []string // delimiters of heredocs whose bodies still have to be skipped at the next newline
	lastReserved string   // the reserved word expectOneOf consumed last
}

func (p *shellParser) eof() bool { return p.pos >= len(p.src) }

func (p *shellParser) peek() byte {
	if p.eof() {
		return 0
	}
	return p.src[p.pos]
}

func (p *shellParser) add(candidate string) {
	if candidate == "" || p.seen[candidate] {
		return
	}
	if p.full() {
		return // the running parse fails when it notices the overflow
	}
	p.seen[candidate] = true
	p.list = append(p.list, candidate)
}

// full marks that the candidate budget is spent; every parse loop checks it before continuing.
func (p *shellParser) full() bool { return len(p.list) >= MaxCandidates }

// skipBlank passes blanks, comments and line continuations, but not a newline: a newline ends the simple command it is inside, so the word
// loop stops at one and the list level consumes it as the separator it is.
func (p *shellParser) skipBlank() {
	for !p.eof() {
		switch c := p.peek(); {
		case c == ' ' || c == '\t' || c == '\r':
			p.pos++
		case c == '\\' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n':
			p.pos += 2
		case c == '#':
			for !p.eof() && p.peek() != '\n' {
				p.pos++
			}
		default:
			return
		}
	}
}

// skipInsignificant passes blanks, comments, line continuations and newlines, and consumes the bodies of heredocs whose delimiters an
// earlier redirection recorded, at the newline that follows their operator.
func (p *shellParser) skipInsignificant() {
	for !p.eof() {
		p.skipBlank()
		if p.eof() || p.peek() != '\n' {
			return
		}
		p.pos++
		p.skipHeredocBodies()
	}
}

// skipHeredocBodies consumes, for each pending heredoc, every line up to and including the line that holds its delimiter (a `<<-` delimiter
// may be indented with tabs).
func (p *shellParser) skipHeredocBodies() {
	for _, delimiter := range p.heredocs {
		for !p.eof() {
			rest := p.src[p.pos:]
			lineEnd := strings.IndexByte(rest, '\n')
			var line string
			if lineEnd < 0 {
				line, lineEnd = rest, len(rest)
			} else {
				line = rest[:lineEnd]
				lineEnd++
			}
			p.pos += lineEnd
			if strings.TrimPrefix(line, "\t") == delimiter {
				break
			}
		}
	}
	p.heredocs = nil
}

// enterDepth raises the nesting depth for one nested list — a brace group, a compound command body or a subshell — and refuses input nested
// deeper than MaxParseDepth. The caller lowers the depth again after the nested list returns; an error aborts the whole parse anyway.
func (p *shellParser) enterDepth() error {
	p.depth++
	if p.depth > MaxParseDepth {
		return unparseable(reasonTooDeep)
	}
	return nil
}

// parseList parses commands until the input ends or the next token is one of the stop words; the stop token is left for the caller to
// consume. A list with stops that runs into the end of the input is missing its closer and is an error. A stop may also be ";;", the case
// branch terminator: a case body's list stops there (at `;;` or `;&`) and the case level consumes it, so the next branch's pattern words
// are never parsed as commands.
func (p *shellParser) parseList(stops []string) error {
	caseBody := false
	for _, stop := range stops {
		if stop == ";;" {
			caseBody = true
			break
		}
	}
	for {
		p.skipInsignificant()
		if p.eof() {
			if len(stops) > 0 {
				return unparseable(reasonNotClosed)
			}
			return nil
		}
		if p.full() {
			return unparseable(reasonTooWide)
		}
		if caseBody && atCaseEnd(p.src, p.pos) {
			return nil
		}
		if p.peek() == ')' {
			if p.depth == 0 {
				return unparseable(reasonUnmodelled)
			}
			return nil
		}
		if p.peek() == '}' {
			// The closer of a brace group is left for its opener's expectReserved; anywhere else a bare `}` is unparseable.
			for _, stop := range stops {
				if stop == "}" {
					return nil
				}
			}
			return unparseable(reasonUnmodelled)
		}
		if word, n := reservedAt(p.src, p.pos); n > 0 {
			for _, stop := range stops {
				if word == stop {
					return nil
				}
			}
			if err := p.enterDepth(); err != nil {
				return err
			}
			err := p.parseCompound(word)
			p.depth--
			if err != nil {
				return err
			}
			continue
		}
		switch p.peek() {
		case '(':
			if err := p.parseParenGroup(); err != nil {
				return err
			}
		case '{':
			p.pos++
			if err := p.enterDepth(); err != nil {
				return err
			}
			err := p.parseList([]string{"}"})
			p.depth--
			if err != nil {
				return err
			}
			if err := p.expectReserved("}"); err != nil {
				return err
			}
		default:
			if err := p.parseSimple(stops); err != nil {
				return err
			}
		}
		if err := p.consumeSeparators(stops); err != nil {
			return err
		}
	}
}

// atCaseEnd reports whether the position holds a case-branch terminator (`;;` or the `;&` forms): in a case body the list stops there and
// the case level consumes it.
func atCaseEnd(src string, i int) bool {
	return strings.HasPrefix(src[i:], ";;") || strings.HasPrefix(src[i:], ";&")
}

// consumeSeparators passes the operators that may follow a command (`&&`, `||`, `|`, `|&`, `;`, `&`, `;;`) so the list keeps parsing on the
// other side of them. A stop word or the end of the input is left alone, and so is a case-branch terminator in a case body: the case level
// consumes it.
func (p *shellParser) consumeSeparators(stops []string) error {
	caseBody := false
	for _, stop := range stops {
		if stop == ";;" {
			caseBody = true
			break
		}
	}
	for {
		p.skipInsignificant()
		if p.eof() {
			return nil
		}
		if caseBody && atCaseEnd(p.src, p.pos) {
			return nil
		}
		switch p.peek() {
		case ';':
			p.pos++
			if p.peek() == '&' || p.peek() == ';' {
				p.pos++
			}
		case '&', '|':
			p.pos++
			if p.peek() == '&' || p.peek() == '|' {
				p.pos++
			}
		default:
			return nil
		}
	}
}

// reservedAt reports the reserved word that starts at i, when one does and it ends at a delimiter.
func reservedAt(src string, i int) (string, int) {
	if i >= len(src) {
		return "", 0
	}
	if c := src[i]; c != '_' && (c < 'a' || c > 'z') {
		return "", 0
	}
	end := i
	for end < len(src) {
		c := src[end]
		if c == '_' || (c >= 'a' && c <= 'z') {
			end++
			continue
		}
		break
	}
	switch src[i:end] {
	case "if", "then", "else", "elif", "fi", "for", "while", "until", "do", "done", "case", "esac", "in", "select", "!", "time", "coproc", "function", "}":
	default:
		return "", 0
	}
	if end < len(src) {
		switch c := src[end]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ';' || c == '&' || c == '|' ||
			c == '(' || c == ')' || c == '<' || c == '>' || c == '#':
		default:
			return "", 0
		}
	}
	return src[i:end], end - i
}

// skipSeparators consumes the list separators a reserved word may follow (`if true; then`, `for i in 1; do`): the loops that look for one
// stop at the separator and leave it, so the expect helpers step over it.
func (p *shellParser) skipSeparators() {
	for {
		p.skipInsignificant()
		switch p.peek() {
		case ';', '&', '|':
			p.pos++
		default:
			return
		}
	}
}

// expectReserved consumes one reserved word or operator token and refuses anything else.
func (p *shellParser) expectReserved(word string) error {
	p.skipSeparators()
	if p.eof() {
		return unparseable(reasonNotClosed)
	}
	if word == "}" {
		if p.peek() == '}' {
			p.pos++
			return nil
		}
	}
	if at, size := reservedAt(p.src, p.pos); size > 0 && at == word {
		p.pos += size
		return nil
	}
	return unparseable(reasonNotClosed)
}

// parseCompound consumes one reserved word and the construct it opens.
func (p *shellParser) parseCompound(word string) error {
	p.pos += len(word)
	switch word {
	case "!", "time", "coproc", "function":
		return nil // a prefix of the pipeline or a definition header: the list keeps going
	case "if":
		if err := p.parseList([]string{"then"}); err != nil {
			return err
		}
		if err := p.expectReserved("then"); err != nil {
			return err
		}
		for {
			if err := p.parseList([]string{"elif", "else", "fi"}); err != nil {
				return err
			}
			if err := p.expectOneOf("elif", "else", "fi"); err != nil {
				return err
			}
			switch p.lastReserved {
			case "elif":
				if err := p.parseList([]string{"then"}); err != nil {
					return err
				}
				if err := p.expectReserved("then"); err != nil {
					return err
				}
			case "else":
				if err := p.parseList([]string{"fi"}); err != nil {
					return err
				}
				return p.expectReserved("fi")
			case "fi":
				return nil
			}
		}
	case "while", "until":
		if err := p.parseList([]string{"do", "done"}); err != nil {
			return err
		}
		if err := p.expectOneOf("do", "done"); err != nil {
			return err
		}
		if p.lastReserved == "done" {
			return nil
		}
		if err := p.parseList([]string{"done"}); err != nil {
			return err
		}
		return p.expectReserved("done")
	case "for", "select":
		return p.parseFor()
	case "case":
		return p.parseCase()
	}
	return unparseable(reasonUnmodelled)
}

// expectOneOf consumes one of the named reserved words and records which one in lastReserved.
func (p *shellParser) expectOneOf(words ...string) error {
	p.skipSeparators()
	if p.eof() {
		return unparseable(reasonNotClosed)
	}
	if at, size := reservedAt(p.src, p.pos); size > 0 {
		for _, word := range words {
			if at == word {
				p.pos += size
				p.lastReserved = word
				return nil
			}
		}
	}
	return unparseable(reasonNotClosed)
}

// parseFor consumes `for name [in words]` and the `do … done` body; the word list between `in` and the next separator names values, not
// commands, so it is skipped rather than matched.
func (p *shellParser) parseFor() error {
	// A C-style arithmetic for is an opaque `((…))` header.
	p.skipInsignificant()
	if strings.HasPrefix(p.src[p.pos:], "((") {
		if _, end, ok := p.extractGroup(p.pos+2, '(', ')'); ok {
			p.pos = end + 1
		} else {
			return unparseable(reasonUnclosed)
		}
	} else {
		// The loop variable(s), then the optional `in` word list.
		for {
			p.skipInsignificant()
			if p.eof() {
				return unparseable(reasonNotClosed)
			}
			if word, n := reservedAt(p.src, p.pos); n > 0 && (word == "in" || word == "do" || word == "done") {
				if word == "in" {
					p.pos += n
				}
				break
			}
			switch p.peek() {
			case ';', '\n', '&', '|':
			default:
				before := p.pos
				if _, _, err := p.readWord(); err != nil {
					return err
				}
				if p.pos == before {
					return unparseable(reasonUnmodelled)
				}
				continue
			}
			break
		}
	}
	// Skip the `in` word list up to the next separator, where the body begins.
	for {
		p.skipInsignificant()
		if p.eof() {
			return unparseable(reasonNotClosed)
		}
		if word, n := reservedAt(p.src, p.pos); n > 0 && (word == "do" || word == "done") {
			break
		}
		if c := p.peek(); c == ';' || c == '\n' || c == '&' || c == '|' || c == '#' {
			break
		}
		before := p.pos
		if _, _, err := p.readWord(); err != nil {
			return err
		}
		if p.pos == before {
			return unparseable(reasonUnmodelled)
		}
	}
	if err := p.expectReserved("do"); err != nil {
		return err
	}
	if err := p.parseList([]string{"done"}); err != nil {
		return err
	}
	return p.expectReserved("done")
}

// parseCase consumes `case word in pat) body;; … esac`; the subject word and the pattern words name nothing that runs, the bodies do. A
// body's list stops at the branch terminator (`;;`, `;&`, `;;&`) or at `esac`, so the next branch's pattern words are read as patterns, not
// as commands.
func (p *shellParser) parseCase() error {
	p.skipInsignificant()
	if p.eof() {
		return unparseable(reasonNotClosed)
	}
	before := p.pos
	if _, _, err := p.readWord(); err != nil {
		return err
	}
	if p.pos == before {
		return unparseable(reasonUnmodelled)
	}
	if err := p.expectReserved("in"); err != nil {
		return err
	}
	for {
		p.skipInsignificant()
		if p.eof() {
			return unparseable(reasonNotClosed)
		}
		if word, n := reservedAt(p.src, p.pos); n > 0 && word == "esac" {
			p.pos += n
			return nil
		}
		// Pattern words up to `)` (a pattern may open with `(`), then the body.
		for {
			p.skipInsignificant()
			if p.eof() {
				return unparseable(reasonNotClosed)
			}
			if p.peek() == '(' {
				p.pos++
				continue
			}
			if p.peek() == ')' {
				p.pos++
				break
			}
			before := p.pos
			if _, _, err := p.readWord(); err != nil {
				return err
			}
			if p.pos == before {
				return unparseable(reasonUnmodelled)
			}
		}
		if err := p.parseList([]string{";;", "esac"}); err != nil {
			return err
		}
		p.skipInsignificant()
		if p.eof() {
			return unparseable(reasonNotClosed)
		}
		if word, n := reservedAt(p.src, p.pos); n > 0 && word == "esac" {
			p.pos += n
			return nil
		}
		if p.peek() == ';' {
			p.pos++
			for p.peek() == ';' || p.peek() == '&' {
				p.pos++
			}
			continue
		}
		return unparseable(reasonNotClosed)
	}
}

// parseParenGroup consumes a subshell `( … )`.
func (p *shellParser) parseParenGroup() error {
	p.pos++ // (
	if err := p.enterDepth(); err != nil {
		return err
	}
	err := p.parseList([]string{")"})
	p.depth--
	if err != nil {
		return err
	}
	p.skipInsignificant()
	if p.eof() || p.peek() != ')' {
		return unparseable(reasonNotClosed)
	}
	p.pos++
	return nil
}

// parseSimple parses one simple command: its words, without its redirections, unwrapped of its leading assignments and common wrappers. The
// raw span between the first word and the last consumed character is a candidate as written, and the canonical form a second one. A `}` or a
// `{` inside the words is an ordinary character of the word it sits in (brace expansion, `find -exec … {}`), and a `(` ends the simple
// command — an array assignment's value list or a subshell after it is the list level's business.
func (p *shellParser) parseSimple(stops []string) error {
	start := p.pos
	var words []string
	var assigns []bool
	lastEnd := p.pos
	for {
		p.skipBlank()
		if p.eof() {
			break
		}
		c := p.peek()
		if c == '\n' || c == ';' || c == '&' || c == '|' || c == ')' || c == '(' {
			break
		}
		if word, n := reservedAt(p.src, p.pos); n > 0 {
			isStop := false
			for _, stop := range stops {
				if word == stop {
					isStop = true
					break
				}
			}
			if isStop {
				break
			}
		}
		if c == '<' || c == '>' || (c >= '0' && c <= '9' && redirectionFollows(p.src, p.pos)) {
			if err := p.skipRedirection(); err != nil {
				return err
			}
			lastEnd = p.pos
			continue
		}
		text, isAssign, err := p.readWord()
		if err != nil {
			return err
		}
		// A first word immediately followed by `()` is a function definition: the body it holds is parsed whole.
		if len(words) == 0 && !isAssign {
			look := p.pos
			for look < len(p.src) && (p.src[look] == ' ' || p.src[look] == '\t') {
				look++
			}
			if look < len(p.src) && p.src[look] == '(' && p.followsFunctionParens(look) {
				p.pos = look + 1
				return p.parseFunctionBody(stops)
			}
		}
		if text == "" && p.pos == lastEnd {
			return unparseable(reasonUnmodelled)
		}
		words = append(words, text)
		assigns = append(assigns, isAssign)
		lastEnd = p.pos
	}
	if len(words) == 0 {
		// Nothing but redirections (or nothing at all): the raw span is still text the shell would act on.
		p.add(strings.TrimSpace(p.src[start:lastEnd]))
		return nil
	}
	p.add(strings.TrimSpace(p.src[start:lastEnd]))
	return p.addCanonical(words, assigns)
}

// parseFunctionBody consumes the body of a function definition `name() body`: the brace group, the subshell, or the list that follows to the
// enclosing stop. The closer of a brace group or a subshell body is consumed here; without it a stray closer would refuse the command.
func (p *shellParser) parseFunctionBody(stops []string) error {
	p.skipInsignificant()
	if p.eof() || p.peek() != ')' {
		return unparseable(reasonNotClosed)
	}
	p.pos++
	if err := p.enterDepth(); err != nil {
		return err
	}
	var err error
	p.skipInsignificant()
	switch p.peek() {
	case '{':
		p.pos++
		if err = p.parseList([]string{"}"}); err == nil {
			err = p.expectReserved("}")
		}
	case '(':
		err = p.parseParenGroup()
	default:
		err = p.parseList(stops)
	}
	p.depth--
	return err
}

// followsFunctionParens reports whether the `(` at i is the empty parenthesis pair of a function definition: `name () body`.
func (p *shellParser) followsFunctionParens(open int) bool {
	i := open + 1
	for i < len(p.src) && (p.src[i] == ' ' || p.src[i] == '\t' || p.src[i] == '\n') {
		i++
	}
	return i < len(p.src) && p.src[i] == ')'
}

// redirectionFollows reports whether the digits at i are an io-number: they must be followed by `<` or `>` with no blank between.
func redirectionFollows(src string, i int) bool {
	for i < len(src) && src[i] >= '0' && src[i] <= '9' {
		i++
	}
	return i < len(src) && (src[i] == '<' || src[i] == '>')
}

// skipRedirection consumes one redirection: its optional io-number, its operator, and its target — a word, a file descriptor (`2>&1`), or a
// process substitution where the target sits (`< <(…)`). A process substitution `<(...)` or `>(...)` holds a program of its own, which is
// parsed as a nested one. For a heredoc the delimiter is recorded, so the body is skipped at the next newline. The canonical form of a
// command never holds a redirection.
func (p *shellParser) skipRedirection() error {
	for !p.eof() && p.peek() >= '0' && p.peek() <= '9' && redirectionFollows(p.src, p.pos) {
		p.pos++
	}
	if rest := p.src[p.pos:]; strings.HasPrefix(rest, "<(") || strings.HasPrefix(rest, ">(") {
		// A process substitution in an argument's place (`diff <(…) <(…)`): its program is parsed as a nested one, and no redirection
		// target follows it.
		p.pos++
		return p.parseProcessSubstitution()
	}
	heredoc, err := p.skipRedirectionOperator()
	if err != nil {
		return err
	}
	for {
		p.skipInsignificant()
		if p.eof() {
			return unparseable(reasonNoRedTarget)
		}
		c := p.peek()
		if c == '-' || c >= '0' && c <= '9' {
			for !p.eof() && (p.peek() >= '0' && p.peek() <= '9' || p.peek() == '-') {
				p.pos++
			}
			return nil
		}
		if c == '<' || c == '>' {
			// A process substitution where the target sits (`< <(…)`): its program is parsed as a nested one, and no word target follows it.
			p.pos++
			if p.eof() || p.peek() != '(' {
				return unparseable(reasonNoRedTarget)
			}
			if err := p.parseProcessSubstitution(); err != nil {
				return err
			}
			return nil
		}
		delimiter, _, err := p.readWord()
		if err != nil {
			return err
		}
		if delimiter == "" {
			return unparseable(reasonNoRedTarget)
		}
		if heredoc {
			p.heredocs = append(p.heredocs, delimiter)
		}
		return nil
	}
}

// skipRedirectionOperator consumes one redirection operator: its optional io-number and the operator itself, reporting whether the operator
// was a heredoc.
func (p *shellParser) skipRedirectionOperator() (bool, error) {
	for !p.eof() && p.peek() >= '0' && p.peek() <= '9' && redirectionFollows(p.src, p.pos) {
		p.pos++
	}
	rest := p.src[p.pos:]
	switch {
	case strings.HasPrefix(rest, "<<<"):
		p.pos += 3
		return false, nil
	case strings.HasPrefix(rest, "<<-"):
		p.pos += 3
		return true, nil
	case strings.HasPrefix(rest, "<<"):
		p.pos += 2
		return true, nil
	case strings.HasPrefix(rest, ">>"), strings.HasPrefix(rest, "<>"):
		p.pos += 2
		return false, nil
	case strings.HasPrefix(rest, "&>>"):
		p.pos += 3
		return false, nil
	case strings.HasPrefix(rest, ">&"), strings.HasPrefix(rest, "<&"), strings.HasPrefix(rest, "&>"):
		p.pos += 2
		return false, nil
	case p.peek() == '<' || p.peek() == '>':
		p.pos++
		return false, nil
	default:
		return false, unparseable(reasonUnmodelled)
	}
}

// parseProcessSubstitution consumes `(<program>)` at the current position and parses the program as a nested one.
func (p *shellParser) parseProcessSubstitution() error {
	inner, end, ok := p.extractGroup(p.pos+1, '(', ')')
	if !ok {
		return unparseable(reasonUnclosed)
	}
	if err := p.nestedParse(inner); err != nil {
		return err
	}
	p.pos = end + 1
	return nil
}

// readWord scans one word from the current position, unquoting it, and leaves the position after it. Substitutions stay in the word as
// written and their contents are parsed as nested programs. isAssign reports the `NAME=…` form a leading command assignment takes. A `}`
// inside the word is an ordinary character of it (brace expansion, `find -exec … {}`); only a delimiter ends the word.
func (p *shellParser) readWord() (text string, isAssign bool, err error) {
	var b strings.Builder
	for !p.eof() {
		c := p.peek()
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ';' || c == '&' || c == '|' ||
			c == '(' || c == ')' || c == '<' || c == '>':
			return b.String(), isAssignmentHead(b.String()), nil
		case c == '\\' && p.pos+1 < len(p.src):
			if p.src[p.pos+1] == '\n' {
				p.pos += 2
				continue
			}
			b.WriteByte(p.src[p.pos+1])
			p.pos += 2
		case c == '\'':
			p.pos++
			closing := strings.IndexByte(p.src[p.pos:], '\'')
			if closing < 0 {
				return "", false, unparseable(reasonUnclosed)
			}
			b.WriteString(p.src[p.pos : p.pos+closing])
			p.pos += closing + 1
		case c == '"':
			if err := p.readDoubleQuoted(&b); err != nil {
				return "", false, err
			}
		case c == '`':
			inner, end, ok := p.extractGroup(p.pos+1, '`', '`')
			if !ok {
				return "", false, unparseable(reasonUnclosed)
			}
			b.WriteString(p.src[p.pos : end+1])
			if err := p.nestedParse(inner); err != nil {
				return "", false, err
			}
			p.pos = end + 1
		case c == '$' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '(':
			inner, end, ok := p.extractGroup(p.pos+2, '(', ')')
			if !ok {
				return "", false, unparseable(reasonUnclosed)
			}
			b.WriteString(p.src[p.pos : end+1])
			if err := p.nestedParse(inner); err != nil {
				return "", false, err
			}
			p.pos = end + 1
		case c == '$' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '{':
			inner, end, ok := p.extractGroup(p.pos+2, '{', '}')
			if !ok {
				return "", false, unparseable(reasonUnclosed)
			}
			b.WriteString(p.src[p.pos : end+1])
			if strings.Contains(inner, "`") || strings.Contains(inner, "$(") {
				if err := p.nestedParse(inner); err != nil {
					return "", false, err
				}
			}
			p.pos = end + 1
		case c == '$':
			b.WriteByte(c)
			p.pos++
		default:
			b.WriteByte(c)
			p.pos++
		}
	}
	// An assignment is decided by the name that runs to the first `=` of the whole word, quotes unquoted: `NAME=value`, also `NAME=$value`.
	// A quoted letter inside the name is rare enough to keep the assign reading, which only ever unwraps more.
	return b.String(), isAssignmentHead(b.String()), nil
}

// isAssignmentHead reports whether text opens with a variable assignment: a name, then `=`.
func isAssignmentHead(text string) bool {
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '=':
			return i > 0
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return false
}

// readDoubleQuoted scans one double-quoted run into b: backslashes escape only the characters that are special there, and a substitution
// inside keeps its text and parses its contents as a nested program.
func (p *shellParser) readDoubleQuoted(b *strings.Builder) error {
	p.pos++ // opening quote
	for {
		if p.eof() {
			return unparseable(reasonUnclosed)
		}
		c := p.peek()
		switch c {
		case '"':
			p.pos++
			return nil
		case '\\':
			if p.pos+1 >= len(p.src) {
				return unparseable(reasonUnclosed)
			}
			switch next := p.src[p.pos+1]; next {
			case '$', '`', '"', '\\':
				b.WriteByte(next)
				p.pos += 2
			case '\n':
				p.pos += 2
			default:
				b.WriteByte(c)
				b.WriteByte(next)
				p.pos += 2
			}
		case '`':
			inner, end, ok := p.extractGroup(p.pos+1, '`', '`')
			if !ok {
				return unparseable(reasonUnclosed)
			}
			b.WriteString(p.src[p.pos : end+1])
			if err := p.nestedParse(inner); err != nil {
				return err
			}
			p.pos = end + 1
		case '$':
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '(' {
				inner, end, ok := p.extractGroup(p.pos+2, '(', ')')
				if !ok {
					return unparseable(reasonUnclosed)
				}
				b.WriteString(p.src[p.pos : end+1])
				if err := p.nestedParse(inner); err != nil {
					return err
				}
				p.pos = end + 1
				continue
			}
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '{' {
				inner, end, ok := p.extractGroup(p.pos+2, '{', '}')
				if !ok {
					return unparseable(reasonUnclosed)
				}
				b.WriteString(p.src[p.pos : end+1])
				if strings.Contains(inner, "`") || strings.Contains(inner, "$(") {
					if err := p.nestedParse(inner); err != nil {
						return err
					}
				}
				p.pos = end + 1
				continue
			}
			b.WriteByte(c)
			p.pos++
		default:
			b.WriteByte(c)
			p.pos++
		}
	}
}

// extractGroup walks from from (just past the opening delimiter) to the matching close, over quotes, backslash escapes and nested groups,
// and returns the inner text and the position of the close. A backtick group ends at the first backtick a backslash does not escape.
func (p *shellParser) extractGroup(from int, open, close byte) (string, int, bool) {
	src := p.src
	if open == '`' {
		i := from
		for i < len(src) {
			switch src[i] {
			case '\\':
				i++
			case '`':
				return src[from:i], i, true
			}
			i++
		}
		return "", 0, false
	}
	depth := 1
	i := from
	for i < len(src) {
		switch c := src[i]; c {
		case '\\':
			i++
		case '\'', '"':
			quote := c
			i++
			for i < len(src) && src[i] != quote {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(src) {
				return "", 0, false
			}
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return src[from:i], i, true
			}
		}
		i++
	}
	return "", 0, false
}

// nestedParse parses one nested program (a command substitution, a backtick group, a quoted `-c` script): its raw text and its canonical
// commands join the same candidate list, one level deeper.
func (p *shellParser) nestedParse(text string) error {
	if p.depth+1 > MaxParseDepth {
		return unparseable(reasonTooDeep)
	}
	if len(text) > MaxCommandBytes {
		return unparseable(reasonTooLong)
	}
	sub := &shellParser{src: text, depth: p.depth + 1, seen: p.seen, list: p.list}
	sub.add(strings.TrimSpace(text))
	err := sub.parseList(nil)
	p.list = sub.list
	if p.full() {
		return unparseable(reasonTooWide)
	}
	return err
}

// addCanonical joins the words of one simple command into the canonical strings the guard matches: the leading assignments and the `!`
// negation are dropped, common wrappers are unwrapped, and a `sh -c` script is parsed as the nested program it is. An unparseable nested
// script makes the whole command unparseable, because the guard cannot then claim to have seen what runs.
func (p *shellParser) addCanonical(words []string, assigns []bool) error {
	i := 0
	for i < len(words) && assigns[i] {
		i++
	}
	for i < len(words) && words[i] == "!" {
		i++
	}
	if i >= len(words) {
		p.add(strings.Join(words, " "))
		return nil
	}
	for {
		head := words[i]
		if dynamicCommandName(head) {
			break // what a substitution or a variable names is parsed, never unwrapped through
		}
		next, script, ok := unwrapWrapper(head, words, i, assigns)
		if !ok {
			break
		}
		if script != "" {
			if err := p.nestedParse(script); err != nil {
				return err
			}
		}
		if next >= len(words) {
			break // the wrapper itself is the command
		}
		i = next
	}
	// A shell interpreter with -c runs its script argument as a nested program; the outer form stays a candidate too.
	if i < len(words) {
		if script, ok := shellDashCScript(words, i); ok {
			if err := p.nestedParse(script); err != nil {
				return err
			}
		}
	}
	p.add(strings.Join(words[i:], " "))
	return nil
}

// dynamicCommandName reports whether a command word names its program only through a substitution or a variable: the guard parses what such
// a name holds but does not pretend to know what it names.
func dynamicCommandName(word string) bool {
	return strings.HasPrefix(word, "$") || strings.Contains(word, "`") || strings.Contains(word, "$(")
}

// shellDashCScript reports the script string of a `sh -c …`-shaped invocation at i, over the interpreters and flags the shell accepts. An
// option that takes an operand (`-o pipefail`, a cluster ending in `o` such as `-euo`) consumes the word after it; the script is the word
// after `-c`, quoted or not, assignment head or not — the nested parse drops leading assignments itself and stays fail-closed.
func shellDashCScript(words []string, i int) (string, bool) {
	head := words[i]
	if name := head[strings.LastIndexByte(head, '/')+1:]; name != "sh" && name != "bash" && name != "dash" &&
		name != "zsh" && name != "ksh" && name != "ash" {
		return "", false
	}
	scriptAt := -1
	for j := i + 1; j < len(words); {
		word := words[j]
		if word == "" || word == "--" || word == "-" || word[0] != '-' && word[0] != '+' {
			break
		}
		if strings.HasPrefix(word, "--") {
			if word == "--rcfile" || word == "--init-file" || word == "--preload" {
				j += 2 // a long option with its own operand
				continue
			}
			j++
			continue
		}
		// A short option or cluster. A cluster that ends in `o` or `O` takes its operand from the next word (`-euo pipefail`); a cluster
		// with `c` anywhere turns the next word into the script (`-lc`).
		last := word[len(word)-1]
		if last == 'o' || last == 'O' {
			j += 2
			continue
		}
		if strings.IndexByte(word[1:], 'c') >= 0 {
			scriptAt = j + 1
			break
		}
		j++
	}
	if scriptAt < 0 || scriptAt >= len(words) {
		return "", false
	}
	return words[scriptAt], true
}

// unwrapWrapper reports where the command wrapped by the command word at i begins — and the script string a `-c`-shaped wrapper runs, which
// the caller parses — and false when the word is no wrapper or the invocation through it runs nothing the guard should see past (a `sudo -l`
// lists, it runs no command).
func unwrapWrapper(head string, words []string, i int, assigns []bool) (int, string, bool) {
	switch head[strings.LastIndexByte(head, '/')+1:] {
	case "env":
		j := i + 1
		for j < len(words) && strings.HasPrefix(words[j], "-") && words[j] != "--" {
			switch words[j] {
			case "-u", "--unset", "-C", "--chdir", "-S", "--split-string":
				j++
			}
			j++
		}
		if j < len(words) && words[j] == "--" {
			j++
		}
		for j < len(words) && assigns[j] {
			j++
		}
		return j, "", true
	case "sudo":
		j := i + 1
		for j < len(words) {
			word := words[j]
			if word == "--" {
				j++
				break
			}
			if !strings.HasPrefix(word, "-") {
				break
			}
			if len(word) == 2 {
				switch word[1] {
				case 'l', 'v', 'V', 'h', 'e', 'k':
					return i, "", false // nothing runs through `sudo -l`, `sudo -v`, `sudo -e` and their like
				case 'u', 'g', 'p', 'C', 'D', 'R', 'T':
					j++
				}
			}
			j++
		}
		return j, "", true
	case "command":
		j := i + 1
		for j < len(words) && strings.HasPrefix(words[j], "-") && words[j] != "--" {
			if words[j] == "-v" || words[j] == "-V" {
				return i, "", false // `command -v` describes a name, it runs nothing
			}
			j++
		}
		if j < len(words) && words[j] == "--" {
			j++
		}
		return j, "", true
	case "exec":
		j := i + 1
		for j < len(words) {
			word := words[j]
			if !strings.HasPrefix(word, "-") || word == "--" {
				break
			}
			if word == "-a" {
				j++
			}
			j++
		}
		if j < len(words) && words[j] == "--" {
			j++
		}
		return j, "", true
	case "nohup", "builtin", "noglob":
		j := i + 1
		for j < len(words) && strings.HasPrefix(words[j], "-") && words[j] != "--" {
			j++
		}
		if j < len(words) && words[j] == "--" {
			j++
		}
		return j, "", true
	case "xargs":
		j := i + 1
		for j < len(words) {
			word := words[j]
			if word == "--" {
				j++
				break
			}
			if !strings.HasPrefix(word, "-") {
				break
			}
			switch word {
			case "-n", "-P", "-s", "-d", "-E", "-I", "-L", "-a", "-S", "--arg-file", "--delimiter":
				j++
			}
			j++
		}
		return j, "", true
	case "nice":
		j := i + 1
		if j < len(words) && words[j] == "-n" {
			j += 2
		} else if j < len(words) && strings.HasPrefix(words[j], "-") {
			j++
		}
		return j, "", true
	case "stdbuf":
		j := i + 1
		for j < len(words) && strings.HasPrefix(words[j], "-") && len(words[j]) == 2 {
			j++
		}
		return j, "", true
	case "ionice":
		j := i + 1
		for j < len(words) {
			word := words[j]
			if !strings.HasPrefix(word, "-") {
				break
			}
			if len(word) == 2 && (word[1] == 'c' || word[1] == 'n') {
				j++
			}
			j++
		}
		return j, "", true
	case "setsid":
		j := i + 1
		for j < len(words) && strings.HasPrefix(words[j], "-") && words[j] != "--" {
			j++
		}
		if j < len(words) && words[j] == "--" {
			j++
		}
		return j, "", true
	case "flock":
		j := i + 1
		var script string
		for j < len(words) {
			word := words[j]
			if word == "--" {
				j++
				break
			}
			if !strings.HasPrefix(word, "-") {
				j++ // the lock file, not the command
				continue
			}
			if word == "-c" {
				if j+1 < len(words) {
					script = words[j+1] // an assignment-head script is a program text; the nested parse drops its leading assignments
				}
				j += 2
				break
			}
			if word == "-w" || word == "-E" {
				j += 2
				continue
			}
			j++
		}
		return j, script, true
	}
	return i, "", false
}
