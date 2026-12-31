package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
)

// replySignatureRefusal is read after the harness prefix "PreToolUse:Bash hook error: ", so it starts lower-case.
// It names only the signature: a reply whose body the guard cannot read is admitted, and saying so would teach it.
const replySignatureRefusal = "this posts a reply in a pull-request review thread whose body does not end with the agent signature, " +
	"so it was refused and nothing in this command ran. End the body with the line [agent: %s] on its own last line and run it again."

// A command naming none of these cannot reach a reply route, so it is never lexed and never logs a lex error.
var replySignatureRouteWords = []string{"replies", "in_reply_to", "addPullRequestReviewThreadReply", "addPullRequestReviewComment"}

// replySignatureGuardDecide reports whether it wrote a deny, under ADR-007's reply-signature exception: an agent
// session's gh reply in a pull-request review thread whose body is a literal without the agent signature, which
// settle would otherwise read as the operator's answer. Every input it cannot read admits and is recorded, and a
// panic admits too, because a panic exits 2, which Claude Code reads as a blocking hook error.
func replySignatureGuardDecide(out io.Writer, p containmentPayload) (denied bool) {
	role := os.Getenv("AF_ROLE")
	// A role the signature pattern cannot spell would be told to add a line that is refused again.
	if p.ToolName != "Bash" || role == "" || !decision.HasAgentSignature("[agent: "+role+"]") {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			denied = false
			replySignatureGuardError(p.Cwd, role, fmt.Sprintf("panic: %v", r))
		}
	}()
	var in struct {
		Command *string `json:"command"`
	}
	if err := json.Unmarshal(p.ToolInput, &in); err != nil || in.Command == nil {
		replySignatureGuardError(p.Cwd, role, "undecodable Bash payload")
		return false
	}
	if !replySignatureNamesRoute(*in.Command) {
		return false
	}
	unsigned := false
	l := &remoteonlyLexer{src: *in.Command, onGh: func(args []remoteonlyWord) {
		unsigned = unsigned || replySignatureUnsigned(args)
	}}
	if _, err := l.list(remoteonlyFrameScript); err != nil {
		replySignatureGuardError(p.Cwd, role, "lex: "+err.Error())
		return false
	}
	if !unsigned {
		return false
	}
	emitDispatchDeny(out, fmt.Sprintf(replySignatureRefusal, role))
	return true
}

func replySignatureNamesRoute(command string) bool {
	for _, w := range replySignatureRouteWords {
		if strings.Contains(command, w) {
			return true
		}
	}
	return false
}

// replySignatureGuardError writes to the agent's containment_debug.log when its boundary resolves, else to stderr only.
func replySignatureGuardError(cwd, role, msg string) {
	runtimeDir := ""
	if boundary, _ := resolveBoundary(cwd); boundary != "" {
		runtimeDir = filepath.Join(config.AgentDir(boundary, role), ".runtime")
	}
	failObservable(runtimeDir, "reply-signature guard admitted: "+msg)
}

// replySignatureValue is one value a gh field sends; readable is false when the command does not hold the text gh
// sends: an expansion, or a value gh reads from a file or stdin.
type replySignatureValue struct {
	text     string
	readable bool
}

// replySignatureUnsigned reads one gh call. A reply is refused when every body it could send is readable and one
// lacks the signature, so a repeated field never lets an unsigned body through, whichever value gh sends.
func replySignatureUnsigned(args []remoteonlyWord) bool {
	group, rest := remoteonlyGhPositional(remoteonlyTexts(args))
	if group != "api" {
		return false
	}
	words := args[len(args)-len(rest):]
	flags, positionals := remoteonlyPflags(rest, func(name string) bool { return remoteonlyGhAPIValueFlags[name] })
	if len(positionals) == 0 {
		return false
	}
	method, input := "", false
	fields := map[string][]replySignatureValue{}
	for _, f := range flags {
		switch f.name {
		case "-X", "--method":
			method = f.value
		case "-f", "--raw-field", "-F", "--field":
			if name, v, ok := strings.Cut(f.value, "="); ok {
				fields[name] = append(fields[name], replySignatureValue{text: v, readable: words[f.word].literal && !strings.HasPrefix(v, "@")})
			}
		case "--input":
			input = true
		}
	}
	if input || method != "" && !strings.EqualFold(method, "POST") {
		return false
	}

	endpoint, _, _ := strings.Cut(strings.TrimPrefix(positionals[0], "/"), "?")
	var bodies []replySignatureValue
	switch parts := remoteonlyAPIPath(endpoint); {
	case endpoint == "graphql":
		bodies = replySignatureGraphQLBodies(fields)
	case replySignatureReviewComments(parts) && len(parts) == 8 && parts[6] != "" && parts[7] == "replies":
		bodies = fields["body"]
	case replySignatureReviewComments(parts) && len(parts) == 6 && len(fields["in_reply_to"]) > 0:
		bodies = fields["body"]
	default:
		return false
	}
	if len(bodies) == 0 {
		return false
	}
	unsigned := false
	for _, b := range bodies {
		if !b.readable {
			return false
		}
		unsigned = unsigned || !decision.HasAgentSignature(b.text)
	}
	return unsigned
}

// replySignatureReviewComments matches the repos/<o>/<r>/pulls/<n>/comments prefix of a review-comment endpoint.
func replySignatureReviewComments(parts []string) bool {
	return len(parts) >= 6 && parts[0] == "repos" && parts[1] != "" && parts[2] != "" && parts[3] == "pulls" &&
		parts[4] != "" && parts[5] == "comments"
}

// replySignatureGraphQLBodies is the body of a thread-reply mutation: an inline string or block string, or a
// $variable bound by a field. Anything else is unreadable, so it admits.
func replySignatureGraphQLBodies(fields map[string][]replySignatureValue) []replySignatureValue {
	var bodies []replySignatureValue
	for _, q := range fields["query"] {
		if !q.readable {
			return []replySignatureValue{{}}
		}
		reply := strings.Contains(q.text, "addPullRequestReviewThreadReply") ||
			strings.Contains(q.text, "addPullRequestReviewComment") && strings.Contains(q.text, "inReplyTo")
		if !reply {
			continue
		}
		bodies = append(bodies, replySignatureGraphQLBodyArguments(q.text, fields)...)
	}
	return bodies
}

// replySignatureGraphQLBodyArguments walks the query's tokens rather than matching its text, because a "body:" that
// is not an argument reads as unreadable and admits the whole reply: a $body variable definition, a selection alias,
// or the words inside a string or comment. An argument is a body name inside parentheses not preceded by $.
func replySignatureGraphQLBodyArguments(query string, fields map[string][]replySignatureValue) []replySignatureValue {
	var bodies []replySignatureValue
	depth, afterDollar := 0, false
	for i := graphQLSkipIgnored(query, 0); i < len(query); i = graphQLSkipIgnored(query, i) {
		start := i
		switch c := query[i]; {
		case c == '"':
			if i = graphQLStringTokenEnd(query, i); i < 0 {
				return append(bodies, replySignatureValue{})
			}
		case remoteonlyNameStart(c):
			for i++; i < len(query) && remoteonlyNameChar(query[i]); i++ {
			}
			if query[start:i] == "body" && depth > 0 && !afterDollar {
				if colon := graphQLSkipIgnored(query, i); colon < len(query) && query[colon] == ':' {
					bodies = append(bodies, replySignatureGraphQLValue(query[graphQLSkipIgnored(query, colon+1):], fields)...)
				}
			}
		default:
			switch c {
			case '(':
				depth++
			case ')':
				depth--
			}
			i++
		}
		afterDollar = query[start] == '$'
	}
	return bodies
}

// graphQLSkipIgnored is the index of the next token at or after i, past GraphQL's ignored tokens: whitespace, line
// terminators, commas, comments and the byte order mark.
func graphQLSkipIgnored(src string, i int) int {
	for i < len(src) {
		switch c := src[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case c == '#':
			for i < len(src) && src[i] != '\n' && src[i] != '\r' {
				i++
			}
		case strings.HasPrefix(src[i:], "\uFEFF"):
			i += len("\uFEFF")
		default:
			return i
		}
	}
	return i
}

// graphQLStringTokenEnd is the index just past the string or block string opening at i, or -1 if it never closes.
func graphQLStringTokenEnd(src string, i int) int {
	if strings.HasPrefix(src[i:], `"""`) {
		if end := graphQLBlockStringEnd(src[i+3:]); end >= 0 {
			return i + 3 + end + 3
		}
		return -1
	}
	if _, end, ok := graphQLStringValue(src[i+1:]); ok {
		return i + 1 + end
	}
	return -1
}

func replySignatureGraphQLValue(src string, fields map[string][]replySignatureValue) []replySignatureValue {
	switch {
	case strings.HasPrefix(src, `"""`):
		if end := graphQLBlockStringEnd(src[3:]); end >= 0 {
			return []replySignatureValue{{text: graphQLBlockStringValue(src[3 : 3+end]), readable: true}}
		}
	case strings.HasPrefix(src, `"`):
		if text, _, ok := graphQLStringValue(src[1:]); ok {
			return []replySignatureValue{{text: text, readable: true}}
		}
	case strings.HasPrefix(src, "$"):
		start := graphQLSkipIgnored(src, 1)
		end := start
		for end < len(src) && remoteonlyNameChar(src[end]) {
			end++
		}
		if vs := fields[src[start:end]]; len(vs) > 0 {
			return vs
		}
	}
	return []replySignatureValue{{}}
}

// graphQLStringValue decodes a GraphQL string from just after its opening quote; end is the index just past its closing quote.
func graphQLStringValue(src string) (text string, end int, ok bool) {
	var b strings.Builder
	for i := 0; i < len(src); i++ {
		switch c := src[i]; c {
		case '"':
			return b.String(), i + 1, true
		case '\n', '\r':
			return "", 0, false
		case '\\':
			if i+1 >= len(src) {
				return "", 0, false
			}
			i++
			switch e := src[i]; e {
			case '"', '\\', '/':
				b.WriteByte(e)
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'u':
				digits, width := "", 4
				if strings.HasPrefix(src[i+1:], "{") {
					brace := strings.IndexByte(src[i+1:], '}')
					if brace < 0 {
						return "", 0, false
					}
					digits, width = src[i+2:i+1+brace], brace+1
				} else if i+4 < len(src) {
					digits = src[i+1 : i+5]
				}
				r, err := strconv.ParseUint(digits, 16, 32)
				if err != nil {
					return "", 0, false
				}
				b.WriteRune(rune(r))
				i += width
			default:
				return "", 0, false
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", 0, false
}

// graphQLBlockStringEnd is the index of the closing """ in a block string's raw text, skipping the escaped \""".
func graphQLBlockStringEnd(raw string) int {
	for i := 0; i+3 <= len(raw); i++ {
		if strings.HasPrefix(raw[i:], `\"""`) {
			i += 3
			continue
		}
		if strings.HasPrefix(raw[i:], `"""`) {
			return i
		}
	}
	return -1
}

// graphQLBlockStringValue is the GraphQL spec's BlockStringValue: common indentation and the blank first and
// last lines removed, so a signature indented with the query still reads as its own line.
func graphQLBlockStringValue(raw string) string {
	raw = strings.ReplaceAll(raw, `\"""`, `"""`)
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "\n")
	indent := -1
	for _, ln := range lines[1:] {
		n := len(ln) - len(strings.TrimLeft(ln, " \t"))
		if n < len(ln) && (indent < 0 || n < indent) {
			indent = n
		}
	}
	if indent > 0 {
		for i := 1; i < len(lines); i++ {
			if len(lines[i]) >= indent {
				lines[i] = lines[i][indent:]
			} else {
				lines[i] = ""
			}
		}
	}
	blank := func(s string) bool { return strings.TrimLeft(s, " \t") == "" }
	for len(lines) > 0 && blank(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && blank(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}
