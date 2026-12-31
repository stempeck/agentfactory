package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
)

// codexNewestFamilyModels is the newest listed model of each family a gateway model list routes to, in
// the model catalog of the Codex release quickstart.sh pins (codex-rs/models-manager/models.json at
// rust-v<release>). ADR-030's 2026-12-29 amendment moves the gateway lists with the pin: each list
// gains a lane for the newer model of a family it routes to, and its aliases route to that model.
var codexNewestFamilyModels = struct {
	release string
	newest  map[string]string
}{
	release: "0.180.0",
	newest:  map[string]string{"sol": "gpt-6.2-sol", "terra": "gpt-6.1-terra", "luna": "gpt-6-luna"},
}

var gptLaneRe = regexp.MustCompile(`^gpt-([0-9]+(?:\.[0-9]+)*)-([a-z]+)$`)

// gptLane splits a Codex model id gpt-<version>-<family> into its family and numeric version.
func gptLane(id string) (family string, version []int, ok bool) {
	m := gptLaneRe.FindStringSubmatch(id)
	if m == nil {
		return "", nil, false
	}
	for _, part := range strings.Split(m[1], ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return "", nil, false
		}
		version = append(version, n)
	}
	return m[2], version, true
}

func versionLess(a, b []int) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

// newestServedLane is the served lane of family with the highest version, or "" when none is served.
func newestServedLane(served map[string]bool, family string) string {
	best, bestVersion := "", []int(nil)
	for lane := range served {
		if f, v, ok := gptLane(lane); ok && f == family && (best == "" || versionLess(bestVersion, v)) {
			best, bestVersion = lane, v
		}
	}
	return best
}

// aliasFollowsProfileLane reports whether an alias routed to lane honours the profile's lane: the same
// size family as profileLane and the newest lane of that family the list serves. An id outside the
// gpt-<version>-<family> grammar has no family to follow, so it must equal the profile's lane.
func aliasFollowsProfileLane(lane, profileLane string, served map[string]bool) bool {
	family, _, ok := gptLane(profileLane)
	if !ok {
		return lane == profileLane
	}
	aliasFamily, _, ok := gptLane(lane)
	return ok && aliasFamily == family && lane == newestServedLane(served, family)
}

func laneOfBackend(backend string) string { return backend[strings.LastIndex(backend, "/")+1:] }

func servedLanes(entries []litellmSeedEntry) map[string]bool {
	served := map[string]bool{}
	for _, e := range entries {
		if !strings.HasPrefix(e.name, "claude-") {
			served[e.name] = true
		}
	}
	return served
}

type gatewayModelList struct {
	source     string
	entries    []litellmSeedEntry
	launchable bool
}

// codexGatewayModelLists are the gateway model lists this repository ships that route to Codex model
// families: the two checked-in gateway configs, the subscription seed a fresh bootstrap writes, and the
// operator example in USING_LITELLM.md.
func codexGatewayModelLists(t *testing.T) []gatewayModelList {
	t.Helper()
	root := findModuleRoot(t)
	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(b)
	}
	var lists []gatewayModelList
	for _, file := range checkedInLitellmFiles {
		rel := ".agentfactory/" + file
		lists = append(lists, gatewayModelList{rel, parseLitellmSeedEntries(t, read(rel)), true})
	}
	return append(lists,
		gatewayModelList{"quickstart.sh subscription seed", parseLitellmSeedEntries(t, subscriptionSeedBlock(t, setupLitellmSource(t, root))), true},
		gatewayModelList{"USING_LITELLM.md Codex-family example", usingLitellmCodexExample(t, read("USING_LITELLM.md")), false},
	)
}

// usingLitellmCodexExample returns the entries of the one yaml block in USING_LITELLM.md that serves a
// Codex model family. It is found by content, not by the prose around it, so rewording that prose
// cannot silently drop the example from the checks.
func usingLitellmCodexExample(t *testing.T, doc string) []litellmSeedEntry {
	t.Helper()
	var found [][]litellmSeedEntry
	for _, block := range regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllStringSubmatch(doc, -1) {
		if !strings.Contains(block[1], "model_list:") {
			continue
		}
		entries := parseLitellmSeedEntries(t, block[1])
		for lane := range servedLanes(entries) {
			if _, _, ok := gptLane(lane); ok {
				found = append(found, entries)
				break
			}
		}
	}
	if len(found) != 1 {
		t.Fatalf("USING_LITELLM.md has %d yaml model lists serving a Codex model family, want exactly 1", len(found))
	}
	return found[0]
}

func checkedInModelsRegistry(t *testing.T) *config.ModelsConfig {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(findModuleRoot(t), ".agentfactory", "models.json"))
	if err != nil {
		t.Fatalf("read checked-in .agentfactory/models.json: %v", err)
	}
	var reg config.ModelsConfig
	if err := json.Unmarshal(b, &reg); err != nil {
		t.Fatalf("parse checked-in .agentfactory/models.json: %v", err)
	}
	return &reg
}

// The family table describes one Codex release; a pin move must restate it from that release's catalog.
func TestCodexNewestFamilyModelsDescribeThePinnedRelease(t *testing.T) {
	if pin := quickstartPin(t, "CODEX_VERSION"); pin != codexNewestFamilyModels.release {
		t.Errorf("quickstart.sh pins CODEX_VERSION=%q, but codexNewestFamilyModels describes Codex %q; restate it from "+
			"that release's codex-rs/models-manager/models.json", pin, codexNewestFamilyModels.release)
	}
}

type codexCatalogModel struct {
	Slug                 string   `json:"slug"`
	Visibility           string   `json:"visibility"`
	MinimalClientVersion string   `json:"minimal_client_version"`
	AvailableInPlans     []string `json:"available_in_plans"`
}

// pinnedCodexCatalog is testdata's trimmed copy of the model catalog of the Codex release quickstart.sh
// pins. It is regenerated on a pin move with
// jq '{release: "<ver>", models: [.models[] | {slug, visibility, minimal_client_version, available_in_plans}]}'
// over codex-rs/models-manager/models.json at rust-v<ver>, so the checks below derive from the vendor's
// data instead of trusting codexNewestFamilyModels.
func pinnedCodexCatalog(t *testing.T) (release string, raw []byte, models []codexCatalogModel) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "codex-models-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("want exactly one testdata/codex-models-<release>.json, got %v (err %v)", files, err)
	}
	raw, err = os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Release string              `json:"release"`
		Models  []codexCatalogModel `json:"models"`
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatalf("parse %s: %v", files[0], err)
	}
	if want := "codex-models-" + catalog.Release + ".json"; filepath.Base(files[0]) != want || len(catalog.Models) == 0 {
		t.Fatalf("%s states release %q and %d models; its name must be %s and it must list models", files[0], catalog.Release, len(catalog.Models), want)
	}
	return catalog.Release, raw, catalog.Models
}

// PR #942 T3: the catalog the family checks derive from is the pinned release's, so a pin move that
// leaves it behind fails here rather than letting a stale table and stale lists agree.
func TestCodexCatalogFixtureIsThePinnedRelease(t *testing.T) {
	release, _, _ := pinnedCodexCatalog(t)
	pin := quickstartPin(t, "CODEX_VERSION")
	if release != pin || release != codexNewestFamilyModels.release {
		t.Errorf("testdata catalog is Codex %s, quickstart.sh pins %s, codexNewestFamilyModels describes %s; re-fetch the "+
			"pinned release's codex-rs/models-manager/models.json and restate both", release, pin, codexNewestFamilyModels.release)
	}
}

// PR #942 T2: ChatGPT serves a model only on the plans its catalog entry lists, so every plan a
// subscription alias loses by following its family's newest model is named, with that model, where
// subscription mode's gotchas are.
func TestUsingLitellmSubscriptionGotchasNameThePlansItsAliasesLose(t *testing.T) {
	_, _, models := pinnedCodexCatalog(t)
	plans := map[string]map[string]bool{}
	for _, m := range models {
		plans[m.Slug] = map[string]bool{}
		for _, p := range m.AvailableInPlans {
			plans[m.Slug][p] = true
		}
	}
	profile := checkedInModelsRegistry(t).Models["codex-subscription"]
	mainLane, haikuLane := profile["ANTHROPIC_MODEL"], profile["ANTHROPIC_DEFAULT_HAIKU_MODEL"]
	if plans[mainLane] == nil || plans[haikuLane] == nil {
		t.Fatalf("the codex-subscription profile's main %q and haiku %q are not in the pinned catalog", mainLane, haikuLane)
	}

	lost := map[string]map[string]bool{}
	subscriptionLists := 0
	for _, list := range codexGatewayModelLists(t) {
		subscription := false
		for _, e := range list.entries {
			subscription = subscription || strings.HasPrefix(e.backend, "chatgpt/")
		}
		if !subscription {
			continue
		}
		subscriptionLists++
		for _, e := range list.entries {
			if !strings.HasPrefix(e.name, "claude-") {
				continue
			}
			from, to := mainLane, laneOfBackend(e.backend)
			if strings.HasPrefix(e.name, "claude-haiku") {
				from = haikuLane
			}
			if plans[to] == nil {
				t.Errorf("%s: %s routes to %s, which the pinned catalog does not list", list.source, e.name, to)
				continue
			}
			for p := range plans[from] {
				if !plans[to][p] {
					if lost[to] == nil {
						lost[to] = map[string]bool{}
					}
					lost[to][p] = true
				}
			}
		}
	}
	if subscriptionLists == 0 {
		t.Fatal("no gateway model list routes through the chatgpt/ backend")
	}

	gotchas := litellmDocSection(t, readUsingLitellmDoc(t), "### Gotchas specific to subscription mode")
	for model, ps := range lost {
		if !strings.Contains(gotchas, "`"+model+"`") {
			t.Errorf("subscription aliases route to %s, which lacks %d plans their profile lane serves, but the "+
				"subscription gotchas do not name `%s`", model, len(ps), model)
		}
		for p := range ps {
			if !strings.Contains(gotchas, "`"+p+"`") {
				t.Errorf("subscription gotchas do not name plan `%s`, on which the catalog does not offer %s", p, model)
			}
		}
	}
}

// Issue #941 C3b: a list serving a lane of a Codex family also serves that family's newest model.
func TestGatewayListsServeTheNewestModelOfEachFamily(t *testing.T) {
	for _, list := range codexGatewayModelLists(t) {
		served := servedLanes(list.entries)
		for lane := range served {
			family, _, ok := gptLane(lane)
			if !ok {
				continue
			}
			newest, known := codexNewestFamilyModels.newest[family]
			if !known {
				t.Errorf("%s serves %s, whose family %q has no newest model in codexNewestFamilyModels", list.source, lane, family)
				continue
			}
			if !served[newest] {
				t.Errorf("%s serves %s but not %s, the newest %s model Codex %s can use", list.source, lane, newest, family, codexNewestFamilyModels.release)
			}
		}
	}
}

// Issue #941 C3c: every claude-* alias routes to the newest model of the size family its profile class
// names — the main lane's family for the large classes, the haiku lane's family for claude-haiku-*.
func TestGatewayAliasesRouteToTheNewestModelOfTheirSizeFamily(t *testing.T) {
	codex := checkedInModelsRegistry(t).Models["codex"]
	mainFamily, _, okMain := gptLane(codex["ANTHROPIC_MODEL"])
	haikuFamily, _, okHaiku := gptLane(codex["ANTHROPIC_DEFAULT_HAIKU_MODEL"])
	if !okMain || !okHaiku {
		t.Fatalf("the codex profile's main %q and haiku %q are not Codex family ids", codex["ANTHROPIC_MODEL"], codex["ANTHROPIC_DEFAULT_HAIKU_MODEL"])
	}
	for _, list := range codexGatewayModelLists(t) {
		served := servedLanes(list.entries)
		aliases := 0
		for _, e := range list.entries {
			if !strings.HasPrefix(e.name, "claude-") {
				continue
			}
			aliases++
			family := mainFamily
			if strings.HasPrefix(e.name, "claude-haiku") {
				family = haikuFamily
			}
			lane, want := laneOfBackend(e.backend), codexNewestFamilyModels.newest[family]
			if lane != want {
				t.Errorf("%s: %s routes to %s, want %s, the newest %s model", list.source, e.name, lane, want, family)
			}
			if !served[lane] {
				t.Errorf("%s: %s routes to %s, which the list does not serve", list.source, e.name, lane)
			}
		}
		if aliases == 0 {
			t.Errorf("%s carries no claude-* alias", list.source)
		}
	}
}

// Issue #941 "keep each lane, because model profiles name them": every class id a gateway profile in
// .agentfactory/models.json names stays a served lane of each gateway config this factory can launch.
func TestGatewayListsKeepEveryLaneAGatewayProfileNames(t *testing.T) {
	reg := checkedInModelsRegistry(t)
	profiles := 0
	for _, list := range codexGatewayModelLists(t) {
		if !list.launchable {
			continue
		}
		served := servedLanes(list.entries)
		for name, profile := range reg.Models {
			if !strings.HasPrefix(profile[authTokenKey], secretPrefix) {
				continue
			}
			profiles++
			for _, id := range effectiveModelIDs(profile, nil) {
				if !served[id] {
					t.Errorf("%s no longer serves %s, which profile %q names", list.source, id, name)
				}
			}
		}
	}
	if profiles == 0 {
		t.Fatal("no gateway profile in .agentfactory/models.json, so nothing was checked")
	}
}

func TestAliasFollowsProfileLane(t *testing.T) {
	served := map[string]bool{"gpt-5.6-sol": true, "gpt-6.2-sol": true, "gpt-5.6-luna": true, "gpt-6-luna": true, "gpt-4o": true}
	for _, tc := range []struct {
		lane, profileLane string
		want              bool
	}{
		{"gpt-6.2-sol", "gpt-5.6-sol", true},
		{"gpt-5.6-sol", "gpt-5.6-sol", false},
		{"gpt-6-luna", "gpt-5.6-sol", false},
		{"gpt-6-luna", "gpt-5.6-luna", true},
		{"gpt-6.2-sol", "gpt-5.6-luna", false},
		{"gpt-4o", "gpt-4o", true},
		{"gpt-6.2-sol", "gpt-4o", false},
	} {
		if got := aliasFollowsProfileLane(tc.lane, tc.profileLane, served); got != tc.want {
			t.Errorf("aliasFollowsProfileLane(%q, %q) = %v, want %v", tc.lane, tc.profileLane, got, tc.want)
		}
	}
	if got := newestServedLane(map[string]bool{"gpt-6.10-sol": true, "gpt-6.9-sol": true}, "sol"); got != "gpt-6.10-sol" {
		t.Errorf("newestServedLane compares versions as text: got %q, want gpt-6.10-sol", got)
	}
}
