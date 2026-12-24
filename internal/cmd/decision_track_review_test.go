package cmd

import "testing"

// The review keys of DD:788: a review thread is keyed by its thread id, a pull-request question without one by
// the hash of its normalised first line (RL-11). 22bdad517fc7 is `printf '%s' 'rename the flag?' | sha1sum`.
func TestDecisionTrack_ReviewSourceKeys(t *testing.T) {
	root, fake, inner := dvSetup(t)
	dvAsSupervisor(t, root, fake, 1)

	review := func(threadID string) map[string]any {
		in := map[string]any{
			"kind":      "review",
			"title":     "Flag name",
			"question":  "Rename the  FLAG?\nsecond line",
			"options":   dvOptionsJSON("a", "b"),
			"source":    map[string]any{"label": "review"},
			"raised_by": "reviewer",
			"pr":        map[string]any{"num": 808},
			"branch":    "feat/flag",
		}
		if threadID != "" {
			in["thread_id"] = threadID
		}
		return in
	}

	cases := []struct {
		name, threadID, wantLabel string
	}{
		{"thread", "PRRT_kwDOabc", "src:review:808:PRRT_kwDOabc"},
		{"no thread", "", "src:pr:808:22bdad517fc7"},
	}
	for _, c := range cases {
		out, err := execDecision(t, dvJSON(t, review(c.threadID)), "track")
		if err != nil {
			t.Fatalf("%s: track: %v\n%s", c.name, err, out)
		}
		id := dvLines(out)[0]
		iss, err := inner.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !dvHasLabel(iss.Labels, c.wantLabel) {
			t.Errorf("%s: root labels = %v, want %s", c.name, iss.Labels, c.wantLabel)
		}
		again, err := execDecision(t, dvJSON(t, review(c.threadID)), "track")
		if err != nil {
			t.Fatalf("%s: repeat track: %v", c.name, err)
		}
		if lines := dvLines(again); len(lines) < 2 || lines[0] != id || lines[1] != "existing" {
			t.Errorf("%s: repeat track printed %q, want %s then existing", c.name, again, id)
		}
	}
	if n := len(dvRoots(t, inner)); n != 2 {
		t.Errorf("roots = %d, want one per key", n)
	}
}
