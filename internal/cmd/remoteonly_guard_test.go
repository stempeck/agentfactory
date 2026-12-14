package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// rogFactory builds a temp factory with one agent, solver, at a symlink-resolved path, and clears
// the session env so the guard derives root and agent from the payload's cwd alone.
func rogFactory(t *testing.T) (string, string) {
	t.Helper()
	raw, _ := setupFactoryFixture(t, "solver")
	root, err := filepath.EvalSymlinks(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"AF_ROOT", "AF_ROLE", "AF_WORKTREE", "AF_WORKTREE_ID"} {
		t.Setenv(k, "")
	}
	agentDir := filepath.Join(root, ".agentfactory", "agents", "solver")
	if got, err := resolveInvokerRootWarn(agentDir, io.Discard); err != nil || got != root {
		t.Fatalf("fixture agent dir resolves to %q (err %v), want the temp factory %q", got, err, root)
	}
	return root, agentDir
}

func rogOn(t *testing.T, root string) {
	t.Helper()
	roWriteState(t, root, "on\n")
}

// rogNoFactoryDir enters a directory no factory encloses and returns it.
func rogNoFactoryDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("AF_ROOT", "")
	if got, err := resolveInvokerRootWarn(dir, io.Discard); err == nil {
		t.Fatalf("fixture %q resolves to factory %q; the outside-every-factory case would be vacuous", dir, got)
	}
	return dir
}

func rogPayload(row rclRow, cwd string) containmentPayload {
	if row.tool == "Bash" {
		return bashPayload(row.cmd, cwd)
	}
	input := json.RawMessage(`{}`)
	if json.Valid([]byte(row.cmd)) {
		input = json.RawMessage(row.cmd)
	}
	return containmentPayload{ToolName: row.tool, ToolInput: input, Cwd: cwd}
}

func rogCore(t *testing.T, p containmentPayload) string {
	t.Helper()
	var out bytes.Buffer
	if err := runContainmentCheckCore(&out, p); err != nil {
		t.Fatalf("runContainmentCheckCore returned %v; the hook must exit 0 on every path", err)
	}
	return out.String()
}

// rogTwin runs the same payload in a fresh factory with no state file, so the baseline shares no
// containment dedup state with the run it is compared against.
func rogTwin(t *testing.T, mk func(cwd string) containmentPayload) string {
	t.Helper()
	_, agentDir := rogFactory(t)
	return rogCore(t, mk(agentDir))
}

func rogEventLines(t *testing.T, root string) []string {
	t.Helper()
	data, err := os.ReadFile(roEventsPath(root))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return roLines(string(data))
}

func rogWantDeny() string {
	var b bytes.Buffer
	emitDispatchDeny(&b, remoteonlyRefusal)
	return b.String()
}

// rogDecodeDeny decodes rather than byte-searches: json.Encoder escapes the refusal's angle
// brackets. Unknown fields are rejected so a deny that also carries additionalContext fails.
func rogDecodeDeny(out string) (string, error) {
	if !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") != 1 {
		return "", fmt.Errorf("stdout %q is not exactly one newline-terminated line", out)
	}
	var doc struct {
		HookSpecificOutput struct {
			HookEventName            string `json:"hookEventName"`
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("stdout %q is not a bare deny document: %v", out, err)
	}
	h := doc.HookSpecificOutput
	if h.HookEventName != "PreToolUse" || h.PermissionDecision != "deny" {
		return "", fmt.Errorf("stdout %q has hookEventName %q, permissionDecision %q; want PreToolUse, deny",
			out, h.HookEventName, h.PermissionDecision)
	}
	return h.PermissionDecisionReason, nil
}

// rogWantDenied asserts out is the exact deny document carrying remoteonlyRefusal.
func rogWantDenied(t *testing.T, where, out string) {
	t.Helper()
	reason, err := rogDecodeDeny(out)
	if err != nil {
		t.Errorf("%s: %v", where, err)
		return
	}
	if reason != remoteonlyRefusal {
		t.Errorf("%s: permissionDecisionReason = %q, want remoteonlyRefusal", where, reason)
	}
	if out != rogWantDeny() {
		t.Errorf("%s: stdout = %q, want emitDispatchDeny's bytes %q", where, out, rogWantDeny())
	}
}

// rogWantRefusedLine asserts the events log holds exactly the lines it held before plus one
// "<ts> refused <agent> <route>" line.
func rogWantRefusedLine(t *testing.T, where string, before, after []string, agent, route string) {
	t.Helper()
	if len(after) != len(before)+1 {
		t.Errorf("%s: events log went from %d to %d lines, want exactly one more: %q", where, len(before), len(after), after)
		return
	}
	f := strings.Fields(after[len(after)-1])
	if len(f) != 4 || f[1] != string(remoteonlyEventRefused) || f[2] != agent || f[3] != route {
		t.Errorf("%s: new events line %q, want fields [<ts> refused %s %s]", where, after[len(after)-1], agent, route)
		return
	}
	if _, err := time.Parse(time.RFC3339Nano, f[0]); err != nil {
		t.Errorf("%s: events line timestamp %q: %v", where, f[0], err)
	}
}

func rogReportRows(t *testing.T, what string, bad []string, total int) {
	t.Helper()
	if len(bad) == 0 {
		return
	}
	shown := bad
	if len(shown) > 5 {
		shown = shown[:5]
	}
	t.Errorf("%s: %d of %d rows failed; first %d:\n  %s", what, len(bad), total, len(shown), strings.Join(shown, "\n  "))
}

func TestRemoteonlyGuard_RefusesWithDenyJSONAndEvent(t *testing.T) {
	t.Run("refusal text", func(t *testing.T) {
		for _, want := range []string{"git push origin HEAD:<that branch>", "git push -u origin HEAD"} {
			if !strings.Contains(remoteonlyRefusal, want) {
				t.Errorf("remoteonlyRefusal does not contain %q", want)
			}
		}
		if regexp.MustCompile(`#[0-9]`).MatchString(remoteonlyRefusal) {
			t.Errorf("remoteonlyRefusal names an issue number: %q", remoteonlyRefusal)
		}
	})

	t.Run("every Bash refuse row", func(t *testing.T) {
		root, agentDir := rogFactory(t)
		t.Chdir(agentDir)
		rogOn(t, root)
		beads := installContainmentRecorder(t)
		mails := rrCaptureDegradedMail(t, nil)
		agent, err := detectAgentName(agentDir, root)
		if err != nil || agent != "solver" {
			t.Fatalf("detectAgentName(agentDir, root) = %q, %v; want solver", agent, err)
		}

		var badOut, badEvent []string
		total := 0
		for _, row := range rclRefuseRows {
			if row.tool != "Bash" {
				continue
			}
			total++
			before := rogEventLines(t, root)
			out := rogCore(t, bashPayload(row.cmd, agentDir))
			if reason, err := rogDecodeDeny(out); err != nil || reason != remoteonlyRefusal || out != rogWantDeny() {
				badOut = append(badOut, fmt.Sprintf("%q: stdout %q (decode err %v, reason %q)", row.cmd, out, err, reason))
			}
			after := rogEventLines(t, root)
			if len(after) != len(before)+1 {
				badEvent = append(badEvent, fmt.Sprintf("%q: events log went from %d to %d lines, want one more", row.cmd, len(before), len(after)))
				continue
			}
			f := strings.Fields(after[len(after)-1])
			if len(f) != 4 || f[1] != string(remoteonlyEventRefused) || f[2] != agent || f[3] != row.want {
				badEvent = append(badEvent, fmt.Sprintf("%q: new line %q, want [<ts> refused %s %s]", row.cmd, after[len(after)-1], agent, row.want))
			} else if _, err := time.Parse(time.RFC3339Nano, f[0]); err != nil {
				badEvent = append(badEvent, fmt.Sprintf("%q: timestamp %q: %v", row.cmd, f[0], err))
			}
		}
		if total == 0 {
			t.Fatal("rclRefuseRows holds no Bash row; the test would be vacuous")
		}
		rogReportRows(t, "stdout is not exactly the remote-only deny document", badOut, total)
		rogReportRows(t, "no single refused event per row", badEvent, total)

		for _, l := range rogEventLines(t, root) {
			if f := strings.Fields(l); len(f) > 1 && f[1] == string(remoteonlyEventGuardError) {
				t.Errorf("a refused row recorded a guard-error: %q", l)
			}
		}
		if len(*beads) != 0 {
			t.Errorf("containment sent %d WORKTREE_CONTAINMENT beads on refused calls, want 0", len(*beads))
		}
		if roExists(filepath.Join(agentDir, ".runtime", "containment_debug.log")) {
			t.Error("containment wrote containment_debug.log on a refused call")
		}
		if len(*mails) != 0 {
			t.Errorf("refusals sent %d degraded mails, want 0", len(*mails))
		}
	})

	t.Run("worktree escape that also opens a pull request is denied only", func(t *testing.T) {
		worktreeRoot, wtAgentDir := setupWorktreeContainmentEnv(t, "solver")
		factoryRoot := filepath.Dir(filepath.Dir(filepath.Dir(worktreeRoot)))
		t.Setenv("AF_ROOT", "")
		t.Chdir(wtAgentDir)
		if got, err := resolveInvokerRootWarn(wtAgentDir, io.Discard); err != nil || got != factoryRoot {
			t.Fatalf("worktree agent dir resolves to %q (err %v), want %q", got, err, factoryRoot)
		}
		rogOn(t, factoryRoot)
		beads := installContainmentRecorder(t)

		out := rogCore(t, bashPayload("cd /parent && gh pr create", wtAgentDir))
		rogWantDenied(t, "cd /parent && gh pr create", out)
		if len(*beads) != 0 {
			t.Errorf("a denied escape still sent %d containment beads, want 0", len(*beads))
		}
		rogWantRefusedLine(t, "cd /parent && gh pr create", nil, rogEventLines(t, factoryRoot), "solver", remoteonlyRoutePRCreate)
	})

	t.Run("no resolvable agent admits without a record", func(t *testing.T) {
		root, _ := rogFactory(t)
		rogOn(t, root)
		t.Chdir(root)
		if name, err := detectAgentName(root, root); err == nil {
			t.Fatalf("the factory root resolves to agent %q; the no-agent case would be vacuous", name)
		}
		if out := rogCore(t, bashPayload("gh pr create", root)); out != "" {
			t.Errorf("stdout = %q, want \"\": a refusal that cannot be attributed is not made", out)
		}
		if roExists(roEventsPath(root)) {
			t.Errorf("events file created with no resolvable agent: %q", rogEventLines(t, root))
		}
	})
}

func TestRemoteonlyGuard_AdmitsSilently(t *testing.T) {
	t.Run("every admit row, then a refuse row as positive control", func(t *testing.T) {
		root, agentDir := rogFactory(t)
		rogOn(t, root)
		mails := rrCaptureDegradedMail(t, nil)

		t.Chdir(agentDir)
		var bad []string
		for _, row := range rclAdmitRows {
			mk := func(cwd string) containmentPayload { return rogPayload(row, cwd) }
			twin := rogTwin(t, mk)
			if got := rogCore(t, mk(agentDir)); got != twin {
				bad = append(bad, fmt.Sprintf("%s %q: stdout %q, twin with no state file %q", row.tool, row.cmd, got, twin))
			}
		}
		if len(rclAdmitRows) == 0 {
			t.Fatal("rclAdmitRows is empty; the test would be vacuous")
		}
		rogReportRows(t, "admitted output differs from containment's own", bad, len(rclAdmitRows))
		if roExists(roEventsPath(root)) {
			t.Errorf("admitted calls wrote events (a guard-error is a defect here): %q", rogEventLines(t, root))
		}
		if len(*mails) != 0 {
			t.Errorf("admitted calls sent %d degraded mails, want 0", len(*mails))
		}

		out := rogCore(t, bashPayload("gh pr create", agentDir))
		rogWantDenied(t, "positive control gh pr create in the same fixture", out)
		rogWantRefusedLine(t, "positive control", nil, rogEventLines(t, root), "solver", remoteonlyRoutePRCreate)
	})

	t.Run("containment still informs with the mode on", func(t *testing.T) {
		worktreeRoot, _ := setupWorktreeContainmentEnv(t, "solver")
		factoryRoot := filepath.Dir(filepath.Dir(filepath.Dir(worktreeRoot)))
		t.Setenv("AF_ROOT", "")
		t.Chdir(worktreeRoot)
		rogOn(t, factoryRoot)
		beads := installContainmentRecorder(t)

		out := rogCore(t, bashPayload("cd /parent && touch x", worktreeRoot))
		if len(*beads) != 1 {
			t.Errorf("containment sent %d beads for an escape with the mode on, want 1", len(*beads))
		}
		if ctx := decodeAdditionalContext(t, out); !strings.Contains(ctx, "/parent") {
			t.Errorf("additionalContext %q does not name /parent", ctx)
		}

		control := rogCore(t, bashPayload("gh pr create", worktreeRoot))
		rogWantDenied(t, "positive control gh pr create in the worktree fixture", control)
		rogWantRefusedLine(t, "positive control in the worktree fixture", nil, rogEventLines(t, factoryRoot), "solver", remoteonlyRoutePRCreate)
	})

	t.Run("a Write payload is admitted unchanged", func(t *testing.T) {
		root, agentDir := rogFactory(t)
		rogOn(t, root)
		mk := func(cwd string) containmentPayload { return writePayload("Write", "notes.txt", cwd) }
		twin := rogTwin(t, mk)
		t.Chdir(agentDir)
		if got := rogCore(t, mk(agentDir)); got != twin {
			t.Errorf("Write: stdout %q, twin with no state file %q", got, twin)
		}
		if roExists(roEventsPath(root)) {
			t.Errorf("a Write payload wrote events: %q", rogEventLines(t, root))
		}
	})
}

func TestRemoteonlyGuard_SilentWhenOffOrAbsent(t *testing.T) {
	rows := append(append([]rclRow{}, rclRefuseRows...), rclAdmitRows...)
	for _, tc := range []struct{ name, state string }{
		{"off", "off\n"},
		{"absent", ""},
		{"unrecognised", "Yes\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, agentDir := rogFactory(t)
			if tc.state != "" {
				roWriteState(t, root, tc.state)
			}
			mails := rrCaptureDegradedMail(t, nil)

			t.Chdir(agentDir)
			var bad []string
			for _, row := range rows {
				mk := func(cwd string) containmentPayload { return rogPayload(row, cwd) }
				twin := rogTwin(t, mk)
				if got := rogCore(t, mk(agentDir)); got != twin {
					bad = append(bad, fmt.Sprintf("%s %q: stdout %q, twin %q", row.tool, row.cmd, got, twin))
				}
			}
			rogReportRows(t, "output differs from the no-state twin", bad, len(rows))
			if roExists(roEventsPath(root)) {
				t.Errorf("mode %s wrote events: %q", tc.name, rogEventLines(t, root))
			}
			if roExists(roMarkerPath(root)) || len(*mails) != 0 {
				t.Errorf("mode %s raised the degraded alarm (marker %v, %d mails)", tc.name, roExists(roMarkerPath(root)), len(*mails))
			}

			rogOn(t, root)
			out := rogCore(t, bashPayload("gh pr create", agentDir))
			rogWantDenied(t, "positive control after flipping the same fixture to on", out)
		})
	}

	t.Run("the state is read at the moment of action: on, off, on", func(t *testing.T) {
		root, agentDir := rogFactory(t)
		t.Chdir(agentDir)
		p := bashPayload("gh pr create", agentDir)

		rogOn(t, root)
		rogWantDenied(t, "first on", rogCore(t, p))
		afterOn := rogEventLines(t, root)
		rogWantRefusedLine(t, "first on", nil, afterOn, "solver", remoteonlyRoutePRCreate)

		roWriteState(t, root, "off\n")
		if out := rogCore(t, p); out != "" {
			t.Errorf("after off: stdout %q, want \"\"", out)
		}
		afterOff := rogEventLines(t, root)
		if len(afterOff) != len(afterOn) {
			t.Errorf("after off: events went from %d to %d lines, want unchanged", len(afterOn), len(afterOff))
		}

		rogOn(t, root)
		rogWantDenied(t, "second on", rogCore(t, p))
		rogWantRefusedLine(t, "second on", afterOff, rogEventLines(t, root), "solver", remoteonlyRoutePRCreate)
	})
}

func TestRemoteonlyGuard_UsesAFRootWhenCwdOutsideFactory(t *testing.T) {
	t.Run("AF_ROOT names a factory with the mode on and AF_ROLE is set", func(t *testing.T) {
		root, _ := rogFactory(t)
		rogOn(t, root)
		cwd := rogNoFactoryDir(t)
		t.Setenv("AF_ROOT", root)
		t.Setenv("AF_ROLE", "solver")

		rogWantDenied(t, "cwd outside, AF_ROOT set", rogCore(t, bashPayload("gh pr create", cwd)))
		rogWantRefusedLine(t, "AF_ROOT's events log", nil, rogEventLines(t, root), "solver", remoteonlyRoutePRCreate)
	})

	t.Run("AF_ROLE unset admits without a record", func(t *testing.T) {
		root, _ := rogFactory(t)
		rogOn(t, root)
		cwd := rogNoFactoryDir(t)
		t.Setenv("AF_ROOT", root)
		t.Setenv("AF_ROLE", "")

		if out := rogCore(t, bashPayload("gh pr create", cwd)); out != "" {
			t.Errorf("stdout = %q, want \"\": no agent resolves, so nothing is refused", out)
		}
		if roExists(roEventsPath(root)) {
			t.Errorf("events written with no resolvable agent: %q", rogEventLines(t, root))
		}
	})

	t.Run("AF_ROOT without .agentfactory admits without a record", func(t *testing.T) {
		cwd := rogNoFactoryDir(t)
		afRoot := t.TempDir()
		t.Setenv("AF_ROOT", afRoot)
		t.Setenv("AF_ROLE", "solver")

		if out := rogCore(t, bashPayload("gh pr create", cwd)); out != "" {
			t.Errorf("stdout = %q, want \"\"", out)
		}
		if roExists(filepath.Join(afRoot, ".agentfactory")) {
			t.Error("the guard created .agentfactory under an AF_ROOT that had none")
		}
	})

	t.Run("AF_ROOT whose .agentfactory is a regular file admits", func(t *testing.T) {
		cwd := rogNoFactoryDir(t)
		afRoot := t.TempDir()
		marker := filepath.Join(afRoot, ".agentfactory")
		writeFixtureFile(t, marker, "on\n")
		t.Setenv("AF_ROOT", afRoot)
		t.Setenv("AF_ROLE", "solver")

		if out := rogCore(t, bashPayload("gh pr create", cwd)); out != "" {
			t.Errorf("stdout = %q, want \"\": .agentfactory must be a directory", out)
		}
		if data, err := os.ReadFile(marker); err != nil || string(data) != "on\n" {
			t.Errorf("the regular file at .agentfactory changed: %q, %v", data, err)
		}
	})
}

// rogDenySiteFindings returns one finding per violated rule; each finding starts with a stable key
// so the self-test can tell which rule fired.
func rogDenySiteFindings(files []*ast.File) []string {
	funcs := map[string][]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Body != nil {
				funcs[fd.Name.Name] = append(funcs[fd.Name.Name], fd)
			}
		}
	}

	type denySite struct {
		call *ast.CallExpr
		fn   *ast.FuncDecl
	}
	var sites []denySite
	refs := 0
	for _, f := range files {
		declared := map[*ast.Ident]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			if vs, ok := n.(*ast.ValueSpec); ok {
				for _, name := range vs.Names {
					declared[name] = true
				}
			}
			return true
		})
		for _, d := range f.Decls {
			fd, _ := d.(*ast.FuncDecl)
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					if x.Name == "remoteonlyRefusal" && !declared[x] {
						refs++
					}
				case *ast.CallExpr:
					if rogCallName(x) == "emitDispatchDeny" && len(x.Args) == 2 {
						if id, ok := x.Args[1].(*ast.Ident); ok && id.Name == "remoteonlyRefusal" {
							sites = append(sites, denySite{x, fd})
						}
					}
				}
				return true
			})
		}
	}

	var findings []string
	if len(sites) != 1 {
		findings = append(findings, fmt.Sprintf("deny-count: %d calls emitDispatchDeny(_, remoteonlyRefusal) in non-test code, want exactly 1", len(sites)))
	}
	if refs != 1 {
		findings = append(findings, fmt.Sprintf("refusal-refs: remoteonlyRefusal is referenced %d times outside its declaration, want exactly 1 (the deny call's argument)", refs))
	}
	if len(sites) != 1 {
		return append(findings, "decision-function: no single deny site, so the mode read, the containment call and the RunE path cannot be checked")
	}
	deny := sites[0]
	if deny.fn == nil {
		return append(findings, "decision-function: the deny call is not inside a function declaration")
	}
	decide := deny.fn.Name.Name

	var stateReads, onCompares []token.Pos
	ast.Inspect(deny.fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if rogCallName(x) == "remoteonlyState" {
				stateReads = append(stateReads, x.Pos())
			}
		case *ast.BinaryExpr:
			if (x.Op == token.EQL || x.Op == token.NEQ) && (rogIsIdent(x.X, "remoteonlyStateOn") || rogIsIdent(x.Y, "remoteonlyStateOn")) {
				onCompares = append(onCompares, x.Pos())
			}
		case *ast.CaseClause:
			for _, e := range x.List {
				if rogIsIdent(e, "remoteonlyStateOn") {
					onCompares = append(onCompares, x.Pos())
				}
			}
		}
		return true
	})
	if len(stateReads) == 0 {
		findings = append(findings, fmt.Sprintf("state-read: %s, which holds the deny call, never calls remoteonlyState(", decide))
	}
	ordered := false
	for _, s := range stateReads {
		for _, c := range onCompares {
			if s < c && c < deny.call.Pos() {
				ordered = true
			}
		}
	}
	if !ordered {
		findings = append(findings, fmt.Sprintf("mode-read-order: in %s no comparison with remoteonlyStateOn sits after a remoteonlyState( call and before the deny call", decide))
	}

	if msg := rogContainmentCallsFirst(funcs["runContainmentCheckCore"], decide); msg != "" {
		findings = append(findings, "containment-first: "+msg)
	}
	if msg := rogRunEReaches(files, funcs, decide, 3); msg != "" {
		findings = append(findings, "runE-reach: "+msg)
	}
	return findings
}

func rogCallName(c *ast.CallExpr) string {
	if id, ok := c.Fun.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func rogIsIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func rogContainmentCallsFirst(cores []*ast.FuncDecl, decide string) string {
	if len(cores) != 1 {
		return fmt.Sprintf("found %d runContainmentCheckCore declarations, want 1", len(cores))
	}
	core := cores[0]
	var params []string
	for _, field := range core.Type.Params.List {
		for _, n := range field.Names {
			params = append(params, n.Name)
		}
	}
	if len(core.Body.List) == 0 {
		return "runContainmentCheckCore has an empty body"
	}
	ifs, ok := core.Body.List[0].(*ast.IfStmt)
	if !ok || ifs.Init != nil {
		return fmt.Sprintf("the first statement of runContainmentCheckCore is not `if %s(...) { return ... }`", decide)
	}
	call, ok := ifs.Cond.(*ast.CallExpr)
	if !ok || rogCallName(call) != decide {
		return fmt.Sprintf("the first statement's condition is not a call to %s", decide)
	}
	if len(call.Args) != len(params) {
		return fmt.Sprintf("%s is called with %d arguments, want runContainmentCheckCore's own %v", decide, len(call.Args), params)
	}
	for i, a := range call.Args {
		if !rogIsIdent(a, params[i]) {
			return fmt.Sprintf("argument %d of %s is not runContainmentCheckCore's parameter %s", i, decide, params[i])
		}
	}
	body := ifs.Body.List
	if len(body) == 0 {
		return fmt.Sprintf("the if around %s does not return", decide)
	}
	if _, ok := body[len(body)-1].(*ast.ReturnStmt); !ok {
		return fmt.Sprintf("the if around %s does not end in a return", decide)
	}
	return ""
}

// rogRunEReaches follows plain calls to package functions from remoteonlyGuardCmd's RunE and
// reports when decide is not called within maxDepth hops.
func rogRunEReaches(files []*ast.File, funcs map[string][]*ast.FuncDecl, decide string, maxDepth int) string {
	var starts []ast.Node
	addStart := func(e ast.Expr) {
		switch v := e.(type) {
		case *ast.FuncLit:
			starts = append(starts, v.Body)
		case *ast.Ident:
			for _, fd := range funcs[v.Name] {
				starts = append(starts, fd.Body)
			}
		}
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ValueSpec:
				for i, name := range x.Names {
					if name.Name != "remoteonlyGuardCmd" || i >= len(x.Values) {
						continue
					}
					v := x.Values[i]
					if u, ok := v.(*ast.UnaryExpr); ok {
						v = u.X
					}
					if lit, ok := v.(*ast.CompositeLit); ok {
						for _, el := range lit.Elts {
							if kv, ok := el.(*ast.KeyValueExpr); ok && rogIsIdent(kv.Key, "RunE") {
								addStart(kv.Value)
							}
						}
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "RunE" && rogIsIdent(sel.X, "remoteonlyGuardCmd") && i < len(x.Rhs) {
						addStart(x.Rhs[i])
					}
				}
			}
			return true
		})
	}
	if len(starts) == 0 {
		return "remoteonlyGuardCmd has no RunE"
	}
	seen := map[string]bool{}
	frontier := starts
	for depth := 1; depth <= maxDepth; depth++ {
		var next []ast.Node
		reached := false
		for _, body := range frontier {
			ast.Inspect(body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := rogCallName(c)
				if name == decide {
					reached = true
				}
				if name != "" && !seen[name] {
					seen[name] = true
					for _, fd := range funcs[name] {
						next = append(next, fd.Body)
					}
				}
				return true
			})
		}
		if reached {
			return ""
		}
		frontier = next
	}
	return fmt.Sprintf("remoteonlyGuardCmd's RunE does not call %s within %d calls", decide, maxDepth)
}

const rogSyntheticDecide = `func remoteonlyGuardDecide(out io.Writer, p containmentPayload) bool {
	root, ok := remoteonlyGuardRoot(p.Cwd)
	if !ok {
		return false
	}
	st, err := remoteonlyState(root)
	if err != nil || st != remoteonlyStateOn {
		return false
	}
	if remoteonlyGuardRoute(p) == "" {
		return false
	}
	emitDispatchDeny(out, remoteonlyRefusal)
	return true
}`

const rogSyntheticCore = `func runContainmentCheckCore(out io.Writer, p containmentPayload) error {
	if remoteonlyGuardDecide(out, p) {
		return nil
	}
	role := os.Getenv("AF_ROLE")
	_ = role
	return nil
}`

const rogSyntheticRunE = `var remoteonlyGuardCmd = &cobra.Command{
	Use:    "guard",
	Hidden: true,
	RunE:   runRemoteonlyGuard,
}

func runRemoteonlyGuard(cmd *cobra.Command, _ []string) error {
	p, ok := readGuardPayload(cmd)
	if !ok {
		remoteonlyGuardPayloadError()
		return nil
	}
	remoteonlyGuardDecide(cmd.OutOrStdout(), p)
	return nil
}`

func rogSyntheticSource(decide, core, runE, extra string) string {
	return "package p\n\nconst remoteonlyRefusal = \"refused\"\n\n" +
		"func dispatchAdmitDeny(out io.Writer, reason string) { emitDispatchDeny(out, reason) }\n\n" +
		decide + "\n\n" + core + "\n\n" + runE + "\n\n" + extra + "\n"
}

func TestRemoteonlyGuard_OneDenySiteBehindTheModeRead(t *testing.T) {
	mod := findModuleRoot(t)

	t.Run("analyser self-test", func(t *testing.T) {
		switchDecide := `func denyWhenRemoteonly(out io.Writer, p containmentPayload) bool {
	root, ok := remoteonlyGuardRoot(p.Cwd)
	if !ok {
		return false
	}
	switch st, _ := remoteonlyState(root); st {
	case remoteonlyStateOn:
		emitDispatchDeny(out, remoteonlyRefusal)
		return true
	}
	return false
}`
		switchCore := strings.ReplaceAll(rogSyntheticCore, "remoteonlyGuardDecide", "denyWhenRemoteonly")
		litRunE := `var remoteonlyGuardCmd = &cobra.Command{
	Use:    "guard",
	Hidden: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		guardStep1(cmd)
		return nil
	},
}

func guardStep1(cmd *cobra.Command) { guardStep2(cmd) }
func guardStep2(cmd *cobra.Command) { denyWhenRemoteonly(cmd.OutOrStdout(), containmentPayload{}) }`
		depth4RunE := `var remoteonlyGuardCmd = &cobra.Command{
	Use:  "guard",
	RunE: func(cmd *cobra.Command, _ []string) error { hop1(); return nil },
}

func hop1() { hop2() }
func hop2() { hop3() }
func hop3() { remoteonlyGuardDecide(nil, containmentPayload{}) }`

		cases := []struct {
			name string
			src  string
			want []string
		}{
			{"the specified shape passes", rogSyntheticSource(rogSyntheticDecide, rogSyntheticCore, rogSyntheticRunE, ""), nil},
			{"a renamed switch-based shape whose RunE reaches it on the 3rd call passes",
				rogSyntheticSource(switchDecide, switchCore, litRunE, ""), nil},
			{"two deny sites",
				rogSyntheticSource(rogSyntheticDecide, rogSyntheticCore, rogSyntheticRunE,
					"func other(out io.Writer) { emitDispatchDeny(out, remoteonlyRefusal) }"),
				[]string{"deny-count", "refusal-refs"}},
			{"the refusal laundered through a local",
				rogSyntheticSource(strings.Replace(rogSyntheticDecide, "emitDispatchDeny(out, remoteonlyRefusal)",
					"r := remoteonlyRefusal\n\temitDispatchDeny(out, r)", 1), rogSyntheticCore, rogSyntheticRunE, ""),
				[]string{"deny-count"}},
			{"a second reference to the refusal",
				rogSyntheticSource(rogSyntheticDecide, rogSyntheticCore, rogSyntheticRunE,
					"func leak() string { return remoteonlyRefusal }"),
				[]string{"refusal-refs"}},
			{"the deny before the state read",
				rogSyntheticSource(`func remoteonlyGuardDecide(out io.Writer, p containmentPayload) bool {
	emitDispatchDeny(out, remoteonlyRefusal)
	st, _ := remoteonlyState(p.Cwd)
	return st == remoteonlyStateOn
}`, rogSyntheticCore, rogSyntheticRunE, ""),
				[]string{"mode-read-order"}},
			{"no state read at all",
				rogSyntheticSource(`func remoteonlyGuardDecide(out io.Writer, p containmentPayload) bool {
	if p.Cwd == "" {
		return false
	}
	emitDispatchDeny(out, remoteonlyRefusal)
	return true
}`, rogSyntheticCore, rogSyntheticRunE, ""),
				[]string{"state-read", "mode-read-order"}},
			{"the state compared with off, never on",
				rogSyntheticSource(strings.ReplaceAll(rogSyntheticDecide, "st != remoteonlyStateOn", "st == remoteonlyStateOff"),
					rogSyntheticCore, rogSyntheticRunE, ""),
				[]string{"mode-read-order"}},
			{"containment does not call the decision first",
				rogSyntheticSource(rogSyntheticDecide, `func runContainmentCheckCore(out io.Writer, p containmentPayload) error {
	role := os.Getenv("AF_ROLE")
	if remoteonlyGuardDecide(out, p) {
		return nil
	}
	_ = role
	return nil
}`, rogSyntheticRunE, ""),
				[]string{"containment-first"}},
			{"containment's first if does not return",
				rogSyntheticSource(rogSyntheticDecide, `func runContainmentCheckCore(out io.Writer, p containmentPayload) error {
	if remoteonlyGuardDecide(out, p) {
		log("denied")
	}
	return nil
}`, rogSyntheticRunE, ""),
				[]string{"containment-first"}},
			{"the deny written directly in containment",
				rogSyntheticSource("", `func runContainmentCheckCore(out io.Writer, p containmentPayload) error {
	if st, _ := remoteonlyState(p.Cwd); st == remoteonlyStateOn {
		emitDispatchDeny(out, remoteonlyRefusal)
		return nil
	}
	return nil
}`, strings.ReplaceAll(rogSyntheticRunE, "remoteonlyGuardDecide", "runContainmentCheckCore"), ""),
				[]string{"containment-first"}},
			{"RunE never reaches the decision",
				rogSyntheticSource(rogSyntheticDecide, rogSyntheticCore, `var remoteonlyGuardCmd = &cobra.Command{
	Use:  "guard",
	RunE: func(*cobra.Command, []string) error { return nil },
}`, ""),
				[]string{"runE-reach"}},
			{"RunE reaches the decision only on the 4th call",
				rogSyntheticSource(rogSyntheticDecide, rogSyntheticCore, depth4RunE, ""),
				[]string{"runE-reach"}},
		}
		for _, tc := range cases {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "synthetic.go", tc.src, 0)
			if err != nil {
				t.Fatalf("%s: parse synthetic source: %v\n%s", tc.name, err, tc.src)
			}
			got := rogDenySiteFindings([]*ast.File{f})
			if tc.want == nil {
				if len(got) != 0 {
					t.Errorf("%s: analyser flagged a correct shape:\n  %s", tc.name, strings.Join(got, "\n  "))
				}
				continue
			}
			for _, key := range tc.want {
				found := false
				for _, g := range got {
					if strings.HasPrefix(g, key+":") {
						found = true
					}
				}
				if !found {
					t.Errorf("%s: analyser did not flag %s; findings:\n  %s", tc.name, key, strings.Join(got, "\n  "))
				}
			}
		}
	})

	t.Run("the package", func(t *testing.T) {
		dir := filepath.Join(mod, "internal", "cmd")
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		var files []*ast.File
		for _, p := range paths {
			if strings.HasSuffix(p, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", p, err)
			}
			files = append(files, f)
		}
		if len(files) == 0 {
			t.Fatalf("no non-test Go files under %s; the scan is broken", dir)
		}
		for _, finding := range rogDenySiteFindings(files) {
			t.Error(finding)
		}
	})
}

const (
	rogbAgent     = "solver"
	rogbRefuseCmd = "gh pr create --title t --body b"
	rogbLexCmd    = "gh pr create 'oops"
	rogbMCPCreate = "mcp__github__create_pull_request"
)

// rogbFactory clears every env var that could name an agent or a root, so identity and root come
// from the payload's path alone, and proves the agent dir resolves to the temp factory, never the
// live one that encloses the test binary.
func rogbFactory(t *testing.T) (root, agentDir string) {
	t.Helper()
	for _, k := range []string{"AF_ROOT", "AF_ROLE", "AF_WORKTREE", "AF_WORKTREE_ID"} {
		t.Setenv(k, "")
	}
	raw, _ := setupFactoryFixture(t, rogbAgent)
	root, err := filepath.EvalSymlinks(raw)
	if err != nil {
		t.Fatal(err)
	}
	agentDir = filepath.Join(root, ".agentfactory", "agents", rogbAgent)
	if got, err := resolveInvokerRootWarn(agentDir, io.Discard); err != nil || got != root {
		t.Fatalf("fixture agent dir resolves to %q (err %v), want the temp factory %q", got, err, root)
	}
	return root, agentDir
}

func rogbOn(t *testing.T, root string) {
	t.Helper()
	roWriteState(t, root, "on\n")
}

// rogbEnter is required before anything that resolves the root through getWd(): without it the
// invalid-payload path would resolve the live factory from the package directory.
func rogbEnter(t *testing.T, root, dir string) {
	t.Helper()
	t.Chdir(dir)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolveInvokerRootWarn(wd, io.Discard); err != nil || got != root {
		t.Fatalf("cwd %q resolves to %q (err %v), want the temp factory %q", wd, got, err, root)
	}
}

func rogbNoFactoryDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolveInvokerRootWarn(dir, io.Discard); err == nil {
		t.Fatalf("%q resolves to factory %q; the unresolvable-root case would be vacuous", dir, got)
	}
	return dir
}

// rogbStdin swaps os.Stdin for a regular file and never calls SetIn, so the test holds whether
// the reader under test uses os.Stdin or cmd.InOrStdin().
func rogbStdin(t *testing.T, raw []byte) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	orig := os.Stdin
	os.Stdin = f
	t.Cleanup(func() {
		os.Stdin = orig
		_ = f.Close()
	})
}

func rogbStdinDevNull(t *testing.T) {
	t.Helper()
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	st, err := f.Stat()
	if err != nil || st.Mode()&os.ModeCharDevice == 0 {
		_ = f.Close()
		t.Fatalf("%s is not a character device here (mode %v, err %v); the terminal-stdin case cannot be built", os.DevNull, st, err)
	}
	orig := os.Stdin
	os.Stdin = f
	t.Cleanup(func() {
		os.Stdin = orig
		_ = f.Close()
	})
}

// rogbCapture returns what fn wrote to its writer and to os.Stdout together, so output sent to
// either destination is seen.
func rogbCapture(t *testing.T, fn func(out io.Writer)) string {
	t.Helper()
	var buf bytes.Buffer
	captured := captureStdout(t, func() { fn(&buf) })
	return buf.String() + captured
}

func rogbCore(t *testing.T, p containmentPayload) string {
	t.Helper()
	var err error
	out := rogbCapture(t, func(w io.Writer) { err = runContainmentCheckCore(w, p) })
	if err != nil {
		t.Errorf("runContainmentCheckCore = %v, want nil on every path", err)
	}
	return out
}

func rogbContainmentCheck(t *testing.T) string {
	t.Helper()
	var err error
	out := rogbCapture(t, func(w io.Writer) {
		c := &cobra.Command{}
		c.SetOut(w)
		err = runContainmentCheck(c, nil)
	})
	if err != nil {
		t.Errorf("runContainmentCheck = %v, want nil on every path", err)
	}
	return out
}

func rogbGuardRunE(t *testing.T) string {
	t.Helper()
	if remoteonlyGuardCmd.RunE == nil {
		t.Fatal("remoteonlyGuardCmd.RunE is nil")
	}
	var err error
	out := rogbCapture(t, func(w io.Writer) {
		c := &cobra.Command{}
		c.SetOut(w)
		err = remoteonlyGuardCmd.RunE(c, nil)
	})
	if err != nil {
		t.Errorf("remoteonlyGuardCmd.RunE = %v, want nil on every path", err)
	}
	return out
}

// rogbTwinCore is the same call against a factory with no state file: what containment alone writes.
func rogbTwinCore(t *testing.T, mk func(root, agentDir string) containmentPayload) string {
	t.Helper()
	root, agentDir := rogbFactory(t)
	return rogbCore(t, mk(root, agentDir))
}

func rogbTwinStdin(t *testing.T, raw []byte) string {
	t.Helper()
	root, agentDir := rogbFactory(t)
	rogbEnter(t, root, agentDir)
	rogbStdin(t, raw)
	return rogbContainmentCheck(t)
}

func rogbPanicClassifier(t *testing.T) {
	t.Helper()
	orig := remoteonlyGuardClassify
	remoteonlyGuardClassify = func(string, string) (string, error) { panic("rogb: forced classifier panic") }
	t.Cleanup(func() { remoteonlyGuardClassify = orig })
}

func rogbEvents(t *testing.T, root string) []string {
	t.Helper()
	data, err := os.ReadFile(roEventsPath(root))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read events log: %v", err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func rogbAssertEvents(t *testing.T, root string, kind remoteonlyEventKind, field string, n int) {
	t.Helper()
	lines := rogbEvents(t, root)
	if len(lines) != n {
		t.Errorf("events log = %q, want exactly %d line(s) %q", lines, n, string(kind)+" "+rogbAgent+" "+field)
		return
	}
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) != 4 {
			t.Errorf("event line %q has %d fields, want 4", l, len(f))
			continue
		}
		if _, err := time.Parse(time.RFC3339Nano, f[0]); err != nil {
			t.Errorf("event line %q: timestamp: %v", l, err)
		}
		if want := []string{string(kind), rogbAgent, field}; !reflect.DeepEqual(f[1:], want) {
			t.Errorf("event line %q, want fields %q", l, want)
		}
	}
}

func rogbAssertNoEvents(t *testing.T, root string) {
	t.Helper()
	if roExists(roEventsPath(root)) {
		t.Errorf("events log was created: %q", rogbEvents(t, root))
	}
}

func rogbAssertMails(t *testing.T, mails *[]rrMail, root string, n int) {
	t.Helper()
	if len(*mails) != n {
		t.Errorf("degraded mails = %d, want %d", len(*mails), n)
		return
	}
	for _, m := range *mails {
		if m.root != root || m.to != remoteonlyDegradedRecipient {
			t.Errorf("degraded mail went to %q in %q, want %q in %q", m.to, m.root, remoteonlyDegradedRecipient, root)
		}
	}
}

func rogbWantDeny() string {
	var want bytes.Buffer
	emitDispatchDeny(&want, remoteonlyRefusal)
	return want.String()
}

func rogbAssertDeny(t *testing.T, got string) {
	t.Helper()
	if got == rogbWantDeny() {
		return
	}
	var doc struct {
		HookSpecificOutput struct {
			HookEventName            string `json:"hookEventName"`
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	err := json.Unmarshal([]byte(got), &doc)
	t.Errorf("stdout is not the remote-only deny document:\n got %q\nwant %q\n(decode err %v, decision %q, reason matches %v)",
		got, rogbWantDeny(), err, doc.HookSpecificOutput.PermissionDecision,
		doc.HookSpecificOutput.PermissionDecisionReason == remoteonlyRefusal)
}

func rogbMCPPayload(t *testing.T, tool, cwd string) []byte {
	t.Helper()
	doc := map[string]any{"tool_name": tool, "tool_input": map[string]any{}}
	if cwd != "" {
		doc["cwd"] = cwd
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func rogbAssertNotClassified(t *testing.T, tool, command string) {
	t.Helper()
	if route, err := classifyRemoteonly(tool, command); err != nil || route != "" {
		t.Fatalf("classifyRemoteonly(%q, %q) = (%q, %v), want an admit; the fixture is wrong", tool, command, route, err)
	}
}

func TestRemoteonlyGuard_FailOpenRecordsGuardError(t *testing.T) {
	stdinCase := func(t *testing.T, raw []byte) {
		twin := rogbTwinStdin(t, raw)
		root, agentDir := rogbFactory(t)
		rogbOn(t, root)
		mails := rrCaptureDegradedMail(t, nil)
		rogbEnter(t, root, agentDir)
		rogbStdin(t, raw)

		out := rogbContainmentCheck(t)
		if out != "" || out != twin {
			t.Errorf("stdout = %q, want empty and equal to the no-state twin %q", out, twin)
		}
		rogbAssertEvents(t, root, remoteonlyEventGuardError, "payload", 1)
		rogbAssertMails(t, mails, root, 1)
	}

	t.Run("(1) non-JSON stdin through containment-check records payload", func(t *testing.T) {
		stdinCase(t, []byte("this is not a hook payload"))
	})

	t.Run("(2) unbalanced quote records lex", func(t *testing.T) {
		if _, err := classifyRemoteonly("Bash", rogbLexCmd); err == nil {
			t.Fatalf("classifyRemoteonly(Bash, %q) succeeded; the lex case needs a classifier error", rogbLexCmd)
		}
		twin := rogbTwinCore(t, func(_, a string) containmentPayload { return bashPayload(rogbLexCmd, a) })
		root, agentDir := rogbFactory(t)
		rogbOn(t, root)
		mails := rrCaptureDegradedMail(t, nil)
		rogbEnter(t, root, agentDir)

		if out := rogbCore(t, bashPayload(rogbLexCmd, agentDir)); out != twin {
			t.Errorf("stdout = %q, want the no-state twin %q", out, twin)
		}
		rogbAssertEvents(t, root, remoteonlyEventGuardError, "lex", 1)
		rogbAssertMails(t, mails, root, 1)
	})

	t.Run("(3) unreadable state records state before classifying an admit command", func(t *testing.T) {
		rogbAssertNotClassified(t, "Bash", "git push")
		twin := rogbTwinCore(t, func(_, a string) containmentPayload { return bashPayload("git push", a) })
		root, agentDir := rogbFactory(t)
		roMkdirState(t, root)
		if st, _ := remoteonlyState(root); st != remoteonlyStateUnreadable {
			t.Fatalf("remoteonlyState with a directory at the state path = %q, want %q", st, remoteonlyStateUnreadable)
		}
		mails := rrCaptureDegradedMail(t, nil)
		rogbEnter(t, root, agentDir)

		if out := rogbCore(t, bashPayload("git push", agentDir)); out != twin {
			t.Errorf("stdout = %q, want the no-state twin %q", out, twin)
		}
		rogbAssertEvents(t, root, remoteonlyEventGuardError, "state", 1)
		rogbAssertMails(t, mails, root, 1)
	})

	t.Run("(4) classifier panic is recovered and records lex", func(t *testing.T) {
		if route, err := classifyRemoteonly("Bash", rogbRefuseCmd); err != nil || route != remoteonlyRoutePRCreate {
			t.Fatalf("classifyRemoteonly(Bash, %q) = (%q, %v), want pr-create; a guard bypassing the seam must be visible as a deny",
				rogbRefuseCmd, route, err)
		}
		twin := rogbTwinCore(t, func(_, a string) containmentPayload { return bashPayload(rogbRefuseCmd, a) })
		root, agentDir := rogbFactory(t)
		rogbOn(t, root)
		mails := rrCaptureDegradedMail(t, nil)
		rogbEnter(t, root, agentDir)
		rogbPanicClassifier(t)

		var panicked any
		var err error
		out := rogbCapture(t, func(w io.Writer) {
			defer func() { panicked = recover() }()
			err = runContainmentCheckCore(w, bashPayload(rogbRefuseCmd, agentDir))
		})
		if panicked != nil {
			t.Errorf("the classifier panic escaped the guard: %v", panicked)
		}
		if err != nil {
			t.Errorf("runContainmentCheckCore = %v, want nil", err)
		}
		if out != twin {
			t.Errorf("stdout = %q, want the no-state twin %q (a panic must admit)", out, twin)
		}
		rogbAssertEvents(t, root, remoteonlyEventGuardError, "lex", 1)
		rogbAssertMails(t, mails, root, 1)
	})

	t.Run("(5) unresolvable root with no AF_ROOT records nothing anywhere", func(t *testing.T) {
		dir := rogbNoFactoryDir(t)
		decoy, decoyAgent := rogbFactory(t)
		mails := rrCaptureDegradedMail(t, nil)
		t.Chdir(dir)
		twin := rogbCore(t, bashPayload(rogbRefuseCmd, dir))
		rogbOn(t, decoy)

		if out := rogbCore(t, bashPayload(rogbRefuseCmd, dir)); out != twin {
			t.Errorf("stdout = %q, want the no-state twin %q", out, twin)
		}
		rogbAssertNoEvents(t, decoy)
		if roExists(filepath.Join(dir, ".agentfactory")) {
			t.Errorf("the guard created %s in a directory no factory encloses", filepath.Join(dir, ".agentfactory"))
		}
		rogbAssertMails(t, mails, decoy, 0)

		t.Log("positive control: the same command from the mode-on factory's agent dir is refused there")
		rogbAssertDeny(t, rogbCore(t, bashPayload(rogbRefuseCmd, decoyAgent)))
		rogbAssertEvents(t, decoy, remoteonlyEventRefused, remoteonlyRoutePRCreate, 1)
	})

	t.Run("(6) the first guard-error mails once and the second does not", func(t *testing.T) {
		root, agentDir := rogbFactory(t)
		rogbOn(t, root)
		mails := rrCaptureDegradedMail(t, nil)
		rogbEnter(t, root, agentDir)

		rogbCore(t, bashPayload(rogbLexCmd, agentDir))
		rogbCore(t, bashPayload(rogbLexCmd, agentDir))
		rogbAssertEvents(t, root, remoteonlyEventGuardError, "lex", 2)
		rogbAssertMails(t, mails, root, 1)
	})

	t.Run("(7) Bash tool_input without a decodable string command records payload", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			input json.RawMessage
		}{
			{"command is a number", json.RawMessage(`{"command":5}`)},
			{"tool_input is not JSON", json.RawMessage(`{bad`)},
			{"command absent", json.RawMessage(`{}`)},
			{"command null", json.RawMessage(`{"command":null}`)},
			{"tool_input missing", nil},
			{"tool_input null", json.RawMessage(`null`)},
			{"tool_input an array", json.RawMessage(`[]`)},
			{"tool_input a string", json.RawMessage(`"gh pr create"`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mk := func(_, a string) containmentPayload {
					return containmentPayload{ToolName: "Bash", ToolInput: tc.input, Cwd: a}
				}
				twin := rogbTwinCore(t, mk)
				root, agentDir := rogbFactory(t)
				rogbOn(t, root)
				mails := rrCaptureDegradedMail(t, nil)
				rogbEnter(t, root, agentDir)

				if out := rogbCore(t, mk(root, agentDir)); out != twin {
					t.Errorf("stdout = %q, want the no-state twin %q", out, twin)
				}
				rogbAssertEvents(t, root, remoteonlyEventGuardError, "payload", 1)
				rogbAssertMails(t, mails, root, 1)
			})
		}

		t.Run("an empty string command is a silent admit", func(t *testing.T) {
			rogbAssertNotClassified(t, "Bash", "")
			mk := func(_, a string) containmentPayload {
				return containmentPayload{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":""}`), Cwd: a}
			}
			twin := rogbTwinCore(t, mk)
			root, agentDir := rogbFactory(t)
			rogbOn(t, root)
			mails := rrCaptureDegradedMail(t, nil)
			rogbEnter(t, root, agentDir)

			if out := rogbCore(t, mk(root, agentDir)); out != twin {
				t.Errorf("stdout = %q, want the no-state twin %q", out, twin)
			}
			rogbAssertNoEvents(t, root)
			rogbAssertMails(t, mails, root, 0)

			t.Log("positive control: a non-string command in the same fixture is recorded")
			rogbCore(t, containmentPayload{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":5}`), Cwd: agentDir})
			rogbAssertEvents(t, root, remoteonlyEventGuardError, "payload", 1)
		})
	})

	t.Run("(8) a guard-error with no resolvable agent is not recorded", func(t *testing.T) {
		twin := rogbTwinCore(t, func(r, _ string) containmentPayload { return bashPayload(rogbLexCmd, r) })
		root, _ := rogbFactory(t)
		rogbOn(t, root)
		mails := rrCaptureDegradedMail(t, nil)
		rogbEnter(t, root, root)
		if agent, err := resolveAgentName(root, root); err == nil {
			t.Fatalf("resolveAgentName(root, root) = %q, want an error; the no-agent case would be vacuous", agent)
		}

		if out := rogbCore(t, bashPayload(rogbLexCmd, root)); out != twin {
			t.Errorf("stdout = %q, want the no-state twin %q", out, twin)
		}
		rogbAssertNoEvents(t, root)
		rogbAssertMails(t, mails, root, 0)

		t.Log("positive control: with AF_ROLE naming the agent, the same call is recorded")
		t.Setenv("AF_ROLE", rogbAgent)
		rogbCore(t, bashPayload(rogbLexCmd, root))
		rogbAssertEvents(t, root, remoteonlyEventGuardError, "lex", 1)
		rogbAssertMails(t, mails, root, 1)
	})

	t.Run("(9) empty piped stdin records payload", func(t *testing.T) {
		stdinCase(t, nil)
	})

	t.Run("(9b) whitespace-only piped stdin records payload", func(t *testing.T) {
		stdinCase(t, []byte(" \n\t \n"))
	})

	t.Run("(9c) a character-device stdin stays silent", func(t *testing.T) {
		root, agentDir := rogbFactory(t)
		rogbOn(t, root)
		mails := rrCaptureDegradedMail(t, nil)
		rogbEnter(t, root, agentDir)
		rogbStdinDevNull(t)

		if out := rogbContainmentCheck(t); out != "" {
			t.Errorf("stdout = %q, want empty", out)
		}
		rogbAssertNoEvents(t, root)
		rogbAssertMails(t, mails, root, 0)

		t.Log("positive control: an empty pipe in the same fixture is recorded")
		rogbStdin(t, nil)
		rogbContainmentCheck(t)
		rogbAssertEvents(t, root, remoteonlyEventGuardError, "payload", 1)
	})
}

func TestRemoteonlyGuard_MCPCreateRoute(t *testing.T) {
	refused := func(t *testing.T, tool string, withCwd bool) {
		root, agentDir := rogbFactory(t)
		rogbOn(t, root)
		mails := rrCaptureDegradedMail(t, nil)
		rogbEnter(t, root, agentDir)
		cwd := ""
		if withCwd {
			cwd = agentDir
		}
		rogbStdin(t, rogbMCPPayload(t, tool, cwd))

		rogbAssertDeny(t, rogbGuardRunE(t))
		rogbAssertEvents(t, root, remoteonlyEventRefused, remoteonlyRouteMCPCreate, 1)
		rogbAssertMails(t, mails, root, 0)
	}

	for _, tool := range []string{rogbMCPCreate, "mcp__plugin_gh_github__create_pull_request"} {
		t.Run("refused "+tool, func(t *testing.T) { refused(t, tool, true) })
	}

	t.Run("refused with an empty payload cwd, taken from the working directory", func(t *testing.T) {
		refused(t, rogbMCPCreate, false)
	})

	for _, tool := range []string{"mcp__github__create_pull_request_review", "BashOutput"} {
		t.Run("admitted "+tool, func(t *testing.T) {
			rogbAssertNotClassified(t, tool, "")
			root, agentDir := rogbFactory(t)
			rogbOn(t, root)
			mails := rrCaptureDegradedMail(t, nil)
			rogbEnter(t, root, agentDir)
			rogbStdin(t, rogbMCPPayload(t, tool, agentDir))

			if out := rogbGuardRunE(t); out != "" {
				t.Errorf("stdout = %q, want empty", out)
			}
			rogbAssertNoEvents(t, root)
			rogbAssertMails(t, mails, root, 0)

			t.Log("positive control: the create tool in the same fixture is refused")
			rogbStdin(t, rogbMCPPayload(t, rogbMCPCreate, agentDir))
			rogbAssertDeny(t, rogbGuardRunE(t))
			rogbAssertEvents(t, root, remoteonlyEventRefused, remoteonlyRouteMCPCreate, 1)
		})
	}
}

func TestRemoteonlyGuardCommandIsHidden(t *testing.T) {
	if !remoteonlyGuardCmd.Hidden {
		t.Error("remoteonlyGuardCmd.Hidden = false, want true")
	}
	if p := remoteonlyGuardCmd.Parent(); p != remoteonlyCmd {
		name := "<nil>"
		if p != nil {
			name = p.CommandPath()
		}
		t.Errorf("remoteonlyGuardCmd.Parent() = %s, want af remoteonly", name)
	}
	if c, rest, err := rootCmd.Find([]string{"remoteonly", "guard"}); err != nil || c != remoteonlyGuardCmd {
		t.Errorf("rootCmd.Find(remoteonly guard) = %q with args %q (err %v), want the guard command", c.CommandPath(), rest, err)
	}

	if usage := remoteonlyCmd.UsageString(); strings.Contains(usage, "guard") {
		t.Errorf("af remoteonly usage lists the guard:\n%s", usage)
	}
	t.Run("usage would list a visible child", func(t *testing.T) {
		probe := &cobra.Command{Use: "rogbvisible", Short: "probe", Run: func(*cobra.Command, []string) {}}
		remoteonlyCmd.AddCommand(probe)
		t.Cleanup(func() { remoteonlyCmd.RemoveCommand(probe) })
		if usage := remoteonlyCmd.UsageString(); !strings.Contains(usage, "rogbvisible") {
			t.Errorf("usage omits a visible child, so the hidden check above proves nothing:\n%s", usage)
		}
	})

	if err := remoteonlyCmd.ValidateArgs([]string{"of"}); err == nil || !strings.Contains(err.Error(), `invalid argument "of" for "af remoteonly"`) {
		t.Errorf("ValidateArgs([of]) = %v, want cobra's invalid-argument error with the child present", err)
	}

	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"empty stdin", nil},
		{"non-JSON stdin", []byte("not json")},
		{"refused payload", rogbMCPPayload(t, rogbMCPCreate, "")},
	} {
		t.Run("RunE returns nil for "+tc.name, func(t *testing.T) {
			root, agentDir := rogbFactory(t)
			rogbOn(t, root)
			rrCaptureDegradedMail(t, nil)
			rogbEnter(t, root, agentDir)
			rogbStdin(t, tc.raw)
			rogbGuardRunE(t)
		})
	}
}

type rogPanicWriter struct{}

func (rogPanicWriter) Write([]byte) (int, error) { panic("forced writer panic") }

// TestRemoteonlyGuard_PanicOutsideTheClassifierAdmits pins that a panic anywhere on the decision path, not only in
// the classifier, admits: the guard runs on every Bash call, and an escaping panic exits 2, which blocks the call.
func TestRemoteonlyGuard_PanicOutsideTheClassifierAdmits(t *testing.T) {
	root, agentDir := rogFactory(t)
	rogOn(t, root)
	var denied bool
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("a panic at the deny write escaped the decision function: %v", r)
			}
		}()
		denied = remoteonlyGuardDecide(rogPanicWriter{}, bashPayload("gh pr create --title t --body b", agentDir))
	}()
	if denied {
		t.Error("remoteonlyGuardDecide reported a deny although writing it panicked")
	}
	lines := rogEventLines(t, root)
	var panics int
	for _, l := range lines {
		if strings.HasSuffix(l, " guard-error solver panic") {
			panics++
		}
	}
	if panics != 1 {
		t.Errorf("events log = %q, want exactly one guard-error solver panic line recording the admitted call", lines)
	}
}

// A refusal the events log cannot hold must admit: af remoteonly status counts refusals from that log,
// so a deny it cannot show would be a refusal the operator never hears of.
func TestRemoteonlyGuard_UnrecordableRefusalAdmits(t *testing.T) {
	if route, err := classifyRemoteonly("Bash", rogbRefuseCmd); err != nil || route != remoteonlyRoutePRCreate {
		t.Fatalf("classifyRemoteonly(Bash, %q) = (%q, %v), want pr-create; only the append may stand between this call and a deny",
			rogbRefuseCmd, route, err)
	}

	// A directory at the log path fails the append for every uid; a read-only file would not stop root.
	unwritableLog := func(t *testing.T) (root, agentDir string, mails *[]rrMail) {
		t.Helper()
		root, agentDir = rogbFactory(t)
		rogbOn(t, root)
		mails = rrCaptureDegradedMail(t, nil)
		rogbEnter(t, root, agentDir)
		if err := os.Mkdir(roEventsPath(root), 0o755); err != nil {
			t.Fatal(err)
		}
		return root, agentDir, mails
	}
	assertNothingRecorded := func(t *testing.T, root string, mails *[]rrMail) {
		t.Helper()
		entries, err := os.ReadDir(roEventsPath(root))
		if err != nil || len(entries) != 0 {
			t.Errorf("the events log path is no longer the empty directory the fixture made (entries %v, err %v)", entries, err)
		}
		rogbAssertMails(t, mails, root, 0)
	}

	t.Run("Bash through containment-check", func(t *testing.T) {
		root, agentDir, mails := unwritableLog(t)

		if out := rogbCore(t, bashPayload(rogbRefuseCmd, agentDir)); out != "" {
			t.Errorf("stdout = %q, want empty: a refusal that was not recorded must not be emitted", out)
		}
		var decision strings.Builder
		if remoteonlyGuardDecide(&decision, bashPayload(rogbRefuseCmd, agentDir)) {
			t.Errorf("remoteonlyGuardDecide reported a deny although the refused line could not be appended (wrote %q)", decision.String())
		}
		assertNothingRecorded(t, root, mails)
	})

	t.Run("MCP create through the guard command", func(t *testing.T) {
		root, agentDir, mails := unwritableLog(t)
		rogbStdin(t, rogbMCPPayload(t, rogbMCPCreate, agentDir))

		if out := rogbGuardRunE(t); out != "" {
			t.Errorf("stdout = %q, want empty: a refusal that was not recorded must not be emitted", out)
		}
		assertNothingRecorded(t, root, mails)
	})

	t.Run("positive control: with a writable log the same calls are refused", func(t *testing.T) {
		root, agentDir := rogbFactory(t)
		rogbOn(t, root)
		rogbEnter(t, root, agentDir)

		rogbAssertDeny(t, rogbCore(t, bashPayload(rogbRefuseCmd, agentDir)))
		rogbStdin(t, rogbMCPPayload(t, rogbMCPCreate, agentDir))
		rogbAssertDeny(t, rogbGuardRunE(t))
	})
}

// A payload that does not decode is recorded only once the mode reads on: with it off, absent or
// unrecognised the guard must leave no trace, because the first guard-error mails the manager.
func TestRemoteonlyGuard_MalformedPayloadSilentWhenNotOn(t *testing.T) {
	const malformed = "this is not a hook payload"
	carriers := []struct {
		name string
		run  func(t *testing.T) string
	}{
		{"containment-check", rogbContainmentCheck},
		{"af remoteonly guard", rogbGuardRunE},
	}
	for _, mode := range []struct{ name, state string }{
		{"off", "off\n"},
		{"absent", ""},
		{"unrecognised", "Yes\n"},
	} {
		for _, carrier := range carriers {
			t.Run(mode.name+" through "+carrier.name, func(t *testing.T) {
				root, agentDir := rogbFactory(t)
				if mode.state != "" {
					roWriteState(t, root, mode.state)
				}
				if st, _ := remoteonlyState(root); st == remoteonlyStateOn || st == remoteonlyStateUnreadable {
					t.Fatalf("remoteonlyState = %q; the fixture must leave the mode readable and not on", st)
				}
				mails := rrCaptureDegradedMail(t, nil)
				rogbEnter(t, root, agentDir)
				rogbStdin(t, []byte(malformed))

				if out := carrier.run(t); out != "" {
					t.Errorf("stdout = %q, want empty", out)
				}
				rogbAssertNoEvents(t, root)
				if roExists(roMarkerPath(root)) {
					t.Errorf("mode %s raised the degraded marker %s", mode.name, roMarkerPath(root))
				}
				rogbAssertMails(t, mails, root, 0)

				t.Log("positive control: the same payload in the same fixture is recorded once the mode is on")
				rogbOn(t, root)
				rogbStdin(t, []byte(malformed))
				carrier.run(t)
				rogbAssertEvents(t, root, remoteonlyEventGuardError, "payload", 1)
				rogbAssertMails(t, mails, root, 1)
			})
		}
	}
}

// With the mode off or absent the decision returns before it calls anything that could panic, so the
// one panic that can happen before the mode reads on is the degraded-mail send behind an unreadable
// state. It must admit without recording a panic: only a mode that read on makes the admit worth showing.
func TestRemoteonlyGuard_PanicBeforeTheModeReadsOnIsNotRecorded(t *testing.T) {
	rogbAssertNotClassified(t, "Bash", "git push")
	root, agentDir := rogbFactory(t)
	roMkdirState(t, root)
	if st, _ := remoteonlyState(root); st != remoteonlyStateUnreadable {
		t.Fatalf("remoteonlyState with a directory at the state path = %q, want %q", st, remoteonlyStateUnreadable)
	}
	rogbEnter(t, root, agentDir)
	sends := 0
	orig := sendRemoteonlyDegradedMail
	sendRemoteonlyDegradedMail = func(string, string, string, string) error {
		sends++
		panic("rogb: forced degraded-mail panic")
	}
	t.Cleanup(func() { sendRemoteonlyDegradedMail = orig })

	var denied bool
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("the degraded-mail panic escaped the decision function: %v", r)
			}
		}()
		denied = remoteonlyGuardDecide(&strings.Builder{}, bashPayload("git push", agentDir))
	}()
	if sends != 1 {
		t.Fatalf("the degraded-mail seam ran %d times, want 1; the panic this test is about never happened", sends)
	}
	if denied {
		t.Error("remoteonlyGuardDecide reported a deny for an admit command")
	}
	rogbAssertEvents(t, root, remoteonlyEventGuardError, "state", 1)
}
