package cmd

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	remoteonlyRoutePRCreate      = "pr-create"
	remoteonlyRoutePRRevert      = "pr-revert"
	remoteonlyRouteAgentTask     = "agent-task"
	remoteonlyRouteAPIPulls      = "api-pulls"
	remoteonlyRouteGraphQLCreate = "graphql-create"
	remoteonlyRouteMCPCreate     = "mcp-create"
)

// A string handed to `bash -c` or `eval` is a script of its own. The design follows such strings three levels
// deep; a fourth is an error rather than a silent admit, so the guard records it.
const remoteonlyMaxRescans = 3

// Substitutions nest only as deep as the command is long. This cap keeps a pathological command from growing
// the stack without limit; no real command comes near it.
const remoteonlyMaxNesting = 256

// classifyRemoteonly names the pull-request creation route a tool call takes, or "" when it takes none. A Bash
// command it cannot lex to the end is an error, whatever it found before the defect.
func classifyRemoteonly(toolName, command string) (string, error) {
	switch {
	case toolName == "Bash":
		l := &remoteonlyLexer{src: command}
		if _, err := l.list(remoteonlyFrameScript); err != nil {
			return "", err
		}
		return l.route, nil
	case strings.HasPrefix(toolName, "mcp__") && strings.HasSuffix(toolName, "__create_pull_request"):
		return remoteonlyRouteMCPCreate, nil
	}
	return "", nil
}

// remoteonlyLexer reads a shell command just far enough to find every simple command at a command position and
// the words that make it up after quote removal.
type remoteonlyLexer struct {
	src      string
	pos      int
	rescans  int
	nesting  int
	heredocs []remoteonlyHeredoc
	route    string
	onGh     func(args []remoteonlyWord) // the reply-signature guard reads gh's words with their literalness
}

type remoteonlyHeredoc struct {
	delim     string
	stripTabs bool
	expands   bool
}

type remoteonlyWord struct {
	text    string
	literal bool // no unquoted expansion, substitution or glob: the shell sees exactly text
	plain   bool // no quoting and no expansion, so it can be a reserved word
	quoted  bool
	assign  bool // NAME=value
	fd      bool // the descriptor digits of a redirection such as 2>
}

type remoteonlyToken struct {
	op   string
	word remoteonlyWord
	eof  bool
}

func (t remoteonlyToken) isKeyword(text string) bool {
	return t.op == "" && !t.eof && t.word.plain && t.word.text == text
}

func (t remoteonlyToken) separates() bool {
	switch t.op {
	case ";", "&", "&&", "||", "|", "|&", "\n", ";;", ";&", ";;&", ")":
		return true
	}
	return false
}

func (t remoteonlyToken) redirects() bool {
	return strings.HasPrefix(t.op, "<") || strings.HasPrefix(t.op, ">") || strings.HasPrefix(t.op, "&>")
}

func (t remoteonlyToken) endsCaseArm() bool {
	return t.op == ";;" || t.op == ";&" || t.op == ";;&" || t.isKeyword("esac")
}

type remoteonlyFrame int

const (
	remoteonlyFrameScript  remoteonlyFrame = iota // runs to the end of the input
	remoteonlyFrameParen                          // a subshell or substitution, closed by ')'
	remoteonlyFrameCaseArm                        // a case arm, closed by ';;', ';&', ';;&' or esac
)

// Longest first, so a prefix never shadows the operator it starts.
var remoteonlyOperators = []string{
	";;&", ";;", ";&", ";", "&&", "&>>", "&>", "&", "||", "|&", "|", "((", "(", ")",
	"<<<", "<<-", "<<", "<>", "<&", "<", ">>", ">&", ">|", ">",
}

var remoteonlyKeywords = remoteonlySet("if", "then", "elif", "else", "fi", "do", "done", "while", "until", "!",
	"time", "{", "}", "case", "esac", "for", "select", "[[", "function")

func (l *remoteonlyLexer) found(route string) {
	if l.route == "" {
		l.route = route
	}
}

// list reads commands until the frame closes and classifies each one.
func (l *remoteonlyLexer) list(frame remoteonlyFrame) (remoteonlyToken, error) {
	for {
		argv, end, err := l.command(frame)
		if err != nil {
			return end, err
		}
		if err := l.classify(argv); err != nil {
			return end, err
		}
		switch {
		case end.eof && frame == remoteonlyFrameParen:
			return end, l.unterminated("subshell or substitution")
		case end.eof:
			return end, nil
		case end.op == ")" && frame == remoteonlyFrameParen:
			return end, nil
		case frame == remoteonlyFrameCaseArm && end.endsCaseArm():
			return end, nil
		}
	}
}

func (l *remoteonlyLexer) nested(frame remoteonlyFrame) (remoteonlyToken, error) {
	if l.nesting >= remoteonlyMaxNesting {
		return remoteonlyToken{}, fmt.Errorf("remoteonly classify: nested deeper than %d", remoteonlyMaxNesting)
	}
	l.nesting++
	defer func() { l.nesting-- }()
	return l.list(frame)
}

// command reads one command up to the operator that ends it and returns its words, less redirections, leading
// assignments and reserved words. A compound command's own words are not a command and are not returned.
func (l *remoteonlyLexer) command(frame remoteonlyFrame) ([]remoteonlyWord, remoteonlyToken, error) {
	var argv []remoteonlyWord
	head, inert := true, false
	for {
		tok, err := l.next()
		if err != nil {
			return nil, tok, err
		}
		switch {
		case tok.eof || tok.separates():
			return argv, tok, nil
		case tok.redirects():
			err = l.redirection(tok.op)
		case tok.op == "((":
			err = l.arithmetic()
			head, inert = false, true
		case tok.op == "(" && !head && l.functionParens():
			// name() defines a function: the name was not a command, the body that follows is.
			argv, head = nil, true
		case tok.op == "(":
			_, err = l.nested(remoteonlyFrameParen)
			head, inert = false, true
		case head && tok.word.plain && remoteonlyKeywords[tok.word.text]:
			if tok.word.text == "esac" && frame == remoteonlyFrameCaseArm {
				return argv, tok, nil
			}
			var commandFollows bool
			commandFollows, err = l.keyword(tok.word.text)
			head, inert = commandFollows, inert || !commandFollows
		case inert || tok.word.fd || head && tok.word.assign:
		default:
			argv = append(argv, tok.word)
			head = false
		}
		if err != nil {
			return nil, tok, err
		}
	}
}

// keyword handles a reserved word at a command position and reports whether a command can still follow it.
func (l *remoteonlyLexer) keyword(word string) (bool, error) {
	switch word {
	case "case":
		return false, l.caseCommand()
	case "[[":
		return false, l.testCommand()
	case "for", "select":
		return false, nil
	case "function":
		_, _, err := l.nextWord()
		return true, err
	case "time":
		l.skipBlanks()
		if rest := l.src[l.pos:]; rest == "-p" || strings.HasPrefix(rest, "-p ") || strings.HasPrefix(rest, "-p\t") {
			l.pos += 2
		}
	}
	return true, nil
}

// caseCommand reads `case WORD in PATTERN) LIST ;; … esac`. Patterns are text; each arm's list is commands.
func (l *remoteonlyLexer) caseCommand() error {
	if _, _, err := l.nextWord(); err != nil {
		return err
	}
	for {
		tok, err := l.next()
		switch {
		case err != nil:
			return err
		case tok.eof || tok.isKeyword("esac"):
			return nil
		case tok.op == ")":
			end, err := l.nested(remoteonlyFrameCaseArm)
			if err != nil || end.eof || end.isKeyword("esac") {
				return err
			}
		}
	}
}

// testCommand reads `[[ … ]]`, where < > ( ) && || belong to the test, not to the shell. Substitutions in it
// still run.
func (l *remoteonlyLexer) testCommand() error {
	for {
		l.skipBlanks()
		if l.pos >= len(l.src) {
			return nil
		}
		if l.src[l.pos] == '\n' {
			l.pos++
			if err := l.heredocBodies(); err != nil {
				return err
			}
			continue
		}
		if l.closesTest() {
			return nil
		}
		if _, err := l.word(true); err != nil {
			return err
		}
	}
}

// closesTest consumes a `]]` that ends the test. Its own word ends where shell syntax resumes, so `]];` closes.
func (l *remoteonlyLexer) closesTest() bool {
	if !strings.HasPrefix(l.src[l.pos:], "]]") {
		return false
	}
	after := l.pos + 2
	if after < len(l.src) && strings.IndexByte(" \t\n;&|)<>", l.src[after]) < 0 {
		return false
	}
	l.pos = after
	return true
}

func (l *remoteonlyLexer) functionParens() bool {
	l.skipBlanks()
	if l.pos < len(l.src) && l.src[l.pos] == ')' {
		l.pos++
		return true
	}
	return false
}

func (l *remoteonlyLexer) redirection(op string) error {
	target, ok, err := l.nextWord()
	if err != nil || !ok {
		return err
	}
	if op == "<<" || op == "<<-" {
		l.heredocs = append(l.heredocs, remoteonlyHeredoc{delim: target.text, stripTabs: op == "<<-", expands: !target.quoted})
	}
	return nil
}

// next returns the next word or operator. A newline also consumes the bodies of the heredocs its line opened.
func (l *remoteonlyLexer) next() (remoteonlyToken, error) {
	l.skipBlanks()
	if l.pos >= len(l.src) {
		if len(l.heredocs) > 0 {
			return remoteonlyToken{eof: true}, l.unterminated("heredoc " + strconv.Quote(l.heredocs[0].delim))
		}
		return remoteonlyToken{eof: true}, nil
	}
	if l.src[l.pos] == '\n' {
		l.pos++
		return remoteonlyToken{op: "\n"}, l.heredocBodies()
	}
	if op := l.operator(); op != "" {
		l.pos += len(op)
		return remoteonlyToken{op: op}, nil
	}
	w, err := l.word(false)
	return remoteonlyToken{word: w}, err
}

// nextWord reads the word that follows, if one does, and leaves an operator or newline in place.
func (l *remoteonlyLexer) nextWord() (remoteonlyWord, bool, error) {
	l.skipBlanks()
	if l.pos >= len(l.src) || l.src[l.pos] == '\n' || l.operator() != "" {
		return remoteonlyWord{}, false, nil
	}
	w, err := l.word(false)
	return w, true, err
}

// skipBlanks skips blanks, backslash-newline joins and a comment, which can only start at a word's start.
func (l *remoteonlyLexer) skipBlanks() {
	for l.pos < len(l.src) {
		switch {
		case l.src[l.pos] == ' ' || l.src[l.pos] == '\t':
			l.pos++
		case strings.HasPrefix(l.src[l.pos:], "\\\n"):
			l.pos += 2
		case l.src[l.pos] == '#':
			if end := strings.IndexByte(l.src[l.pos:], '\n'); end >= 0 {
				l.pos += end
			} else {
				l.pos = len(l.src)
			}
		default:
			return
		}
	}
}

func (l *remoteonlyLexer) operator() string {
	if l.angleStartsWord() {
		return ""
	}
	rest := l.src[l.pos:]
	for _, op := range remoteonlyOperators {
		if strings.HasPrefix(rest, op) {
			return op
		}
	}
	return ""
}

// angleStartsWord reports a process substitution or an agent-filled <placeholder>, which is text the agent
// replaces before running the command, not a redirection.
func (l *remoteonlyLexer) angleStartsWord() bool {
	rest := l.src[l.pos:]
	return strings.HasPrefix(rest, "<(") || strings.HasPrefix(rest, ">(") || remoteonlyPlaceholderLen(rest) > 0
}

func remoteonlyPlaceholderLen(s string) int {
	if !strings.HasPrefix(s, "<") {
		return 0
	}
	end := strings.IndexAny(s[1:], " \t\n<>")
	if end <= 0 || s[1+end] != '>' {
		return 0
	}
	return end + 2
}

func (l *remoteonlyLexer) endsWord(test bool) bool {
	switch l.src[l.pos] {
	case ' ', '\t', '\n':
		return true
	case ';', '&', '|', '(', ')':
		return !test
	case '<', '>':
		return !test && !l.angleStartsWord()
	}
	return false
}

// word reads one word and removes its quotes. Inside [[ … ]] (test) only blanks end a word.
func (l *remoteonlyLexer) word(test bool) (remoteonlyWord, error) {
	b := newRemoteonlyWordBuilder()
	for l.pos < len(l.src) && !l.endsWord(test) {
		if err := l.wordPart(b); err != nil {
			return remoteonlyWord{}, err
		}
	}
	beforeRedirection := l.pos < len(l.src) && (l.src[l.pos] == '<' || l.src[l.pos] == '>')
	return b.finish(beforeRedirection), nil
}

func (l *remoteonlyLexer) wordPart(b *remoteonlyWordBuilder) error {
	rest := l.src[l.pos:]
	switch {
	case strings.HasPrefix(rest, "\\\n"):
		l.pos += 2
	case rest[0] == '\\' && len(rest) > 1:
		b.quoted(rest[1:2])
		l.pos += 2
	case rest[0] == '\'':
		l.pos++
		s, err := l.singleQuoted()
		if err != nil {
			return err
		}
		b.quoted(s)
	case rest[0] == '"':
		return l.doubleQuoted(b)
	case rest[0] == '$':
		return l.dollar(b, false)
	case rest[0] == '`':
		return l.backquoted(b, false)
	case strings.HasPrefix(rest, "<(") || strings.HasPrefix(rest, ">("):
		l.pos += 2
		if _, err := l.nested(remoteonlyFrameParen); err != nil {
			return err
		}
		b.expansion(rest[:len(rest)-len(l.src[l.pos:])])
	default:
		n := max(remoteonlyPlaceholderLen(rest), 1)
		for i := range n {
			b.plain(rest[i])
		}
		l.pos += n
	}
	return nil
}

func (l *remoteonlyLexer) singleQuoted() (string, error) {
	end := strings.IndexByte(l.src[l.pos:], '\'')
	if end < 0 {
		return "", l.unterminated("single quote")
	}
	s := l.src[l.pos : l.pos+end]
	l.pos += end + 1
	return s, nil
}

// ansiQuoted reads a $'…' string, decoding the escapes a command word could plausibly use.
func (l *remoteonlyLexer) ansiQuoted() (string, error) {
	var s strings.Builder
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch {
		case c == '\'':
			l.pos++
			return s.String(), nil
		case c == '\\' && l.pos+1 < len(l.src):
			s.WriteString(remoteonlyANSIEscape(l.src[l.pos+1]))
			l.pos += 2
		default:
			s.WriteByte(c)
			l.pos++
		}
	}
	return "", l.unterminated("$' quote")
}

func remoteonlyANSIEscape(c byte) string {
	switch c {
	case 'n':
		return "\n"
	case 't':
		return "\t"
	case 'r':
		return "\r"
	case '\\', '\'', '"', '?':
		return string(c)
	}
	return "\\" + string(c)
}

func (l *remoteonlyLexer) doubleQuoted(b *remoteonlyWordBuilder) error {
	l.pos++
	b.quoted("")
	return l.expansions(b, '"')
}

// expansions reads the inside of double quotes (closer '"') or an unquoted heredoc body (closer 0): text in
// which only $ and backquotes are active.
func (l *remoteonlyLexer) expansions(b *remoteonlyWordBuilder, closer byte) error {
	escapable := "$`\\\n"
	if closer != 0 {
		escapable += string(closer)
	}
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch {
		case closer != 0 && c == closer:
			l.pos++
			return nil
		case c == '\\' && l.pos+1 < len(l.src) && strings.IndexByte(escapable, l.src[l.pos+1]) >= 0:
			if l.src[l.pos+1] != '\n' {
				b.quoted(l.src[l.pos+1 : l.pos+2])
			}
			l.pos += 2
		case c == '$':
			if err := l.dollar(b, true); err != nil {
				return err
			}
		case c == '`':
			if err := l.backquoted(b, closer == '"'); err != nil {
				return err
			}
		default:
			b.quoted(l.src[l.pos : l.pos+1])
			l.pos++
		}
	}
	if closer != 0 {
		return l.unterminated("double quote")
	}
	return nil
}

// dollar reads whatever a $ introduces. Inside double quotes (quotedContext) $'…' and $"…" are not quotes.
func (l *remoteonlyLexer) dollar(b *remoteonlyWordBuilder, quotedContext bool) error {
	start := l.pos
	rest := l.src[l.pos:]
	var err error
	switch {
	case strings.HasPrefix(rest, "$(("):
		l.pos += 3
		err = l.arithmetic()
	case strings.HasPrefix(rest, "$("):
		l.pos += 2
		_, err = l.nested(remoteonlyFrameParen)
	case strings.HasPrefix(rest, "${"):
		l.pos += 2
		err = l.braced(quotedContext)
	case strings.HasPrefix(rest, "$'") && !quotedContext:
		l.pos += 2
		s, err := l.ansiQuoted()
		b.quoted(s)
		return err
	case strings.HasPrefix(rest, `$"`) && !quotedContext:
		l.pos++
		return l.doubleQuoted(b)
	case len(rest) > 1 && remoteonlyNameStart(rest[1]):
		l.pos++
		for l.pos < len(l.src) && remoteonlyNameChar(l.src[l.pos]) {
			l.pos++
		}
	case len(rest) > 1 && strings.IndexByte("0123456789@*#?$!-", rest[1]) >= 0:
		l.pos += 2
	default:
		l.pos++
		if quotedContext {
			b.quoted("$")
		} else {
			b.plain('$')
		}
		return nil
	}
	b.expansion(l.src[start:l.pos])
	return err
}

// braced skips a ${…} parameter expansion; only substitutions inside it can run commands.
func (l *remoteonlyLexer) braced(quotedContext bool) error {
	scratch := newRemoteonlyWordBuilder()
	for l.pos < len(l.src) {
		var err error
		switch c := l.src[l.pos]; {
		case c == '}':
			l.pos++
			return nil
		case c == '\\':
			l.pos = min(l.pos+2, len(l.src))
		case c == '\'' && !quotedContext:
			l.pos++
			_, err = l.singleQuoted()
		case c == '"':
			err = l.doubleQuoted(scratch)
		case c == '$':
			err = l.dollar(scratch, quotedContext)
		case c == '`':
			err = l.backquoted(scratch, quotedContext)
		default:
			l.pos++
		}
		if err != nil {
			return err
		}
	}
	return l.unterminated("${")
}

// arithmetic skips an arithmetic expression up to its closing "))"; only substitutions inside it can run
// commands.
func (l *remoteonlyLexer) arithmetic() error {
	scratch := newRemoteonlyWordBuilder()
	depth := 0
	for l.pos < len(l.src) {
		var err error
		switch c := l.src[l.pos]; {
		case c == '(':
			depth++
			l.pos++
		case c == ')' && depth > 0:
			depth--
			l.pos++
		case strings.HasPrefix(l.src[l.pos:], "))"):
			l.pos += 2
			return nil
		case c == '\\':
			l.pos = min(l.pos+2, len(l.src))
		case c == '$':
			err = l.dollar(scratch, true)
		case c == '`':
			err = l.backquoted(scratch, true)
		default:
			l.pos++
		}
		if err != nil {
			return err
		}
	}
	return l.unterminated("arithmetic")
}

// backquoted reads a `…` substitution. Its text, with the backslashes that protect `, $ and \ removed, is a
// script of its own.
func (l *remoteonlyLexer) backquoted(b *remoteonlyWordBuilder, inDoubleQuotes bool) error {
	start := l.pos
	l.pos++
	var inner strings.Builder
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch {
		case c == '`':
			l.pos++
			b.expansion(l.src[start:l.pos])
			return l.substitution(inner.String())
		case c == '\\' && l.pos+1 < len(l.src) &&
			(strings.IndexByte("$`\\", l.src[l.pos+1]) >= 0 || inDoubleQuotes && l.src[l.pos+1] == '"'):
			inner.WriteByte(l.src[l.pos+1])
			l.pos += 2
		default:
			inner.WriteByte(c)
			l.pos++
		}
	}
	return l.unterminated("backquote")
}

func (l *remoteonlyLexer) heredocBodies() error {
	pending := l.heredocs
	l.heredocs = nil
	for _, h := range pending {
		body, ok := l.heredocBody(h)
		if !ok {
			return l.unterminated("heredoc " + strconv.Quote(h.delim))
		}
		if !h.expands {
			continue
		}
		c, err := l.child(body, l.rescans)
		if err != nil {
			return err
		}
		if err := c.expansions(newRemoteonlyWordBuilder(), 0); err != nil {
			return err
		}
		l.found(c.route)
	}
	return nil
}

func (l *remoteonlyLexer) heredocBody(h remoteonlyHeredoc) (string, bool) {
	start := l.pos
	for l.pos < len(l.src) {
		lineEnd := len(l.src)
		if i := strings.IndexByte(l.src[l.pos:], '\n'); i >= 0 {
			lineEnd = l.pos + i
		}
		line := l.src[l.pos:lineEnd]
		if h.stripTabs {
			line = strings.TrimLeft(line, "\t")
		}
		body := l.src[start:l.pos]
		l.pos = min(lineEnd+1, len(l.src))
		if line == h.delim {
			return body, true
		}
	}
	return "", false
}

// substitution lexes the text of a backquote substitution at the same rescan depth.
func (l *remoteonlyLexer) substitution(src string) error {
	c, err := l.child(src, l.rescans)
	if err != nil {
		return err
	}
	if _, err := c.list(remoteonlyFrameScript); err != nil {
		return err
	}
	l.found(c.route)
	return nil
}

// rescan lexes a string the shell will run as a script (`bash -c`, `eval`). A string built from an expansion
// cannot be read from the command, so it is undecidable and admitted.
func (l *remoteonlyLexer) rescan(words []remoteonlyWord) error {
	if len(words) == 0 {
		return nil
	}
	texts := make([]string, len(words))
	for i, w := range words {
		if !w.literal {
			return nil
		}
		texts[i] = w.text
	}
	if l.rescans >= remoteonlyMaxRescans {
		return fmt.Errorf("remoteonly classify: command strings nested deeper than %d", remoteonlyMaxRescans)
	}
	c, err := l.child(strings.Join(texts, " "), l.rescans+1)
	if err != nil {
		return err
	}
	if _, err := c.list(remoteonlyFrameScript); err != nil {
		return err
	}
	l.found(c.route)
	return nil
}

func (l *remoteonlyLexer) child(src string, rescans int) (*remoteonlyLexer, error) {
	if l.nesting >= remoteonlyMaxNesting {
		return nil, fmt.Errorf("remoteonly classify: nested deeper than %d", remoteonlyMaxNesting)
	}
	return &remoteonlyLexer{src: src, rescans: rescans, nesting: l.nesting + 1, onGh: l.onGh}, nil
}

func (l *remoteonlyLexer) unterminated(what string) error {
	return fmt.Errorf("remoteonly classify: unterminated %s", what)
}

// classify reads a simple command's words: it skips the prefixes that run another command, follows command
// strings, and reads gh's words for a creation route. A command word that is not a literal is undecidable and
// skips only its own command.
func (l *remoteonlyLexer) classify(argv []remoteonlyWord) error {
	for len(argv) > 0 {
		if !argv[0].literal {
			return nil
		}
		name := argv[0].text[strings.LastIndexByte(argv[0].text, '/')+1:]
		args := argv[1:]
		switch name {
		case "gh":
			if l.onGh != nil {
				l.onGh(args)
			}
			l.found(remoteonlyGhRoute(remoteonlyTexts(args)))
			return nil
		case "bash", "sh", "zsh", "dash":
			return l.rescan(remoteonlyShellString(args))
		case "eval":
			if len(args) > 0 && args[0].text == "--" {
				args = args[1:]
			}
			return l.rescan(args)
		}
		prefix, ok := remoteonlyPrefixes[name]
		if !ok {
			return nil
		}
		if argv, ok = prefix.skip(args); !ok {
			return nil
		}
	}
	return nil
}

// remoteonlyShellString returns the command string of `sh -c STRING`. Without -c the shell reads a file or
// stdin, neither of which the command holds.
func remoteonlyShellString(args []remoteonlyWord) []remoteonlyWord {
	inline := false
	for len(args) > 0 {
		opt := args[0].text
		if opt == "--" || opt == "-" {
			args = args[1:]
			break
		}
		if len(opt) < 2 || opt[0] != '-' && opt[0] != '+' {
			break
		}
		args = args[1:]
		if strings.HasPrefix(opt, "--") {
			if opt == "--rcfile" || opt == "--init-file" {
				args = remoteonlyDrop(args, 1)
			}
			continue
		}
		for _, f := range opt[1:] {
			switch f {
			case 'c':
				inline = true
			case 'o', 'O':
				args = remoteonlyDrop(args, 1)
			}
		}
	}
	if !inline || len(args) == 0 {
		return nil
	}
	return args[:1]
}

// remoteonlyPrefix describes a command that runs the command after its own options.
type remoteonlyPrefix struct {
	valued   map[string]bool // options that take the next word as their value
	opaque   map[string]bool // options after which the command cannot be read from the words
	operands int             // words between the options and the command, such as timeout's duration
}

var remoteonlyPrefixes = map[string]remoteonlyPrefix{
	"env":  {valued: remoteonlySet("-u", "--unset", "-C", "--chdir"), opaque: remoteonlySet("-S", "--split-string")},
	"nice": {valued: remoteonlySet("-n", "--adjustment")},
	"sudo": {valued: remoteonlySet("-u", "--user", "-g", "--group", "-C", "--close-from", "-D", "--chdir",
		"-p", "--prompt", "-r", "--role", "-t", "--type", "-T", "--command-timeout", "-U", "--other-user")},
	"timeout": {valued: remoteonlySet("-s", "--signal", "-k", "--kill-after"), operands: 1},
	"command": {opaque: remoteonlySet("-v", "-V")},
	"exec":    {valued: remoteonlySet("-a")},
	"nohup":   {},
}

// skip drops the prefix's options, operands and any NAME=value words, leaving the command it runs. An option the
// prefix does not know is taken to have no value.
func (p remoteonlyPrefix) skip(args []remoteonlyWord) ([]remoteonlyWord, bool) {
	for len(args) > 0 {
		opt := args[0].text
		if opt == "--" {
			args = args[1:]
			break
		}
		if len(opt) < 2 || opt[0] != '-' {
			break
		}
		args = args[1:]
		if strings.HasPrefix(opt, "--") {
			name, _, glued := strings.Cut(opt, "=")
			if p.opaque[name] {
				return nil, false
			}
			if p.valued[name] && !glued {
				args = remoteonlyDrop(args, 1)
			}
			continue
		}
		for i := 1; i < len(opt); i++ {
			name := "-" + opt[i:i+1]
			if p.opaque[name] {
				return nil, false
			}
			if p.valued[name] {
				if i == len(opt)-1 {
					args = remoteonlyDrop(args, 1)
				}
				break
			}
		}
	}
	args = remoteonlyDrop(args, p.operands)
	for len(args) > 0 && args[0].assign {
		args = args[1:]
	}
	return args, true
}

// remoteonlyGhRoute reads gh's words for a creation route.
func remoteonlyGhRoute(args []string) string {
	group, args := remoteonlyGhPositional(args)
	switch group {
	case "pr":
		verb, flags := remoteonlyGhPositional(args)
		help, dryRun := remoteonlyGhCreateFlags(flags)
		switch {
		case (verb == "create" || verb == "new") && !help && !dryRun:
			return remoteonlyRoutePRCreate
		case verb == "revert" && !help:
			return remoteonlyRoutePRRevert
		}
	case "agent-task", "agent-tasks", "agent", "agents":
		verb, flags := remoteonlyGhPositional(args)
		if help, _ := remoteonlyGhCreateFlags(flags); verb == "create" && !help {
			return remoteonlyRouteAgentTask
		}
	case "api":
		return remoteonlyGhAPIRoute(args)
	}
	return ""
}

// remoteonlyGhPositional returns gh's next positional word and the words after it, skipping the -R/--repo
// global flag and its value.
func remoteonlyGhPositional(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			if i+1 < len(args) {
				return args[i+1], args[i+2:]
			}
			return "", nil
		case a == "-R" || a == "--repo":
			i++
		case len(a) > 1 && a[0] == '-':
		default:
			return a, args[i+1:]
		}
	}
	return "", nil
}

// The flags of `gh pr create` (gh 2.108.0) that take no value. Any other flag after a create verb is read as
// taking one, so an unknown flag can hide a --dry-run but never fake one.
var remoteonlyGhCreateBoolFlags = remoteonlySet("-d", "--draft", "--dry-run", "-e", "--editor", "-f", "--fill",
	"--fill-first", "--fill-verbose", "--no-maintainer-edit", "-w", "--web", "-h", "--help")

// remoteonlyGhCreateFlags reports whether a create verb's flags make gh print help or only do a dry run.
func remoteonlyGhCreateFlags(args []string) (help, dryRun bool) {
	flags, _ := remoteonlyPflags(args, func(name string) bool { return !remoteonlyGhCreateBoolFlags[name] })
	for _, f := range flags {
		switch f.name {
		case "-h", "--help":
			help = f.on()
		case "--dry-run":
			dryRun = f.on()
		}
	}
	return help, dryRun
}

var remoteonlyGhAPIValueFlags = remoteonlySet("-X", "--method", "-f", "--raw-field", "-F", "--field", "-H",
	"--header", "--input", "-q", "--jq", "-t", "--template", "--cache", "-p", "--preview", "--hostname")

func remoteonlyGhAPIRoute(args []string) string {
	flags, positionals := remoteonlyPflags(args, func(name string) bool { return remoteonlyGhAPIValueFlags[name] })
	if len(positionals) == 0 {
		return ""
	}
	endpoint, _, _ := strings.Cut(strings.TrimPrefix(positionals[0], "/"), "?")
	method, sendsBody := "", false
	var fieldValues []string
	for _, f := range flags {
		switch f.name {
		case "-X", "--method":
			method = f.value
		case "-f", "--raw-field", "-F", "--field":
			sendsBody = true
			if _, v, ok := strings.Cut(f.value, "="); ok {
				fieldValues = append(fieldValues, v)
			}
		case "--input":
			sendsBody = true
		}
	}
	if endpoint == "graphql" {
		for _, v := range fieldValues {
			if !strings.HasPrefix(v, "@") && (strings.Contains(v, "createPullRequest") || strings.Contains(v, "revertPullRequest")) {
				return remoteonlyRouteGraphQLCreate
			}
		}
		return ""
	}
	posts := strings.EqualFold(method, "POST") || method == "" && sendsBody
	if posts && remoteonlyPullsCollection(endpoint) {
		return remoteonlyRouteAPIPulls
	}
	return ""
}

// remoteonlyPullsCollection also matches the absolute URL gh api accepts for any host, GitHub
// Enterprise's api/v3/ prefix included, so naming the server does not route around the refusal.
func remoteonlyPullsCollection(endpoint string) bool {
	parts := remoteonlyAPIPath(endpoint)
	return len(parts) == 4 && parts[0] == "repos" && parts[1] != "" && parts[2] != "" && parts[3] == "pulls"
}

// remoteonlyAPIPath is the REST path of a gh api endpoint, split into segments, with any absolute URL's host and
// GitHub Enterprise's api/v3/ prefix removed.
func remoteonlyAPIPath(endpoint string) []string {
	for _, scheme := range []string{"https://", "http://"} {
		if rest, ok := strings.CutPrefix(endpoint, scheme); ok {
			_, path, _ := strings.Cut(rest, "/")
			endpoint = strings.TrimPrefix(path, "api/v3/")
			break
		}
	}
	return strings.Split(strings.TrimSuffix(endpoint, "/"), "/")
}

// remoteonlyFlag is one flag occurrence as pflag reads it; word is the index of the argument its value came from.
type remoteonlyFlag struct {
	name     string
	value    string
	explicit bool
	word     int
}

// on reads a boolean flag: bare is true, and a value pflag cannot parse is not true.
func (f remoteonlyFlag) on() bool {
	if !f.explicit {
		return true
	}
	v, err := strconv.ParseBool(f.value)
	return err == nil && v
}

// remoteonlyPflags splits gh's words the way pflag does: --name=value, --name value, glued short values
// (-XPOST), short clusters, and -- ending the flags.
func remoteonlyPflags(args []string, takesValue func(string) bool) ([]remoteonlyFlag, []string) {
	var flags []remoteonlyFlag
	var positionals []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return flags, append(positionals, args[i+1:]...)
		case strings.HasPrefix(a, "--"):
			name, value, explicit := strings.Cut(a, "=")
			if !explicit && takesValue(name) && i+1 < len(args) {
				i++
				value, explicit = args[i], true
			}
			flags = append(flags, remoteonlyFlag{name, value, explicit, i})
		case len(a) > 1 && a[0] == '-':
			for j := 1; j < len(a); j++ {
				name, rest := "-"+a[j:j+1], a[j+1:]
				if !takesValue(name) && !strings.HasPrefix(rest, "=") {
					flags = append(flags, remoteonlyFlag{name: name, word: i})
					continue
				}
				if rest == "" && i+1 < len(args) {
					i++
					rest = args[i]
				} else if strings.HasPrefix(rest, "=") {
					rest = rest[1:]
				}
				flags = append(flags, remoteonlyFlag{name, rest, true, i})
				break
			}
		default:
			positionals = append(positionals, a)
		}
	}
	return flags, positionals
}

// remoteonlyWordBuilder accumulates a word's text after quote removal and what the quoting says about it.
type remoteonlyWordBuilder struct {
	text strings.Builder
	word remoteonlyWord
	bare bool // every byte so far was an ordinary unquoted character, so '=' can make an assignment
}

func newRemoteonlyWordBuilder() *remoteonlyWordBuilder {
	return &remoteonlyWordBuilder{word: remoteonlyWord{literal: true, plain: true}, bare: true}
}

func (b *remoteonlyWordBuilder) plain(c byte) {
	if c == '=' && b.bare && !b.word.assign && remoteonlyIsName(strings.TrimSuffix(b.text.String(), "+")) {
		b.word.assign = true
	}
	if c == '*' || c == '?' || c == '[' {
		b.word.literal = false
	}
	b.text.WriteByte(c)
}

func (b *remoteonlyWordBuilder) quoted(s string) {
	b.word.quoted, b.word.plain, b.bare = true, false, false
	b.text.WriteString(s)
}

// expansion keeps an expansion's source as the word's text: its value is unknown, and the source can never
// equal a word such as gh, pr or create.
func (b *remoteonlyWordBuilder) expansion(raw string) {
	b.word.literal, b.word.plain, b.bare = false, false, false
	b.text.WriteString(raw)
}

func (b *remoteonlyWordBuilder) finish(beforeRedirection bool) remoteonlyWord {
	w := b.word
	w.text = b.text.String()
	w.fd = beforeRedirection && b.bare && w.text != "" && strings.Trim(w.text, "0123456789") == ""
	return w
}

func remoteonlyIsName(s string) bool {
	if s == "" || !remoteonlyNameStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !remoteonlyNameChar(s[i]) {
			return false
		}
	}
	return true
}

func remoteonlyNameStart(c byte) bool {
	return c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func remoteonlyNameChar(c byte) bool {
	return remoteonlyNameStart(c) || '0' <= c && c <= '9'
}

func remoteonlyTexts(words []remoteonlyWord) []string {
	texts := make([]string, len(words))
	for i, w := range words {
		texts[i] = w.text
	}
	return texts
}

func remoteonlyDrop[T any](s []T, n int) []T {
	return s[min(n, len(s)):]
}

func remoteonlySet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// remoteonlyFencedBlocks returns the body of every fenced code block in a step description, whatever its info
// string, dedented by its opening fence's indentation. The text is read the way an agent executes it, not the
// way CommonMark renders it, so an unclosed fence runs to the end.
func remoteonlyFencedBlocks(desc string) []string {
	lines := strings.Split(desc, "\n")
	var blocks []string
	for i := 0; i < len(lines); i++ {
		indent, fence, ok := remoteonlyFenceOpening(lines[i])
		if !ok {
			continue
		}
		var body []string
		for i++; i < len(lines) && !remoteonlyFenceCloses(lines[i], fence); i++ {
			body = append(body, remoteonlyDedent(lines[i], indent))
		}
		blocks = append(blocks, strings.Join(body, "\n"))
	}
	return blocks
}

func remoteonlyFenceOpening(line string) (indent int, fence string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	if trimmed == "" || trimmed[0] != '`' && trimmed[0] != '~' {
		return 0, "", false
	}
	n := len(trimmed) - len(strings.TrimLeft(trimmed, trimmed[:1]))
	// A backquote in a backtick fence's info string means the line is inline code, not a fence.
	if n < 3 || trimmed[0] == '`' && strings.Contains(trimmed[n:], "`") {
		return 0, "", false
	}
	return len(line) - len(trimmed), trimmed[:n], true
}

func remoteonlyFenceCloses(line, fence string) bool {
	trimmed := strings.TrimLeft(line, " ")
	after := strings.TrimLeft(trimmed, fence[:1])
	return len(trimmed)-len(after) >= len(fence) && strings.TrimSpace(after) == ""
}

func remoteonlyDedent(line string, indent int) string {
	spaces := len(line) - len(strings.TrimLeft(line, " "))
	return line[min(indent, spaces):]
}
