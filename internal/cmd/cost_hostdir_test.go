//go:build !integration

package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// The expected names were printed by node running the host bundle's k/K0/Pe/sre verbatim.
func TestHostProjectDirNameMatchesHostVectors(t *testing.T) {
	long := "/srv/" + strings.Repeat("r", 210) + "/.agentfactory/agents/alpha"
	longPrefix := "-srv-" + strings.Repeat("r", 195)
	for _, c := range []struct{ path, want string }{
		{"/home/dev/My Repo/.agentfactory/agents/alpha", "-home-dev-My-Repo--agentfactory-agents-alpha"},
		{long, longPrefix + "-xpeig1"},
		{long + "/nest", longPrefix + "-yovj22"},
		{"/srv/café/a_b.c+d@e~f", "-srv-caf--a-b-c-d-e-f"},
		{"/srv/\U0001F600/alpha", "-srv----alpha"},
		{"/srv/" + strings.Repeat("é", 199) + "/x", "-srv-" + strings.Repeat("-", 195) + "-dt9h85"},
	} {
		if got := hostProjectDirName(c.path); got != c.want {
			t.Errorf("host name of %q = %q, want %q", c.path, got, c.want)
		}
	}
}

func costfxFactoryAt(t *testing.T, root string, agents ...string) *costfxFactory {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".agentfactory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.FactoryConfigPath(root), []byte(`{"type":"factory","version":1,"name":"costfx"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	entries := map[string]map[string]string{}
	dirs := map[string]string{}
	for _, a := range agents {
		entries[a] = map[string]string{"type": "autonomous", "description": "costfx agent"}
		dirs[a] = config.AgentDir(root, a)
	}
	raw, err := json.Marshal(map[string]any{"agents": entries})
	if err != nil {
		t.Fatal(err)
	}
	writeTestAgentsConfig(t, root, string(raw))
	return wrFactoryAt(t, root, costfxGateOn(t, root), dirs)
}

// A recorded transcript_dir is the host's own directory, named by the host's rule, which af's slug
// does not reproduce for a root with a space or an agent directory past 200 characters.
func TestSettleHostNamedRecordedDirCommits(t *testing.T) {
	for _, c := range []struct {
		name, leaf string
		worktree   bool
	}{
		{"space", "My Repo", false},
		{"long", strings.Repeat("r", 210), false},
		{"space worktree", "My Repo", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := costfxFactoryAt(t, filepath.Join(costfxRealTempDir(t), c.leaf), "alpha")
			nestedCWD := filepath.Join(f.agentDir("alpha"), "nest")
			if c.worktree {
				f.inWorktree("wt-x", "alpha")
				nestedCWD = filepath.Join(f.worktreePath("wt-x"), "internal")
				if err := os.MkdirAll(nestedCWD, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			ad := f.agentDir("alpha")
			host := filepath.Join(f.ConfigDir, "projects", hostProjectDirName(ad))
			if filepath.Base(host) == transcriptDirSlug.Replace(ad) {
				t.Fatalf("precondition: the host name %q equals af's slug", filepath.Base(host))
			}
			e := setlAt(10 * time.Minute)
			r := f.run("alpha", "inst-1")
			r.TranscriptDir = host
			r.instanceStart(costfxT0)
			r.sessionStart(costfxT0.Add(time.Second), "s1")
			r.step(setlAt(10*time.Second), e, "st-1", 1, "s1")
			uOwn, uNest := discU(1), discU(7)
			f.writeTx(filepath.Join(host, "s1.jsonl"), costfxTxCtx{Session: "s1", Entrypoint: "cli", CWD: ad}, e.Add(30*time.Second),
				costfxPrompt(setlAt(11*time.Second), "go"),
				costfxBash("m-launch", setlAt(2*time.Minute), uOwn, "tu-claude", `claude -p "draft"`, false),
				costfxBashResult(setlAt(4*time.Minute), "m-launch", "tu-claude", ""),
				discAsst("m-post", e.Add(30*time.Second), "end_turn", discU(2)),
				costfxHostEnd())
			f.writeTx(filepath.Join(f.ConfigDir, "projects", hostProjectDirName(nestedCWD), "n1.jsonl"),
				costfxTxCtx{Session: "n1", Entrypoint: "sdk-cli", CWD: nestedCWD}, setlAt(3*time.Minute+31*time.Second),
				costfxPrompt(setlAt(3*time.Minute), "nested"),
				discAsst("m-nest", setlAt(3*time.Minute+30*time.Second), "end_turn", uNest),
				costfxHostEnd())
			f.settle("alpha", e.Add(costGradingAllowance+time.Minute))
			recs := f.cost("alpha")
			s := discCommit(t, recs, discStep("inst-1", "st-1"))
			discWant(t, "own part", s.ByPart[telemetry.PartOwn], discTok(uOwn))
			discWant(t, "nested part in the host-named sibling", s.ByPart[telemetry.PartNested], discTok(uNest))
			discExact(t, "the step", s)
		})
	}
}

// A directory named after neither af's slug nor the host's name for the agent directory, whose
// sessions carry another spelling of that directory as their cwd, must never yield an exact figure:
// its files would be listed but attributed to nobody.
func TestSettleUnmatchedRecordedDirNeverExact(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	phys := "/phys/spelling/.agentfactory/agents/alpha"
	dir := filepath.Join(f.ConfigDir, "projects", hostProjectDirName(phys))
	e := setlAt(10 * time.Minute)
	r := f.run("alpha", "inst-1")
	r.TranscriptDir = dir
	r.instanceStart(costfxT0)
	r.sessionStart(costfxT0.Add(time.Second), "s1")
	r.step(setlAt(10*time.Second), e, "st-1", 1, "s1")
	f.writeTx(filepath.Join(dir, "s1.jsonl"), costfxTxCtx{Session: "s1", Entrypoint: "cli", CWD: phys}, e.Add(time.Minute),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(time.Minute), "end_turn", discU(1)),
		discAsst("m-after", e.Add(5*time.Second), "end_turn", discU(4)),
		costfxHostEnd())
	f.settle("alpha", e.Add(costGradingAllowance+3*time.Minute))
	discNoCommit(t, f.cost("alpha"), discStep("inst-1", "st-1"), "no listed file is the agent's own, so nothing proves the step")
}

// Recording another agent's directory lists that agent's files, but none of them becomes this
// agent's own work: the per-file cwd binding refuses them.
func TestSettleOtherAgentsRecordedDirNotOwnWork(t *testing.T) {
	f := newCostfxFactory(t, "alpha", "beta")
	e := setlAt(10 * time.Minute)
	ra := f.run("alpha", "inst-a")
	ra.TranscriptDir = f.projectDir("beta")
	ra.instanceStart(costfxT0)
	ra.sessionStart(costfxT0.Add(time.Second), "sa")
	ra.step(setlAt(10*time.Second), e, "st-1", 1, "sa")
	rb := f.run("beta", "inst-b")
	rb.instanceStart(costfxT0)
	rb.sessionStart(costfxT0.Add(2*time.Second), "sb")
	rb.step(setlAt(12*time.Second), e, "st-1", 1, "sb")
	f.pane("beta", "sb", e.Add(30*time.Second),
		costfxPrompt(setlAt(13*time.Second), "go"),
		discAsst("m-b", setlAt(time.Minute), "end_turn", discU(5)),
		discAsst("m-b-post", e.Add(30*time.Second), "end_turn", discU(9)),
		costfxHostEnd())
	f.fidelityGrader("beta", "gb", ra.Formula, "st-1", e.Add(10*time.Second), discU(6))
	f.settle("alpha", e.Add(costForceHorizon+time.Minute))
	for key, s := range costfxFold(f.cost("alpha")) {
		if s.Total != (costfxTokens{}) {
			t.Errorf("alpha scope %+v counted %+v from beta's directory", key, s.Total)
		}
	}
}
