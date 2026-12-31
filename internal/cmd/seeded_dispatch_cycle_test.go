package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
)

func TestSeededFactory_FirstDispatchCycleSelectsALabelledIssue(t *testing.T) {
	src := newAFSourceWithConfigs(t, seamManifest(map[string]string{
		"dispatch.json": `{"repos":["stempeck/agentfactory-pro"],"trigger_label":"agentic","notify_on_complete":"manager",` +
			`"mappings":[{"labels":["bug"],"source":"issue","agent":"fable-implement"}],"interval_seconds":300,"retry_after_seconds":1800}`,
	}))
	root, configDir := seamFreshFactory(t)
	seedTestCheckout(t, root, "https://github.com/acme/widget.git")
	var seedOut bytes.Buffer
	if err := seedStarterConfigs(&seedOut, io.Discard, configDir, src, false); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// af install --agents is what adds the mapped formula agent; the seed holds only the built-in roles.
	agentsPath := config.AgentsConfigPath(root)
	raw, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	var agents map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &agents); err != nil {
		t.Fatal(err)
	}
	if _, ok := agents["agents"]["manager"]; !ok {
		t.Fatalf("seeded agents.json lacks manager, which notify_on_complete names:\n%s", raw)
	}
	agents["agents"]["fable-implement"] = json.RawMessage(`{"type":"autonomous","description":"d","formula":"fable-implement"}`)
	raw, err = json.Marshal(agents)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentsPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	t.Chdir(root)
	installFakeTmuxPresent(t)
	origAuth := checkGHAuth
	checkGHAuth = func() error { return nil }
	t.Cleanup(func() { checkGHAuth = origAuth })
	gh := fakeGHForDispatch(t)
	if err := os.WriteFile(filepath.Join(gh, "issues.json"), []byte(
		`[{"number":7,"title":"t","url":"https://github.com/acme/widget/issues/7","labels":[{"name":"agentic"},{"name":"bug"}]}]`,
	), 0o644); err != nil {
		t.Fatal(err)
	}
	setDispatchDryRun(t)

	cmd, out, errBuf := phase3Cmd()
	if err := runDispatch(cmd, nil); err != nil {
		t.Fatalf("runDispatch on a freshly seeded factory: %v\nstderr=%s\nseed output:\n%s", err, errBuf.String(), seedOut.String())
	}

	queried := false
	for _, argv := range ghArgv(t, gh) {
		if strings.Contains(argv, "stempeck/agentfactory-pro") {
			t.Errorf("gh was asked about the agentfactory clone's repository: %q", argv)
		}
		if strings.HasPrefix(argv, "issue list") && strings.Contains(argv, "--repo acme/widget") && strings.Contains(argv, "--label agentic") {
			queried = true
		}
	}
	if !queried {
		t.Errorf("no `gh issue list --repo acme/widget --label agentic` call; argv = %q", ghArgv(t, gh))
	}
	if want := "would dispatch acme/widget#7 to fable-implement"; !strings.Contains(out.String(), want) {
		t.Errorf("stdout = %q, want it to contain %q (stderr=%s)", out.String(), want, errBuf.String())
	}
}
