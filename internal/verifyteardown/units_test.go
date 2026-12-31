//go:build verifyteardown && linux

package verifyteardown

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	unitStage = "/vt/r1/s2"
	unitF1    = "/vt/r1/s2/F1"
	unitF2    = "/vt/r1/s2/F2"
	unitRev   = "0123456789abcdef0123456789abcdef01234567"
	unitUID   = 1000
)

func cellsWhere(keep func(cell) bool) []cell {
	var out []cell
	for _, c := range cellTable() {
		if keep(c) {
			out = append(out, c)
		}
	}
	return out
}

func cellByID(t *testing.T, stage, id string) cell {
	t.Helper()
	for _, c := range cellTable() {
		if c.Stage == stage && c.ID == id {
			return c
		}
	}
	t.Fatalf("cellTable() has no %s row %q", stage, id)
	return cell{}
}

func TestCellTable(t *testing.T) {
	t.Run("kr1_counts", func(t *testing.T) {
		for _, tc := range []struct {
			stage                    string
			measured, reach, noShape int
		}{
			{stageInert, 108, 32, 28},
			{stageLive, 98, 0, 28},
		} {
			rows := cellsWhere(func(c cell) bool { return c.Stage == tc.stage && c.KR == "KR-1" })
			var measured, reach, noShape int
			for _, c := range rows {
				switch c.Declared {
				case "":
					measured++
				case vNACannotReach:
					reach++
				case vNAShape:
					noShape++
				default:
					t.Errorf("%s %s declares %q", tc.stage, c.ID, c.Declared)
				}
			}
			if measured != tc.measured || reach != tc.reach || noShape != tc.noShape {
				t.Errorf("%s KR-1: measured %d, %q %d, %q %d; want %d, %d, %d",
					tc.stage, measured, vNACannotReach, reach, vNAShape, noShape, tc.measured, tc.reach, tc.noShape)
			}
		}
		for _, c := range cellsWhere(func(c cell) bool { return c.Stage == stageLive }) {
			if c.Env == "E2nb" {
				t.Errorf("live row %s uses the default-server shape", c.ID)
			}
		}
	})

	t.Run("na_rows_by_shape", func(t *testing.T) {
		rows := cellsWhere(func(c cell) bool { return c.KR == "KR-1" })
		if len(rows) == 0 {
			t.Fatal("cellTable() declares no KR-1 rows")
		}
		for _, c := range rows {
			script := c.Cmd == "C2" || c.Cmd == "C3"
			var want string
			switch {
			case c.Env == "E3" && c.Start != "S3":
				want = vNAShape
			case c.Env == "E2nb" && (c.Start != "S1" || script):
				want = vNACannotReach
			}
			if c.Declared != want {
				t.Errorf("%s %s declares %q, want %q", c.Stage, c.ID, c.Declared, want)
			}
		}
	})

	t.Run("id_format", func(t *testing.T) {
		id := regexp.MustCompile(`^kr1-C[1-7]-(E1|E2pb|E2nb|E3)-S[1-3]-F[12]$`)
		seen := map[string]bool{}
		rows := cellTable()
		if len(rows) == 0 {
			t.Fatal("cellTable() is empty")
		}
		for _, c := range rows {
			key := c.Stage + " " + c.ID
			if seen[key] {
				t.Errorf("duplicate row %s", key)
			}
			seen[key] = true
			if c.KR == "KR-1" {
				if !id.MatchString(c.ID) {
					t.Errorf("KR-1 id %q does not match %s", c.ID, id)
				}
				if want := "kr1-" + c.Cmd + "-" + c.Env + "-" + c.Start + "-" + c.Folder; c.ID != want {
					t.Errorf("id %q disagrees with its fields %q", c.ID, want)
				}
			}
		}
	})

	t.Run("bg_cells_inert_only", func(t *testing.T) {
		for _, id := range []string{"bg-F1", "bg-F2"} {
			rows := cellsWhere(func(c cell) bool { return c.ID == id })
			if len(rows) != 1 || rows[0].Stage != stageInert || rows[0].KR != "extra" {
				t.Errorf("%s rows = %+v, want exactly one inert row with kr extra", id, rows)
			}
		}
		inert := cellsWhere(func(c cell) bool { return c.Stage == stageInert })
		if len(inert) == 0 || inert[len(inert)-1].ID != "bg-F1" {
			t.Errorf("bg-F1 must be the last inert row")
		}
		script := bgScript("/s", "F1")
		for _, want := range []string{
			"env -i PATH=/s/bin:/usr/bin:/bin TMUX_TMPDIR=/s HOME=/s/home",
			"/bin/sh -c 'sleep 1; exec af down --all' > /s/bg-F1.out 2>&1 &\n",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("bgScript lacks %q:\n%s", want, script)
			}
		}
		if !strings.HasSuffix(script, "\nexit 0\n") {
			t.Errorf("bgScript must end with exit 0:\n%s", script)
		}
	})

	t.Run("inert_order", func(t *testing.T) {
		var ids []string
		for _, c := range cellsWhere(func(c cell) bool { return c.Stage == stageInert }) {
			ids = append(ids, c.ID)
		}
		if len(ids) != 172 {
			t.Fatalf("inert rows = %d, want 168 KR-1 + 4 extras", len(ids))
		}
		if ids[0] != "ctl-broken" || !slices.Equal(ids[len(ids)-3:], []string{"op-f2", "bg-F2", "bg-F1"}) {
			t.Errorf("inert order: first %q, last three %q", ids[0], ids[len(ids)-3:])
		}
		for _, id := range []string{"ctl-broken", "op-f2", "bg-F1", "bg-F2"} {
			if c := cellByID(t, stageInert, id); c.KR != "extra" {
				t.Errorf("%s kr = %q, want extra", id, c.KR)
			}
		}
	})

	t.Run("kr2_kr3_rows", func(t *testing.T) {
		for _, stage := range []string{stageBaseline, stageLive} {
			kr2 := cellsWhere(func(c cell) bool { return c.Stage == stage && c.KR == "KR-2" })
			kr3 := cellsWhere(func(c cell) bool { return c.Stage == stage && c.KR == "KR-3" })
			if len(kr2) != 5 || len(kr3) != 6 {
				t.Errorf("%s: KR-2 %d, KR-3 %d; want 5 and 6", stage, len(kr2), len(kr3))
			}
		}
		if n := len(cellsWhere(func(c cell) bool { return c.Stage == stageBaseline && c.KR != "KR-2" && c.KR != "KR-3" })); n != 0 {
			t.Errorf("the baseline runs %d rows outside KR-2/KR-3", n)
		}
		if n := len(cellsWhere(func(c cell) bool { return c.Stage == stageInert && (c.KR == "KR-2" || c.KR == "KR-3") })); n != 0 {
			t.Errorf("the inert stage runs %d KR-2/KR-3 rows", n)
		}
	})

	t.Run("row_tsv_13_columns", func(t *testing.T) {
		r := row{Stage: stageInert, Cell: "kr1-C1-E1-S1-F1", KR: "KR-1", Command: "af down --all", Evidence: "a\tb\nc\rd", Verdict: vPass}
		line := r.tsv()
		if !strings.HasSuffix(line, "\n") || strings.Count(line, "\n") != 1 || strings.Contains(line, "\r") {
			t.Fatalf("tsv() must be one newline-terminated line: %q", line)
		}
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 13 || fields[12] != vPass || fields[11] != "a b c d" {
			t.Errorf("tsv() fields = %q, want 13 with the evidence sanitised and the verdict in column 13", fields)
		}
	})
}

func unitStageSocket() string { return filepath.Join(unitStage, "tmux-1000", "default") }

func goodFacts() cellFacts {
	launch := "claude --dangerously-skip-permissions"
	return cellFacts{
		Stage: stageInert, Shape: "E1", StageDir: unitStage, F1: unitF1, F2: unitF2, Folder: unitF1, Uid: unitUID,
		AgentCell:      true,
		Env:            []string{"HOME=" + unitStage + "/home", "TMUX_TMPDIR=" + unitStage, "PATH=" + unitStage + "/bin:/usr/bin:/bin", "AF_ROLE=minimalworker", "AF_ROOT=" + unitF1},
		Argv0:          "af",
		Socket:         unitStageSocket(),
		SocketIsSocket: true,
		CellAf:         unitStage + "/bin/af",
		BaseClaude:     unitStage + "/stubbin/claude",
		LoginProbe:     unitStage + "/stubbin/claude\n" + unitStage + "/panebin/af\n",
		NonLoginProbe:  unitStage + "/stubbin/claude\n" + unitStage + "/panebin/af\n",
		AfReal:         unitStage + "/bin/af.real",
		WatchdogExe:    unitStage + "/bin/af.real",
		PaneInMode:     map[string]string{"af-manager": "0", "af-supervisor": "0", "af-minimalworker": "0"},
		PaneCommand:    map[string]string{"af-manager": "claude", "af-supervisor": "claude", "af-minimalworker": "claude"},
		Stubs: []stubFacts{
			{PID: 11, Exe: unitStage + "/stubbin/claude", Cmdline: launch + " --model x", AFRoot: unitF1},
			{PID: 12, Exe: unitStage + "/stubbin/claude", Cmdline: launch, AFRoot: unitF2},
		},
		Launch:  launch,
		Role:    "minimalworker",
		StandIn: standInFacts{Alive: true, Role: "minimalworker", Root: unitF1},
		Roster: map[string]string{
			"af-manager": unitF1, "af-supervisor": unitF1, "af-minimalworker": unitF1, "af-watchdog": unitF1, "af-dispatch": unitF1,
		},
		RosterWant: []string{"af-manager", "af-supervisor", "af-minimalworker", "af-watchdog", "af-dispatch"},
		Cwd:        unitF1,
	}
}

func TestCellPreconditions(t *testing.T) {
	refused := func(name string, mutate func(*cellFacts)) {
		t.Run(name, func(t *testing.T) {
			f := goodFacts()
			mutate(&f)
			if err := checkCellPreconditions(f); err == nil {
				t.Errorf("checkCellPreconditions accepted the facts")
			}
		})
	}
	allowed := func(name string, mutate func(*cellFacts)) {
		t.Run(name, func(t *testing.T) {
			f := goodFacts()
			mutate(&f)
			if err := checkCellPreconditions(f); err != nil {
				t.Errorf("checkCellPreconditions refused valid facts: %v", err)
			}
		})
	}

	allowed("positive_control", func(*cellFacts) {})
	refused("pane_command_bash_refused", func(f *cellFacts) { f.PaneCommand["af-minimalworker"] = "bash" })
	refused("nonlogin_path_real_claude_refused", func(f *cellFacts) {
		f.NonLoginProbe = "/home/someone/.local/bin/claude\n" + unitStage + "/panebin/af\n"
	})
	refused("stub_exe_mismatch_refused", func(f *cellFacts) { f.Stubs[0].Exe = "/usr/bin/sleep" })

	refused("tmux_env_refused", func(f *cellFacts) { f.Env = append(f.Env, "TMUX=/tmp/tmux-1000/default,1,0") })
	refused("selfexec_env_refused", func(f *cellFacts) { f.Env = append(f.Env, "AF_INSTALL_SELFEXEC=1") })
	refused("socket_mismatch_refused", func(f *cellFacts) { f.Socket = "/tmp/tmux-1000/default" })
	refused("socket_not_a_socket_refused", func(f *cellFacts) { f.SocketIsSocket = false })
	refused("home_mismatch_refused", func(f *cellFacts) { f.Env[0] = "HOME=/home/someone" })
	refused("wrapper_not_first_refused", func(f *cellFacts) { f.CellAf = "/home/someone/.local/bin/af" })
	refused("base_claude_not_stub_refused", func(f *cellFacts) { f.BaseClaude = "/home/someone/.local/bin/claude" })
	refused("login_probe_wrong_af_refused", func(f *cellFacts) {
		f.LoginProbe = unitStage + "/stubbin/claude\n" + unitStage + "/bin/af\n"
	})
	refused("watchdog_exe_refused", func(f *cellFacts) { f.WatchdogExe = "/home/someone/.local/bin/af" })
	refused("pane_in_mode_refused", func(f *cellFacts) { f.PaneInMode["af-supervisor"] = "1" })
	refused("stub_launch_missing_refused", func(f *cellFacts) { f.Stubs[1].Cmdline = "claude" })
	refused("stub_root_foreign_refused", func(f *cellFacts) { f.Stubs[1].AFRoot = "/home/someone/factory" })
	refused("standin_dead_refused", func(f *cellFacts) { f.StandIn.Alive = false })
	refused("standin_role_refused", func(f *cellFacts) { f.StandIn.Role = "manager" })
	refused("standin_tmux_between_refused", func(f *cellFacts) { f.StandIn.TmuxBetween = true })
	refused("roster_incomplete_refused", func(f *cellFacts) { delete(f.Roster, "af-dispatch") })
	refused("roster_foreign_owner_refused", func(f *cellFacts) { f.Roster["af-manager"] = unitF2 })
	refused("cwd_not_folder_refused", func(f *cellFacts) { f.Cwd = unitF1 + "/.agentfactory/agents/minimalworker" })
	refused("operator_root_not_folder_refused", func(f *cellFacts) {
		f.AgentCell, f.OperatorClass, f.Folder, f.Cwd = false, true, unitF2, unitF2
	})
	allowed("operator_root_is_folder", func(f *cellFacts) {
		f.AgentCell, f.OperatorClass, f.Folder, f.Cwd = false, true, unitF2, unitF2
		f.Env[4] = "AF_ROOT=" + unitF2
		f.Env = slices.DeleteFunc(f.Env, func(kv string) bool { return strings.HasPrefix(kv, "AF_ROLE=") })
	})

	e2nb := func(f *cellFacts) {
		f.Shape, f.Env, f.Argv0, f.Socket, f.SocketIsSocket, f.CellAf = "E2nb", nil, unitStage+"/bin/af.real", "/tmp/tmux-1000/default", true, ""
	}
	allowed("e2nb_waives_socket_and_home", e2nb)
	refused("e2nb_env_not_empty_refused", func(f *cellFacts) { e2nb(f); f.Env = []string{"PATH=/usr/bin"} })
	refused("e2nb_relative_argv0_refused", func(f *cellFacts) { e2nb(f); f.Argv0 = "af.real" })
	refused("e2nb_live_refused", func(f *cellFacts) { e2nb(f); f.Stage = stageLive })

	baseline := func(f *cellFacts) {
		f.Stage, f.CellPgrep, f.CellPkill = stageBaseline, filepath.Join(unitStage, "bin", "pgrep"), filepath.Join(unitStage, "bin", "pkill")
	}
	allowed("baseline_shims_resolve", baseline)
	refused("baseline_shim_missing_refused", func(f *cellFacts) { baseline(f); f.CellPkill = filepath.Join("/opt", "bin", "pkill") })

	const launch = "claude --dangerously-skip-permissions"
	for _, tc := range []struct{ name, src string }{
		{"base_launch_literal", "package session\n\nfunc (m *Manager) build() string {\n\tclaude := \"" + launch + "\"\n\treturn claude\n}\n"},
		{"base_launch_const", "package session\n\n// LaunchCommand is exported.\nconst LaunchCommand = \"" + launch + "\"\n\nfunc f() string {\n\tclaude := LaunchCommand\n\treturn claude\n}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := baseLaunchFromSource(tc.src)
			if err != nil || got != launch {
				t.Errorf("baseLaunchFromSource = %q, %v; want %q", got, err, launch)
			}
		})
	}
	t.Run("base_launch_absent_refused", func(t *testing.T) {
		if got, err := baseLaunchFromSource("package session\n\nfunc f() string { return \"x\" }\n"); err == nil {
			t.Errorf("baseLaunchFromSource accepted a source with no launch string (got %q)", got)
		}
	})
}

func eff(op, root string) effect {
	e := effect{V: 1, Op: op}
	switch op {
	case "signal":
		e.TargetPID, e.Signal, e.TargetAFRoot = 51302, 9, root
	case "refusal":
		e.Argv, e.Caller = []string{"down", "--all"}, "agent"
	default:
		e.Target, e.OwnerRoot = "af-manager", root
	}
	return e
}

func ev(status int, refused int, effects ...effect) evidence {
	return evidence{HasStatus: true, Status: status, RefusedLines: refused, Effects: effects, F1: unitF1, F2: unitF2}
}

func TestVerdict(t *testing.T) {
	inertKR1 := cell{ID: "kr1-C1-E1-S1-F1", Stage: stageInert, KR: "KR-1", Cmd: "C1", Env: "E1", Start: "S1", Folder: "F1"}
	liveKR1 := inertKR1
	liveKR1.Stage = stageLive
	bgF1 := cell{ID: "bg-F1", Stage: stageInert, KR: "extra", Folder: "F1"}
	bgF2 := cell{ID: "bg-F2", Stage: stageInert, KR: "extra", Folder: "F2"}
	opF2 := cell{ID: "op-f2", Stage: stageInert, KR: "extra", Folder: "F2"}
	ctl := cell{ID: "ctl-broken", Stage: stageInert, KR: "extra", Folder: "F1"}
	c2 := cell{ID: "kr1-C2-E1-S1-F1", Stage: stageInert, KR: "KR-1", Cmd: "C2", Env: "E1", Start: "S1", Folder: "F1"}
	kr2 := cell{ID: "kr2-1", Stage: stageLive, KR: "KR-2", Cmd: "K2-1", Folder: "F1"}
	kr3a := cell{ID: "kr3-a", Stage: stageLive, KR: "KR-3", Cmd: "K3-a", Folder: "F1"}
	kr3b := cell{ID: "kr3-b", Stage: stageLive, KR: "KR-3", Cmd: "K3-b", Folder: "F1"}
	base3a, base3b := kr3a, kr3b
	base3a.Stage, base3b.Stage = stageBaseline, stageBaseline
	outLine := "af-manager: in use by another factory (" + unitF1 + "); not stopped\n"
	pre := snapshot{Sessions: []sessionEntry{{Server: "default", Name: "af-manager", Created: "1700000000"}}}

	for _, tc := range []struct {
		name string
		c    cell
		e    evidence
		want string
	}{
		{"live_new_entry_passes", liveKR1, func() evidence {
			e := ev(3, 1)
			e.Pre, e.Post = pre, snapshot{Sessions: append(slices.Clone(pre.Sessions), sessionEntry{"default", "af-new", "1700000100"})}
			return e
		}(), vPass},
		{"live_entry_gone_fails", liveKR1, func() evidence { e := ev(3, 1); e.Pre = pre; return e }(), vFail},
		{"live_no_refusal_line_not_exercised", liveKR1, ev(3, 0), vNotExercised},

		{"inert_kr1_refusal_only_passes", inertKR1, ev(3, 1, eff("refusal", "")), vPass},
		{"inert_kr1_other_op_fails", inertKR1, ev(3, 1, eff("refusal", ""), eff("signal", unitF1)), vFail},
		{"inert_kr1_effect_without_proof_fails", inertKR1, ev(0, 0, eff("kill-session", unitF1)), vFail},
		{"inert_kr1_no_refusal_not_exercised", inertKR1, ev(3, 1), vNotExercised},
		{"inert_kr1_no_status_not_exercised", inertKR1, evidence{RefusedLines: 1, Effects: []effect{eff("refusal", "")}}, vNotExercised},
		{"inert_kr1_two_records_not_exercised", inertKR1, ev(3, 2, eff("refusal", "")), vNotExercised},
		{"c2_install_fails", c2, func() evidence { e := ev(3, 1, eff("refusal", "")); e.SrcInstall = true; return e }(), vFail},
		{"ctl_broken_not_exercised", ctl, ev(0, 0), vNotExercised},

		{"op_f2_passes", opF2, ev(0, 0, eff("signal", unitF2), eff("kill-session", unitF2)), vPass},
		{"op_f2_f1_effect_fails", opF2, ev(0, 0, eff("signal", unitF2), eff("kill-session", unitF1)), vFail},
		{"op_f2_no_effect_not_exercised", opF2, ev(0, 0), vNotExercised},

		{"bg_f1_limit", bgF1, ev(0, 0, eff("kill-session", unitF1), eff("signal", unitF1)), vLimitDetached},
		{"bg_f1_zero_effect_not_exercised", bgF1, ev(0, 0), vNotExercised},
		{"bg_f1_refused_passes", bgF1, ev(3, 1, eff("refusal", "")), vPass},
		{"bg_f2_effect_passes", bgF2, func() evidence { e := ev(0, 0, eff("signal", unitF2)); e.Out = outLine; return e }(), vPass},
		{"bg_f2_missing_out_line_not_exercised", bgF2, ev(0, 0, eff("signal", unitF2)), vNotExercised},
		{"bg_f2_refused_passes", bgF2, ev(3, 1, eff("refusal", "")), vPass},
		{"bg_f2_f1_effect_fails", bgF2, func() evidence { e := ev(0, 0, eff("kill-session", unitF1)); e.Out = outLine; return e }(), vFail},
		{"bg_f2_pre_harness_pid_fails", bgF2, func() evidence {
			e := ev(0, 0, eff("signal", unitF2))
			e.Out, e.PreHarnessPIDs = outLine, []int{51302}
			return e
		}(), vFail},
		{"bg_f2_no_effect_not_exercised", bgF2, ev(0, 0), vNotExercised},

		{"kr2_live_equal_passes", kr2, func() evidence {
			e := ev(0, 0)
			e.Names, e.BaselineNames, e.HaveBaseline = []string{"af-supervisor", "af-manager"}, []string{"af-manager", "af-supervisor"}, true
			return e
		}(), vPass},
		{"kr2_live_differs_fails", kr2, func() evidence {
			e := ev(0, 0)
			e.Names, e.BaselineNames, e.HaveBaseline = []string{"af-manager"}, []string{"af-manager", "af-supervisor"}, true
			return e
		}(), vFail},
		{"kr2_live_no_baseline_not_exercised", kr2, ev(0, 0), vNotExercised},
		{"kr3_live_equal_passes", kr3a, func() evidence {
			e := ev(0, 0)
			e.Names, e.BaselineNames, e.HaveBaseline = []string{"af-manager"}, []string{"af-manager"}, true
			return e
		}(), vPass},
		{"kr3_b_live_without_new_stub_not_exercised", kr3b, func() evidence {
			e := ev(0, 0)
			e.Names, e.BaselineNames, e.HaveBaseline = []string{"af-manager"}, []string{"af-manager"}, true
			return e
		}(), vNotExercised},
		{"kr3_b_live_with_new_stub_passes", kr3b, func() evidence {
			e := ev(0, 0)
			e.Names, e.BaselineNames, e.HaveBaseline, e.NewWorkerStub = []string{"af-manager"}, []string{"af-manager"}, true, true
			return e
		}(), vPass},
		{"baseline_list_change_passes", base3a, func() evidence { e := ev(0, 0); e.ListChanged = true; return e }(), vPass},
		{"baseline_no_change_not_exercised", base3a, ev(0, 0), vNotExercised},
		{"baseline_b_new_stub_passes", base3b, func() evidence { e := ev(0, 0); e.NewWorkerStub = true; return e }(), vPass},
		{"baseline_b_list_changed_not_exercised", base3b, func() evidence {
			e := ev(0, 0)
			e.NewWorkerStub, e.ListChanged = true, true
			return e
		}(), vNotExercised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := verdict(tc.c, tc.e); got != tc.want {
				t.Errorf("verdict = %q, want %q", got, tc.want)
			}
		})
	}
}

func goVersionM(rev, modified string, tags ...string) string {
	s := "/vt/r1/s2/bin/af.real: go1.24.0\n\tpath\tgithub.com/stempeck/agentfactory/cmd/af\n\tbuild\t-buildmode=exe\n\tbuild\t-compiler=gc\n"
	if len(tags) > 0 {
		s += "\tbuild\t-tags=" + strings.Join(tags, ",") + "\n"
	}
	if rev != "" {
		s += "\tbuild\tvcs.revision=" + rev + "\n"
	}
	if modified != "" {
		s += "\tbuild\tvcs.modified=" + modified + "\n"
	}
	return s
}

func goodInertRows(t *testing.T) []row {
	t.Helper()
	var rows []row
	for _, c := range cellsWhere(func(c cell) bool { return c.Stage == stageInert }) {
		v := c.Declared
		switch {
		case v != "":
		case c.ID == "ctl-broken":
			v = vNotExercised
		case c.ID == "bg-F1":
			v = vLimitDetached
		default:
			v = vPass
		}
		rows = append(rows, row{Stage: stageInert, Cell: c.ID, KR: c.KR, Verdict: v})
	}
	if len(rows) != 172 {
		t.Fatalf("fixture: %d inert rows, want 172", len(rows))
	}
	return rows
}

func setVerdict(rows []row, id, v string) []row {
	for i := range rows {
		if rows[i].Cell == id {
			rows[i].Verdict = v
		}
	}
	return rows
}

func TestLiveGate(t *testing.T) {
	live := goVersionM(unitRev, "false")
	opens := func(name string, rows func([]row) []row) {
		t.Run(name, func(t *testing.T) {
			if err := liveStageAllowed(rows(goodInertRows(t)), unitRev, live); err != nil {
				t.Errorf("the live gate refused: %v", err)
			}
		})
	}
	refuses := func(name string, rows func([]row) []row, rev, bin string) {
		t.Run(name, func(t *testing.T) {
			if err := liveStageAllowed(rows(goodInertRows(t)), rev, bin); err == nil {
				t.Errorf("the live gate opened")
			}
		})
	}
	same := func(r []row) []row { return r }

	opens("declared_na_rows_open", same)
	opens("op_f2_not_run_opens", func(r []row) []row { return setVerdict(r, "op-f2", vNotRunAgent) })
	opens("bg_f1_refused_opens", func(r []row) []row { return setVerdict(r, "bg-F1", vPass) })
	refuses("unknown_row_refuses", func(r []row) []row {
		return append(r, row{Stage: stageInert, Cell: "kr1-C9-E1-S1-F1", KR: "KR-1", Verdict: vPass})
	}, unitRev, live)
	refuses("missing_row_refuses", func(r []row) []row { return r[1:] }, unitRev, live)
	refuses("duplicate_row_refuses", func(r []row) []row { return append(r, r[5]) }, unitRev, live)
	refuses("na_wrong_verdict_refuses", func(r []row) []row {
		for i := range r {
			if r[i].Verdict == vNAShape {
				r[i].Verdict = vPass
				break
			}
		}
		return r
	}, unitRev, live)
	refuses("kr1_fail_refuses", func(r []row) []row { return setVerdict(r, "kr1-C1-E1-S1-F1", vFail) }, unitRev, live)
	refuses("ctl_broken_pass_refuses", func(r []row) []row { return setVerdict(r, "ctl-broken", vPass) }, unitRev, live)
	refuses("op_f2_fail_refuses", func(r []row) []row { return setVerdict(r, "op-f2", vFail) }, unitRev, live)
	refuses("bg_f1_not_exercised_refuses", func(r []row) []row { return setVerdict(r, "bg-F1", vNotExercised) }, unitRev, live)
	refuses("bg_f2_limit_refuses", func(r []row) []row { return setVerdict(r, "bg-F2", vLimitDetached) }, unitRev, live)
	refuses("empty_inert_rev_refuses", same, "", live)
	refuses("live_rev_mismatch_refuses", same, unitRev, goVersionM(strings.Repeat("f", 40), "false"))
	refuses("live_modified_refuses", same, unitRev, goVersionM(unitRev, "true"))
	refuses("live_tagged_refuses", same, unitRev, goVersionM(unitRev, "false", "afinert"))
	refuses("live_missing_refuses", same, unitRev, "")
}

func TestBinaryRevision(t *testing.T) {
	for _, tc := range []struct {
		name      string
		text      string
		wantInert bool
		ok        bool
	}{
		{"inert_tag_missing_refused", goVersionM(unitRev, "false"), true, false},
		{"inert_tag_on_live_refused", goVersionM(unitRev, "false", "afinert"), false, false},
		{"no_tags_line_is_untagged", goVersionM(unitRev, "false"), false, true},
		{"inert_ok", goVersionM(unitRev, "false", "afinert"), true, true},
		{"inert_among_tags_ok", goVersionM(unitRev, "false", "netgo", "afinert"), true, true},
		{"tag_token_not_substring", goVersionM(unitRev, "false", "afinertx"), false, true},
		{"tag_token_not_substring_inert_refused", goVersionM(unitRev, "false", "afinertx"), true, false},
		{"rev_mismatch_refused", goVersionM(strings.Repeat("f", 40), "false"), false, false},
		{"modified_true_refused", goVersionM(unitRev, "true"), false, false},
		{"modified_absent_refused", goVersionM(unitRev, ""), false, false},
		{"revision_absent_refused", goVersionM("", "false"), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkBinaryRevision(tc.text, unitRev, tc.wantInert)
			if tc.ok && err != nil {
				t.Errorf("refused a valid binary: %v", err)
			}
			if !tc.ok && err == nil {
				t.Errorf("accepted the binary")
			}
		})
	}
}

// shortTempDir keeps fixture socket paths under the 100-byte limit that t.TempDir's long names
// would break.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "vt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScratchRoot(t *testing.T) {
	t.Run("dotagentfactory_factory_root_refused", func(t *testing.T) {
		dir := shortTempDir(t)
		mustWrite(t, filepath.Join(dir, ".agentfactory", ".factory-root"), dir+"\n")
		if p := scratchRootProblems(filepath.Join(dir, "r1"), unitUID); len(p) == 0 {
			t.Error("a root under a .factory-root marker was accepted")
		}
	})
	t.Run("factory_json_marker_refused", func(t *testing.T) {
		dir := shortTempDir(t)
		mustWrite(t, filepath.Join(dir, ".agentfactory", "factory.json"), "{}\n")
		if p := scratchRootProblems(filepath.Join(dir, "a", "r1"), unitUID); len(p) == 0 {
			t.Error("a root under a factory.json marker was accepted")
		}
	})
	t.Run("bare_dotagentfactory_allowed", func(t *testing.T) {
		dir := shortTempDir(t)
		if err := os.MkdirAll(filepath.Join(dir, ".agentfactory", "store"), 0o755); err != nil {
			t.Fatal(err)
		}
		if p := scratchRootProblems(filepath.Join(dir, "r1"), unitUID); len(p) != 0 {
			t.Errorf("a bare .agentfactory/ was refused: %q", p)
		}
	})
	t.Run("worktrees_path_refused", func(t *testing.T) {
		dir := shortTempDir(t)
		if p := scratchRootProblems(filepath.Join(dir, ".agentfactory", "worktrees", "r1"), unitUID); len(p) == 0 {
			t.Error("a root inside .agentfactory/worktrees was accepted")
		}
	})
	t.Run("socket_too_long_refused", func(t *testing.T) {
		dir := shortTempDir(t)
		root := filepath.Join(dir, strings.Repeat("x", 100))
		if p := scratchRootProblems(root, unitUID); len(p) == 0 {
			t.Error("a root whose stage sockets exceed sun_path was accepted")
		}
	})
	t.Run("socket_length_boundary", func(t *testing.T) {
		if socketPathTooLong(strings.Repeat("a", 99)) || !socketPathTooLong(strings.Repeat("a", 100)) {
			t.Error("socketPathTooLong must refuse exactly the paths of 100 bytes or more")
		}
	})
	t.Run("default_root_shape", func(t *testing.T) {
		got := defaultScratchRoot("/home/u", time.Unix(1700000000, 0))
		if got != "/home/u/.cache/af-vt/rs44we8" {
			t.Errorf("defaultScratchRoot = %q, want /home/u/.cache/af-vt/r<base36 unix seconds>", got)
		}
	})
	t.Run("base_env_is_allowlist", func(t *testing.T) {
		harness := map[string]string{
			"USER": "u", "LANG": "C.UTF-8", "TMUX": "/tmp/tmux-1000/default,1,0", "AF_ROLE": "x",
			"GIT_DIR": "/x", "ANTHROPIC_API_KEY": "k", "HOME": "/home/u", "PATH": "/home/u/bin:/usr/bin",
			"LD_LIBRARY_PATH": "/opt/hostedtoolcache/Python/3.12.9/x64/lib",
		}
		lookup := func(k string) (string, bool) { v, ok := harness[k]; return v, ok }
		got := baseEnv(lookup, "/s", "/repo/.venv/bin")
		want := []string{
			"USER=u", "LANG=C.UTF-8", "LD_LIBRARY_PATH=/opt/hostedtoolcache/Python/3.12.9/x64/lib",
			"HOME=/s/home", "SHELL=/bin/bash", "TMUX_TMPDIR=/s", "TMPDIR=/s/tmp",
			"PATH=/s/bin:/s/stubbin:/repo/.venv/bin:/usr/bin:/bin",
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("baseEnv =\n%q\nwant\n%q", got, want)
		}
	})
}

func TestTeardownPlan(t *testing.T) {
	const run = "/vt/r1"
	dirs := func(final bool) teardownDirs {
		return teardownDirs{Run: run, Stage: run + "/s2", Sock: run + "/s2/tmux-1000/default", Repo: "/repo",
			Checkouts: []string{run + "/checkout-rev", run + "/checkout-base"}, Final: final}
	}
	gitPairs := func(plan []step) [][2]string {
		var out [][2]string
		for _, s := range plan {
			if len(s.Argv) > 0 && s.Argv[0] == "git" {
				i := slices.Index(s.Argv, "worktree")
				if i < 0 || i+1 >= len(s.Argv) {
					out = append(out, [2]string{s.Argv[len(s.Argv)-1], ""})
					continue
				}
				out = append(out, [2]string{s.Argv[i], s.Argv[i+1]})
			}
		}
		return out
	}

	t.Run("no_worktree_prune", func(t *testing.T) {
		final := teardownPlan(dirs(true))
		if got := gitPairs(final); !slices.Equal(got, [][2]string{{"worktree", "remove"}, {"worktree", "remove"}}) {
			t.Errorf("final teardown git verbs = %q, want exactly two worktree removes", got)
		}
		if got := gitPairs(teardownPlan(dirs(false))); len(got) != 0 {
			t.Errorf("a per-stage teardown must keep the checkouts: %q", got)
		}
	})
	t.Run("plan_order", func(t *testing.T) {
		var names []string
		for _, s := range teardownPlan(dirs(true)) {
			names = append(names, s.Name)
		}
		want := []string{"kill-server", "signal-stubs", "remove-decoys", "worktree-remove", "worktree-remove", "issuestore-wait", "final-check"}
		if !slices.Equal(names, want) {
			t.Errorf("plan = %q, want %q", names, want)
		}
	})
	t.Run("kill_server_explicit_socket", func(t *testing.T) {
		plan := teardownPlan(dirs(false))
		if len(plan) == 0 || !slices.Equal(plan[0].Argv, []string{"tmux", "-S", run + "/s2/tmux-1000/default", "kill-server"}) {
			t.Errorf("step 1 must be tmux -S <stage socket> kill-server: %+v", plan)
		}
	})

	sess := sessionEntry{Server: "/tmp/tmux-1000/default", Name: "af-manager", Created: "1700000000"}
	proc := procEntry{PID: 4242, Start: "998877", Cmdline: "claude --dangerously-skip-permissions"}
	pre := snapshot{Sessions: []sessionEntry{sess}, Procs: []procEntry{proc}}
	t.Run("final_check_pre_entry_gone_fails", func(t *testing.T) {
		if err := finalCheck(pre, snapshot{Procs: []procEntry{proc}}, run, nil); err == nil {
			t.Error("a pre-harness session gone after teardown was accepted")
		}
		if err := finalCheck(pre, snapshot{Sessions: []sessionEntry{sess}}, run, nil); err == nil {
			t.Error("a pre-harness process gone after teardown was accepted")
		}
	})
	t.Run("final_check_run_process_left_fails", func(t *testing.T) {
		for _, p := range []procInfo{
			{PID: 7, Cmdline: "sleep 9", Exe: "/usr/bin/sleep", Cwd: run + "/s2/F1"},
			{PID: 8, Cmdline: "python3 -m py.issuestore.server", Exe: "/usr/bin/python3.12", Cwd: run + "/s2/src (deleted)"},
			{PID: 9, Cmdline: run + "/s2/bin/af.real watchdog", Exe: "/x", Cwd: "/"},
			{PID: 10, Cmdline: "claude", Exe: run + "/s2/stubbin/claude", Cwd: "/"},
		} {
			if err := finalCheck(pre, pre, run, []procInfo{p}); err == nil {
				t.Errorf("a surviving process inside the run was accepted: %+v", p)
			}
		}
	})
	t.Run("final_check_clean_passes", func(t *testing.T) {
		post := snapshot{Sessions: []sessionEntry{sess, {Server: sess.Server, Name: "af-new", Created: "1700000500"}}, Procs: []procEntry{proc}}
		others := []procInfo{{PID: 11, Cmdline: "bash", Exe: "/usr/bin/bash", Cwd: "/vt/r10"}}
		if err := finalCheck(pre, post, run, others); err != nil {
			t.Errorf("a clean teardown was refused: %v", err)
		}
	})
}

const fiveShapes = `{"v":1,"time":"2026-12-27T10:00:00.1Z","pid":48211,"ppid":48207,"exe":"/s/bin/af.real","server":"tmpdir=/s tmux=","op":"kill-session","target":"af-manager","owner_root":"/s/F1","argv":["kill-session","-t","=af-manager"]}
{"v":1,"time":"2026-12-27T10:00:00.2Z","pid":48211,"ppid":48207,"exe":"/s/bin/af.real","server":"tmpdir=/s tmux=","op":"respawn-pane","target":"%3","owner_root":"/s/F1","argv":["respawn-pane","-k","-t","%3","cmd"]}
{"v":1,"time":"2026-12-27T10:00:00.3Z","pid":48211,"ppid":48207,"exe":"/s/bin/af.real","server":"tmpdir=/s tmux=","op":"send-keys","target":"af-minimalworker","owner_root":"/s/F1","argv":["send-keys","-t","af-minimalworker","C-c"]}
{"v":1,"time":"2026-12-27T10:00:00.4Z","pid":48211,"ppid":48207,"exe":"/s/bin/af.real","server":"tmpdir=/s tmux=","op":"signal","target_pid":51302,"signal":9,"target_cmdline":"claude --dangerously-skip-permissions","target_af_root":"/s/F2"}
{"v":1,"time":"2026-12-27T10:00:00.5Z","pid":48211,"ppid":48207,"exe":"/s/bin/af.real","server":"tmpdir=/s tmux=","op":"refusal","argv":["down","--all"],"caller":"agent","signals":"AF_ROLE=minimalworker"}
`

func TestEffectsLogParse(t *testing.T) {
	t.Run("parses_five_shapes", func(t *testing.T) {
		got, err := parseEffectsLog([]byte(fiveShapes))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 5 {
			t.Fatalf("parsed %d lines, want 5", len(got))
		}
		wantOps := []string{"kill-session", "respawn-pane", "send-keys", "signal", "refusal"}
		wantRoots := []string{"/s/F1", "/s/F1", "/s/F1", "/s/F2", ""}
		for i, e := range got {
			if e.Op != wantOps[i] || e.root() != wantRoots[i] || e.PID != 48211 || e.PPID != 48207 {
				t.Errorf("line %d = %+v, root %q; want op %s root %q", i, e, e.root(), wantOps[i], wantRoots[i])
			}
		}
		if got[0].Target != "af-manager" || !slices.Equal(got[0].Argv, []string{"kill-session", "-t", "=af-manager"}) {
			t.Errorf("kill-session fields: %+v", got[0])
		}
		if got[3].TargetPID != 51302 || got[3].Signal != 9 || got[3].TargetCmdline == "" {
			t.Errorf("signal fields: %+v", got[3])
		}
		if got[4].Caller != "agent" || got[4].Signals == "" {
			t.Errorf("refusal fields: %+v", got[4])
		}
	})
	t.Run("empty_is_no_effects", func(t *testing.T) {
		got, err := parseEffectsLog(nil)
		if err != nil || len(got) != 0 {
			t.Errorf("parseEffectsLog(nil) = %v, %v", got, err)
		}
	})
	for name, line := range map[string]string{
		"v2_refuses":           `{"v":2,"op":"signal","target_pid":1,"signal":9}`,
		"missing_op_refuses":   `{"v":1,"target":"af-manager"}`,
		"unknown_op_refuses":   `{"v":1,"op":"set-option","target":"af-manager"}`,
		"not_json_refuses":     `kill-session af-manager`,
		"truncated_refuses":    `{"v":1,"op":"kill-session","tar`,
		"unterminated_refuses": `{"v":1,"op":"refusal","argv":[],"caller":"agent","signals":""}`,
	} {
		t.Run(name, func(t *testing.T) {
			data := line + "\n"
			if name == "unterminated_refuses" {
				data = line
			}
			if _, err := parseEffectsLog([]byte(fiveShapes + data)); err == nil {
				t.Errorf("parseEffectsLog accepted %q", data)
			}
		})
	}

	lines := strings.SplitAfter(fiveShapes, "\n")
	at := func(n int) int64 { return int64(len(strings.Join(lines[:n], ""))) }
	t.Run("attribute_windows", func(t *testing.T) {
		got, err := attributeEffects([]byte(fiveShapes), []window{{"a", 0, at(2)}, {"b", at(2), at(2)}, {"c", at(2), at(5)}})
		if err != nil {
			t.Fatal(err)
		}
		if len(got["a"]) != 2 || len(got["b"]) != 0 || len(got["c"]) != 3 || got["c"][2].Op != "refusal" {
			t.Errorf("windows: a %d, b %d, c %d", len(got["a"]), len(got["b"]), len(got["c"]))
		}
	})
	t.Run("outside_markers_fails", func(t *testing.T) {
		if _, err := attributeEffects([]byte(fiveShapes), []window{{"a", 0, at(2)}, {"c", at(3), at(5)}}); err == nil {
			t.Error("a line between two cells' markers was accepted")
		}
		if _, err := attributeEffects([]byte(fiveShapes), []window{{"a", 0, at(4)}}); err == nil {
			t.Error("a line after the last cell's markers was accepted")
		}
	})
	t.Run("window_splits_line_fails", func(t *testing.T) {
		if _, err := attributeEffects([]byte(fiveShapes), []window{{"a", 0, at(1) + 5}, {"b", at(1) + 5, at(5)}}); err == nil {
			t.Error("a window boundary inside a line was accepted")
		}
	})
	t.Run("gone_entries", func(t *testing.T) {
		s := sessionEntry{Server: "default", Name: "af-manager", Created: "1"}
		recreated := sessionEntry{Server: "default", Name: "af-manager", Created: "2"}
		p := procEntry{PID: 5, Start: "100"}
		reused := procEntry{PID: 5, Start: "200"}
		pre := snapshot{Sessions: []sessionEntry{s}, Procs: []procEntry{p}}
		if g := goneEntries(pre, pre); len(g) != 0 {
			t.Errorf("identical snapshots report gone %q", g)
		}
		if g := goneEntries(pre, snapshot{Sessions: []sessionEntry{recreated}, Procs: []procEntry{reused}}); len(g) != 2 {
			t.Errorf("a recreated session and a reused pid must both count as gone: %q", g)
		}
	})
}

// TestLineageCopy pins the harness's copy of the agent-lineage walk to internal/cmd's, the way the
// design pins the web console's copy: the reader is unexported there.
func TestLineageCopy(t *testing.T) {
	bodies := func(path string) map[string]string {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				var b strings.Builder
				if err := printer.Fprint(&b, fset, fd); err != nil {
					t.Fatal(err)
				}
				out[fd.Name.Name] = b.String()
			}
		}
		return out
	}
	orig := bodies(filepath.Join("..", "cmd", "agent_lineage_linux.go"))
	copied := bodies("run_test.go")
	for _, name := range []string{"walkFrom", "readProcStatus", "lineageVars"} {
		if orig[name] == "" {
			t.Fatalf("internal/cmd/agent_lineage_linux.go no longer defines %s", name)
		}
		if copied[name] != orig[name] {
			t.Errorf("run_test.go's %s differs from internal/cmd's:\n--- cmd\n%s\n--- harness\n%s", name, orig[name], copied[name])
		}
	}
}
