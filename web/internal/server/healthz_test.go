package server

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory-web/internal/readmodel"
	"github.com/stempeck/agentfactory-web/internal/web"
)

// TestHealthz_OK — the web module's rendezvous liveness probe (web/internal/rendezvous) GETs
// /healthz and reuses a running server only on 200. It returns 200 {ok:true}.
func TestHealthz_OK(t *testing.T) {
	s := New(&fakeMutator{}, fakeAssembler{}, nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", rec.Code)
	}
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("/healthz response not JSON: %v", err)
	}
	if env["ok"] != true {
		t.Errorf("/healthz ok = %v, want true", env["ok"])
	}
}

// TestHealthz_CarriesRoot — K5/Gap 7: /healthz surfaces the resolved factory root so an operator (or
// an automated probe) can see WHICH factory the console resolved to. The root is nested under data
// (Envelope.Data is json:"data,omitempty"), so the bare {ok:true} liveness contract is preserved.
func TestHealthz_CarriesRoot(t *testing.T) {
	const root = "/some/root"
	s := New(&fakeMutator{}, fakeAssembler{}, nil, WithRoot(root))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", rec.Code)
	}
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("/healthz response not JSON: %v", err)
	}
	if env["ok"] != true {
		t.Errorf("/healthz ok = %v, want true", env["ok"])
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("/healthz data = %v, want a JSON object carrying the served root", env["data"])
	}
	if data["root"] != root {
		t.Errorf("/healthz data.root = %v, want %q", data["root"], root)
	}
}

// TestHealthz_OpenWhenNotLoopback — liveness must NOT require the session token even when the bind
// is non-loopback (where the API mandates auth), so the loopback rendezvous probe is never blocked.
// Mirrors mcpstore's unauthenticated /health.
func TestHealthz_OpenWhenNotLoopback(t *testing.T) {
	s := New(&fakeMutator{}, fakeAssembler{}, nil, WithBind("0.0.0.0:8080"), WithToken("secret"))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200 (must stay open even when not loopback)", rec.Code)
	}
}

// TestHealthzCarriesBuild pins the build identity on both surfaces a reader can see it: the rendezvous
// reads it from the /healthz body, and the page reads it from X-AF-Build on API responses and from the
// af-build meta of the shell it was served.
func TestHealthzCarriesBuild(t *testing.T) {
	t.Run("healthz data carries the build", func(t *testing.T) {
		s := New(&fakeMutator{}, fakeAssembler{}, nil, WithRoot("/r"), WithBuild("b"))
		rec := serve(s, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/healthz status = %d, want 200", rec.Code)
		}
		var env struct {
			OK   bool              `json:"ok"`
			Data map[string]string `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("/healthz response not JSON: %v", err)
		}
		if !env.OK {
			t.Errorf("/healthz ok = false, want true")
		}
		if env.Data["root"] != "/r" {
			t.Errorf("/healthz data.root = %q, want %q", env.Data["root"], "/r")
		}
		if env.Data["build"] != "b" {
			t.Errorf("/healthz data.build = %q, want %q", env.Data["build"], "b")
		}
	})

	t.Run("every API response carries X-AF-Build", func(t *testing.T) {
		views := []readmodel.AgentView{{Name: "alpha", Running: true}}
		open := New(&fakeMutator{}, fakeAssembler{views: views}, staleShellDoc, WithBuild("b"),
			WithTelemetry(&fakeTelemetry{raw: json.RawMessage(`{"state":"ok"}`)}))
		guarded := New(&fakeMutator{}, fakeAssembler{views: views}, staleShellDoc, WithBuild("b"),
			WithBind("0.0.0.0:8080"), WithToken(wtoken))

		refusal := httptest.NewRequest(http.MethodGet, "/api/telemetry", nil)
		refusal.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, c := range []struct {
			name   string
			s      *Server
			req    *http.Request
			status int
		}{
			{name: "healthz", s: open, req: httptest.NewRequest(http.MethodGet, "/healthz", nil), status: http.StatusOK},
			{name: "agents", s: open, req: httptest.NewRequest(http.MethodGet, "/api/agents", nil), status: http.StatusOK},
			{name: "guard 401", s: guarded, req: httptest.NewRequest(http.MethodGet, "/api/agents", nil), status: http.StatusUnauthorized},
			{name: "stale-page 409", s: open, req: refusal, status: http.StatusConflict},
		} {
			rec := serve(c.s, c.req)
			if rec.Code != c.status {
				t.Errorf("%s: status = %d, want %d", c.name, rec.Code, c.status)
			}
			if got := rec.Header().Get("X-AF-Build"); got != "b" {
				t.Errorf("%s: X-AF-Build = %q, want %q", c.name, got, "b")
			}
			if got := rec.Header().Get("Content-Security-Policy"); got != "" {
				t.Errorf("%s: API JSON must not carry a CSP, got %q", c.name, got)
			}
		}
	})

	shell := httptest.NewServer(New(&fakeMutator{}, fakeAssembler{}, web.Handler("b"), WithBuild("b")).Handler())
	t.Cleanup(shell.Close)

	t.Run("the served shell carries the build meta", func(t *testing.T) {
		resp, err := http.Get(shell.URL + "/")
		if err != nil {
			t.Fatalf("GET /: %v", err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("reading the shell did not complete: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET / status = %d, want 200", resp.StatusCode)
		}
		if resp.ContentLength >= 0 && resp.ContentLength != int64(len(body)) {
			t.Errorf("Content-Length %d != body length %d", resp.ContentLength, len(body))
		}

		const meta = `<meta name="af-build" content="b">`
		doc := string(body)
		if n := strings.Count(doc, meta); n != 1 {
			t.Fatalf("shell carries %d copies of %s, want exactly 1", n, meta)
		}
		if n := strings.Count(doc, `name="af-build"`); n != 1 {
			t.Errorf("shell carries %d af-build metas, want 1 (the placeholder must be replaced, not joined)", n)
		}
		head, endHead, at := strings.Index(doc, "<head>"), strings.Index(doc, "</head>"), strings.Index(doc, meta)
		if head < 0 || endHead < 0 || at < head || at > endHead {
			t.Errorf("af-build meta at %d is not inside <head> (%d..%d)", at, head, endHead)
		}

		csp := resp.Header.Get("Content-Security-Policy")
		if csp != cspPolicy {
			t.Errorf("shell CSP = %q, want the shell policy %q", csp, cspPolicy)
		}
		if strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
			t.Errorf("shell CSP must not allow inline script, got %q", csp)
		}

		hreq, _ := http.NewRequest(http.MethodHead, shell.URL+"/", nil)
		hresp, err := http.DefaultClient.Do(hreq)
		if err != nil {
			t.Fatalf("HEAD /: %v", err)
		}
		_ = hresp.Body.Close()
		if hresp.StatusCode != http.StatusOK || hresp.ContentLength != int64(len(body)) {
			t.Errorf("HEAD / = %d with Content-Length %d, want 200 with %d", hresp.StatusCode, hresp.ContentLength, len(body))
		}
	})

	t.Run("the editor subtree is served byte-identical", func(t *testing.T) {
		for _, c := range []struct{ path, file string }{
			{"/formula-editor/", "formula-editor/index.html"},
			{"/formula-editor/screens/editor.html", "formula-editor/screens/editor.html"},
			{"/app.js", "app.js"},
		} {
			want, err := fs.ReadFile(web.Static(), c.file)
			if err != nil {
				t.Fatalf("read embedded %s: %v", c.file, err)
			}
			resp, err := http.Get(shell.URL + c.path)
			if err != nil {
				t.Fatalf("GET %s: %v", c.path, err)
			}
			got, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				t.Fatalf("GET %s body: %v", c.path, err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Errorf("GET %s status = %d, want 200", c.path, resp.StatusCode)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("GET %s is not byte-identical to the embedded %s (%d vs %d bytes)", c.path, c.file, len(got), len(want))
			}
		}
	})
}
