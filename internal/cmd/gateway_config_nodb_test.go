package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const gatewayMasterKeyLine = "master_key: os.environ/LITELLM_MASTER_KEY"

const gatewayLaunchCommand = "litellm --port"

// The names litellm reads to build or select a database URL. The scrub is pane-local because a warm
// tmux server hands its global environment to every new pane, and the relaunch script's
// `set-environment -g -u` lines run only after both launches.
var gatewayDBEnvNames = []string{"DATABASE_URL", "DIRECT_URL", "DATABASE_HOST", "DATABASE_PORT", "DATABASE_USER",
	"DATABASE_USERNAME", "DATABASE_PASSWORD", "DATABASE_NAME", "DATABASE_SCHEMA", "IAM_TOKEN_DB_AUTH"}

var gatewayDBEnvScrub = "env -u " + strings.Join(gatewayDBEnvNames, " -u ") + " "

// gatewayNoDBConsequence is what a database in the gateway would break: no non-admin gateway principal
// can exist without one, and an exception reviewed under that premise is only as good as it.
const gatewayNoDBConsequence = "the LiteLLM gateway runs without a user/key database; re-evaluate any " +
	advisoryRegisterPath + " entry whose evidence rests on that before the gateway gains one"

// A database would first appear in the config quickstart.sh writes, in a checked-in config quickstart.sh
// left in place, or in the environment the gateway inherits at launch.
func gatewayConfigNoDBViolations(quickstart, consequence string) []string {
	var out []string
	launches := strings.Count(quickstart, gatewayLaunchCommand)
	if scrubbed := strings.Count(quickstart, gatewayDBEnvScrub+gatewayLaunchCommand); scrubbed != 2 || launches != 2 {
		out = append(out, fmt.Sprintf("quickstart.sh launches litellm %d time(s), %d of them right behind %q, want 2 of 2 (the api-key and codex-subscription pane commands): %s", launches, scrubbed, gatewayDBEnvScrub, consequence))
	}
	if n := strings.Count(strings.ToLower(strings.ReplaceAll(quickstart, gatewayDBEnvScrub, "")), "database_url"); n != 0 {
		out = append(out, fmt.Sprintf("quickstart.sh mentions database_url %d time(s) outside the launch scrub: %s", n, consequence))
	}
	if n := strings.Count(quickstart, gatewayMasterKeyLine); n != 2 {
		out = append(out, fmt.Sprintf("quickstart.sh has %d %q lines, want 2 (the api-key config and subscription_yaml_body): %s", n, gatewayMasterKeyLine, consequence))
	}
	return out
}

func gatewayCheckedInConfigNoDBViolations(path, config, consequence string) []string {
	if n := strings.Count(strings.ToLower(config), "database_url"); n != 0 {
		return []string{fmt.Sprintf("%s mentions database_url %d time(s): %s", path, n, consequence)}
	}
	return nil
}

const (
	gatewayFakeMasterKey = "sk-fake-master-key-bytes"
	gatewayFakeOpenAIKey = "sk-fake-openai-key-bytes"
)

type gatewayLaunchObservation struct {
	env  map[string]string
	argv string
}

// gatewayLaunchUnderInheritedDBEnv writes the relaunch script from quickstart's setup_litellm and runs
// it in mode with every scrubbed name inherited. The tmux stub runs the pane command in that inherited
// environment, as a tmux server holding it in its global environment would.
func gatewayLaunchUnderInheritedDBEnv(t *testing.T, quickstart, mode string) gatewayLaunchObservation {
	t.Helper()
	writer := relaunchWriterSource(t, extractShellFunction(quickstart, "setup_litellm"))
	root := t.TempDir()
	secrets := filepath.Join(root, ".agentfactory", "secrets")
	for path, body := range map[string]string{
		filepath.Join(secrets, "litellm.key"):                     gatewayFakeMasterKey,
		filepath.Join(secrets, "openai.key"):                      gatewayFakeOpenAIKey,
		filepath.Join(secrets, "chatgpt", "auth.json"):            `{"auth_mode":"chatgpt","tokens":{"refresh_token":"rt-fake"}}`,
		filepath.Join(root, ".agentfactory", "litellm-auth-mode"): mode + "\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	logs := t.TempDir()
	inherited := []string{"AF_TEST_UNRELATED=inherited"}
	for _, name := range gatewayDBEnvNames {
		inherited = append(inherited, name+"=inherited")
	}
	serverEnv := filepath.Join(logs, "tmux-server.env")
	if err := os.WriteFile(serverEnv, []byte(strings.Join(inherited, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	realEnv, err := exec.LookPath("env")
	if err != nil {
		t.Fatalf("resolving the real env: %v", err)
	}
	argvLog, envDump := filepath.Join(logs, "argv"), filepath.Join(logs, "litellm.env")

	bin := hermeticGatewayBinDir(t)
	writeCodexStub(t, bin, "env", `printf '%s\n' "$*" >> `+shq(argvLog)+`
exec `+shq(realEnv)+` "$@"
`)
	writeCodexStub(t, bin, "litellm", `if [ "$1" = "--version" ]; then echo "litellm-fake 1.93.2"; exit 0; fi
printf '%s\n' "$*" >> `+shq(argvLog)+`
exec `+shq(realEnv)+` > `+shq(envDump)+`
`)
	writeCodexStub(t, bin, "tmux", `case "$1" in
  has-session) exit 1 ;;
  list-panes) echo 4242; exit 0 ;;
  new-session)
    dir=""
    while [ $# -gt 1 ]; do
      case "$1" in -c) dir="$2"; shift 2 ;; *) shift ;; esac
    done
    cd "$dir" || exit 1
    set -a; . `+shq(serverEnv)+`; set +a
    exec /bin/sh -c "$1" ;;
  *) exit 0 ;;
esac
`)

	script := "set -euo pipefail\n" +
		"_write_relaunch() {\n" +
		"  local factory_root=\"$1\"\n" +
		"  local LITELLM_PORT=\"$2\"\n" +
		"  local LITELLM_AUTH_MODE=\"$3\"\n" +
		writer + "\n" +
		"  printf '%s' \"$relaunch_script\"\n" +
		"}\n" +
		"script_path=\"$(_write_relaunch " + shq(root) + " 45999 " + mode + ")\"\n" +
		"\"$script_path\"\n"
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = hermeticCodexEnv(bin, inherited...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("writing and running the %s gateway-relaunch.sh: %v\n%s", mode, err, out)
	}

	dump, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatalf("the %s relaunch never ran litellm: %v", mode, err)
	}
	obs := gatewayLaunchObservation{env: map[string]string{}}
	for _, line := range strings.Split(string(dump), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			obs.env[k] = v
		}
	}
	argv, _ := os.ReadFile(argvLog)
	obs.argv = string(argv)
	return obs
}

func TestGatewayConfigHasNoUserDatabase(t *testing.T) {
	src := readQuickstartSh(t)
	consequence := gatewayNoDBConsequence

	t.Run("each way the evidence can break is caught", func(t *testing.T) {
		withoutOne := strings.Replace(src, gatewayMasterKeyLine, "", 1)
		arms := map[string][]string{
			"yaml database_url":                    gatewayConfigNoDBViolations(src+"\n  database_url: os.environ/DATABASE_URL\n", consequence),
			"DATABASE_URL export":                  gatewayConfigNoDBViolations(src+"\nDATABASE_URL=postgres://x litellm --config .agentfactory/litellm.yaml\n", consequence),
			"a launch lost its scrub":              gatewayConfigNoDBViolations(strings.Replace(src, gatewayDBEnvScrub, "", 1), consequence),
			"a variable set again after the scrub": gatewayConfigNoDBViolations(strings.Replace(src, gatewayDBEnvScrub+gatewayLaunchCommand, gatewayDBEnvScrub+"DATABASE_URL=postgres://x "+gatewayLaunchCommand, 1), consequence),
			"a third, unscrubbed launch":           gatewayConfigNoDBViolations(src+"\n"+gatewayLaunchCommand+" 4000 --config .agentfactory/litellm.yaml\n", consequence),
			"a master_key line lost":               gatewayConfigNoDBViolations(withoutOne, consequence),
			"a third master_key":                   gatewayConfigNoDBViolations(src+"\n"+gatewayMasterKeyLine+"\n", consequence),
		}
		for _, f := range checkedInLitellmFiles {
			path := ".agentfactory/" + f
			v := gatewayCheckedInConfigNoDBViolations(path, readRepoFile(t, path)+"\ngeneral_settings:\n  database_url: os.environ/DATABASE_URL\n", consequence)
			if joined := strings.Join(v, "\n"); !strings.Contains(joined, path) {
				t.Errorf("seed database_url in %s: violation missing or does not name the file: %q", path, joined)
			}
			arms["seed database_url in "+path] = v
		}
		for name, v := range arms {
			if joined := strings.Join(v, "\n"); !strings.Contains(joined, consequence) {
				t.Errorf("%s: violation missing or does not state its consequence: %q", name, joined)
			}
		}
	})

	t.Run("an inherited database variable never reaches the gateway", func(t *testing.T) {
		for _, mode := range []string{"api-key", "codex-subscription"} {
			obs := gatewayLaunchUnderInheritedDBEnv(t, src, mode)
			for _, name := range gatewayDBEnvNames {
				if _, ok := obs.env[name]; ok {
					t.Errorf("%s launch: the inherited %s reached litellm: %s", mode, name, consequence)
				}
			}
			if got := obs.env["AF_TEST_UNRELATED"]; got != "inherited" {
				t.Errorf("%s launch: an unrelated inherited variable arrived as %q, want it untouched", mode, got)
			}
			if got := obs.env["LITELLM_MASTER_KEY"]; got != gatewayFakeMasterKey {
				t.Errorf("%s launch: LITELLM_MASTER_KEY = %q, want the litellm.key bytes", mode, got)
			}
			if mode == "api-key" && obs.env["OPENAI_API_KEY"] != gatewayFakeOpenAIKey {
				t.Errorf("api-key launch: OPENAI_API_KEY = %q, want the openai.key bytes", obs.env["OPENAI_API_KEY"])
			}
			if mode == "codex-subscription" && !strings.HasSuffix(obs.env["CHATGPT_TOKEN_DIR"], "/.agentfactory/secrets/chatgpt") {
				t.Errorf("codex-subscription launch: CHATGPT_TOKEN_DIR = %q, want the factory's secrets/chatgpt dir", obs.env["CHATGPT_TOKEN_DIR"])
			}
			for _, secret := range []string{gatewayFakeMasterKey, gatewayFakeOpenAIKey} {
				if strings.Contains(obs.argv, secret) {
					t.Errorf("%s launch: a secret reached a process argv:\n%s", mode, obs.argv)
				}
			}
		}
	})

	violations := gatewayConfigNoDBViolations(src, consequence)
	for _, f := range checkedInLitellmFiles {
		path := ".agentfactory/" + f
		violations = append(violations, gatewayCheckedInConfigNoDBViolations(path, readRepoFile(t, path), consequence)...)
	}
	for _, v := range violations {
		t.Error(v)
	}
}
