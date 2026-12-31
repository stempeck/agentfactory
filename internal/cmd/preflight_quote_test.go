package cmd

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPreflightNamesNoLineAQuoteOrHereDocHolds(t *testing.T) {
	cases := []struct {
		name    string
		desc    string
		named   []string
		unnamed []string
	}{
		{
			name:    "a double-quoted message over several lines",
			desc:    "```bash\nzzpq-mail send x -m \"zzpq-first line\nzzpq-in-string to start: next step\nzzpq-last-in-string step\"\nzzpq-after\n```",
			named:   []string{"zzpq-mail", "zzpq-after"},
			unnamed: []string{"zzpq-in-string", "zzpq-last-in-string"},
		},
		{
			name:    "a single-quoted body over several lines",
			desc:    "```bash\nzzpq-gh pr create --body 'Summary\nzzpq-please review it\n'\nzzpq-next\n```",
			named:   []string{"zzpq-gh", "zzpq-next"},
			unnamed: []string{"zzpq-please"},
		},
		{
			name:    "a pipe after the closing quote",
			desc:    "```bash\nzzpq-printer \"a\nzzpq-mid b\" | zzpq-filter .\n```",
			named:   []string{"zzpq-printer", "zzpq-filter"},
			unnamed: []string{"zzpq-mid"},
		},
		{
			name:    "an escaped double quote does not close the string",
			desc:    "```bash\nzzpq-say -m \"he said \\\"hi\\\" and\nzzpq-still-string here\"\nzzpq-then\n```",
			named:   []string{"zzpq-say", "zzpq-then"},
			unnamed: []string{"zzpq-still-string"},
		},
		{
			name:    "a here-document's lines",
			desc:    "```bash\nzzpq-cat > f <<'EOF'\nzzpq-heredoc-line it's here\nzzpq-heredoc-two\nEOF\nzzpq-post\nzzpq-cat2 <<-END\nzzpq-heredoc-three\n\tEND\nzzpq-post2\n```",
			named:   []string{"zzpq-cat", "zzpq-post", "zzpq-cat2", "zzpq-post2"},
			unnamed: []string{"zzpq-heredoc-line", "zzpq-heredoc-two", "zzpq-heredoc-three"},
		},
		{
			name:    "a command substitution assigned to a variable",
			desc:    "```bash\nZZ_A=$(zzpq-sub1 rev-parse HEAD)\nZZ_B=\"$(zzpq-sub2 rev-parse --show-toplevel)/x\"\nZZ_C=1 ZZ_D=$(zzpq-sub3 x)\nZZ_E=$(zzpq-sub4 y) zzpq-runs z\n```",
			named:   []string{"zzpq-sub1", "zzpq-sub2", "zzpq-sub3", "zzpq-sub4", "zzpq-runs"},
			unnamed: []string{"rev-parse", "x", "y"},
		},
		{
			name:  "a quote that never closes in its block hides nothing",
			desc:  "```bash\nzzpq-x it's here\nzzpq-y\n```\n```bash\nzzpq-z \"open\n```",
			named: []string{"zzpq-x", "zzpq-y", "zzpq-z"},
		},
		{
			name:  "a # and an apostrophe inside a quoted string",
			desc:  "```bash\nzzpq-a -m \"see #12 here\"\nzzpq-b -m \"don't stop\"\nzzpq-c 'say \"hi\"'\nzzpq-d\n```",
			named: []string{"zzpq-a", "zzpq-b", "zzpq-c", "zzpq-d"},
		},
		{
			name:    "awk and sed programs",
			desc:    "```bash\nawk '{ print $1 | \"sort\" }' f\nsed 's|zzpq-a|zzpq-b|' f\nZZ=$(awk '{print}' f)\nsed -n '\nzzpq-in-sed p\n' f\nawk \"\n  /x/ { found=1; next }\n  found { print }\n\" f\nzzpq-after-awk\n```",
			named:   []string{"awk", "sed", "zzpq-after-awk"},
			unnamed: []string{"zzpq-a", "zzpq-b", "zzpq-in-sed", "found"},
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
			for _, not := range c.unnamed {
				if slices.Contains(got, not) {
					t.Errorf("extractCommands = %v, names %q, which no shell runs as a command", got, not)
				}
			}
		})
	}
}

func TestPreflightPairsOnlyQuotesAndHereDocsTheShellReads(t *testing.T) {
	cases := []struct {
		name    string
		desc    string
		named   []string
		unnamed []string
	}{
		{
			name:  "an apostrophe in a word is not closed by a later quoted argument",
			desc:  "```bash\n<the PR's tests> 2>&1 | zzr-tee -a log\nzzr-hidden1 arg\nzzr-jq -r '.x' f\nzzr-hidden2\n```",
			named: []string{"zzr-tee", "zzr-hidden1", "zzr-jq", "zzr-hidden2"},
		},
		{
			name:  "an apostrophe in a word is not closed by a comment line",
			desc:  "```bash\n<the PR's tests> 2>&1 | zzr-tee -a log\nzzr-hidden1 arg\n# don't forget\nzzr-hidden2\n```",
			named: []string{"zzr-tee", "zzr-hidden1", "zzr-hidden2"},
		},
		{
			name:    "a # inside a double-quoted body does not end the body",
			desc:    "```bash\nzzr-gh pr create --body \"Fixes it.\nCloses #12.\"\nzzr-next \"x\"\nzzr-after\n```",
			named:   []string{"zzr-gh", "zzr-next", "zzr-after"},
			unnamed: []string{"Closes"},
		},
		{
			name:  "an apostrophe in a word is not paired with a quote on its own line",
			desc:  "```bash\n<the PR's tests> -run 'TestX' 2>&1 | zzr-tee log\nzzr-hidden1 arg\nzzr-jq -r '.x' f\nzzr-hidden2\n```",
			named: []string{"zzr-tee", "zzr-hidden1", "zzr-jq", "zzr-hidden2"},
		},
		{
			name:  "an apostrophe after one letter is not paired with a quote on its own line",
			desc:  "```bash\nI'm 'x' here | zzr-tee\nzzr-hidden1\nzzr-jq '.x' f\nzzr-hidden2\n```",
			named: []string{"zzr-tee", "zzr-hidden1", "zzr-jq", "zzr-hidden2"},
		},
		{
			name:    "a program over several lines after a quote right after a flag letter",
			desc:    "```bash\nzzr-awk -F'x' '{\n  zzr-print\n}' f\nzzr-after\n```",
			named:   []string{"zzr-awk", "zzr-after"},
			unnamed: []string{"zzr-print"},
		},
		{
			name:  "a quote right after a flag letter still opens a quote",
			desc:  "```bash\nzzr-awk -F'x' '{print}' f\nzzr-mid\nzzr-jq '.x' f\nzzr-end\n```",
			named: []string{"zzr-awk", "zzr-mid", "zzr-jq", "zzr-end"},
		},
		{
			name:  "a shift inside arithmetic starts no here-document",
			desc:  "```bash\necho $((x << 2))\nzzr-after-shift2 x\n2\n```",
			named: []string{"zzr-after-shift2"},
		},
		{
			name:  "a shift after parentheses inside arithmetic starts no here-document",
			desc:  "```bash\necho $(( (x + 1) << 2 ))\nzzr-after-shift x\n2\n```",
			named: []string{"zzr-after-shift"},
		},
		{
			name:    "a here-document after arithmetic on the same line",
			desc:    "```bash\nN=$((n+1)) zzr-cat <<EOF\nzzr-body\nEOF\nzzr-after\n```",
			named:   []string{"zzr-cat", "zzr-after"},
			unnamed: []string{"zzr-body"},
		},
		{
			name:    "every here-document a line starts is passed over in order",
			desc:    "```bash\ncat <<A && cat <<B\nzzr-bodyA\nA\nzzr-bodyB\nB\nzzr-after\n```",
			named:   []string{"cat", "zzr-after"},
			unnamed: []string{"zzr-bodyA", "zzr-bodyB"},
		},
		{
			name:    "a second here-document whose end is missing hides nothing",
			desc:    "```bash\ncat <<A && cat <<B\nzzr-bodyA\nA\nzzr-bodyB\n```",
			named:   []string{"cat", "zzr-bodyB"},
			unnamed: []string{"zzr-bodyA"},
		},
		{
			name:    "a here-document inside a command substitution",
			desc:    "```bash\nzzr-mem -m \"$(zzr-cat <<'D'\nzzr-body x\nD\n)\"\nzzr-after\n```",
			named:   []string{"zzr-mem", "zzr-after"},
			unnamed: []string{"zzr-body"},
		},
		{
			name:    "a here-string starts no here-document, a here-document after it does",
			desc:    "```bash\nzzr-tr a b <<< \"$x\" && zzr-cat <<EOF\nzzr-body\nEOF\nzzr-next\n```",
			named:   []string{"zzr-tr", "zzr-next"},
			unnamed: []string{"zzr-body"},
		},
		{
			name:  "a name() line in a here-document defines no function",
			desc:  "```bash\ncat > notes.txt <<EOF\nzzr-tool() is the helper we wrap\nEOF\n```\n```bash\nzzr-tool --check\n```",
			named: []string{"cat", "zzr-tool"},
		},
		{
			name:  "a name() line in a quoted message defines no function",
			desc:  "```bash\nzzr-mail -m \"a\nzzr-tool() wraps it\nb\"\n```\n```bash\nzzr-tool --check\n```",
			named: []string{"zzr-mail", "zzr-tool"},
		},
		{
			name:    "a function defined in one block and called in another",
			desc:    "```bash\nzzr-helper() { :; }\n```\n```bash\nzzr-helper x | zzr-real\n```",
			named:   []string{"zzr-real"},
			unnamed: []string{"zzr-helper"},
		},
		{
			name:    "a function called before the block that defines it",
			desc:    "```bash\nzzr-later x | zzr-real\n```\n```bash\nfunction zzr-later() {\n  zzr-inner\n}\n```",
			named:   []string{"zzr-real", "zzr-inner"},
			unnamed: []string{"zzr-later"},
		},
		{
			name:    "a quote over several lines inside \"$( keeps the substitution open",
			desc:    "```bash\nX=\"$(jq -n '\n  {a: 1}\n')\"\ngh pr view 1\necho \"done\"\nmake build\n```",
			named:   []string{"jq", "gh", "make"},
			unnamed: []string{"{a:"},
		},
		{
			name:    "a quote over several lines inside a substitution opened on an earlier line",
			desc:    "```bash\nX=\"$(\nzzr-jq -n '\n  {a:1}\n')\"\nzzr-gh pr view\necho \"done\"\nzzr-make\n```",
			named:   []string{"zzr-jq", "zzr-gh", "zzr-make"},
			unnamed: []string{"{a:1}"},
		},
		{
			name:    "a double quote over several lines inside \"$(",
			desc:    "```bash\nX=\"$(zzr-jq -n \"\n  {a: 1}\n\")\"\nzzr-gh pr view 1\necho \"done\"\nzzr-make build\n```",
			named:   []string{"zzr-jq", "zzr-gh", "zzr-make"},
			unnamed: []string{"{a:"},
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
			for _, not := range c.unnamed {
				if slices.Contains(got, not) {
					t.Errorf("extractCommands = %v, names %q, which no shell runs as a command", got, not)
				}
			}
		})
	}
}

func TestShippedFormulaStepsNameNoWordAfterGitOrQuoteJunk(t *testing.T) {
	entries, err := formulasFS.ReadDir(formulaEmbedDir)
	if err != nil {
		t.Fatalf("read embedded %s: %v", formulaEmbedDir, err)
	}
	junk := func(name string) bool {
		return slices.Contains([]string{"rev-parse", "Ready", "merge-base", "rev-list"}, name) || strings.HasSuffix(name, "'")
	}
	scanned := 0
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".toml" {
			continue
		}
		f := embeddedFormula(t, e.Name())
		texts := map[string]string{}
		for _, s := range f.Steps {
			texts["step "+s.ID] = s.Description
		}
		for _, s := range f.Template {
			texts["template "+s.ID] = s.Description
		}
		for where, text := range texts {
			scanned++
			for _, name := range extractCommands(text) {
				if junk(name) {
					t.Errorf("%s %s: the pre-flight names %q", e.Name(), where, name)
				}
			}
		}
	}
	if scanned == 0 {
		t.Fatal("no shipped formula step was scanned")
	}
}
