package cost

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

const corpusRoot = "testdata/corpus"

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("parsing %q: %v", s, err)
	}
	return ts
}

// jsonl renders records the way the host writes them: one compact object per line.
func jsonl(t *testing.T, recs ...map[string]any) io.Reader {
	t.Helper()
	var b bytes.Buffer
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshalling fixture record: %v", err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return &b
}

func usageOf(in, out, cacheRead, cw5m, cw1h int64) map[string]any {
	return map[string]any{
		"input_tokens":                in,
		"output_tokens":               out,
		"cache_read_input_tokens":     cacheRead,
		"cache_creation_input_tokens": cw5m + cw1h,
		"cache_creation": map[string]any{
			"ephemeral_5m_input_tokens": cw5m,
			"ephemeral_1h_input_tokens": cw1h,
		},
		"speed":         "standard",
		"service_tier":  "standard",
		"inference_geo": "global",
	}
}

func assistant(id, ts, model, stop string, usage map[string]any) map[string]any {
	msg := map[string]any{"id": id, "model": model, "usage": usage, "content": []any{map[string]any{"type": "text"}}}
	if stop != "" {
		msg["stop_reason"] = stop
	} else {
		msg["stop_reason"] = nil
	}
	return map[string]any{"type": "assistant", "timestamp": ts, "version": "2.1.322", "message": msg}
}

func prompt(ts string) map[string]any {
	return map[string]any{"type": "user", "timestamp": ts, "message": map[string]any{"content": ""}}
}

func toolResult(ts string) map[string]any {
	return map[string]any{"type": "user", "timestamp": ts, "toolUseResult": map[string]any{},
		"message": map[string]any{"content": []any{map[string]any{"type": "tool_result"}}}}
}

func marker(ts, text string) map[string]any {
	return map[string]any{"type": "user", "timestamp": ts,
		"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}}
}

func oneFile(name string, r io.Reader) []Transcript {
	return []Transcript{{Name: name, Session: "s", Main: true, Part: telemetry.PartOwn, R: r}}
}

func requestByID(t *testing.T, s Scan, id string) Request {
	t.Helper()
	for _, r := range s.Requests {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no request %q in the scan (%d requests)", id, len(s.Requests))
	return Request{}
}

func faultKinds(s Scan) []string {
	var kinds []string
	for _, f := range s.Faults {
		kinds = append(kinds, f.Kind)
	}
	sort.Strings(kinds)
	return kinds
}

// corpusTree opens one session tree of the corpus the way a caller attributes it: the top-level
// file is main and everything under the session directory is a sub-agent file. Names are paths
// relative to the corpus root, the same strings perfeval's recount sees.
func corpusTree(t *testing.T, class, session string) []Transcript {
	t.Helper()
	var ts []Transcript
	main := filepath.Join(corpusRoot, class, session+".jsonl")
	if b, err := os.ReadFile(main); err == nil {
		ts = append(ts, Transcript{Name: rel(t, main), Session: class + "/" + session, Main: true,
			Part: telemetry.PartOwn, R: bytes.NewReader(b)})
	}
	dir := filepath.Join(corpusRoot, class, session)
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			t.Fatalf("reading %s: %v", p, rerr)
		}
		ts = append(ts, Transcript{Name: rel(t, p), Session: class + "/" + session,
			Part: telemetry.PartSubagent, R: bytes.NewReader(b)})
		return nil
	})
	if len(ts) == 0 {
		t.Fatalf("corpus tree %s/%s holds no transcript", class, session)
	}
	return ts
}

// corpusAll is every session tree of the corpus.
func corpusAll(t *testing.T) []Transcript {
	t.Helper()
	var all []Transcript
	classes, err := os.ReadDir(corpusRoot)
	if err != nil {
		t.Fatalf("reading corpus: %v", err)
	}
	for _, c := range classes {
		if !c.IsDir() {
			continue
		}
		sessions := map[string]bool{}
		entries, _ := os.ReadDir(filepath.Join(corpusRoot, c.Name()))
		for _, e := range entries {
			sessions[strings.TrimSuffix(e.Name(), ".jsonl")] = true
		}
		names := make([]string, 0, len(sessions))
		for s := range sessions {
			names = append(names, s)
		}
		sort.Strings(names)
		for _, s := range names {
			all = append(all, corpusTree(t, c.Name(), s)...)
		}
	}
	return all
}

func corpusFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	_ = filepath.WalkDir(corpusRoot, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			files = append(files, rel(t, p))
		}
		return nil
	})
	sort.Strings(files)
	return files
}

func rel(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.Rel(corpusRoot, p)
	if err != nil {
		t.Fatalf("relative path of %s: %v", p, err)
	}
	return filepath.ToSlash(r)
}
