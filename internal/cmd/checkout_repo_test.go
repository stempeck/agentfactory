package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
)

const (
	sshGitHubPrefix      = "ssh://git@github.com/"
	userinfoGitHubPrefix = "https://user:tok@github.com/"
)

var githubRemoteCases = []struct{ origin, want string }{
	{"git@github.com:acme/widget.git", "acme/widget"},
	{"https://github.com/acme/widget.git", "acme/widget"},
	{"https://github.com/acme/widget", "acme/widget"},
	{sshGitHubPrefix + "acme/widget.git", "acme/widget"},
	{"", ""},
	{"https://gitlab.com/acme/widget.git", ""},
	{userinfoGitHubPrefix + "acme/widget.git", ""},
	{"https://github.com/acme/widget/", ""},
	{"https://github.com/acme", ""},
	{"https://GitHub.com/acme/widget.git", ""},
}

func TestDecisionRepo_ReadsOriginThroughRunGitDetect(t *testing.T) {
	origGit := runGitDetect
	t.Cleanup(func() { runGitDetect = origGit })
	for _, c := range githubRemoteCases {
		var gotArgs []string
		runGitDetect = func(workDir, name string, args ...string) string {
			gotArgs = append([]string{workDir, name}, args...)
			return c.origin
		}

		if got := decisionRepo("/factory"); got != c.want {
			t.Errorf("origin %q: decisionRepo = %q, want %q", c.origin, got, c.want)
		}
		if want := []string{"/factory", "git", "remote", "get-url", "origin"}; !slices.Equal(gotArgs, want) {
			t.Errorf("decisionRepo ran %q, want %q", gotArgs, want)
		}
	}
}

func TestGithubRepoFromRemote(t *testing.T) {
	for _, c := range githubRemoteCases {
		if got := githubRepoFromRemote(c.origin); got != c.want {
			t.Errorf("githubRepoFromRemote(%q) = %q, want %q", c.origin, got, c.want)
		}
	}
}

// stubSeedOriginRemote swaps the seed's origin read for a canned answer and reports whether it ran.
func stubSeedOriginRemote(t *testing.T, origin string) *bool {
	t.Helper()
	called := new(bool)
	orig := seedOriginRemote
	seedOriginRemote = func(string) string {
		*called = true
		return origin
	}
	t.Cleanup(func() { seedOriginRemote = orig })
	return called
}

// seedTestCheckout makes root look like the top of a checkout whose origin is the given URL.
func seedTestCheckout(t *testing.T, root, origin string) *bool {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return stubSeedOriginRemote(t, origin)
}

func checkoutRepoGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

func requireIsolatedGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
}

func newOriginRepo(t *testing.T, dir, origin string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	checkoutRepoGit(t, dir, "init", "-q")
	checkoutRepoGit(t, dir, "remote", "add", "origin", origin)
}

func TestSeedDispatchRepos_Preconditions(t *testing.T) {
	const (
		noRepo     = "its origin is not a plain GitHub URL (credentials in the URL are not read)"
		unreadable = "its origin remote could not be read (none is set, or git cannot run)"
	)
	for _, c := range []struct {
		name       string
		origin     string
		wantRepos  []string
		wantReason string
	}{
		{"empty origin", "", []string{}, unreadable},
		{"another host", "https://gitlab.com/acme/widget.git", []string{}, noRepo},
		{"userinfo", userinfoGitHubPrefix + "acme/widget.git", []string{}, noRepo},
		{"trailing slash", "https://github.com/acme/widget/", []string{}, noRepo},
		{"uppercase host", "https://GitHub.com/acme/widget.git", []string{}, noRepo},
		{"dot-dot owner", "https://github.com/../x", []string{}, noRepo},
		{"leading dash owner", "https://github.com/-x/y", []string{}, noRepo},
		{"query string", "https://github.com/o/n?x=1", []string{}, noRepo},
		{"scp shape", "git@github.com:acme/widget.git", []string{"acme/widget"}, ""},
		{"https shape", "https://github.com/acme/widget.git", []string{"acme/widget"}, ""},
		{"ssh shape", sshGitHubPrefix + "acme/widget.git", []string{"acme/widget"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			seedTestCheckout(t, root, c.origin)
			repos, reason := seedDispatchRepos(root)
			if !slices.Equal(repos, c.wantRepos) || repos == nil || reason != c.wantReason {
				t.Errorf("seedDispatchRepos = (%q, %q), want (%q, %q)", repos, reason, c.wantRepos, c.wantReason)
			}
		})
	}

	t.Run("no .git", func(t *testing.T) {
		called := stubSeedOriginRemote(t, "https://github.com/acme/widget.git")
		repos, reason := seedDispatchRepos(t.TempDir())
		if repos == nil || len(repos) != 0 || reason != "the factory root is not the top of a git checkout" {
			t.Errorf("seedDispatchRepos = (%q, %q), want ([], the not-a-checkout reason)", repos, reason)
		}
		if *called {
			t.Error("origin must not be read when the factory root has no .git")
		}
	})
}

func TestSeedDispatchRepos_UnreadableOriginIsNotCalledANonGitHubURL(t *testing.T) {
	requireIsolatedGit(t)
	const unreadable = "its origin remote could not be read (none is set, or git cannot run)"

	t.Run("no origin remote", func(t *testing.T) {
		root := t.TempDir()
		checkoutRepoGit(t, root, "init", "-q")
		repos, reason := seedDispatchRepos(root)
		if repos == nil || len(repos) != 0 || reason != unreadable {
			t.Errorf("seedDispatchRepos = (%q, %q), want ([], %q)", repos, reason, unreadable)
		}
	})

	t.Run("git cannot run", func(t *testing.T) {
		root := t.TempDir()
		newOriginRepo(t, root, "https://github.com/acme/widget.git")
		t.Setenv("PATH", "")
		repos, reason := seedDispatchRepos(root)
		if repos == nil || len(repos) != 0 || reason != unreadable {
			t.Errorf("seedDispatchRepos = (%q, %q), want ([], %q)", repos, reason, unreadable)
		}
	})
}

func TestSeedOriginRemote_IgnoresExportedGitDir(t *testing.T) {
	requireIsolatedGit(t)
	base := t.TempDir()
	first, second := filepath.Join(base, "first"), filepath.Join(base, "second")
	newOriginRepo(t, first, "https://github.com/one/a.git")
	newOriginRepo(t, second, "https://github.com/two/b.git")

	// --git-dir already overrides GIT_DIR; only GIT_COMMON_DIR proves the environment is scrubbed.
	t.Setenv("GIT_DIR", filepath.Join(second, ".git"))
	t.Setenv("GIT_COMMON_DIR", filepath.Join(second, ".git"))

	if got := seedOriginRemote(first); got != "https://github.com/one/a.git" {
		t.Errorf("seedOriginRemote(first) = %q, want first's own origin", got)
	}
}

func TestSeedOriginRemote_NeverReadsAnEnclosingRepository(t *testing.T) {
	requireIsolatedGit(t)
	outer := filepath.Join(t.TempDir(), "outer")
	newOriginRepo(t, outer, "https://github.com/leak/one.git")
	factory := filepath.Join(outer, "factory")
	if err := os.MkdirAll(filepath.Join(factory, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	if got := seedOriginRemote(factory); got != "" {
		t.Errorf("seedOriginRemote on an invalid .git = %q, want \"\" (never the enclosing checkout's origin)", got)
	}
}

func seededDispatch(t *testing.T, configDir string) config.DispatchConfig {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(configDir, "dispatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg config.DispatchConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("seeded dispatch.json: %v\n%s", err, data)
	}
	return cfg
}

func seedSourceWithMapping(t *testing.T) string {
	t.Helper()
	return newAFSourceWithConfigs(t, seamManifest(map[string]string{
		"dispatch.json": seamDispatchWithMapping(`{"labels":["bug"],"source":"issue","agent":"fable-implement"}`, ""),
	}))
}

func TestSanitizeSeed_NeverEchoesOrigin(t *testing.T) {
	const secret = "ghp_SECRET123"
	root, configDir := seamFreshFactory(t)
	seedTestCheckout(t, root, "https://x-access-token:"+secret+"@github.com/"+"acme/widget.git")
	src := seedSourceWithMapping(t)

	var out bytes.Buffer
	if err := seedStarterConfigs(&out, io.Discard, configDir, src, false); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seeded, err := os.ReadFile(filepath.Join(configDir, "dispatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	seedLog, err := os.ReadFile(filepath.Join(configDir, ".config-seed.log"))
	if err != nil {
		t.Fatal(err)
	}
	clone, err := os.ReadFile(filepath.Join(src, ".agentfactory", "dispatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, records, err := sanitizeSeed("dispatch.json", clone, root)
	if err != nil {
		t.Fatal(err)
	}
	for label, s := range map[string]string{
		"seeded bytes": string(seeded), "records": strings.Join(records, "\n"),
		"stdout": out.String(), ".config-seed.log": string(seedLog),
	} {
		if strings.Contains(s, secret) {
			t.Errorf("%s echo the origin's credential:\n%s", label, s)
		}
	}
	if cfg := seededDispatch(t, configDir); cfg.Repos == nil || len(cfg.Repos) != 0 {
		t.Errorf("a credentialed origin must leave repos empty, got %q", cfg.Repos)
	}
	if !strings.Contains(out.String(), "repos left empty, its origin is not a plain GitHub URL (credentials in the URL are not read)") {
		t.Errorf("stdout must record why repos is empty; got:\n%s", out.String())
	}
}

func TestSanitizeSeed_OnlyTheCheckoutRepositoryArms(t *testing.T) {
	root := t.TempDir()
	seedTestCheckout(t, root, "https://github.com/acme/widget.git")
	in := seamDispatchWithMapping(`{"labels":["bug"],"source":"issue","agent":"fable-implement"}`, "")

	out, _, err := sanitizeSeed("dispatch.json", []byte(in), root)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatal(err)
	}
	if got := compactJSON(t, fields["repos"]); got != `["acme/widget"]` {
		t.Fatalf("the resolved seed's repos = %s, want [\"acme/widget\"]", got)
	}
	delete(fields, "repos")
	stripped, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.ParseDispatchConfig(stripped); !errors.Is(err, config.ErrMissingField) {
		t.Errorf("without the checkout's repository the seed must load as not configured, got %v\n%s", err, stripped)
	}
}

func TestSanitizeSeed_DispatchConfigFieldsAreClassified(t *testing.T) {
	replacedBySeed := []string{"repos", "crons"}
	keptFromClone := map[reflect.Type][]string{
		reflect.TypeOf(config.DispatchConfig{}):  {"trigger_label", "notify_on_complete", "mappings", "interval_seconds", "retry_after_seconds", "remove_trigger_after_dispatch", "workflows"},
		reflect.TypeOf(config.DispatchMapping{}): {"label", "labels", "source", "agent", "model"},
		reflect.TypeOf(config.Workflow{}):        {"label", "phases"},
	}
	seen := map[reflect.Type]bool{}
	var classify func(typ reflect.Type, top bool)
	classify = func(typ reflect.Type, top bool) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		kept, ok := keptFromClone[typ]
		if !ok {
			t.Errorf("%s is reachable from a dispatch.json field the seed keeps from the clone, but has no classification: list its JSON tags here after deciding whether the seed must clear any of them", typ)
			return
		}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if top && slices.Contains(replacedBySeed, tag) {
				continue
			}
			if !slices.Contains(kept, tag) {
				t.Errorf("%s.%s (json %q) is unclassified: decide whether the seed must clear it (it would otherwise be copied from the agentfactory clone into a new, armed factory), then list it here", typ, f.Name, tag)
				continue
			}
			if elem := structUnder(f.Type); elem != nil {
				classify(elem, false)
			}
		}
	}
	classify(reflect.TypeOf(config.DispatchConfig{}), true)
}

func structUnder(typ reflect.Type) reflect.Type {
	for {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			typ = typ.Elem()
		case reflect.Struct:
			return typ
		default:
			return nil
		}
	}
}

func TestSeedStarterConfigs_RealCheckoutOriginSeedsRepos(t *testing.T) {
	requireIsolatedGit(t)
	root, configDir := seamFreshFactory(t)
	newOriginRepo(t, root, "https://github.com/acme/widget.git")

	var out bytes.Buffer
	if err := seedStarterConfigs(&out, io.Discard, configDir, seedSourceWithMapping(t), false); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if cfg := seededDispatch(t, configDir); !slices.Equal(cfg.Repos, []string{"acme/widget"}) {
		t.Errorf("repos = %q, want [acme/widget] read from the real checkout's origin", cfg.Repos)
	}
	if !strings.Contains(out.String(), "repos set to acme/widget from this checkout's origin (was: marker-clone)") {
		t.Errorf("stdout must name the repository written; got:\n%s", out.String())
	}
}

func compactJSON(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		t.Fatalf("compacting %s: %v", raw, err)
	}
	return buf.String()
}
