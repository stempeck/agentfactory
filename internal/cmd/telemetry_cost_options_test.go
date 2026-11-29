package cmd

import (
	"testing"
	"time"
)

// TestStepOptionTitleIsDeterministic: options.steps shows a step value by the title of its latest
// close. Two closes of one value in the same millisecond tie on that rule, and the title offered
// must not then depend on which row a map hands out first: the one whose agent, run and step id
// sort first is shown, read after read.
func TestStepOptionTitleIsDeterministic(t *testing.T) {
	at := time.Date(2026, 8, 10, 9, 5, 0, 0, time.UTC)
	row := func(agent, instance, title string) *costFoldRow {
		return &costFoldRow{agent: agent, instance: instance, stepID: "s1", kind: reportRowKindStep,
			label: "label-s1", title: title, formula: "fx", end: at, closed: true}
	}
	fold := func(agent string, rows ...*costFoldRow) *costAgentFold {
		a := &costAgentFold{agent: agent, rows: map[string]*costFoldRow{}}
		for _, r := range rows {
			a.rows[r.key()] = r
		}
		return a
	}
	for _, tc := range []struct {
		name  string
		folds []*costAgentFold
		want  string
	}{
		{"two runs of one agent", []*costAgentFold{fold("alpha", row("alpha", "r-2", "Second run"), row("alpha", "r-1", "First run"))}, "First run"},
		{"two agents", []*costAgentFold{fold("alpha", row("alpha", "r-9", "Alpha's")), fold("beta", row("beta", "r-1", "Beta's"))}, "Alpha's"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rp := &costReport{folds: tc.folds}
			seen := map[string]int{}
			for i := 0; i < 200; i++ {
				opts := rp.options()
				if len(opts.Steps) != 1 {
					t.Fatalf("options.steps = %+v, want the one value fx/label-s1", opts.Steps)
				}
				seen[opts.Steps[0].Title]++
			}
			if len(seen) != 1 || seen[tc.want] != 200 {
				t.Errorf("over 200 reads options.steps[0].title was %v, want %q every time", seen, tc.want)
			}
		})
	}
}
