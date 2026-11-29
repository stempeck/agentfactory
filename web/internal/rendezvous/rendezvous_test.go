package rendezvous

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stempeck/agentfactory-web/internal/genjob"
	"github.com/stempeck/agentfactory-web/internal/server"
)

// deadPID spawns a trivial child, reaps it, and returns its now-dead PID. syscall.Kill(pid,0) on a
// reaped PID returns ESRCH, so processAlive(pid) is false — a hermetic "stale owner" fixture.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatalf("cannot spawn helper process for deadPID: %v", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Wait()
	return pid
}

// healthyServer starts an httptest server answering /healthz with 200 and returns its host:port.
func healthyServer(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestLock_AcquireRelease_RoundTrip(t *testing.T) {
	root := t.TempDir()
	lk := NewLock(LockPath(root))
	if err := lk.Acquire("webui-test"); err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	info, err := lk.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if info.PID != os.Getpid() {
		t.Errorf("lock PID = %d, want %d", info.PID, os.Getpid())
	}
	if info.SessionID != "webui-test" {
		t.Errorf("lock SessionID = %q, want webui-test", info.SessionID)
	}
	if err := lk.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := os.Stat(LockPath(root)); !os.IsNotExist(err) {
		t.Errorf("lock file should be gone after Release, stat err = %v", err)
	}
}

func TestLock_SecondAcquire_ErrLocked(t *testing.T) {
	root := t.TempDir()
	a := NewLock(LockPath(root))
	if err := a.Acquire("a"); err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	defer a.Release()
	b := NewLock(LockPath(root))
	if err := b.Acquire("b"); err != ErrLocked {
		t.Errorf("second Acquire err = %v, want ErrLocked (PID %d is alive)", err, os.Getpid())
	}
}

func TestLock_StalePID_Reclaimed(t *testing.T) {
	root := t.TempDir()
	// Hand-write a lock file owned by a dead PID.
	stale := LockInfo{PID: deadPID(t), AcquiredAt: time.Now().UTC(), SessionID: "ghost"}
	if err := os.MkdirAll(filepath.Dir(LockPath(root)), 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.MarshalIndent(stale, "", "  ")
	if err := os.WriteFile(LockPath(root), data, 0o644); err != nil {
		t.Fatal(err)
	}
	lk := NewLock(LockPath(root))
	if err := lk.Acquire("reclaimer"); err != nil {
		t.Fatalf("Acquire over stale lock should succeed, got %v", err)
	}
	info, err := lk.Read()
	if err != nil {
		t.Fatal(err)
	}
	if info.PID != os.Getpid() {
		t.Errorf("after reclaim lock PID = %d, want %d", info.PID, os.Getpid())
	}
}

func TestEndpoint_WriteRead_RoundTrip(t *testing.T) {
	root := t.TempDir()
	in := EndpointInfo{Transport: "tcp", Address: "127.0.0.1:54321", PID: os.Getpid(), StartedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := WriteEndpoint(root, in); err != nil {
		t.Fatalf("WriteEndpoint: %v", err)
	}
	out, err := readEndpoint(ServerFile(root))
	if err != nil {
		t.Fatalf("readEndpoint: %v", err)
	}
	if out != in {
		t.Errorf("round-trip mismatch: got %+v want %+v", out, in)
	}
}

func TestEnsure_LiveServer_NoOp(t *testing.T) {
	root := t.TempDir()
	addr := healthyServer(t)
	// Publish an endpoint file for a live (this-process) PID + healthy server.
	if err := WriteEndpoint(root, EndpointInfo{Transport: "tcp", Address: addr, PID: os.Getpid(), StartedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	bindCalled := 0
	url, owned, err := Ensure(root, "webui-test", func(addr string) (string, error) {
		bindCalled++
		return "127.0.0.1:0", nil
	})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if owned {
		t.Errorf("owned = true, want false (a live healthy server already runs)")
	}
	if bindCalled != 0 {
		t.Errorf("bind called %d times, want 0 (must not start a duplicate)", bindCalled)
	}
	if url != "http://"+addr {
		t.Errorf("url = %q, want %q", url, "http://"+addr)
	}
}

func TestEnsure_StaleEndpoint_BindsFresh(t *testing.T) {
	root := t.TempDir()
	// A stale endpoint: dead PID, address that nothing listens on.
	if err := WriteEndpoint(root, EndpointInfo{Transport: "tcp", Address: "127.0.0.1:1", PID: deadPID(t), StartedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	bindCalled := 0
	_, owned, err := Ensure(root, "webui-test", func(addr string) (string, error) {
		bindCalled++
		return "127.0.0.1:45678", nil
	})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !owned {
		t.Errorf("owned = false, want true (stale endpoint must be reclaimed and a fresh server bound)")
	}
	if bindCalled != 1 {
		t.Errorf("bind called %d times, want 1", bindCalled)
	}
	got, err := readEndpoint(ServerFile(root))
	if err != nil {
		t.Fatal(err)
	}
	if got.PID != os.Getpid() || got.Address != "127.0.0.1:45678" {
		t.Errorf("fresh endpoint = %+v, want PID %d addr 127.0.0.1:45678", got, os.Getpid())
	}
}

func TestEnsure_LosesLock_PollsForPeer(t *testing.T) {
	root := t.TempDir()
	// Shorten the poll window so the test is fast.
	defer swapTunables(50*time.Millisecond, 5*time.Millisecond)()

	// A live peer holds the start-lock but has not yet published its endpoint.
	peer := NewLock(LockPath(root))
	if err := peer.Acquire("peer"); err != nil {
		t.Fatalf("peer Acquire: %v", err)
	}
	defer peer.Release()

	// After a short delay the peer publishes a live endpoint.
	addr := healthyServer(t)
	go func() {
		time.Sleep(10 * time.Millisecond)
		_ = WriteEndpoint(root, EndpointInfo{Transport: "tcp", Address: addr, PID: os.Getpid(), StartedAt: time.Now().UTC().Format(time.RFC3339)})
	}()

	bindCalled := 0
	url, owned, err := Ensure(root, "loser", func(addr string) (string, error) {
		bindCalled++
		return "127.0.0.1:0", nil
	})
	if err != nil {
		t.Fatalf("Ensure (loser) should find the peer's endpoint, got %v", err)
	}
	if owned {
		t.Errorf("owned = true, want false (lost the start-lock, must reuse the peer's server)")
	}
	if bindCalled != 0 {
		t.Errorf("bind called %d times, want 0 (loser must not start a duplicate)", bindCalled)
	}
	if url != "http://"+addr {
		t.Errorf("url = %q, want %q", url, "http://"+addr)
	}
}

// swapTunables temporarily shortens the poll timeouts and returns a restore func.
func swapTunables(wait, every time.Duration) func() {
	ow, oe := StartWaitTimeout, StartPollEvery
	StartWaitTimeout, StartPollEvery = wait, every
	return func() { StartWaitTimeout, StartPollEvery = ow, oe }
}

// ---- Phase 6: replacing an older console (RL-151..RL-166) ----

const (
	ownerHelperEnv = "AF_RENDEZVOUS_OWNER_HELPER"
	generatePath   = "/api/factory/generate"
	freshAddr      = "127.0.0.1:45678"
	wantLsofArgv   = "-a\n-p\n%d\n-d\ntxt\n-Fn\n"
)

var oldBuild = strings.Repeat("0", 64)

// TestRendezvousOwnerHelper is the stand-in for a running console. It exits on stdin EOF so the
// fake stopOwner can end it by closing a pipe: no test ever sends a real signal (RL-166).
func TestRendezvousOwnerHelper(t *testing.T) {
	if os.Getenv(ownerHelperEnv) != "1" {
		return
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

type ownerProc struct {
	pid    int
	stdin  *os.File
	once   sync.Once
	reaped chan struct{}
}

// startOwner spawns the helper and reaps it the moment it exits: an unreaped child is a zombie that
// kill(pid,0) still reports alive, so the replacement's wait would never see it gone.
func startOwner(t *testing.T) *ownerProc {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe for owner helper: %v", err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRendezvousOwnerHelper$")
	cmd.Env = append(os.Environ(), ownerHelperEnv+"=1")
	cmd.Stdin = r
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		t.Fatalf("spawn owner helper: %v", err)
	}
	r.Close()
	o := &ownerProc{pid: cmd.Process.Pid, stdin: w, reaped: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(o.reaped)
	}()
	t.Cleanup(func() {
		o.release()
		select {
		case <-o.reaped:
		case <-time.After(10 * time.Second):
			t.Errorf("owner helper pid %d did not exit after its stdin closed", o.pid)
		}
	})
	return o
}

func (o *ownerProc) release() { o.once.Do(func() { _ = o.stdin.Close() }) }

// execCapableDir returns a dir whose files can be executed. TMPDIR may be mounted noexec; the probe
// runs the file directly because the web module lint forbids a shell-string exec in this file.
func execCapableDir(t *testing.T) string {
	t.Helper()
	runs := func(dir string) bool {
		probe := filepath.Join(dir, "x-probe")
		if err := os.WriteFile(probe, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return exec.Command(probe).Run() == nil
	}
	dir := t.TempDir()
	if runs(dir) {
		return dir
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatalf("TMPDIR is noexec and there is no user cache dir to fall back to: %v", err)
	}
	base := filepath.Join(cache, "af-test")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err = os.MkdirTemp(base, "rendezvous-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if !runs(dir) {
		t.Fatalf("no exec-capable temp dir: TMPDIR and %s are both noexec", base)
	}
	return dir
}

// seams swaps every replacement input and the stop effect, restoring all of them on cleanup. The
// fake /proc is always swapped: reading the real one would make Linux and macOS take different paths.
type seams struct {
	t         *testing.T
	procDir   string
	lsofCalls string
	lsofOut   string
	statePath string

	mu     sync.Mutex
	stops  []int
	onStop func(pid int)
}

func swapSeams(t *testing.T) *seams {
	t.Helper()
	oProc, oLsof, oClient, oState := procRoot, lsofCommand, newHTTPClient, generateStatePath
	oStop, oWait, oPoll := stopOwner, replaceStopWait, replaceStopPoll
	t.Cleanup(func() {
		procRoot, lsofCommand, newHTTPClient, generateStatePath = oProc, oLsof, oClient, oState
		stopOwner, replaceStopWait, replaceStopPoll = oStop, oWait, oPoll
	})

	s := &seams{t: t, procDir: t.TempDir(), statePath: filepath.Join(t.TempDir(), "generate-agents.json")}
	stubDir := execCapableDir(t)
	s.lsofCalls = filepath.Join(stubDir, "lsof.calls")
	s.lsofOut = filepath.Join(stubDir, "lsof.out")
	s.setLsofOutput("")
	stub := filepath.Join(stubDir, "lsof")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done >> '" + s.lsofCalls + "'\ncat '" + s.lsofOut + "'\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	procRoot = s.procDir
	lsofCommand = stub
	generateStatePath = func(string) string { return s.statePath }
	stopOwner = func(pid int) error {
		if pid <= 1 || pid == os.Getpid() {
			t.Errorf("stopOwner(%d): an unsafe pid reached the stop", pid)
		}
		s.mu.Lock()
		s.stops = append(s.stops, pid)
		onStop := s.onStop
		s.mu.Unlock()
		if onStop != nil {
			onStop(pid)
		}
		return nil
	}
	replaceStopWait = 5 * time.Second
	replaceStopPoll = 5 * time.Millisecond
	return s
}

func (s *seams) setLsofOutput(out string) {
	if err := os.WriteFile(s.lsofOut, []byte(out), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s *seams) lsofArgv() string {
	b, err := os.ReadFile(s.lsofCalls)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		s.t.Fatal(err)
	}
	return string(b)
}

func (s *seams) setProcExe(pid int, target string) {
	dir := filepath.Join(s.procDir, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "exe")); err != nil {
		s.t.Fatal(err)
	}
}

func (s *seams) setProcDirOnly(pid int) {
	if err := os.MkdirAll(filepath.Join(s.procDir, strconv.Itoa(pid)), 0o755); err != nil {
		s.t.Fatal(err)
	}
}

func (s *seams) stopCalls() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.stops...)
}

func (s *seams) setOnStop(fn func(pid int)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onStop = fn
}

func launcherExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return exe
}

func selfBuild(t *testing.T) string {
	t.Helper()
	b, err := SelfBuild()
	if err != nil {
		t.Fatalf("SelfBuild: %v", err)
	}
	return b
}

// ownerOpts describes one owner console. The zero value plus build/recordBuild = oldBuild is the
// positive fixture: all four checks pass.
type ownerOpts struct {
	build       string // healthz data.build and X-AF-Build; "" omits both
	recordBuild string // the endpoint record's build; "" omits it
	healthzRaw  string // served verbatim (200) instead of the generated healthz body
	healthRoot  func(t *testing.T, root string) string
	running     bool
	generate    http.HandlerFunc // replaces the generate answer
	handler     func(root string) http.Handler
	exeTarget   string // the fake <pid>/exe link target; "" = the launcher's executable
	noProcEntry bool
	procDirOnly bool
	lsofOut     string
	lsofMissing bool
	state       *genjob.State
	stateRaw    string
	recordPID   *int   // publishes this pid instead of spawning an owner
	publishHost string // publishes this host; the HTTP client still reaches the fake console
}

func positiveOpts() ownerOpts { return ownerOpts{build: oldBuild, recordBuild: oldBuild} }

func intp(n int) *int { return &n }

type generateRequest struct {
	method, path, query, authorization, token string
}

type ownerFixture struct {
	*seams
	t      *testing.T
	root   string
	addr   string
	pid    int
	owner  *ownerProc
	srv    *httptest.Server
	record []byte

	hmu     sync.Mutex
	hits    map[string]int
	genReqs []generateRequest

	binds  []string
	bindFn func(addr string) (string, error)
}

func newBareFixture(t *testing.T) *ownerFixture {
	t.Helper()
	return &ownerFixture{seams: swapSeams(t), t: t, root: t.TempDir(), hits: map[string]int{}}
}

func newOwnerFixture(t *testing.T, o ownerOpts) *ownerFixture {
	t.Helper()
	f := newBareFixture(t)
	exe := launcherExe(t)

	if o.recordPID != nil {
		f.pid = *o.recordPID
	} else {
		f.owner = startOwner(t)
		f.pid = f.owner.pid
		f.setOnStop(func(int) { f.owner.release() })
	}

	var console http.Handler
	if o.handler != nil {
		console = o.handler(f.root)
	} else {
		console = f.fakeConsole(o)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hmu.Lock()
		f.hits[r.URL.Path]++
		if r.URL.Path == generatePath {
			f.genReqs = append(f.genReqs, generateRequest{
				method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
				authorization: r.Header.Get("Authorization"), token: r.Header.Get("X-AF-Token"),
			})
		}
		f.hmu.Unlock()
		console.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)
	f.addr = f.srv.Listener.Addr().String()
	if o.publishHost != "" {
		_, port, err := net.SplitHostPort(f.addr)
		if err != nil {
			t.Fatal(err)
		}
		f.addr = net.JoinHostPort(o.publishHost, port)
		consoleAddr := f.srv.Listener.Addr().String()
		newHTTPClient = func() *http.Client {
			return &http.Client{Timeout: HealthTimeout, Transport: &http.Transport{
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, consoleAddr)
				},
			}}
		}
	}

	switch {
	case o.noProcEntry:
	case o.procDirOnly:
		f.setProcDirOnly(f.pid)
	case o.exeTarget != "":
		f.setProcExe(f.pid, o.exeTarget)
	default:
		f.setProcExe(f.pid, exe)
	}
	if o.lsofMissing {
		lsofCommand = filepath.Join(t.TempDir(), "no-such-lsof")
	} else {
		f.setLsofOutput(o.lsofOut)
	}

	if o.state != nil {
		data, err := json.MarshalIndent(*o.state, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		f.writeState(data)
	}
	if o.stateRaw != "" {
		f.writeState([]byte(o.stateRaw))
	}

	info := EndpointInfo{Transport: "tcp", Address: f.addr, PID: f.pid, StartedAt: time.Now().UTC().Format(time.RFC3339), Build: o.recordBuild}
	if err := WriteEndpoint(f.root, info); err != nil {
		t.Fatal(err)
	}
	f.record = f.readRecord()
	return f
}

func (f *ownerFixture) writeState(data []byte) {
	if err := os.WriteFile(f.statePath, data, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *ownerFixture) readRecord() []byte {
	b, err := os.ReadFile(ServerFile(f.root))
	if err != nil {
		f.t.Fatalf("read endpoint record: %v", err)
	}
	return b
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *ownerFixture) fakeConsole(o ownerOpts) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.build != "" {
			w.Header().Set("X-AF-Build", o.build)
		}
		switch r.URL.Path {
		case "/healthz":
			if o.healthzRaw != "" {
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, o.healthzRaw)
				return
			}
			root := f.root
			if o.healthRoot != nil {
				root = o.healthRoot(f.t, f.root)
			}
			data := map[string]string{"root": root}
			if o.build != "" {
				data["build"] = o.build
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
		case generatePath:
			if o.generate != nil {
				o.generate(w, r)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": genjob.Progress{State: genjob.State{Running: o.running}}})
		default:
			http.NotFound(w, r)
		}
	})
}

func (f *ownerFixture) ensure() (string, bool, error) {
	return Ensure(f.root, "webui-test", func(addr string) (string, error) {
		f.binds = append(f.binds, addr)
		if f.bindFn != nil {
			return f.bindFn(addr)
		}
		if addr == "" {
			return freshAddr, nil
		}
		return addr, nil
	})
}

func (f *ownerFixture) generateHits() int {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	return f.hits[generatePath]
}

func (f *ownerFixture) generateRequests() []generateRequest {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	return append([]generateRequest(nil), f.genReqs...)
}

func (f *ownerFixture) recordUnchanged(t *testing.T) {
	t.Helper()
	if got := f.readRecord(); !bytes.Equal(got, f.record) {
		t.Errorf("endpoint record changed:\n got %s\nwant %s", got, f.record)
	}
}

// assertNotReplaced is "the launch exits as it does today" (DD:401): no stop, no bind, the live
// console's URL, and the record untouched.
func (f *ownerFixture) assertNotReplaced(t *testing.T, url string, owned bool, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("Ensure err = %v, want nil (a decline exits 0)", err)
	}
	if owned {
		t.Errorf("owned = true, want false (the old console keeps serving)")
	}
	if url != "http://"+f.addr {
		t.Errorf("url = %q, want the live console %q", url, "http://"+f.addr)
	}
	if stops := f.stopCalls(); len(stops) != 0 {
		t.Errorf("stopOwner called with %v, want no stop", stops)
	}
	if len(f.binds) != 0 {
		t.Errorf("bind called with %q, want no bind", f.binds)
	}
	f.recordUnchanged(t)
}

func (f *ownerFixture) assertReplaced(t *testing.T, url string, owned bool, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("Ensure err = %v, want nil", err)
	}
	if !owned {
		t.Errorf("owned = false, want true (the older console must be replaced)")
	}
	if url != "http://"+f.addr {
		t.Errorf("url = %q, want %q", url, "http://"+f.addr)
	}
	if stops := f.stopCalls(); len(stops) != 1 || stops[0] != f.pid {
		t.Errorf("stopOwner calls = %v, want exactly [%d] (the owner pid)", stops, f.pid)
	}
	if len(f.binds) != 1 || f.binds[0] != f.addr {
		t.Errorf("bind calls = %q, want exactly [%q] (the published address)", f.binds, f.addr)
	}
	got, rerr := readEndpoint(ServerFile(f.root))
	if rerr != nil {
		t.Errorf("read new record: %v", rerr)
		return
	}
	want, _ := SelfBuild()
	if got.PID != os.Getpid() || got.Address != f.addr || want == "" || got.Build != want {
		t.Errorf("new record = %+v, want PID %d, Address %s, Build %q (non-empty SelfBuild)", got, os.Getpid(), f.addr, want)
	}
}

func (f *ownerFixture) assertGenerateRequestShape(t *testing.T) {
	t.Helper()
	reqs := f.generateRequests()
	if len(reqs) == 0 {
		t.Errorf("check 4 never asked the live console %s", generatePath)
	}
	for _, r := range reqs {
		if r.method != http.MethodGet || r.path != generatePath || r.query != "from=9223372036854775807" {
			t.Errorf("generate request = %s %s?%s, want GET %s?from=9223372036854775807", r.method, r.path, r.query, generatePath)
		}
		if r.authorization != "" || r.token != "" {
			t.Errorf("generate request carried credentials (Authorization %q, X-AF-Token %q); the launcher never sends a token", r.authorization, r.token)
		}
	}
}

type fakeGen struct{ running bool }

func (g fakeGen) Start(context.Context) error { return errors.New("fakeGen: Start is never expected") }
func (g fakeGen) Status() (genjob.State, error) {
	return genjob.State{Running: g.running}, nil
}
func (g fakeGen) Progress(int64) (genjob.Progress, error) {
	return genjob.Progress{State: genjob.State{Running: g.running}}, nil
}
func (g fakeGen) Confirm() (genjob.ConfirmPayload, error) { return genjob.ConfirmPayload{}, nil }

func realConsole(build string, running bool) func(root string) http.Handler {
	return func(root string) http.Handler {
		return server.New(nil, nil, nil, server.WithRoot(root), server.WithBuild(build), server.WithGenerator(fakeGen{running: running})).Handler()
	}
}

func TestEnsureReplacesOlderBuild(t *testing.T) {
	t.Setenv("AF_BIND", "")

	replaced := []struct {
		name string
		opts func(t *testing.T) ownerOpts
	}{
		{"positive/owner from before build identity is replaced", func(t *testing.T) ownerOpts {
			return ownerOpts{}
		}},
		{`positive/owner executable reads "(deleted)"`, func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.exeTarget = launcherExe(t) + " (deleted)"
			return o
		}},
		{"positive/owner executable path is a symlink to the launcher's", func(t *testing.T) ownerOpts {
			link := filepath.Join(t.TempDir(), "webui")
			if err := os.Symlink(launcherExe(t), link); err != nil {
				t.Fatal(err)
			}
			o := positiveOpts()
			o.exeTarget = link
			return o
		}},
		{"positive/healthz root is a symlink to the factory root", func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.healthRoot = func(t *testing.T, root string) string {
				link := filepath.Join(t.TempDir(), "root-link")
				if err := os.Symlink(root, link); err != nil {
					t.Fatal(err)
				}
				return link
			}
			return o
		}},
		{"positive/the record says same build but healthz says older", func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.recordBuild = selfBuild(t)
			return o
		}},
	}

	t.Run("positive/all four checks pass", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		url, owned, err := f.ensure()
		f.assertReplaced(t, url, owned, err)
		f.assertGenerateRequestShape(t)
	})
	for _, tc := range replaced {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwnerFixture(t, tc.opts(t))
			url, owned, err := f.ensure()
			f.assertReplaced(t, url, owned, err)
		})
	}
	t.Run("positive/lsof path when /proc has no entry", func(t *testing.T) {
		o := positiveOpts()
		o.noProcEntry = true
		f := newOwnerFixture(t, o)
		f.setLsofOutput(fmt.Sprintf("p%d\nftxt\nn%s\nftxt\nn/usr/lib/dyld\n", f.pid, launcherExe(t)))
		url, owned, err := f.ensure()
		f.assertReplaced(t, url, owned, err)
		if got, want := f.lsofArgv(), fmt.Sprintf(wantLsofArgv, f.pid); got != want {
			t.Errorf("lsof argv = %q, want exactly %q", got, want)
		}
	})

	declined := []struct {
		name          string
		opts          func(t *testing.T) ownerOpts
		noGenerateHit bool
		noLsof        bool
	}{
		{"check1/executable is another program", func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.exeTarget = "/usr/bin/env"
			return o
		}, false, false},
		{"check1/neither /proc nor lsof readable", func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.noProcEntry = true
			o.lsofMissing = true
			return o
		}, false, false},
		{"check1/an unreadable /proc entry does not fall to lsof", func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.procDirOnly = true
			o.lsofOut = "p1\nftxt\nn" + launcherExe(t) + "\n"
			return o
		}, false, true},
		{"check2/healthz names another root", func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.healthRoot = func(t *testing.T, _ string) string { return t.TempDir() }
			return o
		}, true, false},
		{"check2/healthz carries no root (pre-0fa55dea console, G6.3)", func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.healthzRaw = `{"ok":true}`
			return o
		}, true, false},
		{"check2/healthz body is not JSON", func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.healthzRaw = "ok"
			return o
		}, true, false},
		{"check3/same build", func(t *testing.T) ownerOpts {
			b := selfBuild(t)
			return ownerOpts{build: b, recordBuild: b}
		}, true, false},
		{"check3/healthz says same build but the record says older", func(t *testing.T) ownerOpts {
			return ownerOpts{build: selfBuild(t), recordBuild: oldBuild}
		}, true, false},
		{"check4/live console reports a running job", func(t *testing.T) ownerOpts {
			o := positiveOpts()
			o.running = true
			return o
		}, false, false},
	}
	for _, tc := range declined {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwnerFixture(t, tc.opts(t))
			url, owned, err := f.ensure()
			f.assertNotReplaced(t, url, owned, err)
			if tc.noGenerateHit {
				if n := f.generateHits(); n != 0 {
					t.Errorf("generate route hit %d times, want 0 (check 4 runs only after checks 1-3 pass)", n)
				}
			}
			if tc.noLsof {
				if got := f.lsofArgv(); got != "" {
					t.Errorf("lsof ran with %q, want no lsof when <procRoot>/<pid> exists", got)
				}
			}
		})
	}

	t.Run("under the start-lock/a live peer holds the lock", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		t.Cleanup(swapTunables(50*time.Millisecond, 5*time.Millisecond))
		peer := NewLock(LockPath(f.root))
		if err := peer.Acquire("peer"); err != nil {
			t.Fatalf("peer Acquire: %v", err)
		}
		t.Cleanup(func() { _ = peer.Release() })
		url, owned, err := f.ensure()
		f.assertNotReplaced(t, url, owned, err)
	})

	t.Run("contract/against the real server's routes", func(t *testing.T) {
		t.Run("an idle console of an older build is replaced", func(t *testing.T) {
			o := ownerOpts{recordBuild: oldBuild, handler: realConsole(oldBuild, false)}
			f := newOwnerFixture(t, o)
			url, owned, err := f.ensure()
			f.assertReplaced(t, url, owned, err)
		})
		t.Run("a console running a job is not replaced", func(t *testing.T) {
			o := ownerOpts{recordBuild: oldBuild, handler: realConsole(oldBuild, true)}
			f := newOwnerFixture(t, o)
			url, owned, err := f.ensure()
			f.assertNotReplaced(t, url, owned, err)
		})
		t.Run("a console of the same build is not replaced", func(t *testing.T) {
			b := selfBuild(t)
			o := ownerOpts{recordBuild: b, handler: realConsole(b, false)}
			f := newOwnerFixture(t, o)
			url, owned, err := f.ensure()
			f.assertNotReplaced(t, url, owned, err)
		})
	})

	t.Run("the launcher's build is the sha256 of its executable", func(t *testing.T) {
		data, err := os.ReadFile(launcherExe(t))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		want := hex.EncodeToString(sum[:])
		got := selfBuild(t)
		if got != want {
			t.Errorf("SelfBuild() = %q, want sha256 of the executable %q", got, want)
		}
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(got) {
			t.Errorf("SelfBuild() = %q, want 64 lowercase hex characters", got)
		}
	})
}

func TestEnsureRefusesUnsafePID(t *testing.T) {
	t.Setenv("AF_BIND", "")

	declined := []struct {
		name string
		pid  int
	}{
		{"-1 (every process of the user)", -1},
		{"1 (init or launchd)", 1},
		{"self (the launcher)", os.Getpid()},
	}
	for _, tc := range declined {
		t.Run(tc.name, func(t *testing.T) {
			o := positiveOpts()
			o.recordPID = intp(tc.pid)
			f := newOwnerFixture(t, o)
			url, owned, err := f.ensure()
			f.assertNotReplaced(t, url, owned, err)
		})
	}

	// Without this control every declined case above would pass against a launcher that never stops anything.
	t.Run("control: the same fixture with the owner's own pid is stopped", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		_, owned, err := f.ensure()
		if err != nil || !owned {
			t.Errorf("Ensure = owned %v, err %v; want the owner replaced", owned, err)
		}
		if stops := f.stopCalls(); len(stops) != 1 || stops[0] != f.pid {
			t.Errorf("stopOwner calls = %v, want exactly [%d]", stops, f.pid)
		}
	})

	stale := []struct {
		name string
		pid  int
	}{
		{"0 (rejected by readEndpoint)", 0},
		// Beyond PID_MAX_LIMIT, so no such process group exists and the record is stale by kill(pid,0).
		{"-4194305 (a process-group form)", -4194305},
	}
	for _, tc := range stale {
		t.Run(tc.name, func(t *testing.T) {
			o := positiveOpts()
			o.recordPID = intp(tc.pid)
			f := newOwnerFixture(t, o)
			_, owned, err := f.ensure()
			if err != nil {
				t.Errorf("Ensure err = %v, want nil (the stale path binds fresh)", err)
			}
			if !owned {
				t.Errorf("owned = false, want true (a stale record binds fresh as today)")
			}
			if stops := f.stopCalls(); len(stops) != 0 {
				t.Errorf("stopOwner called with %v, want no stop", stops)
			}
			if len(f.binds) != 1 || f.binds[0] != "" {
				t.Errorf("bind calls = %q, want exactly [\"\"] (a fresh bind as today)", f.binds)
			}
		})
	}

	t.Run("the pid guard runs before any check", func(t *testing.T) {
		for _, tc := range declined {
			t.Run(tc.name, func(t *testing.T) {
				o := positiveOpts()
				o.recordPID = intp(tc.pid)
				o.noProcEntry = true
				o.lsofOut = "p1\nftxt\nn" + launcherExe(t) + "\n"
				f := newOwnerFixture(t, o)
				url, owned, err := f.ensure()
				f.assertNotReplaced(t, url, owned, err)
				if got := f.lsofArgv(); got != "" {
					t.Errorf("lsof ran with %q before the pid guard declined", got)
				}
				if n := f.generateHits(); n != 0 {
					t.Errorf("generate route hit %d times before the pid guard declined", n)
				}
			})
		}
	})

	t.Run("the real stop signals pid, never -pid", func(t *testing.T) {
		src, err := os.ReadFile("rendezvous.go")
		if err != nil {
			t.Fatal(err)
		}
		lit := regexp.MustCompile(`stopOwner\s*=\s*func\(pid int\) error \{[^}]*\}`).Find(src)
		if lit == nil || !bytes.Contains(lit, []byte("syscall.Kill(pid, syscall.SIGTERM)")) {
			t.Errorf("stopOwner literal = %q, want it to call syscall.Kill(pid, syscall.SIGTERM)", lit)
		}
		if regexp.MustCompile(`Kill\(\s*-`).Match(src) {
			t.Errorf("rendezvous.go signals a negative pid (Kill(-...))")
		}
		if bytes.Contains(src, []byte("-pid")) {
			t.Errorf("rendezvous.go mentions -pid; the stop signals the owner pid only")
		}
	})
}

func TestEnsureBindsPublishedAddress(t *testing.T) {
	t.Setenv("AF_BIND", "")

	t.Run("replacement binds the address the owner published", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		f.setOnStop(func(int) {
			f.srv.Close()
			go func() {
				time.Sleep(100 * time.Millisecond)
				f.owner.release()
			}()
		})
		f.bindFn = func(addr string) (string, error) {
			if processAlive(f.pid) {
				t.Errorf("owner pid %d still alive at bind time; the launcher must wait for it to exit", f.pid)
			}
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				t.Errorf("re-listen on the published address %s: %v", addr, err)
				return "", err
			}
			t.Cleanup(func() { ln.Close() })
			return addr, nil
		}
		url, owned, err := f.ensure()
		f.assertReplaced(t, url, owned, err)
	})

	t.Run("the owner outlives the wait", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		f.setOnStop(func(int) {})
		replaceStopWait = 200 * time.Millisecond
		url, owned, err := f.ensure()
		if err == nil || !strings.Contains(err.Error(), strconv.Itoa(f.pid)) {
			t.Errorf("Ensure err = %v, want an error naming the owner pid %d that outlived the wait", err, f.pid)
		}
		if owned || url != "" {
			t.Errorf("Ensure = (%q, %v), want (\"\", false) with the error", url, owned)
		}
		if stops := f.stopCalls(); len(stops) != 1 || stops[0] != f.pid {
			t.Errorf("stopOwner calls = %v, want exactly [%d]", stops, f.pid)
		}
		if len(f.binds) != 0 {
			t.Errorf("bind called with %q while the owner was still alive", f.binds)
		}
		f.recordUnchanged(t)
	})

	t.Run("bind at the published address fails", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		bindErr := errors.New("address in use")
		f.bindFn = func(string) (string, error) { return "", bindErr }
		_, owned, err := f.ensure()
		if !errors.Is(err, bindErr) {
			t.Errorf("Ensure err = %v, want it to wrap the bind failure %v", err, bindErr)
		}
		if owned {
			t.Errorf("owned = true after a failed bind")
		}
		if len(f.binds) != 1 || f.binds[0] != f.addr {
			t.Errorf("bind calls = %q, want exactly [%q]", f.binds, f.addr)
		}
		f.recordUnchanged(t)
	})

	t.Run("AF_BIND set and different", func(t *testing.T) {
		t.Setenv("AF_BIND", "127.0.0.1:1")
		f := newOwnerFixture(t, positiveOpts())
		url, owned, err := f.ensure()
		f.assertNotReplaced(t, url, owned, err)
	})

	t.Run("AF_BIND names another host with port 0", func(t *testing.T) {
		t.Setenv("AF_BIND", "localhost:0")
		f := newOwnerFixture(t, positiveOpts())
		url, owned, err := f.ensure()
		f.assertNotReplaced(t, url, owned, err)
	})

	t.Run("AF_BIND equal to the published address", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		t.Setenv("AF_BIND", f.addr)
		url, owned, err := f.ensure()
		f.assertReplaced(t, url, owned, err)
	})

	t.Run("AF_BIND the published host with port 0", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		host, _, err := net.SplitHostPort(f.addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("AF_BIND", net.JoinHostPort(host, "0"))
		url, owned, err := f.ensure()
		f.assertReplaced(t, url, owned, err)
	})

	t.Run("a fresh launch binds as today", func(t *testing.T) {
		f := newBareFixture(t)
		_, owned, err := f.ensure()
		if err != nil || !owned {
			t.Errorf("Ensure = (owned %v, err %v), want (true, nil)", owned, err)
		}
		if len(f.binds) != 1 || f.binds[0] != "" {
			t.Errorf("bind calls = %q, want exactly [\"\"]", f.binds)
		}
	})

	t.Run("a stale record binds as today", func(t *testing.T) {
		f := newBareFixture(t)
		if err := WriteEndpoint(f.root, EndpointInfo{Transport: "tcp", Address: "127.0.0.1:1", PID: deadPID(t), StartedAt: time.Now().UTC().Format(time.RFC3339), Build: oldBuild}); err != nil {
			t.Fatal(err)
		}
		_, owned, err := f.ensure()
		if err != nil || !owned {
			t.Errorf("Ensure = (owned %v, err %v), want (true, nil)", owned, err)
		}
		if len(f.binds) != 1 || f.binds[0] != "" {
			t.Errorf("bind calls = %q, want exactly [\"\"], not the stale address", f.binds)
		}
		if stops := f.stopCalls(); len(stops) != 0 {
			t.Errorf("stopOwner called with %v for a dead owner", stops)
		}
	})
}

type failGenerateTransport struct{}

func (failGenerateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == generatePath {
		return nil, errors.New("connection reset by peer")
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestGenerateJobNotInterrupted(t *testing.T) {
	t.Setenv("AF_BIND", "")

	t.Run("state path default", func(t *testing.T) {
		root := t.TempDir()
		if got, want := generateStatePath(root), filepath.Join(root, ".runtime", "webui_jobs", "generate-agents.json"); got != want {
			t.Errorf("generateStatePath(root) = %q, want genjob's statePath %q", got, want)
		}
	})

	cases := []struct {
		name     string
		state    func(t *testing.T) *genjob.State
		stateRaw string
		running  bool
		generate http.HandlerFunc
		replace  bool
	}{
		{name: "install phase, live pid", state: func(*testing.T) *genjob.State {
			return &genjob.State{Phase: genjob.PhaseInstall, PID: os.Getpid()}
		}},
		{name: "up phase, live pid", state: func(*testing.T) *genjob.State {
			return &genjob.State{Phase: genjob.PhaseUp, PID: os.Getpid()}
		}},
		{name: "between the phases (P6:F20)", running: true, state: func(t *testing.T) *genjob.State {
			return &genjob.State{Phase: genjob.PhaseInstall, PID: deadPID(t)}
		}},
		{name: "stale foreign marker", replace: true, state: func(t *testing.T) *genjob.State {
			return &genjob.State{Phase: genjob.PhaseInstall, PID: deadPID(t)}
		}},
		{name: "terminal phase with a recycled pid", replace: true, state: func(*testing.T) *genjob.State {
			return &genjob.State{Phase: genjob.PhaseDone, PID: os.Getpid()}
		}},
		{name: "no job ever ran", replace: true},
		{name: "console reports running with no marker yet", running: true},
		{name: "badge text cannot fake a phase", state: func(*testing.T) *genjob.State {
			return &genjob.State{Phase: genjob.PhaseInstall, PID: os.Getpid(), Badges: []genjob.Badge{{Guard: 5, Message: `"phase": "done"`}}}
		}},
		{name: "state file is garbled", stateRaw: `{"phase": "done", "pid": `},
		{name: "non-loopback console refuses", generate: func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "message": "authentication required"})
		}},
		{name: "console answer unusable/500", generate: func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "message": "generator not configured"})
		}},
		{name: "console answer unusable/502", generate: func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "message": "read state"})
		}},
		{name: "console answer unusable/404", generate: func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}},
		{name: "console answer unusable/200 not JSON", generate: func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "ok")
		}},
		{name: "console answer unusable/200 with ok false", generate: func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "data": genjob.Progress{}})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := positiveOpts()
			o.running = tc.running
			o.generate = tc.generate
			o.stateRaw = tc.stateRaw
			if tc.state != nil {
				o.state = tc.state(t)
			}
			f := newOwnerFixture(t, o)
			url, owned, err := f.ensure()
			if tc.replace {
				f.assertReplaced(t, url, owned, err)
			} else {
				f.assertNotReplaced(t, url, owned, err)
			}
		})
	}

	t.Run("console answer unusable/transport error", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		newHTTPClient = func() *http.Client {
			return &http.Client{Timeout: HealthTimeout, Transport: failGenerateTransport{}}
		}
		url, owned, err := f.ensure()
		f.assertNotReplaced(t, url, owned, err)
	})

	t.Run("published address is not loopback", func(t *testing.T) {
		o := positiveOpts()
		o.publishHost = "192.0.2.10"
		f := newOwnerFixture(t, o)
		url, owned, err := f.ensure()
		f.assertNotReplaced(t, url, owned, err)
	})

	t.Run("request shape", func(t *testing.T) {
		f := newOwnerFixture(t, positiveOpts())
		_, _, _ = f.ensure()
		f.assertGenerateRequestShape(t)
	})
}

func TestOwnerExecutableReadOnLinuxAndMacOS(t *testing.T) {
	procCases := []struct {
		name   string
		target string // "" = a pid dir with no exe link
		noDir  bool
		want   string
		ok     bool
	}{
		{name: "proc/plain", target: "/x/.local/bin/webui", want: "/x/.local/bin/webui", ok: true},
		{name: "proc/deleted suffix stripped", target: "/x/webui (deleted)", want: "/x/webui", ok: true},
		{name: "proc/only the suffix is stripped", target: "/x/a (deleted)/webui", want: "/x/a (deleted)/webui", ok: true},
		{name: "proc/the suffix is stripped once", target: "/x/webui (deleted) (deleted)", want: "/x/webui (deleted)", ok: true},
		{name: "proc/no pid dir", noDir: true},
		{name: "proc/pid dir without exe"},
	}
	for _, tc := range procCases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if !tc.noDir {
				dir := filepath.Join(root, "42")
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if tc.target != "" {
					if err := os.Symlink(tc.target, filepath.Join(dir, "exe")); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, ok := ownerExeFromProc(root, 42)
			if got != tc.want || ok != tc.ok {
				t.Errorf("ownerExeFromProc = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}

	lsofCases := []struct {
		name, out, want string
		ok              bool
	}{
		{"lsof/first txt entry", "p42\nftxt\nn/x/webui\nftxt\nn/usr/lib/dyld\n", "/x/webui", true},
		{"lsof/first txt is another binary", "p42\nftxt\nn/usr/lib/dyld\nftxt\nn/x/webui\n", "/usr/lib/dyld", true},
		{"lsof/n line before any ftxt", "p42\nfcwd\nn/x\nftxt\nn/x/webui\n", "/x/webui", true},
		{"lsof/no txt", "p42\nfcwd\nn/x\n", "", false},
		{"lsof/empty", "", "", false},
	}
	for _, tc := range lsofCases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ownerExeFromLsof([]byte(tc.out))
			if got != tc.want || ok != tc.ok {
				t.Errorf("ownerExeFromLsof(%q) = (%q, %v), want (%q, %v)", tc.out, got, ok, tc.want, tc.ok)
			}
		})
	}

	t.Run("selector/proc wins when present", func(t *testing.T) {
		s := swapSeams(t)
		s.setProcExe(42, "/x/proc-webui")
		s.setLsofOutput("p42\nftxt\nn/x/lsof-webui\n")
		got, ok := ownerExecutable(42)
		if got != "/x/proc-webui" || !ok {
			t.Errorf("ownerExecutable = (%q, %v), want (\"/x/proc-webui\", true)", got, ok)
		}
		if argv := s.lsofArgv(); argv != "" {
			t.Errorf("lsof ran with %q although <procRoot>/42 exists", argv)
		}
	})

	t.Run("selector/lsof when proc absent", func(t *testing.T) {
		s := swapSeams(t)
		s.setLsofOutput("p42\nftxt\nn/x/lsof-webui\n")
		got, ok := ownerExecutable(42)
		if got != "/x/lsof-webui" || !ok {
			t.Errorf("ownerExecutable = (%q, %v), want (\"/x/lsof-webui\", true)", got, ok)
		}
		if argv, want := s.lsofArgv(), fmt.Sprintf(wantLsofArgv, 42); argv != want {
			t.Errorf("lsof argv = %q, want exactly %q", argv, want)
		}
	})

	t.Run("selector/a pid dir without exe does not fall to lsof", func(t *testing.T) {
		s := swapSeams(t)
		s.setProcDirOnly(42)
		s.setLsofOutput("p42\nftxt\nn/x/lsof-webui\n")
		got, ok := ownerExecutable(42)
		if got != "" || ok {
			t.Errorf("ownerExecutable = (%q, %v), want (\"\", false)", got, ok)
		}
		if argv := s.lsofArgv(); argv != "" {
			t.Errorf("lsof ran with %q although <procRoot>/42 exists", argv)
		}
	})
}
