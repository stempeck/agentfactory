package cmd

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestReportGoldensHoldEveryMirroredRowKind: the web mirror is pinned only where a golden holds a
// value, so an array that is empty in every golden, or a nullable count that is never null, leaves
// its mirror field free to be renamed or retyped with every lane green. The report goldens together
// hold at least one requests[] row, one unattributed[] row and one null grader_runs.
func TestReportGoldensHoldEveryMirroredRowKind(t *testing.T) {
	need := map[string]bool{"requests[]": false, "unattributed[]": false, "grader_runs null": false}
	for _, name := range gldReportGoldens {
		var doc map[string]any
		raw, err := json.Marshal(readGolden(t, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, k := range []string{"requests", "unattributed"} {
			if arr, _ := doc[k].([]any); len(arr) > 0 {
				need[k+"[]"] = true
			}
		}
		gldWalkAny(doc, func(m map[string]any) {
			if v, ok := m["grader_runs"]; ok && v == nil {
				need["grader_runs null"] = true
			}
		})
	}
	var missing []string
	for k, ok := range need {
		if !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		t.Errorf("no report golden holds %s, so the web mirror's field for it is pinned by no test",
			strings.Join(missing, ", "))
	}
}

// gldWalkAny visits every object of a decoded document.
func gldWalkAny(v any, visit func(map[string]any)) {
	switch x := v.(type) {
	case map[string]any:
		visit(x)
		for _, e := range x {
			gldWalkAny(e, visit)
		}
	case []any:
		for _, e := range x {
			gldWalkAny(e, visit)
		}
	}
}
