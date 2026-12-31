package cmd

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
)

func gatewayAuthStatusLaunch(t *testing.T, root string) map[string]any {
	t.Helper()
	t.Chdir(root)
	t.Setenv("AF_ROOT", "")
	t.Setenv("AF_ROLE", "")
	if err := gatewayAuthStatusCmd.Flags().Set("json", "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gatewayAuthStatusCmd.Flags().Set("json", "false") })
	var out strings.Builder
	gatewayAuthStatusCmd.SetOut(&out)
	if err := runGatewayAuthStatus(gatewayAuthStatusCmd, nil); err != nil {
		t.Fatalf("runGatewayAuthStatus: %v", err)
	}
	var rec struct {
		Launch map[string]any `json:"launch"`
	}
	if err := json.Unmarshal([]byte(out.String()), &rec); err != nil {
		t.Fatalf("status --json is not JSON: %v\n%s", err, out.String())
	}
	if rec.Launch == nil {
		t.Fatalf("status --json printed no launch object although .runtime/gateway/launch.json exists:\n%s", out.String())
	}
	return rec.Launch
}

// TestGatewayAuthStatusJSONFromRealWriter is T-6 (issue 934 KR-6): the launch record the real
// gateway script writes is the one `af gateway auth status --json` reads back, and records already
// on disk with a string pane_pid keep reading.
func TestGatewayAuthStatusJSONFromRealWriter(t *testing.T) {
	newRoot := func(t *testing.T) *relaunchRig {
		r := newRelaunchRig(t)
		writeAgentsJSON(t, r.root, `{"agents":{"manager":{"type":"interactive","description":"c"}}}`)
		if err := os.WriteFile(config.FactoryConfigPath(r.root), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		r.seedGateway("codex-subscription")
		return r
	}

	t.Run("record_from_the_real_writer", func(t *testing.T) {
		r := newRoot(t)
		script := r.writeGatewayScript(freeLoopbackPort(t))
		if out, err := r.run([]string{script}); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		launch := gatewayAuthStatusLaunch(t, r.root)
		if launch["litellm_version"] != "litellm-fake 1.93.0" {
			t.Errorf("launch.litellm_version = %#v, want the probe's line", launch["litellm_version"])
		}
		if pid, ok := launch["pane_pid"].(float64); !ok || pid != 4242 {
			t.Errorf("launch.pane_pid = %#v, want the number 4242", launch["pane_pid"])
		}
	})

	for raw, want := range map[string]any{`"344752"`: float64(344752), `"abc"`: nil} {
		t.Run("stored_pane_pid_"+strings.Trim(raw, `"`), func(t *testing.T) {
			r := newRoot(t)
			r.write(".runtime/gateway/launch.json", `{"v":1,"mode":"codex-subscription","config_sha256":"abc123",`+
				`"litellm_version":"LiteLLM: Current Version = 1.93.0","credential_ref":"1","port":4000,`+
				`"factory_root":"`+r.root+`","launched_at":1,"pane_pid":`+raw+`}`)
			launch := gatewayAuthStatusLaunch(t, r.root)
			if launch["litellm_version"] != "LiteLLM: Current Version = 1.93.0" {
				t.Errorf("launch.litellm_version = %#v", launch["litellm_version"])
			}
			if got := launch["pane_pid"]; got != want {
				t.Errorf("launch.pane_pid = %#v, want %#v", got, want)
			}
		})
	}
}
