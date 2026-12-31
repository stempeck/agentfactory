package cmd

import (
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var shellFenceLanguages = map[string]bool{"": true, "bash": true, "sh": true, "shell": true, "zsh": true}
var inlineBacktickRegex = regexp.MustCompile("`([^`]+)`")
var hasLetterRegex = regexp.MustCompile("[a-zA-Z]")
var shellFunctionRegex = regexp.MustCompile(`(?m)^[ \t]*(?:function[ \t]+)?([A-Za-z_][A-Za-z0-9_-]*)[ \t]*\(\)`)
var listMarkerRegex = regexp.MustCompile(`^(?:(?:[-*+]|[0-9]+[.)])[ \t]+(?:\[[ xX]\][ \t]+)?)+`)

var shellBuiltins = map[string]bool{
	// Original 20
	"echo": true, "export": true, "if": true, "then": true,
	"else": true, "fi": true, "for": true, "do": true,
	"done": true, "true": true, "false": true, "test": true,
	"[": true, "]": true, "set": true, "unset": true,
	"local": true, "return": true, "shift": true, "read": true,
	// bash builtins (compgen -b)
	"alias": true, "bg": true, "bind": true, "break": true,
	"builtin": true, "caller": true, "cd": true, "command": true,
	"compgen": true, "complete": true, "compopt": true, "continue": true,
	"declare": true, "dirs": true, "disown": true, "enable": true,
	"eval": true, "exec": true, "exit": true, "fc": true,
	"fg": true, "getopts": true, "hash": true, "help": true,
	"history": true, "jobs": true, "kill": true, "let": true,
	"logout": true, "mapfile": true, "popd": true, "printf": true,
	"pushd": true, "pwd": true, "readarray": true, "readonly": true,
	"source": true, "suspend": true, "times": true, "trap": true,
	"type": true, "typeset": true, "ulimit": true, "umask": true,
	"unalias": true, "wait": true,
	// bash keywords (compgen -k)
	"!": true, "[[": true, "]]": true, "case": true, "coproc": true,
	"esac": true, "function": true, "in": true, "select": true,
	"until": true, "while": true, "{": true, "}": true,
	"elif": true, "time": true,
	// special builtins
	".": true, ":": true, "shopt": true,
}

func extractCommands(description string) []string {
	commands := make(map[string]bool)

	shellBlocks, prose := splitFencedBlocks(description)

	// Phase 1: Fenced code blocks
	defined := make(map[string]bool)
	for _, block := range shellBlocks {
		extractShellBlock(block, commands, defined)
	}
	// A function the step defines, such as input() { ... }, is called like a command but is not on PATH.
	for name := range defined {
		delete(commands, name)
	}

	// Phase 2: Inline backticks (outside fenced blocks)
	for _, match := range inlineBacktickRegex.FindAllStringSubmatch(prose, -1) {
		words := strings.Fields(match[1])
		// A one-word span such as `look` or `singularity-try` names a thing far more often than
		// it runs one, and a step that runs a tool runs it in a code block.
		if len(words) < 2 {
			continue
		}
		token := words[0]
		if shouldSkipInlineToken(token) || !isPlausibleCommand(token) || strings.HasSuffix(token, ":") {
			continue
		}
		if !shellBuiltins[token] {
			commands[token] = true
		}
	}

	if len(commands) == 0 {
		return nil
	}
	result := make([]string, 0, len(commands))
	for cmd := range commands {
		result = append(result, cmd)
	}
	sort.Strings(result)
	return result
}

// splitFencedBlocks pairs fences line by line, so that the closing fence of a markdown or toml
// block can never open a block of its own over the prose after it. A fence closes only on a bare
// run of at least as many backticks as opened it, which keeps a ```bash example inside a
// ````markdown template in its template.
func splitFencedBlocks(description string) (shellBlocks []string, prose string) {
	var proseLines, blockLines []string
	openFence, isShell := "", false
	for _, line := range strings.Split(description, "\n") {
		trimmed := strings.TrimSpace(line)
		fence := leadingBackticks(trimmed)
		opener := listMarkerRegex.ReplaceAllString(trimmed, "")
		openerFence := leadingBackticks(opener)
		switch {
		// A backtick in the info string makes the line inline code such as ```x``` y, not a fence.
		case openFence == "" && len(openerFence) >= 3 && !strings.Contains(opener[len(openerFence):], "`"):
			openFence = openerFence
			info := strings.Fields(opener[len(openerFence):])
			isShell = len(info) == 0 || shellFenceLanguages[info[0]]
		case openFence != "" && len(fence) >= len(openFence) && fence == trimmed:
			if isShell {
				shellBlocks = append(shellBlocks, strings.Join(blockLines, "\n"))
			}
			openFence, blockLines = "", nil
		case openFence != "":
			blockLines = append(blockLines, line)
		default:
			proseLines = append(proseLines, line)
		}
	}
	if openFence != "" && isShell {
		shellBlocks = append(shellBlocks, strings.Join(blockLines, "\n"))
	}
	return shellBlocks, strings.Join(proseLines, "\n")
}

func leadingBackticks(s string) string {
	return s[:len(s)-len(strings.TrimLeft(s, "`"))]
}

// extractShellBlock reads a shell block line by line, passing over the lines that are the inside of
// a quoted string or a here-document: an awk program, a mail body, a PR description. Such a span is
// passed over only when the block holds its end, because an apostrophe in a line that never closes
// would otherwise hide every command after it. An apostrophe between two letters, as in PR's, opens
// no span unless the letters are a flag's, as in awk -F'x'; one outside a word, as in the agents'
// tests, still pairs with the next apostrophe on a later line and hides the commands in between.
func extractShellBlock(block string, commands, defined map[string]bool) {
	lines := strings.Split(block, "\n")
	continued := false
	var carry []byte
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !continued && (line == "" || strings.HasPrefix(line, "#")) {
			continue
		}
		if m := shellFunctionRegex.FindStringSubmatch(line); m != nil && !continued {
			defined[m[1]] = true
		}
		text := wordApostrophes(line)
		scan := scanShellLine(line, carry, text)
		end, tail, closes := 0, "", false
		for scan.openQuote {
			if end, tail, closes = quoteCloses(lines, i+1, line[scan.openAt]); closes {
				break
			}
			// A quote that no later line closes is an apostrophe in text, such as the agents' tests.
			line = line[:scan.openAt] + " " + line[scan.openAt+1:]
			scan = scanShellLine(line, carry, text)
		}
		segments := scan.segments
		// The text after a closing quote still belongs to the command that opened it.
		if continued {
			segments = segments[1:]
		}
		continued = false
		for _, seg := range segments {
			extractFencedCommand(seg, commands)
		}
		switch {
		case closes:
			// The substitution the quote sits in is still open when the quote closes.
			carry = scanShellLine(line[:scan.openAt], carry, text).carry
			lines[end], i, continued = tail, end-1, true
		default:
			carry = scan.carry
			i = skipHereDocs(lines, i, scan.hereDocs)
		}
	}
}

// skipHereDocs passes over the bodies in the order the line opened them, and stops at the first
// whose end is missing, so that a here-document without one hides nothing.
func skipHereDocs(lines []string, i int, delimiters []string) int {
	for _, delimiter := range delimiters {
		end := i + 1
		for end < len(lines) && strings.TrimSpace(lines[end]) != delimiter {
			end++
		}
		if end == len(lines) {
			break
		}
		i = end
	}
	return i
}

func wordApostrophes(line string) []int {
	var text []int
	for at := 1; at+1 < len(line); at++ {
		if line[at] != '\'' || !isASCIILetter(line[at-1]) || !isASCIILetter(line[at+1]) {
			continue
		}
		start := at - 1
		for start > 0 && isASCIILetter(line[start-1]) {
			start--
		}
		if start == 0 || line[start-1] != '-' {
			text = append(text, at)
		}
	}
	return text
}

func isASCIILetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

type shellLine struct {
	segments  []string
	openQuote bool
	openAt    int
	hereDocs  []string
	carry     []byte
}

// scanShellLine splits a line at the pipes outside its quotes, drops a comment, and reports where
// the quote the line leaves open begins and the delimiters of the here-documents it starts. The
// apostrophes at the indexes in text are read as text. A $( opens a
// command substitution even inside double quotes, and its pipes and quotes are its own, as in
// X="$(af list | jq -r '.[]')". A substitution the line leaves open is carried to the next line,
// so the )" that ends -m "$(cat <<'EOF' ... EOF closes it instead of opening a quote.
func scanShellLine(line string, carry []byte, text []int) shellLine {
	var out shellLine
	arithmetic := 0
	kinds := append([]byte(nil), carry...)
	at := make([]int, len(carry))
	for k := range at {
		at[k] = -1
	}
	push := func(kind byte, i int) { kinds, at = append(kinds, kind), append(at, i) }
	pop := func() { kinds, at = kinds[:len(kinds)-1], at[:len(at)-1] }
	start, end := 0, len(line)
scan:
	for i := 0; i < len(line); i++ {
		c, in := line[i], byte(0)
		if len(kinds) > 0 {
			in = kinds[len(kinds)-1]
		}
		switch {
		case in == '\'':
			if c == '\'' {
				pop()
			}
		case c == '\\':
			i++
		case strings.HasPrefix(line[i:], "$(("):
			push('(', i)
			push('(', i+1)
			if arithmetic == 0 {
				arithmetic = len(kinds)
			}
			i += 2
		case strings.HasPrefix(line[i:], "$("):
			push('(', i)
			i++
		case in == '"':
			if c == '"' {
				pop()
			}
		case c == '\'' && slices.Contains(text, i):
		case c == '"' || c == '\'' || (c == '(' && in == '('):
			push(c, i)
		case c == ')' && in == '(':
			pop()
			if len(kinds) < arithmetic {
				arithmetic = 0
			}
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			end = i
			break scan
		case c == '|':
			out.segments = append(out.segments, line[start:i])
			start = i + 1
		case strings.HasPrefix(line[i:], "<<<"):
			i += 2
		// A << inside $(( )) is a shift.
		case strings.HasPrefix(line[i:], "<<") && arithmetic == 0:
			if delimiter := hereDocDelimiter(line[i+2:]); delimiter != "" {
				out.hereDocs = append(out.hereDocs, delimiter)
			}
			i++
		}
	}
	out.segments = append(out.segments, line[start:end])
	if n := len(kinds); n > 0 {
		if kinds[n-1] == '(' {
			out.carry = kinds
		} else if at[n-1] >= 0 {
			out.openQuote, out.openAt = true, at[n-1]
		}
	}
	return out
}

func hereDocDelimiter(s string) string {
	s = strings.TrimLeft(strings.TrimPrefix(s, "-"), " \t")
	if s != "" && (s[0] == '\'' || s[0] == '"') {
		word, _, _ := strings.Cut(s[1:], s[:1])
		return word
	}
	if end := strings.IndexAny(s, " \t;|&<>()"); end >= 0 {
		s = s[:end]
	}
	return s
}

// quoteCloses finds the first line from `from` on that closes quote, and returns it with the text
// after the closing quote.
func quoteCloses(lines []string, from int, quote byte) (int, string, bool) {
	for j := from; j < len(lines); j++ {
		line := lines[j]
		for k := 0; k < len(line); k++ {
			switch {
			case quote == '"' && line[k] == '\\':
				k++
			case line[k] == quote:
				return j, line[k+1:], true
			}
		}
	}
	return 0, "", false
}

func extractFencedCommand(segment string, commands map[string]bool) {
	tokens := shellWords(segment)
	if len(tokens) == 0 {
		return
	}

	// Skip variable assignments at the start: VAR=val cmd → extract cmd. A value holding a command
	// substitution, VAR=$(cmd args) or VAR="${D:-$(cmd args)}/x", runs cmd, and its args are not commands.
	i := 0
	for i < len(tokens) && strings.Contains(tokens[i], "=") && !strings.HasPrefix(tokens[i], "-") {
		_, value, _ := strings.Cut(tokens[i], "=")
		if _, sub, ok := strings.Cut(value, "$("); ok && !strings.HasPrefix(sub, "(") {
			if words := strings.Fields(sub); len(words) > 0 {
				cmd, _, _ := strings.Cut(words[0], ")")
				addCommandToken(cmd, commands)
			}
		}
		i++
	}
	if i >= len(tokens) {
		return
	}
	// Only an assignment's value is read as one word: a stray quote in the command's own words, as in
	// the tail of a substitution split at a pipe, would otherwise join them into one name.
	addCommandToken(strings.Fields(tokens[i])[0], commands)
}

// shellWords splits a command where strings.Fields would, except inside quotes and substitutions,
// so that a quoted value such as RAN='^ok|[0-9]* passed' or a substitution such as
// $(git rev-parse HEAD) stays one word. Quotes, substitutions and an apostrophe inside a word, as in
// don't, are read as scanShellLine reads them.
func shellWords(segment string) []string {
	var kinds []byte
	var out []string
	text := wordApostrophes(segment)
	start := -1
	for i := 0; i < len(segment); i++ {
		c, in := segment[i], byte(0)
		if len(kinds) > 0 {
			in = kinds[len(kinds)-1]
		}
		if r, size := utf8.DecodeRuneInString(segment[i:]); len(kinds) == 0 && unicode.IsSpace(r) {
			if start >= 0 {
				out, start = append(out, segment[start:i]), -1
			}
			i += size - 1
			continue
		}
		if start < 0 {
			start = i
		}
		switch {
		case in == '\'':
			if c == '\'' {
				kinds = kinds[:len(kinds)-1]
			}
		case c == '\\':
			i++
		case strings.HasPrefix(segment[i:], "$("):
			kinds = append(kinds, '(')
			i++
		case in == '"':
			if c == '"' {
				kinds = kinds[:len(kinds)-1]
			}
		case c == '\'' && slices.Contains(text, i):
		case c == '"' || c == '\'' || (c == '(' && in == '('):
			kinds = append(kinds, c)
		case c == ')' && in == '(':
			kinds = kinds[:len(kinds)-1]
		}
	}
	if start >= 0 {
		out = append(out, segment[start:])
	}
	return out
}

func addCommandToken(cmd string, commands map[string]bool) {
	// Strip trailing semicolons
	cmd = strings.TrimRight(cmd, ";")
	if cmd == "" || strings.HasSuffix(cmd, "()") {
		return
	}

	// Skip redirections (e.g., 2>/dev/null, >/dev/null)
	if isRedirection(cmd) {
		return
	}
	// Skip template variables
	if strings.HasPrefix(cmd, "{{") || strings.HasPrefix(cmd, "${") || strings.HasPrefix(cmd, "$") {
		return
	}
	// Skip shell builtins
	if shellBuiltins[cmd] {
		return
	}
	if !isPlausibleCommand(cmd) {
		return
	}
	// Skip angle-bracket tokens
	if strings.HasPrefix(cmd, "<") || strings.HasPrefix(cmd, ">") {
		return
	}
	// Skip tokens ending with colon (labels, not commands)
	if strings.HasSuffix(cmd, ":") {
		return
	}

	commands[cmd] = true
}

func isRedirection(token string) bool {
	if strings.HasPrefix(token, ">") || strings.HasPrefix(token, "<") {
		return true
	}
	// Handle 2>/dev/null, 2>&1, etc.
	for i, ch := range token {
		if ch >= '0' && ch <= '9' {
			continue
		}
		if ch == '>' || ch == '<' {
			return i > 0 // e.g., "2>" at position 1+
		}
		break
	}
	return false
}

func isPlausibleCommand(token string) bool {
	if !hasLetterRegex.MatchString(token) {
		return false
	}
	if strings.HasPrefix(token, "\"") || strings.HasPrefix(token, "'") {
		return false
	}
	if strings.HasSuffix(token, ")") && !strings.Contains(token, "(") {
		return false
	}
	if strings.Contains(token, ".") || strings.Contains(token, "/") {
		return false
	}
	if token == strings.ToUpper(token) && token != strings.ToLower(token) {
		return false
	}
	if strings.HasPrefix(token, "**") || strings.HasPrefix(token, "---") {
		return false
	}
	return true
}

func shouldSkipInlineToken(token string) bool {
	if token == "" {
		return true
	}
	// Skip flags
	if strings.HasPrefix(token, "-") {
		return true
	}
	if strings.HasPrefix(token, "#") {
		return true
	}
	// Skip variables
	if strings.HasPrefix(token, "$") {
		return true
	}
	// Skip paths
	if strings.HasPrefix(token, ".") || strings.HasPrefix(token, "/") {
		return true
	}
	// Skip angle brackets and redirects
	if strings.HasPrefix(token, "<") || strings.HasPrefix(token, ">") {
		return true
	}
	// Skip brackets
	if strings.HasPrefix(token, "[") {
		return true
	}
	// Skip template variables
	if strings.HasPrefix(token, "{{") {
		return true
	}
	// Skip if contains . or / (filenames, paths)
	if strings.Contains(token, ".") || strings.Contains(token, "/") {
		return true
	}
	// Skip all-caps tokens
	if token == strings.ToUpper(token) && token != strings.ToLower(token) {
		return true
	}
	return false
}

func outputCommandPreflight(out io.Writer, description string) {
	cmds := extractCommands(description)
	if len(cmds) == 0 {
		return
	}

	var missing []string
	for _, cmd := range cmds {
		if _, err := exec.LookPath(cmd); err != nil {
			missing = append(missing, cmd)
		}
	}
	if len(missing) == 0 {
		return
	}

	fmt.Fprintln(out, "### Command Pre-flight")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "**WARNING — the following commands are referenced in this step but are NOT available on PATH:**")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "| Command | Status |")
	fmt.Fprintln(out, "|---------|--------|")
	for _, cmd := range missing {
		fmt.Fprintf(out, "| %s | NOT FOUND |\n", cmd)
	}
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "**Note:** The commands listed above were not found on PATH. This check is best-effort — the scanner may produce false positives and may miss commands in complex step instructions. Verify command availability with `which <command>` before proceeding.")
	fmt.Fprintln(out, "")
}

func outputStandingDirective(out io.Writer) {
	fmt.Fprintln(out, "### Command Verification")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "Before executing any CLI command from the step instructions above:")
	fmt.Fprintln(out, "1. Verify the command exists: `which <command>` or `command -v <command>`")
	fmt.Fprintln(out, "2. If a command is not found: STOP. Do not skip, substitute, or continue. Report the missing command to the dispatcher via `af mail send`.")
	fmt.Fprintln(out, "")
}
