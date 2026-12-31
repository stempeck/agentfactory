package cmd

import (
	"slices"
	"strings"
	"testing"
)

func TestPreflightReadsAQuotedAssignmentValueAsOneWord(t *testing.T) {
	cases := []struct {
		name    string
		desc    string
		named   []string
		inValue []string
	}{
		{
			name:    "a single-quoted value with a blank",
			desc:    "```bash\nX='zzq-a zzq-b'\n```",
			inValue: []string{"zzq-a", "zzq-b"},
		},
		{
			name:    "a double-quoted value with a blank",
			desc:    "```bash\nX=\"zzq-a zzq-b\"\n```",
			inValue: []string{"zzq-a", "zzq-b"},
		},
		{
			name:    "a quoted pattern holding a pipe and a blank, as in fable-implement's GATE 6",
			desc:    "```bash\nRAN='^ok[[:space:]]|[1-9][0-9]* zzq-passed'\nzzq-grep -qE \"$RAN\" out.txt\n```",
			named:   []string{"zzq-grep"},
			inValue: []string{"zzq-passed"},
		},
		{
			name:    "the command after quoted assignments",
			desc:    "```bash\nA='zzq-x zzq-y' B=\"zzq-z zzq-w\" zzq-tool --flag\n```",
			named:   []string{"zzq-tool"},
			inValue: []string{"zzq-x", "zzq-y", "zzq-z", "zzq-w"},
		},
		{
			name:    "a substitution with a quoted argument inside a quoted value",
			desc:    "```bash\nX=\"$(zzq-jq -r \"zzq-c zzq-d\")\"\nzzq-gh pr view\n```",
			named:   []string{"zzq-jq", "zzq-gh"},
			inValue: []string{"zzq-c", "zzq-d"},
		},
		{
			name:    "an unquoted substitution before a command",
			desc:    "```bash\nX=$(zzq-git rev-parse HEAD) zzq-make build\n```",
			named:   []string{"zzq-git", "zzq-make"},
			inValue: []string{"rev-parse", "HEAD"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := extractCommands(c.desc)
			for _, want := range c.named {
				if !slices.Contains(got, want) {
					t.Errorf("extractCommands = %v, want %q named", got, want)
				}
			}
			for _, name := range got {
				for _, word := range c.inValue {
					if strings.Contains(name, word) {
						t.Errorf("extractCommands = %v, names %q, which lies inside an assignment's value", got, name)
					}
				}
			}
		})
	}
}
