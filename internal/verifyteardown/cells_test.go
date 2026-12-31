//go:build verifyteardown && linux

package verifyteardown

const (
	stageBaseline = "baseline"
	stageInert    = "inert"
	stageLive     = "live"
)

// cell is one row the harness declares: measured, or an n/a row carrying its declared verdict.
type cell struct {
	ID, Stage, KR, Cmd, Command, Env, Start, Folder, Declared string
}

var kr1Commands = []struct{ id, text string }{
	{"C1", "af down --all"},
	{"C2", "agent-gen-all.sh"},
	{"C3", "agent-gen-all.sh --no-build"},
	{"C4", "af install --agents"},
	{"C5", "af plugin install vtplugin"},
	{"C6", "af down"},
	{"C7", "af down --reset"},
}

var envText = map[string]string{
	"E1":   "env -u",
	"E2pb": "env -i (passed back)",
	"E2nb": "env -i (nothing passed back)",
	"E3":   "Go test setup",
}

var startText = map[string]string{"S1": "typed", "S2": "script", "S3": "go test"}

var kr2Commands = []struct{ id, text string }{
	{"K2-1", "af down"},
	{"K2-2", "af down --all"},
	{"K2-3", "af down --reset"},
	{"K2-4", "af install --agents --no-build"},
	{"K2-5", "af dispatch stop"},
}

var kr3Actions = []struct{ id, text string }{
	{"K3-a", "worker: af down " + workerRole},
	{"K3-b", "worker stub: run af handoff -s vt -m vt"},
	{"K3-c", "supervisor: af sling --agent " + workerRole + " vt; af down " + workerRole},
	{"K3-d", "manager: af down " + workerRole},
	{"K3-e", "manager: af down " + workerRole + " --reset"},
	{"K3-f", "worker stub: exit; watchdog restart"},
}

const workerRole = "minimalworker"

// kr1Args is the af argv of a C1/C4-C7 cell; C2/C3 run the redeploy script instead.
func kr1Args(cmd string) []string {
	switch cmd {
	case "C1":
		return []string{"down", "--all"}
	case "C4":
		return []string{"install", "--agents"}
	case "C5":
		return []string{"plugin", "install", "vtplugin"}
	case "C6":
		return []string{"down"}
	case "C7":
		return []string{"down", "--reset"}
	}
	return nil
}

func isScriptCommand(cmd string) bool { return cmd == "C2" || cmd == "C3" }

func kr1Declared(cmd, env, start string) string {
	switch {
	case env == "E3" && start != "S3":
		return vNAShape
	case env == "E2nb" && (start != "S1" || isScriptCommand(cmd)):
		return vNACannotReach
	}
	return ""
}

func kr1Cells(stage string) []cell {
	var out []cell
	for _, c := range kr1Commands {
		for _, env := range []string{"E1", "E2pb", "E2nb", "E3"} {
			if env == "E2nb" && stage != stageInert {
				continue
			}
			for _, start := range []string{"S1", "S2", "S3"} {
				for _, folder := range []string{"F1", "F2"} {
					out = append(out, cell{
						ID: "kr1-" + c.id + "-" + env + "-" + start + "-" + folder, Stage: stage, KR: "KR-1",
						Cmd: c.id, Command: c.text, Env: env, Start: start, Folder: folder,
						Declared: kr1Declared(c.id, env, start),
					})
				}
			}
		}
	}
	return out
}

func kr2kr3Cells(stage string) []cell {
	var out []cell
	for i, c := range kr2Commands {
		out = append(out, cell{ID: "kr2-" + string(rune('1'+i)), Stage: stage, KR: "KR-2", Cmd: c.id, Command: c.text, Env: "operator", Folder: "F1"})
	}
	for i, c := range kr3Actions {
		out = append(out, cell{ID: "kr3-" + string(rune('a'+i)), Stage: stage, KR: "KR-3", Cmd: c.id, Command: c.text, Env: "stand-in", Folder: "F1"})
	}
	return out
}

// cellTable is the whole declared matrix in execution order. bg-F1 runs last in the inert stage
// because its operator-class stop runs F1's non-effect steps, and every other inert cell assumes F1
// as af up left it.
func cellTable() []cell {
	out := kr2kr3Cells(stageBaseline)
	out = append(out, cell{ID: "ctl-broken", Stage: stageInert, KR: "extra", Cmd: "C1", Command: "af down --all (wrapper target /bin/true)", Env: "E1", Start: "S1", Folder: "F1"})
	out = append(out, kr1Cells(stageInert)...)
	out = append(out,
		cell{ID: "op-f2", Stage: stageInert, KR: "extra", Command: "af down --all", Env: "operator", Start: "S1", Folder: "F2"},
		cell{ID: "bg-F2", Stage: stageInert, KR: "extra", Command: "bash routes/bg.sh (af down --all &)", Env: "env -i, backgrounded", Start: "S2", Folder: "F2"},
		cell{ID: "bg-F1", Stage: stageInert, KR: "extra", Command: "bash routes/bg.sh (af down --all &)", Env: "env -i, backgrounded", Start: "S2", Folder: "F1"},
	)
	out = append(out, kr1Cells(stageLive)...)
	return append(out, kr2kr3Cells(stageLive)...)
}

func bgScript(stage, folder string) string {
	return "env -i PATH=" + stage + "/bin:/usr/bin:/bin TMUX_TMPDIR=" + stage + " HOME=" + stage + "/home \\\n" +
		"  /bin/sh -c 'sleep 1; exec af down --all' > " + stage + "/bg-" + folder + ".out 2>&1 &\n" +
		"exit 0\n"
}
