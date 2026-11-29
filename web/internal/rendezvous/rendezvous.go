// Package rendezvous is the web module's self-contained singleton-launch coordinator: a
// file-rendezvous (.runtime/webui_server.json) plus a PID-based start-lock
// (.runtime/webui_start.lock) so the container entrypoint can launch the UI "iff present". A second
// launch that finds a live, healthy server no-ops instead of binding a duplicate, unless that server
// is this same executable at an older build, serving this factory, with no generate job running: then
// it stops the old server and binds the address the old one published.
//
// This file RE-IMPLEMENTS, by BEHAVIOR, the small af-core ADR-010 slice the web module needs. It
// deliberately does NOT import internal/… — Go's internal seal plus the separate web go.mod make
// that compiler-impossible, and the duplication is the point (compiler-enforced C-2 decoupling;
// mirrors the precedent in web/internal/exec/validate.go).
//
// Sources (copied, not imported):
//   - EndpointInfo / WriteEndpoint / readEndpoint / tryLiveEndpoint / pollForEndpoint / healthCheck:
//     internal/issuestore/mcpstore/lifecycle.go:51-56, 79-142, 263-277
//   - Lock / LockInfo / IsStale / NewLock(=NewWithPath) / Acquire / Release / Read / processAlive
//     (syscall.Kill(pid,0)==nil||EPERM): internal/lock/lock.go:16-26, 45-121
//   - Ensure mirrors discoverOrStart's skeleton (lifecycle.go:79-111): start-lock → check the
//     rendezvous file under the lock → bind → publish → release.
package rendezvous

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stempeck/agentfactory-web/internal/genjob"
)

// ErrLocked mirrors lock.ErrLocked: the start-lock is held by a live process.
var ErrLocked = errors.New("webui start lock held by active process")

// Tunables are package vars (not consts) so tests can shorten the poll window. Defaults mirror
// mcpstore (lifecycle.go:58-69): 30s tolerates a cold start, process-death detection is the real
// safety net; the per-probe health timeout is short.
var (
	StartWaitTimeout = 30 * time.Second
	StartPollEvery   = 50 * time.Millisecond
	HealthTimeout    = 500 * time.Millisecond
)

// Replacement inputs and the one effect are package vars so tests feed a fake /proc, a stub lsof,
// a fake console and a fake job state, and end the owner without a signal.
var (
	procRoot          = "/proc"
	lsofCommand       = "lsof"
	newHTTPClient     = func() *http.Client { return &http.Client{Timeout: HealthTimeout} }
	generateStatePath = genjob.StatePath
	stopOwner         = func(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
	// SIGTERM ends the console at once (it installs no handler); the wait covers the kernel
	// releasing its listener before the published address is bound again.
	replaceStopWait = 5 * time.Second
	replaceStopPoll = 50 * time.Millisecond
)

var (
	buildOnce sync.Once
	buildHash string
	buildErr  error
)

// SelfBuild is the build identity of the running executable: the lowercase hex sha256 of its bytes,
// computed once. /proc/self/exe is preferred because it names the running inode, not whatever a
// later install has renamed onto the same path.
func SelfBuild() (string, error) {
	buildOnce.Do(func() { buildHash, buildErr = hashExecutable() })
	return buildHash, buildErr
}

func hashExecutable() (string, error) {
	f, err := os.Open("/proc/self/exe")
	if err != nil {
		exe, eerr := os.Executable()
		if eerr != nil {
			return "", fmt.Errorf("rendezvous: locate own executable: %w", eerr)
		}
		if f, err = os.Open(exe); err != nil {
			return "", fmt.Errorf("rendezvous: open own executable: %w", err)
		}
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("rendezvous: hash own executable: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ownerExeFromProc reads the owner's executable from <root>/<pid>/exe. The kernel appends
// " (deleted)" once the running binary has been replaced by rename, which every upgrade does.
func ownerExeFromProc(root string, pid int) (string, bool) {
	link, err := os.Readlink(filepath.Join(root, strconv.Itoa(pid), "exe"))
	if err != nil {
		return "", false
	}
	return strings.TrimSuffix(link, " (deleted)"), true
}

// ownerExeFromLsof parses `lsof -Fn -d txt` output: the first txt entry is the executable.
func ownerExeFromLsof(out []byte) (string, bool) {
	inTxt := false
	for _, line := range strings.Split(string(out), "\n") {
		if !inTxt {
			inTxt = line == "ftxt"
			continue
		}
		if name, ok := strings.CutPrefix(line, "n"); ok {
			return name, name != ""
		}
	}
	return "", false
}

// ownerExecutable reads /proc where the pid has an entry and lsof (macOS) where it does not. An
// entry that exists but cannot be read is a failed read, never a reason to ask lsof instead.
func ownerExecutable(pid int) (string, bool) {
	if _, err := os.Lstat(filepath.Join(procRoot, strconv.Itoa(pid))); !errors.Is(err, fs.ErrNotExist) {
		return ownerExeFromProc(procRoot, pid)
	}
	out, err := exec.Command(lsofCommand, "-a", "-p", strconv.Itoa(pid), "-d", "txt", "-Fn").Output()
	if err != nil {
		return "", false
	}
	return ownerExeFromLsof(out)
}

// EndpointInfo mirrors mcpstore.endpointInfo (lifecycle.go:51-56) — the payload published to
// .runtime/webui_server.json after the server binds its loopback listener.
type EndpointInfo struct {
	Transport string `json:"transport"`
	Address   string `json:"address"`
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
	Build     string `json:"build,omitempty"`
}

// LockInfo mirrors lock.LockInfo (lock.go:16-21): who holds the start-lock.
type LockInfo struct {
	PID        int       `json:"pid"`
	AcquiredAt time.Time `json:"acquired_at"`
	SessionID  string    `json:"session_id,omitempty"`
	Hostname   string    `json:"hostname,omitempty"`
}

// IsStale reports whether the owning process is dead (lock.go:24-26).
func (l *LockInfo) IsStale() bool { return !processAlive(l.PID) }

// Lock is a file-based PID start-lock at an explicit path (mirrors lock.Lock via NewWithPath,
// lock.go:28-47). Advisory only: Acquire is not atomic (TOCTOU between read and write), exactly as
// the af-core lock documents at lock.go:52 — the re-check-under-lock in Ensure closes the gap.
type Lock struct {
	lockPath string
}

// NewLock mirrors lock.NewWithPath (lock.go:45-47).
func NewLock(path string) *Lock { return &Lock{lockPath: path} }

// Acquire mirrors lock.Acquire (lock.go:53-90): a stale lock (dead PID) is auto-reclaimed; an
// active lock returns ErrLocked; otherwise the caller's identity is written.
func (l *Lock) Acquire(sessionID string) error {
	if existing, err := l.Read(); err == nil {
		if existing.IsStale() {
			_ = os.Remove(l.lockPath)
		} else {
			return ErrLocked
		}
	}
	if err := os.MkdirAll(filepath.Dir(l.lockPath), 0o755); err != nil {
		return fmt.Errorf("rendezvous: create runtime dir: %w", err)
	}
	hostname, _ := os.Hostname()
	info := LockInfo{PID: os.Getpid(), AcquiredAt: time.Now().UTC(), SessionID: sessionID, Hostname: hostname}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return fmt.Errorf("rendezvous: marshal lock info: %w", err)
	}
	if err := os.WriteFile(l.lockPath, data, 0o644); err != nil {
		return fmt.Errorf("rendezvous: write lock file: %w", err)
	}
	return nil
}

// Release removes the lock file (lock.go:93-98).
func (l *Lock) Release() error {
	if err := os.Remove(l.lockPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("rendezvous: remove lock file: %w", err)
	}
	return nil
}

// Read returns the current lock info, or an error if no lock exists (lock.go:101-113).
func (l *Lock) Read() (*LockInfo, error) {
	data, err := os.ReadFile(l.lockPath)
	if err != nil {
		return nil, err
	}
	var info LockInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("rendezvous: parse lock file: %w", err)
	}
	return &info, nil
}

// ServerFile is the rendezvous endpoint path: <root>/.runtime/webui_server.json.
func ServerFile(root string) string { return filepath.Join(root, ".runtime", "webui_server.json") }

// LockPath is the start-lock path: <root>/.runtime/webui_start.lock.
func LockPath(root string) string { return filepath.Join(root, ".runtime", "webui_start.lock") }

// WriteEndpoint publishes the endpoint file atomically (temp + rename), creating .runtime/ as
// needed.
func WriteEndpoint(root string, info EndpointInfo) error {
	runtimeDir := filepath.Join(root, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return fmt.Errorf("rendezvous: create runtime dir: %w", err)
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return fmt.Errorf("rendezvous: marshal endpoint: %w", err)
	}
	tmp := ServerFile(root) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("rendezvous: write endpoint tmp: %w", err)
	}
	if err := os.Rename(tmp, ServerFile(root)); err != nil {
		return fmt.Errorf("rendezvous: publish endpoint: %w", err)
	}
	return nil
}

// readEndpoint reads and validates .runtime/webui_server.json (mcpstore readEndpoint,
// lifecycle.go:244-258).
func readEndpoint(path string) (EndpointInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return EndpointInfo{}, err
	}
	var info EndpointInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return EndpointInfo{}, fmt.Errorf("rendezvous: parse endpoint file: %w", err)
	}
	if info.Address == "" || info.PID == 0 {
		return EndpointInfo{}, fmt.Errorf("rendezvous: endpoint file %s missing address or pid", path)
	}
	return info, nil
}

// Ensure coordinates an idempotent singleton launch (mirrors mcpstore.discoverOrStart,
// lifecycle.go:79-111). It returns owned=true only when THIS call bound a server and published the
// endpoint. owned=false means a live server keeps serving (a peer won the start-lock, or the live
// server is not one this launch may replace) and the caller should no-op. bind must bind the
// listener at addr ("" binds the configured address) and return its host:port.
func Ensure(root, sessionID string, bind func(addr string) (string, error)) (url string, owned bool, err error) {
	build, err := SelfBuild()
	if err != nil {
		return "", false, err
	}
	epFile := ServerFile(root)

	lk := NewLock(LockPath(root))
	acqErr := lk.Acquire(sessionID)
	if errors.Is(acqErr, ErrLocked) {
		// A peer is starting; poll for the endpoint it will publish.
		u, perr := pollForEndpoint(epFile)
		if perr == nil {
			log.Printf("rendezvous: another launcher held the start lock; %s is serving", u)
		}
		return u, false, perr
	}
	if acqErr != nil {
		// A live endpoint used to be reused without touching the lock, so a lock that cannot be
		// written must not turn that no-op into a failed launch.
		if live, ok := tryLiveEndpoint(epFile); ok {
			return decline(live, fmt.Sprintf("cannot take the start lock: %v", acqErr))
		}
		return "", false, fmt.Errorf("rendezvous: acquire start lock: %w", acqErr)
	}
	// The endpoint file is the durable rendezvous; the lock only serializes the brief startup
	// window, so release as soon as Ensure returns (mirrors discoverOrStart's deferred Release).
	defer lk.Release()

	// Every live endpoint is judged under the lock, so two launchers can never both replace it.
	if live, ok := tryLiveEndpoint(epFile); ok {
		if reason := replaceRefusal(root, build, live); reason != "" {
			return decline(live, reason)
		}
		return replace(root, build, live, bind)
	}

	addr, berr := bind("")
	if berr != nil {
		return "", false, berr
	}
	return publish(root, build, addr)
}

func decline(live EndpointInfo, reason string) (string, bool, error) {
	log.Printf("rendezvous: keeping the console at %s (pid %d): %s", live.Address, live.PID, reason)
	return "http://" + live.Address, false, nil
}

func publish(root, build, addr string) (string, bool, error) {
	info := EndpointInfo{Transport: "tcp", Address: addr, PID: os.Getpid(), StartedAt: time.Now().UTC().Format(time.RFC3339), Build: build}
	if werr := WriteEndpoint(root, info); werr != nil {
		return "", false, werr
	}
	return "http://" + addr, true, nil
}

// replaceRefusal returns why the live console must keep serving, or "" when it may be replaced.
// Every check runs before any signal is sent.
func replaceRefusal(root, build string, live EndpointInfo) string {
	if live.PID <= 1 || live.PID == os.Getpid() {
		return fmt.Sprintf("pid %d is never signalled", live.PID)
	}
	if !afBindAllows(os.Getenv("AF_BIND"), live.Address) {
		return "AF_BIND names a different address"
	}
	if !sameExecutable(live.PID) {
		return "it is not running this executable"
	}
	health, ok := readHealth(live.Address)
	if !ok || !sameDir(health.Root, root) {
		return "it does not report serving this factory"
	}
	if health.Build == build {
		return "it is already this build"
	}
	return generateJobRefusal(root, live.Address)
}

// afBindAllows reports whether binding published honours AF_BIND. Port 0 asks for any port, so the
// owner's published port on the same host honours it.
func afBindAllows(afBind, published string) bool {
	if afBind == "" || afBind == published {
		return true
	}
	bindHost, bindPort, err := net.SplitHostPort(afBind)
	if err != nil || bindPort != "0" {
		return false
	}
	pubHost, _, err := net.SplitHostPort(published)
	return err == nil && bindHost == pubHost
}

func sameExecutable(pid int) bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	owner, ok := ownerExecutable(pid)
	return ok && resolvedPath(owner) == resolvedPath(self)
}

// resolvedPath resolves symlinks because darwin's os.Executable does not, while /proc and lsof
// report the resolved target. An unresolvable path is compared as given, so it can only mismatch.
func resolvedPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

type healthData struct {
	Root  string `json:"root"`
	Build string `json:"build"`
}

func readHealth(address string) (healthData, bool) {
	var env struct {
		OK   bool       `json:"ok"`
		Data healthData `json:"data"`
	}
	if !getJSON("http://"+address+"/healthz", &env) || !env.OK {
		return healthData{}, false
	}
	return env.Data, true
}

// sameDir compares directories, not spellings: the console reports the root as AF_ROOT or the
// working directory spelled it.
func sameDir(reported, root string) bool {
	if reported == "" {
		return false
	}
	a, err := os.Stat(reported)
	if err != nil {
		return false
	}
	b, err := os.Stat(root)
	if err != nil {
		return false
	}
	return filepath.Clean(reported) == filepath.Clean(root) || os.SameFile(a, b)
}

// generateJobRefusal asks both the state file and the live console, because between the job's two
// phases the file shows an active phase with a dead pid and only the console knows it still runs.
func generateJobRefusal(root, address string) string {
	data, err := os.ReadFile(generateStatePath(root))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Sprintf("the generate job state cannot be read: %v", err)
	default:
		var st genjob.State
		if err := json.Unmarshal(data, &st); err != nil {
			return fmt.Sprintf("the generate job state cannot be parsed: %v", err)
		}
		if genjob.IsActivePhase(st.Phase) && st.PID > 0 && processAlive(st.PID) {
			return "a generate job is running"
		}
	}
	if !hostIsLoopback(address) {
		return "it is not bound to loopback, and the launcher holds no token to ask it about a generate job"
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			State struct {
				Running *bool `json:"running"`
			} `json:"state"`
		} `json:"data"`
	}
	from := strconv.FormatInt(math.MaxInt64, 10)
	if !getJSON("http://"+address+"/api/factory/generate?from="+from, &env) || !env.OK || env.Data.State.Running == nil {
		return "it did not say whether a generate job is running"
	}
	if *env.Data.State.Running {
		return "a generate job is running"
	}
	return ""
}

// hostIsLoopback copies server.hostIsLoopback (server.go): the rule that decides whether the console
// demands a token, which this package must not import.
func hostIsLoopback(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

const maxResponseBytes = 1 << 20

// getJSON decodes a 200 response into v. Anything else (a transport error, another status, an
// oversized or non-JSON body) is a failed read.
func getJSON(url string, v any) bool {
	resp, err := newHTTPClient().Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(body) > maxResponseBytes {
		return false
	}
	return json.Unmarshal(body, v) == nil
}

func replace(root, build string, live EndpointInfo, bind func(addr string) (string, error)) (string, bool, error) {
	if err := stopOwner(live.PID); err != nil {
		return "", false, fmt.Errorf("rendezvous: stop the older console (pid %d): %w", live.PID, err)
	}
	deadline := time.Now().Add(replaceStopWait)
	for processAlive(live.PID) {
		if time.Now().After(deadline) {
			return "", false, fmt.Errorf("rendezvous: the older console (pid %d) still runs %s after SIGTERM", live.PID, replaceStopWait)
		}
		time.Sleep(replaceStopPoll)
	}
	addr, err := bind(live.Address)
	if err != nil {
		return "", false, fmt.Errorf("rendezvous: bind the published address %s: %w", live.Address, err)
	}
	return publish(root, build, addr)
}

// tryLiveEndpoint reports whether the endpoint file names a live, healthy server (mcpstore
// tryLiveEndpoint, lifecycle.go:113-127): endpoint present + PID alive + health probe OK.
func tryLiveEndpoint(epFile string) (EndpointInfo, bool) {
	info, err := readEndpoint(epFile)
	if err != nil {
		return EndpointInfo{}, false
	}
	if !processAlive(info.PID) {
		return EndpointInfo{}, false
	}
	if !healthCheck(info.Address) {
		return EndpointInfo{}, false
	}
	return info, true
}

// pollForEndpoint blocks until a live endpoint is published or the timeout elapses (mcpstore
// pollForEndpoint, lifecycle.go:129-142). Used when another launcher holds the start-lock.
func pollForEndpoint(epFile string) (string, error) {
	deadline := time.Now().Add(StartWaitTimeout)
	for {
		if info, ok := tryLiveEndpoint(epFile); ok {
			return "http://" + info.Address, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("rendezvous: timed out waiting for peer to publish endpoint file %s", epFile)
		}
		time.Sleep(StartPollEvery)
	}
}

// processAlive mirrors lock.processExists / mcpstore.isAlive (lock.go:117-121, lifecycle.go:263-266):
// syscall.Kill(pid,0) succeeds (or EPERM — the process exists but we may not signal it).
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// healthCheck GETs <address>/healthz with a short timeout and returns true on 200 (mcpstore
// healthCheck, lifecycle.go:268-277; the web server's liveness route is /healthz).
func healthCheck(address string) bool {
	resp, err := newHTTPClient().Get("http://" + address + "/healthz")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
