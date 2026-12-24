package decisionview

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory-web/internal/exec"
)

var _ Reader = (*exec.Wrapper)(nil)

type writeCall struct {
	verb, id, a, b string
}

type fakeReader struct {
	listOut string
	listErr error

	writeRes exec.Result
	writeErr error
	calls    []writeCall
}

func (f *fakeReader) DecisionListJSON(context.Context) (string, error) {
	return f.listOut, f.listErr
}

func (f *fakeReader) DecisionAnswer(_ context.Context, id, choice, note string) (exec.Result, error) {
	f.calls = append(f.calls, writeCall{"answer", id, choice, note})
	return f.writeRes, f.writeErr
}

func (f *fakeReader) DecisionRephrase(_ context.Context, id, asked, guidance string) (exec.Result, error) {
	f.calls = append(f.calls, writeCall{"rephrase", id, asked, guidance})
	return f.writeRes, f.writeErr
}

// The goldens live in the root module, which this module cannot import, so they are read from disk.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for start := dir; ; {
		if _, err := os.Stat(filepath.Join(dir, "quickstart.sh")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate quickstart.sh by walking up from %q", start)
		}
		dir = parent
	}
}

func goldenDir(t *testing.T) string {
	return filepath.Join(repoRoot(t), "internal", "cmd", "testdata", "decision-list")
}

func TestDecisionView_RelaysErrorStateAt200(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(goldenDir(t), "error.json"))
	if err != nil {
		t.Fatalf("read error.json: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"state": "error"`)) {
		t.Fatalf("error.json no longer carries state:error; this test would pin nothing:\n%s", raw)
	}

	data, err := New(&fakeReader{listOut: string(raw)}).List(context.Background())
	if err != nil {
		t.Fatalf("List error = %v, want nil: a state:error payload is data, not a Go error", err)
	}
	if !bytes.Equal(bytes.TrimSpace(data), bytes.TrimSpace(raw)) {
		t.Fatalf("List data = %q, want error.json bytes %q", string(data), bytes.TrimSpace(raw))
	}
}

func TestDecisionView_ExecErrorKeepsAfMessage(t *testing.T) {
	execErr := errors.New("af decision: exit 1: Error: unknown command \"decision\" for \"af\"")
	data, err := New(&fakeReader{listErr: execErr}).List(context.Background())
	if err == nil {
		t.Fatalf("List error = nil, want one containing %q", `unknown command "decision"`)
	}
	if !strings.Contains(err.Error(), `unknown command "decision"`) {
		t.Fatalf("List error = %q, want af's message %q kept", err.Error(), `unknown command "decision"`)
	}
	if data != nil {
		t.Fatalf("List data = %q, want nil alongside an error", string(data))
	}
}

func TestDecisionView_GoldenFixturesRelayVerbatim(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(goldenDir(t), "*.json"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) < 4 {
		t.Fatalf("found %d golden fixtures, want at least 4 (empty, error, offline-supervisor-stopped, wall): %v", len(files), files)
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			data, err := New(&fakeReader{listOut: string(raw)}).List(context.Background())
			if err != nil {
				t.Fatalf("List error = %v, want nil", err)
			}
			if !bytes.Equal(bytes.TrimSpace(data), bytes.TrimSpace(raw)) {
				t.Fatalf("relayed bytes differ from the golden after trimming:\n got: %q\nwant: %q", string(data), bytes.TrimSpace(raw))
			}
		})
	}
}

func TestDecisionView_NonJSONIsError(t *testing.T) {
	cases := []struct{ name, out string }{
		{"empty", ""},
		{"whitespace", "  \n\t "},
		{"not-json", "not json"},
		{"array-empty", "[]"},
		{"array-one", "[1]"},
		{"truncated-object", `{"state":"ok"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := New(&fakeReader{listOut: tc.out}).List(context.Background())
			if err == nil {
				t.Fatalf("List(%q) error = nil, want a non-nil error", tc.out)
			}
			if err.Error() == "" {
				t.Fatalf("List(%q) error has empty text; it must name the cause", tc.out)
			}
			if data != nil {
				t.Fatalf("List(%q) data = %q, want nil", tc.out, string(data))
			}
		})
	}

	t.Run("garbage-300-head-only", func(t *testing.T) {
		const headMark, pastMark = "HEADMARKzq", "PASTMARKzq"
		garbage := headMark + strings.Repeat("g", 250-len(headMark)) + pastMark
		garbage += strings.Repeat("h", 300-len(garbage))
		if len(garbage) != 300 {
			t.Fatalf("fixture is %d bytes, want 300", len(garbage))
		}

		data, err := New(&fakeReader{listOut: garbage}).List(context.Background())
		if err == nil {
			t.Fatal("List(300-byte garbage) error = nil, want a non-nil error")
		}
		if data != nil {
			t.Fatalf("List(300-byte garbage) data = %q, want nil", string(data))
		}
		if !strings.Contains(err.Error(), headMark) {
			t.Fatalf("error %q does not include the head of the output (%q)", err.Error(), headMark)
		}
		if strings.Contains(err.Error(), pastMark) || strings.Contains(err.Error(), garbage[:201]) {
			t.Fatalf("error %q carries bytes past 200 of the output", err.Error())
		}
	})
}

func TestDecisionView_WritesPassThrough(t *testing.T) {
	sentinel := errors.New("zqx reader failure")
	want := exec.Result{Stdout: `{"state":"refused","reason":"zqx"}`, Stderr: "zqx-stderr", ExitCode: 3}

	t.Run("answer", func(t *testing.T) {
		fr := &fakeReader{writeRes: want, writeErr: sentinel}
		got, err := New(fr).Answer(context.Background(), "mem-6", "a", "zqx-note")
		if len(fr.calls) != 1 || fr.calls[0] != (writeCall{"answer", "mem-6", "a", "zqx-note"}) {
			t.Fatalf("reader calls = %+v, want exactly one answer(mem-6, a, zqx-note)", fr.calls)
		}
		if got != want {
			t.Fatalf("Answer result = %+v, want the reader's %+v unchanged", got, want)
		}
		if err != sentinel {
			t.Fatalf("Answer error = %v, want the reader's error unchanged", err)
		}
	})

	t.Run("rephrase", func(t *testing.T) {
		fr := &fakeReader{writeRes: want, writeErr: sentinel}
		got, err := New(fr).Rephrase(context.Background(), "mem-6", "zqx-asked", "zqx-guidance")
		if len(fr.calls) != 1 || fr.calls[0] != (writeCall{"rephrase", "mem-6", "zqx-asked", "zqx-guidance"}) {
			t.Fatalf("reader calls = %+v, want exactly one rephrase(mem-6, zqx-asked, zqx-guidance)", fr.calls)
		}
		if got != want {
			t.Fatalf("Rephrase result = %+v, want the reader's %+v unchanged", got, want)
		}
		if err != sentinel {
			t.Fatalf("Rephrase error = %v, want the reader's error unchanged", err)
		}
	})
}
