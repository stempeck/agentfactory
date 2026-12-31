package cmd

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestPreflightNamesOnlyWhatAShellRuns(t *testing.T) {
	cases := []struct {
		name    string
		desc    string
		named   []string
		unnamed []string
	}{
		{
			name:    "prose after a markdown block, and the shell block after it",
			desc:    "```bash\nzzpf-before --x\n```\n\nWrite this:\n```markdown\n# Title\nzzpf-in-markdown here\n```\n\nzzpf-prose is what the next line runs:\n\n```bash\nzzpf-after\n```\n",
			named:   []string{"zzpf-before", "zzpf-after"},
			unnamed: []string{"zzpf-in-markdown", "zzpf-prose", "markdown", "Write", "#"},
		},
		{
			name:    "prose after a toml block",
			desc:    "Add:\n```toml\nzzpf-key = 1\n```\nzzpf-toml-prose follows.\n```sh\nzzpf-sh-cmd\n```\n",
			named:   []string{"zzpf-sh-cmd"},
			unnamed: []string{"zzpf-key", "zzpf-toml-prose", "toml"},
		},
		{
			name:    "an inline mention inside a non-shell block",
			desc:    "```markdown\nRun `zzpf-in-md-inline arg` now\n```\n",
			unnamed: []string{"zzpf-in-md-inline", "Run"},
		},
		{
			name:    "one-word inline mentions and headings",
			desc:    "Keep it, because `zzpf-oneword` reads it. Record under `## zzpf-heading`.",
			unnamed: []string{"zzpf-oneword", "##", "zzpf-heading"},
		},
		{
			name:  "inline commands with arguments",
			desc:  "Run `zzpf-inline --flag` to finish.",
			named: []string{"zzpf-inline"},
		},
		{
			name:  "untagged, shell and zsh blocks",
			desc:  "```\nzzpf-bare\n```\n```shell\nzzpf-shell\n```\n```zsh\nzzpf-zsh\n```\n",
			named: []string{"zzpf-bare", "zzpf-shell", "zzpf-zsh"},
		},
		{
			name:    "indented fences in a list",
			desc:    "1. Write:\n   ```markdown\n   zzpf-indented-md\n   ```\n   zzpf-indented-prose then\n   ```bash\n   zzpf-indented-cmd\n   ```\n",
			named:   []string{"zzpf-indented-cmd"},
			unnamed: []string{"zzpf-indented-md", "zzpf-indented-prose"},
		},
		{
			name:    "labels and keyword arguments in inline prose",
			desc:    "Record `Verdict: MATCH` in the table, pass `subagent_type: general-purpose`, then run `zzpf-label-real --x`.",
			named:   []string{"zzpf-label-real"},
			unnamed: []string{"Verdict:", "subagent_type:"},
		},
		{
			name:    "inline prose that is not shaped like a command",
			desc:    "Write `\"Fidelity gate\" passed`, mark `**Status** done`, chain `&& zzpf-next`, end `done) zzpf-arm`, and call `zzpf-fn(x) y`.",
			named:   []string{"zzpf-fn(x)"},
			unnamed: []string{"\"Fidelity", "**Status**", "&&", "done)"},
		},
		{
			name:    "a fence opened on a list-marker line",
			desc:    "1. Run:\n- ```bash\n  zzM-real --x\n  ```\n\nzzM-prose follows the block.\n\n```bash\nzzM-after\n```\n",
			named:   []string{"zzM-after", "zzM-real"},
			unnamed: []string{"```bash", "zzM-prose"},
		},
		{
			name:    "a fence opened on a star list item",
			desc:    "* ```bash\n  zzpf-star-cmd\n  ```\n  zzpf-star-prose follows.\n```bash\nzzpf-star-after\n```\n",
			named:   []string{"zzpf-star-after", "zzpf-star-cmd"},
			unnamed: []string{"```bash", "zzpf-star-prose"},
		},
		{
			name:    "a fence opened on a plus list item",
			desc:    "+ ```sh\n  zzpf-plus-cmd\n  ```\n  zzpf-plus-prose follows.\n```bash\nzzpf-plus-after\n```\n",
			named:   []string{"zzpf-plus-after", "zzpf-plus-cmd"},
			unnamed: []string{"```bash", "zzpf-plus-prose"},
		},
		{
			name:    "a fence opened on a numbered list item",
			desc:    "10. ```bash\n    zzpf-num-cmd\n    ```\n    zzpf-num-prose follows.\n```bash\nzzpf-num-after\n```\n",
			named:   []string{"zzpf-num-after", "zzpf-num-cmd"},
			unnamed: []string{"```bash", "zzpf-num-prose"},
		},
		{
			name:    "a fence opened on a parenthesised numbered list item",
			desc:    "1) ```bash\n   zzpf-paren-cmd\n   ```\n   zzpf-paren-prose follows.\n```bash\nzzpf-paren-after\n```\n",
			named:   []string{"zzpf-paren-after", "zzpf-paren-cmd"},
			unnamed: []string{"```bash", "zzpf-paren-prose"},
		},
		{
			name:    "a fence opened on an unchecked task item",
			desc:    "- [ ] ```bash\n  zzpf-task-cmd\n  ```\n  zzpf-task-prose follows.\n```bash\nzzpf-task-after\n```\n",
			named:   []string{"zzpf-task-after", "zzpf-task-cmd"},
			unnamed: []string{"```bash", "zzpf-task-prose"},
		},
		{
			name:    "a fence opened on a checked task item",
			desc:    "* [x] ```sh\n  zzpf-done-cmd\n  ```\n  zzpf-done-prose follows.\n```bash\nzzpf-done-after\n```\n",
			named:   []string{"zzpf-done-after", "zzpf-done-cmd"},
			unnamed: []string{"```bash", "zzpf-done-prose"},
		},
		{
			name:    "a fence opened on a nested list item",
			desc:    "- 1. ```bash\n     zzpf-nested-cmd\n     ```\n     zzpf-nested-prose follows.\n```bash\nzzpf-nested-after\n```\n",
			named:   []string{"zzpf-nested-after", "zzpf-nested-cmd"},
			unnamed: []string{"```bash", "zzpf-nested-prose"},
		},
		{
			name:    "a markdown block opened on a list item",
			desc:    "- ```markdown\n  zzpf-list-md here\n  ```\n  zzpf-list-md-prose follows.\n```bash\nzzpf-list-md-after\n```\n",
			named:   []string{"zzpf-list-md-after"},
			unnamed: []string{"```bash", "zzpf-list-md", "zzpf-list-md-prose"},
		},
		{
			name:    "a list-item fence inside an open block is content",
			desc:    "```markdown\n- ```\nzzpf-md-listfence here\n```\nzzpf-md-listfence-prose follows.\n```bash\nzzpf-md-listfence-cmd\n```\n",
			named:   []string{"zzpf-md-listfence-cmd"},
			unnamed: []string{"```bash", "zzpf-md-listfence", "zzpf-md-listfence-prose"},
		},
		{
			name:  "inline triple-backtick code on a list item opens no block",
			desc:  "- ```zzpf-code``` is inline code.\n```bash\nzzpf-code-after\n```\n",
			named: []string{"zzpf-code-after"},
		},
		{
			name:    "a bash example inside a four-backtick markdown template",
			desc:    "Use this template:\n````markdown\n## Steps\n```bash\nzzpf-template-example --x\n```\n````\nzzpf-template-prose follows.\n```bash\nzzpf-template-after\n```\n",
			named:   []string{"zzpf-template-after"},
			unnamed: []string{"```bash", "zzpf-template-example", "zzpf-template-prose"},
		},
		{
			name:    "an opener line inside a markdown block does not close it",
			desc:    "```markdown\nAn opener line:\n```bash\nzzpf-shown-not-run\n```\nzzpf-bare-prose follows.\n```sh\nzzpf-bare-after\n```\n",
			named:   []string{"zzpf-bare-after"},
			unnamed: []string{"zzpf-shown-not-run", "zzpf-bare-prose"},
		},
		{
			name:  "an unclosed shell block at the end",
			desc:  "Run:\n```bash\nzzpf-unclosed --x\n",
			named: []string{"zzpf-unclosed"},
		},
		{
			name:    "an unclosed markdown block at the end",
			desc:    "Write:\n```markdown\nzzpf-unclosed-md here\n",
			unnamed: []string{"zzpf-unclosed-md"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractCommands(tc.desc)
			for _, cmd := range tc.named {
				if !slices.Contains(got, cmd) {
					t.Errorf("the scanner did not list %q, which the step's shell runs: %q", cmd, got)
				}
			}
			for _, word := range tc.unnamed {
				if slices.Contains(got, word) {
					t.Errorf("the scanner listed %q, which no shell runs: %q", word, got)
				}
			}

			var out bytes.Buffer
			outputCommandPreflight(&out, tc.desc)
			table := out.String()
			for _, cmd := range tc.named {
				if !strings.Contains(table, "| "+cmd+" | NOT FOUND |") {
					t.Errorf("the pre-flight did not name %q, which the step's shell runs:\n%s", cmd, table)
				}
			}
			for _, word := range tc.unnamed {
				if strings.Contains(table, "| "+word+" | NOT FOUND |") {
					t.Errorf("the pre-flight named %q, which no shell runs:\n%s", word, table)
				}
			}
		})
	}
}
