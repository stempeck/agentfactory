package decision

import "testing"

// The 12-hex values below were computed outside Go (printf '%s' … | sha1sum | cut -c1-12) so a shared wrong
// assumption about the separator, case or truncation cannot pass both the code and the test.
func TestSourceKey_FixedVectors(t *testing.T) {
	const messyQuestion = "  Should  we\tship the LEDGER in phase 1?\nsecond line"
	const cleanQuestion = "should we ship the ledger in phase 1?"

	if got := Anchor(messyQuestion); got != cleanQuestion {
		t.Errorf("Anchor(%q) = %q, want %q", messyQuestion, got, cleanQuestion)
	}
	if got := Anchor(cleanQuestion); got != cleanQuestion {
		t.Errorf("Anchor(%q) = %q, want it unchanged", cleanQuestion, got)
	}

	cases := []struct {
		name string
		got  string
		want string
	}{
		{"doc: path NUL anchor", DocSourceKey(".designs/822/design-doc.md", cleanQuestion), "src:doc:aba27b5c58ac"},
		{"doc: whitespace collapsed, case folded, first line only", DocSourceKey(".designs/822/design-doc.md", messyQuestion), "src:doc:aba27b5c58ac"},
		{"doc: non-ASCII anchor is lower-cased", DocSourceKey("docs/a.md", "É Ünïcode   Question"), "src:doc:a546ec66eec7"},
		{"doc: path is hashed verbatim", DocSourceKey("Docs/A.md", "é ünïcode question"), "src:doc:51a6e430cad2"},
		{"pr: sha1 of the anchor", PRSourceKey(42, messyQuestion), "src:pr:42:be4f7066d3ba"},
		{"gate: sha1 of the form path", GateSourceKey("alice", ".designs/822/prototype-v2/feedback-form.md"), "src:gate:alice:c8b4d7386a7c"},
		{"gate: form path takes the same normalisation", GateSourceKey("alice", ".designs/822/Prototype-V2/Feedback-Form.md"), "src:gate:alice:c8b4d7386a7c"},
		{"mail: literal id", MailSourceKey("af-1a2b3c"), "src:mail:af-1a2b3c"},
		{"review: literal pr and thread", ReviewSourceKey(42, "PRRT_kwDOabc123"), "src:review:42:PRRT_kwDOabc123"},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	if got := DocSourceKey(".designs/822/design-doc.md", cleanQuestion); got == "src:doc:ba0a0491c045" {
		t.Errorf("doc key %q is sha1(path+anchor) with no NUL separator", got)
	}
}

func TestReviewThreadOf(t *testing.T) {
	cases := []struct {
		label   string
		pr      int
		comment int64
		ok      bool
	}{
		{"src:review:877:5034099958", 877, 5034099958, true},
		{ReviewSourceKey(42, "PRRT_kwDOabc123"), 0, 0, false},
		{"src:review:877:+5034099958", 0, 0, false},
		{"src:review:877:", 0, 0, false},
		{"src:review:877:0", 0, 0, false},
		{"src:review:0:5", 0, 0, false},
		{"src:review:877:99999999999999999999", 0, 0, false},
		{"src:review:x:5", 0, 0, false},
		{"src:pr:877:be4f7066d3ba", 0, 0, false},
	}
	for _, tc := range cases {
		pr, comment, ok := ReviewThreadOf(tc.label)
		if pr != tc.pr || comment != tc.comment || ok != tc.ok {
			t.Errorf("ReviewThreadOf(%q) = (%d, %d, %v), want (%d, %d, %v)", tc.label, pr, comment, ok, tc.pr, tc.comment, tc.ok)
		}
	}
}
