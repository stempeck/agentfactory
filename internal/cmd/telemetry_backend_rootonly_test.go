package cmd

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The openobserve register entries rest on these facts: GHSA-3jpx needs a configured mail path. The
// route scan keeps true the root-only premise an entry for a multi-principal advisory would rest on.
const telemetryBackendRootOnlyConsequence = "the OpenObserve telemetry backend runs with root as its only principal, " +
	"in the default organization, with no SMTP; re-review every openobserve entry in " + advisoryRegisterPath +
	" whose evidence rests on that before the backend gains another principal, organization, alert or mail path"

var openobserveLaunchEnv = []string{"ZO_DATA_DIR", "ZO_GRPC_ADDR", "ZO_HTTP_ADDR", "ZO_HTTP_PORT", "ZO_ROOT_USER_EMAIL", "ZO_ROOT_USER_PASSWORD"}

var (
	zoAssignment = regexp.MustCompile(`\bZO_[A-Z0-9_]+=`)
	// Anchored to OpenObserve's shapes because af's console serves its own /api/ routes and "alerts" is an af word.
	// af's endpoint already ends in /api/default, where OpenObserve v1.2.0 serves no bare /alerts route.
	openobserveManagementRoute = regexp.MustCompile("/api/(organizations\\b|(v2/)?(default|_meta)/(users|organizations|service_accounts|alerts|destinations|invites|member_subscription)\\b)|[\"'`]/(users|organizations|service_accounts|invites|member_subscription|alerts/(templates|destinations))\\b")
)

func telemetryBackendRootOnlyViolations(quickstart string, sources map[string]string, consequence string) []string {
	var out []string
	launches := 0
	for i, line := range strings.Split(quickstart, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") || !zoAssignment.MatchString(line) {
			continue
		}
		launches++
		var names []string
		for _, m := range zoAssignment.FindAllString(line, -1) {
			names = append(names, strings.TrimSuffix(m, "="))
		}
		sort.Strings(names)
		if strings.Join(names, " ") != strings.Join(openobserveLaunchEnv, " ") {
			out = append(out, fmt.Sprintf("quickstart.sh:%d sets %v, want exactly %v: %s", i+1, names, openobserveLaunchEnv, consequence))
		}
	}
	if launches != 2 {
		out = append(out, fmt.Sprintf("quickstart.sh sets ZO_* variables on %d line(s), want 2 (setup_telemetry's launch and the relaunch hook): %s", launches, consequence))
	}
	paths := make([]string, 0, len(sources)+1)
	for p := range sources {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range append([]string{"quickstart.sh"}, paths...) {
		src := sources[p]
		if p == "quickstart.sh" {
			src = quickstart
		}
		if strings.Contains(src, "ZO_SMTP") {
			out = append(out, fmt.Sprintf("%s mentions ZO_SMTP: %s", p, consequence))
		}
		if m := openobserveManagementRoute.FindString(src); m != "" {
			out = append(out, fmt.Sprintf("%s calls the OpenObserve management route %q: %s", p, m, consequence))
		}
	}
	return out
}

func withoutFirstLineContaining(src, substr string) string {
	lines := strings.Split(src, "\n")
	for i, l := range lines {
		if strings.Contains(l, substr) {
			return strings.Join(append(lines[:i:i], lines[i+1:]...), "\n")
		}
	}
	return src
}

func shippedBackendSources(t *testing.T) map[string]string {
	t.Helper()
	root := findModuleRoot(t)
	sources := map[string]string{"quickdocker.sh": readRepoFile(t, "quickdocker.sh")}
	for _, dir := range []string{"cmd", "internal", "web"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			switch ext := filepath.Ext(path); {
			case strings.HasSuffix(path, "_test.go"):
				return nil
			case ext == ".go" || ext == ".js" || ext == ".sh" || ext == ".html":
				rel, _ := filepath.Rel(root, path)
				sources[filepath.ToSlash(rel)] = readRepoFile(t, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", dir, err)
		}
	}
	return sources
}

func TestTelemetryBackendIsRootOnly(t *testing.T) {
	quickstart := readQuickstartSh(t)
	sources := shippedBackendSources(t)
	consequence := telemetryBackendRootOnlyConsequence

	t.Run("each way the evidence can break is caught", func(t *testing.T) {
		launch := `ZO_GRPC_ADDR="127.0.0.1"`
		if strings.Count(quickstart, launch) != 2 {
			t.Fatalf("quickstart.sh has %d %s assignments, want 2 to seed the arms from", strings.Count(quickstart, launch), launch)
		}
		withGo := func(src string) map[string]string {
			s := map[string]string{"internal/cmd/x.go": src}
			for k, v := range sources {
				s[k] = v
			}
			return s
		}
		arms := map[string][]string{
			"an SMTP variable on a launch": telemetryBackendRootOnlyViolations(strings.Replace(quickstart, launch, launch+` ZO_SMTP_ENABLED="true"`, 1), sources, consequence),
			"a second user on a launch":    telemetryBackendRootOnlyViolations(strings.Replace(quickstart, launch, launch+` ZO_SERVICE_ACCOUNT_EMAIL="a@b"`, 1), sources, consequence),
			"a third launch":               telemetryBackendRootOnlyViolations(quickstart+"\nZO_HTTP_PORT=5081 openobserve\n", sources, consequence),
			"a launch lost":                telemetryBackendRootOnlyViolations(withoutFirstLineContaining(quickstart, launch), sources, consequence),
			"quickstart creates a user":    telemetryBackendRootOnlyViolations(quickstart+"\ncurl -X POST \"http://127.0.0.1:$TELEMETRY_PORT/api/default/users\"\n", sources, consequence),
			"af creates an organization":   telemetryBackendRootOnlyViolations(quickstart, withGo(`u := endpoint + "/api/organizations"`), consequence),
			"af creates an alert":          telemetryBackendRootOnlyViolations(quickstart, withGo(`u := base + "/api/default/alerts/templates/x"`), consequence),
			"af appends a users path":      telemetryBackendRootOnlyViolations(quickstart, withGo(`u := joinEndpoint(cfg.Endpoint, "/users")`), consequence),
			"af appends an alerts path":    telemetryBackendRootOnlyViolations(quickstart, withGo("const p = `/alerts/templates`"), consequence),
			"af calls the v2 alerts API":   telemetryBackendRootOnlyViolations(quickstart, withGo(`telemetryAlertsPath = "/api/v2/default/alerts"`), consequence),
			"af adds a _meta user":         telemetryBackendRootOnlyViolations(quickstart, withGo(`u := base + "/api/_meta/users"`), consequence),
			"af joins a destinations path": telemetryBackendRootOnlyViolations(quickstart, withGo(`u := joinEndpoint(cfg.Endpoint, "/alerts/destinations")`), consequence),
			"af sets an SMTP variable":     telemetryBackendRootOnlyViolations(quickstart, withGo(`os.Setenv("ZO_SMTP_HOST", h)`), consequence),
		}
		for name, v := range arms {
			if joined := strings.Join(v, "\n"); !strings.Contains(joined, consequence) {
				t.Errorf("%s: violation missing or does not state its consequence: %q", name, joined)
			}
		}
	})

	t.Run("af's own routes are not OpenObserve routes", func(t *testing.T) {
		const seeded = "web/internal/server/x.go"
		src := `s.mux.HandleFunc("GET /api/recovery/alerts", h)` + "\n" + `x := "/alerts"`
		for _, v := range telemetryBackendRootOnlyViolations(quickstart, map[string]string{seeded: src}, consequence) {
			if strings.HasPrefix(v, seeded+" ") {
				t.Errorf("an af route is flagged as an OpenObserve route: %s", v)
			}
		}
	})

	if _, ok := sources["internal/cmd/telemetry_usage.go"]; !ok {
		t.Fatalf("the source walk did not reach internal/cmd/telemetry_usage.go, the af client of the backend")
	}
	for _, p := range []string{"quickdocker.sh", "cmd/af/main.go", "web/internal/server/server.go"} {
		if _, ok := sources[p]; !ok {
			t.Fatalf("the scanned sources do not include %s", p)
		}
	}
	for _, ext := range []string{".js", ".sh", ".html"} {
		reached := false
		for p := range sources {
			if p != "quickdocker.sh" && strings.HasSuffix(p, ext) {
				reached = true
				break
			}
		}
		if !reached {
			t.Fatalf("the source walk reached no %s file under cmd/, internal/ or web/", ext)
		}
	}
	for _, v := range telemetryBackendRootOnlyViolations(quickstart, sources, consequence) {
		t.Error(v)
	}
}
