package cmd

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/stempeck/agentfactory/internal/decision"
)

const decisionIntakePreviewBytes = 240

// decisionIntakeBranchRead is one round's view of origin after the pruning fetch, read before any
// branch is listed so that stale can judge "branch gone" on the same view. Every git call of the
// round happens here, so list and its budget loop only arrange what was read.
type decisionIntakeBranchRead struct {
	r *decisionIntakeRound
	// failure means the source could not be read at all, so nothing is listed.
	failure string
	origin  map[string]bool
	refused []string
	moved   []decisionIntakeMovedBranch
}

// decisionIntakeMovedBranch is one moved branch with the Markdown it added; paths are in lexical
// order so a truncated listing is a prefix a reader can resume by name.
type decisionIntakeMovedBranch struct {
	name   string
	head   string
	orphan bool
	paths  []decisionIntakePathJSON
	bytes  int
}

type decisionIntakeOriginRef struct {
	name string
	head string
}

func (r *decisionIntakeRound) readBranches() *decisionIntakeBranchRead {
	b := &decisionIntakeBranchRead{r: r, refused: []string{}}
	ctx, root := r.v.ctx, r.v.root
	if _, err := decisionIntakeGit(ctx, root, "fetch", "--prune", "origin"); err != nil {
		b.failure = err.Error()
		return b
	}
	def := detectDefaultBranch(root)
	refs, err := decisionIntakeOriginRefs(ctx, root)
	if err != nil {
		b.failure = err.Error()
		return b
	}
	b.origin = map[string]bool{}
	for _, ref := range refs {
		b.origin[ref.name] = true
	}
	if def == "" {
		b.failure = "the default branch of origin cannot be resolved"
		return b
	}
	i := slices.IndexFunc(refs, func(ref decisionIntakeOriginRef) bool { return ref.name == def })
	if i < 0 {
		b.failure = fmt.Sprintf("origin has no default branch %s", def)
		return b
	}
	defHead := refs[i].head

	var readable []decisionIntakeOriginRef
	for _, ref := range refs {
		switch {
		case ref.name == def:
		case !decisionBranchNameOK(ref.name):
			b.refused = append(b.refused, ref.name)
		default:
			readable = append(readable, ref)
		}
	}
	// The assembly reports an undecodable previous record itself; with no previous heads every
	// branch would read as moved, so its diffs are not worth running.
	if r.prevErr != "" {
		return b
	}
	for _, ref := range readable {
		recorded := ""
		if r.prev != nil {
			recorded = r.prev.Heads[ref.name]
		}
		if recorded == ref.head {
			continue
		}
		m, err := decisionIntakeBranchChanges(ctx, root, defHead, ref, recorded)
		if err != nil {
			b.failure = fmt.Sprintf("reading branch %s: %v", ref.name, err)
			b.moved = nil
			return b
		}
		b.moved = append(b.moved, m)
	}
	return b
}

// decisionIntakeOriginRefs lists origin's branches newest commit first. origin/HEAD is a pointer,
// not a branch, and prints as a branch named HEAD.
func decisionIntakeOriginRefs(ctx context.Context, root string) ([]decisionIntakeOriginRef, error) {
	const prefix = "refs/remotes/origin/"
	out, err := decisionIntakeGit(ctx, root, "for-each-ref", "--sort=-committerdate",
		"--format=%(objectname)%00%(refname)", prefix)
	if err != nil {
		return nil, err
	}
	var refs []decisionIntakeOriginRef
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		head, ref, ok := strings.Cut(line, "\x00")
		name, under := strings.CutPrefix(ref, prefix)
		if !ok || !under || !commitPattern.MatchString(head) {
			return nil, fmt.Errorf("git for-each-ref printed %q", line)
		}
		if name != "HEAD" {
			refs = append(refs, decisionIntakeOriginRef{name: name, head: head})
		}
	}
	return refs, nil
}

// decisionIntakeBranchChanges reads revisions as the ids for-each-ref printed, so every call of a
// round sees one snapshot of origin even if another fetch moves its refs meanwhile.
func decisionIntakeBranchChanges(ctx context.Context, root, defHead string, ref decisionIntakeOriginRef, recorded string) (decisionIntakeMovedBranch, error) {
	m := decisionIntakeMovedBranch{name: ref.name, head: ref.head, paths: []decisionIntakePathJSON{}}
	// An orphan has no merge base, so the three-dot range is undefined: list it by name only.
	switch _, exit, err := decisionGit(ctx, root, "merge-base", "--end-of-options", defHead, ref.head); exit {
	case 0:
	case 1:
		m.orphan = true
		return m, nil
	default:
		return m, decisionIntakeGitError([]string{"merge-base", defHead, ref.head}, exit, err)
	}

	changes, err := decisionIntakeRawChanges(ctx, root, defHead+"..."+ref.head)
	if err != nil {
		return m, err
	}
	from, to := defHead+"..."+ref.head, ""
	ancestor, err := decisionIntakeIsAncestor(ctx, root, recorded, ref.head)
	if err != nil {
		return m, err
	}
	// After the branch merges the default branch, recorded..new also carries the default
	// branch's changes; only what the branch itself changes since the recorded head is new.
	if ancestor {
		since, err := decisionIntakeRawChanges(ctx, root, recorded, ref.head)
		if err != nil {
			return m, err
		}
		onBranch := map[string]bool{}
		for _, c := range changes {
			onBranch[c.path] = true
		}
		changes = slices.DeleteFunc(since, func(c decisionIntakeRawChange) bool { return !onBranch[c.path] })
		from, to = recorded, ref.head
	}

	for _, c := range changes {
		n, err := decisionIntakeAddedBytes(ctx, root, c, from, to)
		if err != nil {
			return m, err
		}
		m.paths = append(m.paths, decisionIntakePathJSON{Path: c.path, AddedBytes: n})
		m.bytes += n
	}
	slices.SortFunc(m.paths, func(a, b decisionIntakePathJSON) int { return strings.Compare(a.Path, b.Path) })
	return m, nil
}

// decisionIntakeIsAncestor treats exit 1 and exit 128 alike: a recorded head that was rewritten
// away or garbage-collected is simply not an ancestor any more.
func decisionIntakeIsAncestor(ctx context.Context, root, recorded, head string) (bool, error) {
	if !commitPattern.MatchString(recorded) {
		return false, nil
	}
	_, exit, err := decisionGit(ctx, root, "merge-base", "--is-ancestor", "--end-of-options", recorded, head)
	switch exit {
	case 0:
		return true, nil
	case 1, 128:
		return false, nil
	}
	return false, decisionIntakeGitError([]string{"merge-base", "--is-ancestor", recorded, head}, exit, err)
}

type decisionIntakeRawChange struct {
	path  string
	added bool
	blob  string
}

// decisionIntakeRawChanges uses plumbing output so the user's color, rename, quoting and external
// diff settings cannot change what is parsed.
func decisionIntakeRawChanges(ctx context.Context, root string, revs ...string) ([]decisionIntakeRawChange, error) {
	args := append([]string{"diff", "--raw", "-z", "--no-abbrev", "--no-renames", "--diff-filter=d",
		"--no-color", "--no-ext-diff", "--no-textconv", "--end-of-options"}, revs...)
	out, err := decisionIntakeGit(ctx, root, append(args, "--", "*.md")...)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(out, "\x00")
	var changes []decisionIntakeRawChange
	for i := 0; i+1 < len(fields); i += 2 {
		meta, p := fields[i], fields[i+1]
		parts := strings.Fields(strings.TrimPrefix(meta, ":"))
		if !strings.HasPrefix(meta, ":") || len(parts) != 5 || !commitPattern.MatchString(parts[3]) {
			return nil, fmt.Errorf("git diff --raw printed %q", meta)
		}
		if strings.HasSuffix(p, ".md") {
			changes = append(changes, decisionIntakeRawChange{path: p, added: parts[4] == "A", blob: parts[3]})
		}
	}
	return changes, nil
}

// decisionIntakeAddedBytes takes an added file's size from its blob, so an added binary counts
// what it holds; a modified file counts the lines its patch adds.
func decisionIntakeAddedBytes(ctx context.Context, root string, c decisionIntakeRawChange, from, to string) (int, error) {
	if c.added {
		out, err := decisionIntakeGit(ctx, root, "cat-file", "-s", c.blob)
		if err != nil {
			return 0, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(out))
		if err != nil {
			return 0, fmt.Errorf("git cat-file -s %s printed %q", c.blob, out)
		}
		return n, nil
	}
	patch, err := decisionIntakePatch(ctx, root, c.path, from, to)
	if err != nil {
		return 0, err
	}
	_, n := decisionIntakeAddedLines(patch)
	return n, nil
}

func decisionIntakePatch(ctx context.Context, root, file, from, to string) (string, error) {
	args := []string{"diff", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--end-of-options", from}
	if to != "" {
		args = append(args, to)
	}
	return decisionIntakeGit(ctx, root, append(args, "--", ":(literal)"+file)...)
}

// decisionIntakeAddedLines reads a one-file patch: the new-side line numbers it adds and their
// bytes, each line's newline counted unless the patch marks it missing. A binary patch has no
// hunks and adds nothing.
func decisionIntakeAddedLines(patch string) (map[int]bool, int) {
	added := map[int]bool{}
	bytes, line := 0, 0
	inHunks, lastAdded := false, false
	for _, l := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(l, "@@"):
			inHunks, lastAdded = true, false
			line = decisionIntakeHunkStart(l)
		case !inHunks || l == "":
		case l[0] == '+':
			added[line] = true
			bytes += len(l)
			line++
			lastAdded = true
		case l[0] == ' ':
			line++
			lastAdded = false
		case l[0] == '\\':
			if lastAdded {
				bytes--
			}
		default:
			lastAdded = false
		}
	}
	return added, bytes
}

// decisionIntakeHunkStart reads c from "@@ -a,b +c,d @@".
func decisionIntakeHunkStart(header string) int {
	_, rest, _ := strings.Cut(header, " +")
	end := strings.IndexAny(rest, ", ")
	if end < 0 {
		end = len(rest)
	}
	n, _ := strconv.Atoi(rest[:end])
	return n
}

// originBranches is every branch name on origin after this round's fetch, refused names included.
// ok is false when the fetch or the listing failed, and then no branch reads as gone.
func (b *decisionIntakeBranchRead) originBranches() (names map[string]bool, ok bool) {
	return b.origin, b.origin != nil
}

// list lists the moved branches newest first while fits accepts the source and cursor part with
// one more entry; the first branch of a round is listed truncated rather than skipped, so every
// round makes progress. byHead maps a head branch to its open pull requests.
// shell is the branches source before any branch is listed: its state, error text and refused
// names. The other sources are fitted around it, so its bytes are held before they are.
func (b *decisionIntakeBranchRead) shell() decisionIntakeBranchesJSON {
	src := decisionIntakeBranchesJSON{State: decision.SourceStateOK, Items: []decisionIntakeBranchJSON{}, Refused: b.refused}
	if b.failure != "" {
		src.State, src.Error = decision.SourceStateError, b.failure
		return src
	}
	// A refused name keeps the source in error, so its cursor part does not advance, but what can
	// be read is still listed for the supervisor.
	if len(b.refused) > 0 {
		src.State = decision.SourceStateError
		src.Error = "origin has branch names intake refuses to read: " + strings.Join(b.refused, ", ")
	}
	return src
}

// unlisted is the cursor list returns when no branch fits. The other sources are fitted against it,
// so its backlog counts are held in the budget before they are; every other cursor list returns
// passes its own fit.
func (b *decisionIntakeBranchRead) unlisted() decisionIntakeBranchesCursor {
	total := 0
	for _, m := range b.moved {
		total += m.bytes
	}
	return b.cursor(map[string]string{}, len(b.moved), total)
}

func (b *decisionIntakeBranchRead) list(byHead map[string][]int, fits func(decisionIntakeBranchesJSON, decisionIntakeBranchesCursor) bool) (decisionIntakeBranchesJSON, decisionIntakeBranchesCursor) {
	src := b.shell()
	if b.failure != "" {
		return src, b.cursor(nil, 0, 0)
	}

	restBytes := make([]int, len(b.moved)+1)
	for i := len(b.moved) - 1; i >= 0; i-- {
		restBytes[i] = restBytes[i+1] + b.moved[i].bytes
	}
	heads := map[string]string{}
	omitted := 0
	for i, m := range b.moved {
		cand := src
		cand.Items = append(slices.Clip(src.Items), m.item(byHead))
		heads[m.name] = m.head
		if fits(cand, b.cursor(heads, len(b.moved)-i-1, restBytes[i+1])) {
			src = cand
			continue
		}
		delete(heads, m.name)
		if i == 0 {
			if item, ok := b.truncate(m, byHead, src, heads, restBytes[1], fits); ok {
				src.Items = append(src.Items, item)
				heads[m.name] = m.head
				omitted = item.OmittedBytes
			}
		}
		break
	}
	listed := len(src.Items)
	return src, b.cursor(heads, len(b.moved)-listed, restBytes[listed]+omitted)
}

// truncate lists the longest prefix of the paths that fits. The omitted paths are not offered
// again until the branch moves, because the cursor records only heads.
func (b *decisionIntakeBranchRead) truncate(m decisionIntakeMovedBranch, byHead map[string][]int, src decisionIntakeBranchesJSON,
	heads map[string]string, laterBytes int, fits func(decisionIntakeBranchesJSON, decisionIntakeBranchesCursor) bool) (decisionIntakeBranchJSON, bool) {
	n := len(m.paths)
	if n == 0 {
		return decisionIntakeBranchJSON{}, false
	}
	tailBytes := make([]int, n+1)
	for i := n - 1; i >= 0; i-- {
		tailBytes[i] = tailBytes[i+1] + m.paths[i].AddedBytes
	}
	listing := func(k int) decisionIntakeBranchJSON {
		item := m.item(byHead)
		item.Paths = m.paths[:k:k]
		item.Truncated, item.OmittedPaths, item.OmittedBytes = true, n-k, tailBytes[k]
		return item
	}
	withHead := maps.Clone(heads)
	withHead[m.name] = m.head
	ok := func(k int) bool {
		cand := src
		cand.Items = append(slices.Clip(src.Items), listing(k))
		return fits(cand, b.cursor(withHead, len(b.moved)-1, laterBytes+tailBytes[k]))
	}
	if !ok(0) {
		return decisionIntakeBranchJSON{}, false
	}
	lo, hi := 0, n-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if ok(mid) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return listing(lo), true
}

// cursor carries the previous record's backlog and no heads while the source is in error, so an
// unread or refused branch is never recorded as seen.
func (b *decisionIntakeBranchRead) cursor(heads map[string]string, backlog, bytes int) decisionIntakeBranchesCursor {
	if b.failure != "" || len(b.refused) > 0 {
		var cur decisionIntakeBranchesCursor
		if prev := b.r.prev; prev != nil {
			cur.Backlog, cur.Bytes = prev.Backlog.Branches, prev.Backlog.Bytes
		}
		return cur
	}
	return decisionIntakeBranchesCursor{Heads: maps.Clone(heads), Backlog: backlog, Bytes: bytes}
}

func (m decisionIntakeMovedBranch) item(byHead map[string][]int) decisionIntakeBranchJSON {
	prs := slices.Clone(byHead[m.name])
	if prs == nil {
		prs = []int{}
	}
	return decisionIntakeBranchJSON{Name: m.name, Head: m.head, PRs: prs, Paths: m.paths, Orphan: m.orphan}
}

func decisionIntakeOutline(v *decisionVerb, branch, path string) (decisionIntakeOutlineJSON, error) {
	text, err := decisionIntakeReadAdded(v, branch, path, "")
	if err != nil {
		return decisionIntakeOutlineJSON{}, err
	}
	o := decisionIntakeOutlineJSON{Branch: branch, Path: path, Head: text.head, Headings: []decisionIntakeHeadingJSON{}}
	for n, s := range text.sections {
		if s.added != "" {
			o.Headings = append(o.Headings, decisionIntakeHeadingJSON{N: n, Heading: s.heading, AddedBytes: len(s.added),
				Preview: decisionIntakeRuneCut(s.added, decisionIntakePreviewBytes)})
		}
	}
	data, err := decisionIntakeEncode(o)
	if err != nil {
		return decisionIntakeOutlineJSON{}, err
	}
	if len(data) > decisionIntakeDetailBudget {
		return decisionIntakeOutlineJSON{}, fmt.Errorf("the outline of %s on %s is %d bytes, over the %d-byte budget",
			path, branch, len(data), decisionIntakeDetailBudget)
	}
	return o, nil
}

func decisionIntakeSection(v *decisionVerb, branch, path string, n, offset int, head string) (decisionIntakeSectionJSON, error) {
	if head == "" && v.cmd.Flags().Changed("head") || head != "" && !commitPattern.MatchString(head) {
		return decisionIntakeSectionJSON{}, decisionRefused("--head takes the 40-hex commit --outline echoed")
	}
	if offset < 0 {
		return decisionIntakeSectionJSON{}, decisionRefused("--offset takes a byte offset of 0 or more")
	}
	text, err := decisionIntakeReadAdded(v, branch, path, head)
	if err != nil {
		return decisionIntakeSectionJSON{}, err
	}
	if n >= len(text.sections) {
		return decisionIntakeSectionJSON{}, decisionRefusedf("%s on %s at %s has no heading %d", path, branch, text.head, n)
	}
	added := text.sections[n].added
	if offset > len(added) {
		return decisionIntakeSectionJSON{}, decisionRefusedf("--offset %d is past the %d bytes added under heading %d", offset, len(added), n)
	}
	offset = len(decisionIntakeRuneCut(added, offset))

	rest := added[offset:]
	s := decisionIntakeSectionJSON{Branch: branch, Path: path, Head: text.head, N: n, Offset: offset}
	piece := func(k int) (decisionIntakeSectionJSON, bool) {
		p := s
		p.Text = decisionIntakeRuneCut(rest, k)
		if len(p.Text) < len(rest) {
			next := offset + len(p.Text)
			p.NextOffset = &next
		}
		data, err := decisionIntakeEncode(p)
		return p, err == nil && len(data) <= decisionIntakeDetailBudget
	}
	if whole, ok := piece(len(rest)); ok {
		return whole, nil
	}
	lo, hi := 0, len(rest)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if _, ok := piece(mid); ok {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	p, ok := piece(lo)
	if !ok || p.Text == "" {
		return decisionIntakeSectionJSON{}, fmt.Errorf("no part of heading %d of %s fits the %d-byte budget", n, path, decisionIntakeDetailBudget)
	}
	return p, nil
}

// decisionIntakeRuneCut never splits a rune, so every preview and piece is valid UTF-8 and pieces
// concatenate back to the original bytes.
func decisionIntakeRuneCut(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

type decisionIntakeAddedText struct {
	head string
	// sections[0] is the text before the first heading; sections[n] is under heading n.
	sections []decisionIntakeAddedSection
}

type decisionIntakeAddedSection struct {
	heading string
	added   string
}

// decisionIntakeReadAdded reads what the branch added to path over the three-dot range from the
// default branch, at head or, when head is empty, at the head the last fetch recorded. It does not
// fetch: a continuation must read the same commit its outline did.
func decisionIntakeReadAdded(v *decisionVerb, branch, file, head string) (decisionIntakeAddedText, error) {
	if !decisionBranchNameOK(branch) {
		return decisionIntakeAddedText{}, decisionRefusedf("%q is not a branch name intake reads", branch)
	}
	if path.Clean(file) != file || path.IsAbs(file) || file == ".." || strings.HasPrefix(file, "../") || !strings.HasSuffix(file, ".md") {
		return decisionIntakeAddedText{}, decisionRefusedf("%q must be a clean relative path that ends in .md", file)
	}
	ctx, root := v.ctx, v.root
	if head == "" {
		resolved, ok, err := decisionIntakeResolve(ctx, root, "refs/remotes/origin/"+branch)
		if err != nil {
			return decisionIntakeAddedText{}, err
		}
		if !ok {
			return decisionIntakeAddedText{}, decisionRefusedf("origin has no branch %s", branch)
		}
		head = resolved
	} else if _, ok, err := decisionIntakeResolve(ctx, root, head); err != nil {
		return decisionIntakeAddedText{}, err
	} else if !ok {
		return decisionIntakeAddedText{}, decisionRefusedf("commit %s is not in this repository", head)
	}

	def := detectDefaultBranch(root)
	if def == "" {
		return decisionIntakeAddedText{}, fmt.Errorf("the default branch of origin cannot be resolved")
	}
	defHead, ok, err := decisionIntakeResolve(ctx, root, "refs/remotes/origin/"+def)
	if err != nil {
		return decisionIntakeAddedText{}, err
	}
	if !ok {
		return decisionIntakeAddedText{}, fmt.Errorf("origin has no default branch %s", def)
	}
	base, exit, err := decisionGit(ctx, root, "merge-base", "--end-of-options", defHead, head)
	switch {
	case exit == 1:
		return decisionIntakeAddedText{}, decisionRefusedf("%s shares no history with %s", branch, def)
	case exit != 0:
		return decisionIntakeAddedText{}, decisionIntakeGitError([]string{"merge-base", defHead, head}, exit, err)
	}
	base = strings.TrimSpace(base)

	content, exit, err := decisionGit(ctx, root, "cat-file", "blob", "--end-of-options", head+":"+file)
	switch {
	case exit == 128:
		return decisionIntakeAddedText{}, decisionRefusedf("%s is not on %s at %s", file, branch, head)
	case exit != 0:
		return decisionIntakeAddedText{}, decisionIntakeGitError([]string{"cat-file", "blob", head + ":" + file}, exit, err)
	}
	patch, err := decisionIntakePatch(ctx, root, file, base, head)
	if err != nil {
		return decisionIntakeAddedText{}, err
	}
	added, _ := decisionIntakeAddedLines(patch)
	return decisionIntakeAddedText{head: head, sections: decisionIntakeSections(content, added)}, nil
}

// decisionIntakeResolve answers ok=false for a revision the repository does not hold, which the
// caller can fix, and an error only when git itself failed.
func decisionIntakeResolve(ctx context.Context, root, rev string) (string, bool, error) {
	out, exit, err := decisionGit(ctx, root, "rev-parse", "--verify", "-q", "--end-of-options", rev+"^{commit}")
	switch exit {
	case 0:
		sha := strings.TrimSpace(out)
		if !commitPattern.MatchString(sha) {
			return "", false, fmt.Errorf("git rev-parse %s printed %q", rev, out)
		}
		return sha, true, nil
	case 1, 128:
		return "", false, nil
	}
	return "", false, decisionIntakeGitError([]string{"rev-parse", rev}, exit, err)
}

// decisionIntakeSections numbers every ATX heading outside a fenced block from 1, so the numbers
// match the file a reader opens, and gathers the added lines under each.
func decisionIntakeSections(content string, added map[int]bool) []decisionIntakeAddedSection {
	sections := []decisionIntakeAddedSection{{}}
	var fence string
	var text strings.Builder
	flush := func() { sections[len(sections)-1].added = text.String(); text.Reset() }
	for i, line := range strings.SplitAfter(content, "\n") {
		if line == "" {
			continue
		}
		bare := strings.TrimRight(line, "\r\n")
		switch {
		case fence != "":
			if decisionIntakeClosesFence(bare, fence) {
				fence = ""
			}
		case decisionIntakeOpensFence(bare) != "":
			fence = decisionIntakeOpensFence(bare)
		default:
			if heading, ok := decisionIntakeATXHeading(bare); ok {
				flush()
				sections = append(sections, decisionIntakeAddedSection{heading: heading})
			}
		}
		if added[i+1] {
			text.WriteString(line)
		}
	}
	flush()
	return sections
}

func decisionIntakeIndent(line string) (string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	return trimmed, len(line)-len(trimmed) <= 3
}

// decisionIntakeOpensFence returns the fence's marker run, which a closing line must repeat at
// least as long.
func decisionIntakeOpensFence(line string) string {
	rest, ok := decisionIntakeIndent(line)
	if !ok || rest == "" || rest[0] != '`' && rest[0] != '~' {
		return ""
	}
	run := len(rest) - len(strings.TrimLeft(rest, rest[:1]))
	if run < 3 || rest[0] == '`' && strings.Contains(rest[run:], "`") {
		return ""
	}
	return rest[:run]
}

func decisionIntakeClosesFence(line, fence string) bool {
	rest, ok := decisionIntakeIndent(line)
	if !ok || !strings.HasPrefix(rest, fence) {
		return false
	}
	return strings.TrimLeft(rest, fence[:1]+" \t") == ""
}

func decisionIntakeATXHeading(line string) (string, bool) {
	rest, ok := decisionIntakeIndent(line)
	level := len(rest) - len(strings.TrimLeft(rest, "#"))
	if !ok || level < 1 || level > 6 {
		return "", false
	}
	rest = rest[level:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return "", false
	}
	text := strings.Trim(rest, " \t")
	if body := strings.TrimRight(text, "#"); body == "" {
		text = ""
	} else if strings.HasSuffix(body, " ") || strings.HasSuffix(body, "\t") {
		text = strings.TrimRight(body, " \t")
	}
	return text, true
}

func decisionIntakeGit(ctx context.Context, root string, args ...string) (string, error) {
	out, exit, err := decisionGit(ctx, root, args...)
	if exit != 0 {
		return "", decisionIntakeGitError(args, exit, err)
	}
	return out, nil
}

// decisionIntakeGitError does not trust err alone: a failed git always has a non-zero exit, but a
// non-zero exit need not carry an error.
func decisionIntakeGitError(args []string, exit int, err error) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("git %s exited %d", strings.Join(args, " "), exit)
}
