#!/bin/bash
set -euo pipefail

#
# Agentfactory Container Creator
# ===============================
# Creates a Docker container from the agentfactory-base image, clones
# agentfactory (to build af) and the target project repo, runs quickstart.sh,
# and leaves the container ready for `af up`.
#
# Usage:
#   ./quickdocker.sh <github-repo-path> [--name <name>] [--platform ios] [--build-host user@host] [--web | --shell | --codex-auth]
#   ./quickdocker.sh user/myrepo
#   ./quickdocker.sh user/myrepo --name review
#   ./quickdocker.sh --help
#
# Prerequisites:
#   - Docker installed and running
#   - GitHub PAT with repo and read:org scopes
#
# Base image:
#   If agentfactory-base:latest is not present locally, this script builds it
#   from the Dockerfile in this repo. The Dockerfile build context requires:
#     - Dockerfile          (in repo root)
#     - py/requirements.txt (COPY'd into image for Python MCP dependencies)
#   Both files ship with the agentfactory repo. If either is missing, the
#   docker build will fail with a clear error.
#
# Environment variables (optional — will prompt if not set):
#   GH_TOKEN or GITHUB_TOKEN    GitHub Personal Access Token
#
# Environment variables (optional — no prompt, no default):
#   AF_MEMORY_HOST_DIR          Host directory to hold the agent memory vault. Mounted at
#                               /home/dev/.af-vault and linked from the factory's vault path
#                               after install. Applies at container CREATION only; an existing
#                               container is never modified. Without it the vault is
#                               container-local and `af memory export` is how it reaches the
#                               host. Must not contain spaces.
#

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Overridable so quickdocker-pro.sh (the registry-image wrapper) can inject a
# pre-pulled image (e.g. ghcr.io/stempeck/agentfactory-base:latest) without copying
# Step 1. Default is unchanged: build/use the local agentfactory-base:latest.
BASE_IMAGE="${BASE_IMAGE:-agentfactory-base:latest}"
CONTAINER_MEMORY="16g"
PROJECTS_DIR="/home/dev/projects"
WORKSPACE_DIR="/home/dev/af"
QUICKSTART_SRC="$SCRIPT_DIR/quickstart.sh"
AF_REMOTE="$(git -C "$SCRIPT_DIR" remote get-url origin 2>/dev/null || echo "")"
AF_REMOTE="${AF_REMOTE#https://github.com/}"
AF_REMOTE="${AF_REMOTE#git@github.com:}"
AF_REMOTE="${AF_REMOTE%.git}"
if [[ -z "$AF_REMOTE" ]]; then
    echo "Error: cannot determine agentfactory repo from git remote in $SCRIPT_DIR" >&2
    exit 1
fi
AF_REPO="$AF_REMOTE"
AF_DIR="${AF_REPO##*/}"

TOTAL_STEPS=8

step() {
    local num="$1"
    local msg="$2"
    echo ""
    echo "[${num}/${TOTAL_STEPS}] ${msg}"
}

step_done() {
    echo "  -> Done"
}

# ─── Issue #425 Phase 1B: host (laptop) listen-port derivation ───────────────
# Derive a deterministic, stateless host listen port from the UNIQUE container
# name $CONTAINER_NAME, never the colliding REPO_NAME
# basename — hashing the basename re-opens the design's "Gap 9" (alice/myrepo
# and bob/myrepo would collide). Formula, range [20000, 30000):
#     HOSTPORT = 20000 + (cksum(name) mod 10000)
# Same name always re-derives the same base port (stable, bookmarkable URL) with
# no registry file — determinism comes from the hash, not persistence. If
# 127.0.0.1:HOSTPORT is already taken on the laptop, scan forward in range for
# the next free port. The /dev/tcp probe is wrapped (2>/dev/null + explicit
# return) so it is safe under `set -euo pipefail`: a free port fails the connect
# (nonzero) and must NOT abort the script — it is only consumed in a `while`
# condition, where errexit is suspended. Echoes the chosen port to stdout.
derive_hostport() {
    local name="$1"
    local HOSTPORT_BASE=20000
    local HOSTPORT_RANGE=10000
    local _name_hash HOSTPORT
    _name_hash="$(printf '%s' "$name" | cksum | cut -d' ' -f1)"
    HOSTPORT=$(( HOSTPORT_BASE + (_name_hash % HOSTPORT_RANGE) ))
    # free-port fallback: if 127.0.0.1:HOSTPORT is taken, advance within range.
    _port_in_use() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null && { exec 3>&-; return 0; } || return 1; }
    while _port_in_use "$HOSTPORT"; do
        HOSTPORT=$(( HOSTPORT_BASE + ((HOSTPORT - HOSTPORT_BASE + 1) % HOSTPORT_RANGE) ))
    done
    printf '%s\n' "$HOSTPORT"
}

# ─── Issue #425 Phase 2: --web docker-exec loopback bridge ───────────────────
# Stand up a detached, idempotent, 127.0.0.1-only forking bridge to webui's
# in-container loopback and print the clickable URL, then return immediately.
# Because the relay reaches webui from INSIDE the container, webui sees a loopback
# client and its existing auth/origin checks pass with NO Go change (ADR-006).
# Nothing is ever published; the container is never recreated (ADR-017 / CR-1).
#
# SINGLE SOURCE OF TRUTH: derive_hostport()+_web_bridge() live ONLY here.
# quickdocker-pro.sh is a thin wrapper that pulls the registry base image and then
# `exec`s this script, so the bridge is inherited — never copied. Do not duplicate
# it back into the wrapper.
_web_bridge() {
    local CONTAINER_NAME="$1"
    # The SPECIFIC factory this container serves (${WORKSPACE_DIR}/<repo>) — used to target the
    # right webui rendezvous and to pin AF_ROOT on relaunch. Never glob-and-guess (a sibling
    # factory under /home/dev/af would otherwise be served by mistake).
    local _factory_root="$2"
    # Set when the operator named the container with --name: never serve a different one in its place.
    local _chosen_name="${3:-}"

    # (1) Resolve the target: the requested name if running, else (only for a name the operator did
    # not choose) a single af_* container.
    if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qxF -- "$CONTAINER_NAME"; then
        local _running
        _running="$(docker ps --format '{{.Names}}' 2>/dev/null | grep '^af_' || true)"
        if [[ -z "$_chosen_name" && -n "$_running" && "$(printf '%s\n' "$_running" | grep -c . || true)" == "1" ]]; then
            CONTAINER_NAME="$_running"
        else
            echo "ERROR: container '$CONTAINER_NAME' is not running — start it (docker start '$CONTAINER_NAME') or create it first, then retry." >&2
            exit 1
        fi
    fi

    # (2) Require webui installed inside — do NOT build on the fly.
    if ! docker exec "$CONTAINER_NAME" test -x /home/dev/.local/bin/webui 2>/dev/null; then
        echo "ERROR: webui not installed in this container — pull latest and run quickstart.sh inside it once, then retry." >&2
        exit 1
    fi

    # Host listener tool: socat -> python3 (forking, 127.0.0.1 only); never silent. nc is
    # deliberately NOT in the ladder (Issue #428): BSD/Apple nc (macOS) and OpenBSD nc
    # (default Linux) both reject `-e`, so an `nc … -e` listener binds nothing and the
    # browser gets connection-refused. python3 is a de-facto hard dependency here (the
    # in-container relay below runs `docker exec … python3 -c`), so socat→python3 covers
    # the realistic host set without the BSD/OpenBSD-nc failure surface.
    local _tool=""
    if   command -v socat   >/dev/null 2>&1; then _tool="socat"
    elif command -v python3 >/dev/null 2>&1; then _tool="python3"
    else
        echo "ERROR: need socat or python3 on this machine — install one and retry." >&2
        exit 1
    fi

    # (5) Deterministic laptop listen port (Phase 1B helper).
    local HOSTPORT
    HOSTPORT="$(derive_hostport "$CONTAINER_NAME")"
    local _url="http://127.0.0.1:${HOSTPORT}/"
    local _marker="${TMPDIR:-/tmp}/af-web-bridge-${CONTAINER_NAME}.pid"

    # (3) Idempotent + self-healing: reuse ONLY if a prior bridge's marker names a live
    # supervisor AND the port it actually bound still answers. The marker records "PID PORT"
    # (see the supervisor below), so the reuse path probes the REAL persisted port and reprints
    # the SAME URL — NOT the freshly-derived HOSTPORT. This matters because derive_hostport's
    # free-port scan advances past any in-use port, including the live bridge's own: a re-run
    # would derive HOSTPORT+1, so probing the derived port would always miss the running listener
    # and spawn a duplicate on a shifted URL. A marker whose listener never bound (e.g. a pre-fix
    # failed run, Issue #428) fails the port probe and self-heals: the stale marker is removed and
    # we fall through to re-setup, so the user never has to hunt a file in $TMPDIR.
    _port_in_use() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null && { exec 3>&-; return 0; } || return 1; }
    if [[ -f "$_marker" ]]; then
        local _mpid="" _mport=""
        read -r _mpid _mport < "$_marker" 2>/dev/null || true
        if [[ -n "$_mpid" ]] && kill -0 "$_mpid" 2>/dev/null && [[ -n "$_mport" ]] && _port_in_use "$_mport"; then
            local _rurl="http://127.0.0.1:${_mport}/"
            echo "🔗 Open your factory:  ${_rurl}"
            command -v open >/dev/null 2>&1 && open "$_rurl" 2>/dev/null \
                || { command -v xdg-open >/dev/null 2>&1 && xdg-open "$_rurl" 2>/dev/null; } \
                || { command -v wslview >/dev/null 2>&1 && wslview "$_rurl" 2>/dev/null; } \
                || true
            return 0
        fi
        rm -f "$_marker" 2>/dev/null || true   # stale marker (listener never bound / died) -> re-setup
    fi

    # (4) Learn webui's LIVE loopback address for THIS factory. The bridge targets ONE specific
    # factory — _factory_root = ${WORKSPACE_DIR}/<repo>, passed in — never "whatever webui is
    # running": multiple factories can coexist under /home/dev/af, and relaying to the wrong one is
    # a silent correctness bug (it would show a different repo's console). The published "address"
    # is NOT trusted blindly: a webui that died (e.g. `docker stop`/`docker start` with no Phase-4
    # relaunch) leaves a STALE rendezvous pointing at a dead port -> ERR_EMPTY_RESPONSE (Issue #428).
    # So discovery reads ONLY this factory's .runtime/webui_server.json and HEALTH-CHECKS it (urllib
    # GET /healthz); if it is not live, it relaunches webui detached WITH AF_ROOT PINNED to this
    # factory root (an unpinned launch roots webui at $HOME and never serves — the Phase-4 trap).
    # webui's idempotent rendezvous.Ensure heals the canonical file to the new live address.
    if [[ -z "$_factory_root" ]]; then
        echo "ERROR: --web could not determine the factory root for container '$CONTAINER_NAME'." >&2
        exit 1
    fi
    local _internal="" _relaunched="" _i _out
    for _i in $(seq 1 30); do
        _out="$(docker exec "$CONTAINER_NAME" python3 -c '
import json, os, sys, urllib.request
root = sys.argv[1]
def live(a):
    try:
        with urllib.request.urlopen("http://" + a + "/healthz", timeout=2) as r:
            return r.status == 200
    except Exception:
        return False
a = ""
try:
    a = json.load(open(os.path.join(root, ".runtime", "webui_server.json"))).get("address", "")
except Exception:
    a = ""
print("LIVE " + a if (a and live(a)) else "STALE")
' "$_factory_root" 2>/dev/null || true)"
        if [[ "$_out" == LIVE\ * ]]; then _internal="${_out#LIVE }"; break; fi
        if [[ -z "$_relaunched" ]]; then
            _relaunched=1
            docker exec -d -u dev "$CONTAINER_NAME" sh -lc "AF_ROOT='$_factory_root' nohup \"\$HOME/.local/bin/webui\" >/tmp/webui.log 2>&1 &" 2>/dev/null || true
        fi
        sleep 0.3
    done
    if [[ -z "$_internal" ]]; then
        echo "ERROR: webui did not come up with a LIVE loopback address for '${_factory_root}' within ~9s (see /tmp/webui.log inside the container)." >&2
        exit 1
    fi

    # Per-connection relay (host helper): pipe a connection's bytes through docker exec into an
    # INLINE in-container python3 relay that reaches webui's loopback. The relay is inlined via
    # `python3 -c` (never copied into the container). The container name and the address (read from
    # inside the container) go in as %q-quoted data and the relay as a quoted heredoc, so neither can
    # be parsed as code by the shell that runs this handler on the host.
    local _handler="${TMPDIR:-/tmp}/af-web-bridge-${CONTAINER_NAME}.handler"
    {
        printf '#!/bin/bash\n'
        printf 'container=%q\naddr=%q\n' "$CONTAINER_NAME" "$_internal"
        cat <<'EOF'
exec docker exec -i "$container" python3 -c 'import os,socket,sys,threading
h,p=sys.argv[1].rsplit(":",1)
s=socket.create_connection((h,int(p)))
def up():
    while True:
        d=os.read(0,65536)
        if not d: break
        s.sendall(d)
    try: s.shutdown(socket.SHUT_WR)
    except Exception: pass
threading.Thread(target=up,daemon=True).start()
while True:
    d=s.recv(65536)
    if not d: break
    os.write(1,d)' "$addr"
EOF
    } > "$_handler"
    chmod +x "$_handler"

    # (5,6) Detached supervisor: a forking 127.0.0.1-only listener on HOSTPORT + a watcher that
    # self-exits (removing the pidfile) when the container stops. nohup/setsid keep it alive past
    # this shell; the function returns immediately ("reveal the URL", not a session).
    local _logf="${TMPDIR:-/tmp}/af-web-bridge-${CONTAINER_NAME}.log"
    local _supervisor='set +e
cname="$1"; hostport="$2"; handler="$3"; tool="$4"; marker="$5"
case "$tool" in
    socat)
        socat "TCP-LISTEN:${hostport},bind=127.0.0.1,reuseaddr,fork" "EXEC:${handler}" &
        ;;
    python3)
        python3 - "$hostport" "$handler" <<"PYL" &
import socket, subprocess, sys, threading
port = int(sys.argv[1]); handler = sys.argv[2]
srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
srv.bind(("127.0.0.1", port)); srv.listen(64)
def handle(conn):
    p = None
    try:
        p = subprocess.Popen([handler], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        def c2p():
            try:
                while True:
                    d = conn.recv(65536)
                    if not d: break
                    p.stdin.write(d); p.stdin.flush()
            except Exception: pass
            try: p.stdin.close()
            except Exception: pass
        threading.Thread(target=c2p, daemon=True).start()
        while True:
            # read1: return as soon as ANY bytes are available (one underlying read).
            # Plain read(65536) on a BufferedReader BLOCKS until the full 65536 bytes
            # arrive or EOF — which never happens on a keep-alive HTTP response smaller
            # than the buffer, deadlocking the response direction (the page spins forever).
            d = p.stdout.read1(65536)
            if not d: break
            conn.sendall(d)
    except Exception: pass
    finally:
        try: conn.close()
        except Exception: pass
        try:
            if p: p.terminate()
        except Exception: pass
while True:
    try: c, _ = srv.accept()
    except Exception: break
    threading.Thread(target=handle, args=(c,), daemon=True).start()
PYL
        ;;
esac
lpid="$!"
# Marker written AFTER the listener launches (Issue #428): records the supervisor PID AND the
# port it bound ("PID PORT"). The PID lets the next run liveness-check; the persisted PORT lets
# it reprint the SAME URL and reuse this listener instead of deriving a shifted port (HOSTPORT+1)
# and spawning a duplicate. Paired with the port-probe in the idempotency check, a failed launch
# never leaves a reuse-passing marker.
printf "%s %s\n" "$$" "$hostport" > "$marker"
# Self-exit watcher: live exactly as long as the container.
while docker inspect -f "{{.State.Running}}" "$cname" 2>/dev/null | grep -q true; do
    sleep 2
done
kill "$lpid" 2>/dev/null
rm -f "$marker" "$handler"'
    if command -v setsid >/dev/null 2>&1; then
        setsid bash -c "$_supervisor" _ "$CONTAINER_NAME" "$HOSTPORT" "$_handler" "$_tool" "$_marker" >"$_logf" 2>&1 </dev/null &
    else
        nohup bash -c "$_supervisor" _ "$CONTAINER_NAME" "$HOSTPORT" "$_handler" "$_tool" "$_marker" >"$_logf" 2>&1 </dev/null &
    fi

    # (7) Reveal the URL and return immediately.
    echo "🔗 Open your factory:  ${_url}"
    command -v open >/dev/null 2>&1 && open "$_url" 2>/dev/null \
        || { command -v xdg-open >/dev/null 2>&1 && xdg-open "$_url" 2>/dev/null; } \
        || { command -v wslview >/dev/null 2>&1 && wslview "$_url" 2>/dev/null; } \
        || true
}

# Parse arguments
if [[ $# -lt 1 ]] || [[ "$1" == "-h" ]] || [[ "$1" == "--help" ]]; then
    echo "Usage: $0 <github-repo-path> [--name <name>] [--platform ios] [--build-host user@host] [--web | --shell | --codex-auth]"
    echo ""
    echo "  <github-repo-path>   Target project repo (e.g., user/myrepo)"
    echo ""
    echo "Options:"
    echo "  --name <name>          Name the container af_<name> instead of af_<owner>_<repo>; a name"
    echo "                         that already starts with af_ is used as is. Use a new name to create"
    echo "                         another container for the same repo, and pass the same --name with"
    echo "                         --web, --shell or --codex-auth to reach it. Letters, digits, '_',"
    echo "                         '.' and '-' only."
    echo "  --platform ios         Enable iOS build-host support (dedicated SSH key setup,"
    echo "                         build-host.json config, connectivity verification)"
    echo "  --build-host user@host SSH build host in user@host format"
    echo "                         (or set AF_BUILD_HOST_USER and AF_BUILD_HOST_HOST)"
    echo "  --web                  Open the web console for an ALREADY-RUNNING container."
    echo "                         Prints/opens a 127.0.0.1 URL via a local loopback bridge."
    echo "                         Acts on the existing container only — never creates or"
    echo "                         modifies it, never publishes a port."
    echo "  --shell                Open a shell in an ALREADY-RUNNING container."
    echo "                         Acts on the existing container only — never creates or"
    echo "                         modifies it."
    echo "  --codex-auth           Relay ~/.codex/auth.json into an ALREADY-RUNNING container."
    echo "                         Acts on the existing container only — never creates or"
    echo "                         modifies it."
    echo ""
    echo "Example:"
    echo "  $0 stempeck/myproject"
    echo "  $0 stempeck/myproject --platform ios --build-host admin@macmini.local"
    echo "  $0 stempeck/myproject --name review"
    echo "  $0 stempeck/myproject --name review --shell"
    echo ""
    echo "Environment variables (optional — prompts if not set):"
    echo "  GH_TOKEN or GITHUB_TOKEN      GitHub Personal Access Token"
    echo "  AF_BUILD_HOST_USER             iOS build host SSH username"
    echo "  AF_BUILD_HOST_HOST             iOS build host hostname/IP"
    if [[ $# -lt 1 ]]; then
        exit 1
    fi
    exit 0
fi

if [[ "$1" == -* ]]; then
    echo "Error: the first argument must be the GitHub repo path (e.g. user/myrepo); see $0 --help" >&2
    exit 1
fi

# Normalize input: accept full URLs, SSH URLs, or shorthand (owner/repo)
REPO_PATH="$1"
REPO_PATH="${REPO_PATH#https://}"
REPO_PATH="${REPO_PATH#http://}"
REPO_PATH="${REPO_PATH#git@github.com:}"
REPO_PATH="${REPO_PATH#git@github.com/}"
REPO_PATH="${REPO_PATH#github.com/}"
REPO_PATH="${REPO_PATH%.git}"

# --shell, --web and --codex-auth act on an ALREADY-RUNNING container and leave the script before the
# create/recreate steps below (ADR-017, ADR-019).
_run_action() {
    case "$1" in
        --shell)
            exec docker exec -it -u dev "$CONTAINER_NAME" bash
            ;;
        --web)
            # Target THIS repo's factory root inside the container (WORKSPACE_DIR/<repo basename>),
            # so the bridge serves this repo's console — not a sibling factory under /home/dev/af.
            _web_bridge "$CONTAINER_NAME" "${WORKSPACE_DIR}/${REPO_PATH##*/}" "$NAME_ARG"
            exit 0
            ;;
        --codex-auth)
            # Relay the operator's Codex CLI ChatGPT-subscription login into an ALREADY-RUNNING
            # container, mirroring the SSH-key idiom below (mkdir -p, docker cp, chown, chmod 600).
            # mkdir -p is required, not optional: this feature's primary use case is a container
            # where /home/dev/.codex has never been created (npm-installing the codex CLI does not
            # create it; only an interactive `codex login` does, which is exactly the step this
            # relay exists to avoid running a second time inside the container).
            docker exec -u dev "$CONTAINER_NAME" mkdir -p /home/dev/.codex
            docker cp ~/.codex/auth.json "$CONTAINER_NAME:/home/dev/.codex/auth.json"
            docker exec "$CONTAINER_NAME" chown dev:dev /home/dev/.codex/auth.json
            docker exec "$CONTAINER_NAME" chmod 600 /home/dev/.codex/auth.json
            exit 0
            ;;
    esac
}

_require_value() {
    if [[ "$2" -lt 2 || -z "$3" || "$3" == -* ]]; then
        echo "Error: $1 requires a value" >&2
        exit 1
    fi
}

# Every argument is parsed, and the name resolved, before any action runs: an action that ran first
# would act on the repo-derived container whatever --name said.
PLATFORM=""
BUILD_HOST_ARG=""
NAME_ARG=""
ACTION=""
shift
while [[ $# -gt 0 ]]; do
    case "$1" in
        --name)       _require_value "$1" "$#" "${2:-}"; NAME_ARG="$2"; shift 2 ;;
        --platform)   _require_value "$1" "$#" "${2:-}"; PLATFORM="$2"; shift 2 ;;
        --build-host) _require_value "$1" "$#" "${2:-}"; BUILD_HOST_ARG="$2"; shift 2 ;;
        --web|--shell|--codex-auth)
            if [[ -n "$ACTION" && "$ACTION" != "$1" ]]; then
                echo "Error: $ACTION and $1 cannot be combined" >&2
                exit 1
            fi
            ACTION="$1"; shift ;;
        *) echo "Unknown option: $1" >&2; exit 1 ;;
    esac
done

# The name is spliced into a script the web bridge generates and runs, socat's address syntax, file
# names, the iOS -v argument and the build host's shell (via --mount-path). So a chosen name is held to
# Docker's own characters and refused otherwise: repairing it would merge different names into one.
_resolve_container_name() {
    if [[ -z "$NAME_ARG" ]]; then
        CONTAINER_NAME="af_$(echo "$REPO_PATH" | sed 's/[^a-zA-Z0-9_.-]/_/g')"
        return
    fi
    local LC_ALL=C
    local suffix="${NAME_ARG#af_}"
    if [[ -z "$suffix" || ${#suffix} -gt 200 || ! "$suffix" =~ ^[a-zA-Z0-9_.-]+$ ]]; then
        echo "Error: --name takes 1-200 letters, digits, '_', '.' or '-' (an af_ prefix is optional)" >&2
        exit 1
    fi
    CONTAINER_NAME="af_${suffix}"
}

_resolve_container_name
if [[ -n "$ACTION" ]]; then
    _run_action "$ACTION"
fi

REPO_NAME="${REPO_PATH##*/}"
WEB_REOPEN="./quickdocker.sh ${REPO_PATH} --web"
if [[ -n "$NAME_ARG" ]]; then
    WEB_REOPEN="./quickdocker.sh ${REPO_PATH} --name ${CONTAINER_NAME} --web"
fi

echo ""
echo "=========================================="
echo "  Agentfactory Container Creator"
echo "=========================================="
echo ""
echo "  Target repo: $REPO_PATH"
echo "  Container:   $CONTAINER_NAME"
echo "  Workspace:   $WORKSPACE_DIR/$REPO_NAME"
echo ""

# ─── Step 1: Check / build base image ─────────────────────────────────────

step 1 "Checking base image..."

if docker image inspect "$BASE_IMAGE" &>/dev/null; then
    echo "  Using existing base image: $BASE_IMAGE"
else
    if [[ ! -f "$SCRIPT_DIR/Dockerfile" ]]; then
        echo "" >&2
        echo "Error: Base image '$BASE_IMAGE' not found and no Dockerfile in $SCRIPT_DIR." >&2
        echo "  Either build the image manually or add a Dockerfile to this repo." >&2
        exit 1
    fi
    if [[ ! -f "$SCRIPT_DIR/py/requirements.txt" ]]; then
        echo "" >&2
        echo "Error: Dockerfile requires py/requirements.txt but it is missing from $SCRIPT_DIR." >&2
        exit 1
    fi
    echo "  Base image not found locally. Building from $SCRIPT_DIR/Dockerfile..."
    docker build -t "$BASE_IMAGE" "$SCRIPT_DIR"
    echo "  Built base image: $BASE_IMAGE"
fi
step_done

# ─── Step 2: Collect credentials ────────────────────────────────────────────

step 2 "Collecting credentials..."

# GitHub PAT
GH_TOKEN="${GH_TOKEN:-${GITHUB_TOKEN:-}}"
if [ -z "$GH_TOKEN" ]; then
    echo ""
    echo "  GitHub authentication required."
    echo "  Enter a GitHub Personal Access Token (PAT)"
    echo "  with repo and read:org scopes."
    echo ""
    read -rsp "  GitHub PAT: " GH_TOKEN
    echo ""
fi

if [ -z "$GH_TOKEN" ]; then
    echo "Error: GitHub PAT is required" >&2
    exit 1
fi

if [[ "$PLATFORM" == "ios" ]]; then
    BUILD_USER="${AF_BUILD_HOST_USER:-}"
    BUILD_HOST="${AF_BUILD_HOST_HOST:-}"
    if [[ -n "$BUILD_HOST_ARG" ]]; then
        if [[ "$BUILD_HOST_ARG" != *@* ]]; then
            echo "ERROR: --build-host must be in user@host format" >&2
            exit 1
        fi
        BUILD_USER="${BUILD_HOST_ARG%%@*}"
        BUILD_HOST="${BUILD_HOST_ARG#*@}"
    fi
    if [[ -z "$BUILD_HOST" ]]; then
        read -rp "  SSH build host (user@host): " BUILD_HOST_INPUT
        if [[ "$BUILD_HOST_INPUT" != *@* ]]; then
            echo "ERROR: Build host must be in user@host format" >&2
            exit 1
        fi
        BUILD_USER="${BUILD_HOST_INPUT%%@*}"
        BUILD_HOST="${BUILD_HOST_INPUT#*@}"
    fi
fi

if [[ "$PLATFORM" == "ios" ]]; then
    AF_KEY="${HOME}/.ssh/af_container_ed25519"
    if [[ ! -f "$AF_KEY" ]]; then
        echo "  Generating container SSH keypair..."
        ssh-keygen -t ed25519 -f "$AF_KEY" -N "" -C "agentfactory-container"
    fi
    # Key authorization: the build host IS the local Mac (the container reaches it
    # via host.docker.internal, which only resolves inside containers). Authorize by
    # appending the pubkey to the LOCAL authorized_keys — no SSH. Only on macOS, where
    # sshd ("Remote Login") serves the container's connection.
    if [[ "$OSTYPE" == "darwin"* ]]; then
        mkdir -p "${HOME}/.ssh"
        chmod 700 "${HOME}/.ssh"
        touch "${HOME}/.ssh/authorized_keys"
        chmod 600 "${HOME}/.ssh/authorized_keys"
        if ! grep -qF "agentfactory-container" "${HOME}/.ssh/authorized_keys"; then
            echo "  Authorizing container key in ~/.ssh/authorized_keys..."
            cat "${AF_KEY}.pub" >> "${HOME}/.ssh/authorized_keys"
        fi
    fi
fi

step_done

# ─── Step 3: Create container ───────────────────────────────────────────────

step 3 "Creating container: $CONTAINER_NAME..."

# Check for existing container
if docker ps -a --format '{{.Names}}' | grep -qxF -- "$CONTAINER_NAME"; then
    echo "  Container '$CONTAINER_NAME' already exists."
    read -rp "  Remove and recreate? (y/N): " CONFIRM
    if [[ "$CONFIRM" == "y" || "$CONFIRM" == "Y" ]]; then
        docker rm -f "$CONTAINER_NAME"
        echo "  Removed existing container."
    else
        echo "  Aborted; '$CONTAINER_NAME' was left as it is. To create another container for this repo, re-run with --name <name>."
        unset GH_TOKEN
        exit 1
    fi
fi

# Check quickstart.sh exists
if [[ ! -f "$QUICKSTART_SRC" ]]; then
    echo "Error: quickstart.sh not found at $QUICKSTART_SRC" >&2
    unset GH_TOKEN
    exit 1
fi

IOS_DOCKER_ARGS=""
if [[ "$PLATFORM" == "ios" ]]; then
    HOST_MOUNT="${HOME}/.af-containers/${CONTAINER_NAME}"
    mkdir -p "$HOST_MOUNT"
    IOS_DOCKER_ARGS="-v ${HOST_MOUNT}:${WORKSPACE_DIR}/${REPO_NAME}"
fi

# Optional host persistence for the memory vault (#515 R1). The vault is container-local and
# git-invisible, so removing the container takes every recorded learning with it. ADR-019 forbids
# closing that hole by requiring container recreation, so this is opt-in and CREATION-TIME ONLY:
# an already-running container is never modified, and `af memory export` stays the documented
# default path for one. Initialized unconditionally because `set -u` is in force above.
#
# The mount target is MEMORY_MOUNT_PATH, deliberately outside the workspace, and the vault is
# linked to it after quickstart (Step 8b). Mounting straight onto
# ${WORKSPACE_DIR}/${REPO_NAME}/.agentfactory/memory cannot work: docker pre-creates a missing
# container-side mount path at `docker run` time, which would leave Step 5's `gh repo clone`
# facing a non-empty, root-owned destination and abort the whole run under `set -e`. That is why
# IOS_DOCKER_ARGS below can mount directly — its target IS the (empty) clone destination — while
# this one, a descendant of it, cannot.
MEMORY_MOUNT_PATH="/home/dev/.af-vault"
MEMORY_DOCKER_ARGS=""
if [[ -n "${AF_MEMORY_HOST_DIR:-}" ]]; then
    mkdir -p "$AF_MEMORY_HOST_DIR"
    MEMORY_DOCKER_ARGS="-v ${AF_MEMORY_HOST_DIR}:${MEMORY_MOUNT_PATH}"
    echo "  Memory vault: $AF_MEMORY_HOST_DIR -> ${WORKSPACE_DIR}/${REPO_NAME}/.agentfactory/memory"
fi

# Optional host persistence for a Codex CLI ChatGPT-subscription login (#686 Phase 4), a sibling
# of the memory-vault mount above but read-only: unlike the vault, this directory is the
# operator's own ~/.codex, never written to by anything running inside the container. Opt-in and
# CREATION-TIME ONLY, same rationale as AF_MEMORY_HOST_DIR — an already-running container uses
# --codex-auth's docker-cp relay above instead. Mounted at /home/dev/.codex, the same path
# `af gateway auth import`'s zero-config default (no --from, no CODEX_HOME) already reads, so the
# two delivery mechanisms converge on one container-side location.
CODEX_DOCKER_ARGS=""
if [[ -n "${AF_CODEX_HOST_DIR:-}" ]]; then
    mkdir -p "$AF_CODEX_HOST_DIR"
    CODEX_DOCKER_ARGS="-v ${AF_CODEX_HOST_DIR}:/home/dev/.codex:ro"
    echo "  Codex auth: $AF_CODEX_HOST_DIR -> /home/dev/.codex (read-only)"
fi

docker run -dit \
    --memory="$CONTAINER_MEMORY" \
    --memory-swap="24g" \
    --tmpfs /tmp:size=2g \
    --shm-size=256m \
    $IOS_DOCKER_ARGS \
    $MEMORY_DOCKER_ARGS \
    $CODEX_DOCKER_ARGS \
    --name "$CONTAINER_NAME" \
    "$BASE_IMAGE" bash --login

if [[ "$PLATFORM" == "ios" ]]; then
    docker exec -u dev "$CONTAINER_NAME" mkdir -p /home/dev/.ssh
    docker cp "${HOME}/.ssh/af_container_ed25519" "${CONTAINER_NAME}:/home/dev/.ssh/id_ed25519"
    docker cp "${HOME}/.ssh/af_container_ed25519.pub" "${CONTAINER_NAME}:/home/dev/.ssh/id_ed25519.pub"
    docker exec "$CONTAINER_NAME" chown dev:dev /home/dev/.ssh/id_ed25519 /home/dev/.ssh/id_ed25519.pub
    docker exec "$CONTAINER_NAME" chmod 600 /home/dev/.ssh/id_ed25519
fi

step_done

# ─── Step 4: Inject GitHub PAT ──────────────────────────────────────────────

step 4 "Authenticating GitHub inside container..."

# Before the login: on a gh >= 2.108.0 image the login's first config write saves expiring_credentials:
# enabled, which quickstart then keeps as a saved choice. See quickstart.sh _pin_gh_expiring_credentials.
if docker exec -u dev "$CONTAINER_NAME" gh config set expiring_credentials disabled; then
    echo "  gh: new logins will not prefer expiring credentials (expiring_credentials: disabled); run 'gh config set expiring_credentials enabled' to opt in"
else
    echo "  WARNING: could not set gh's expiring_credentials, so a login by gh 2.108.0 or later prefers expiring credentials; run 'gh config set expiring_credentials disabled' in the container"
fi
echo "$GH_TOKEN" | docker exec -i -u dev "$CONTAINER_NAME" gh auth login --with-token
unset GH_TOKEN

# Verify auth
if ! docker exec -u dev "$CONTAINER_NAME" gh auth status &>/dev/null; then
    echo "Error: GitHub authentication failed inside container" >&2
    exit 1
fi

# Configure git credential helper
docker exec -u dev "$CONTAINER_NAME" gh auth setup-git

step_done

# ─── Step 5: Clone repositories ─────────────────────────────────────────────

step 5 "Cloning repositories..."

# Clone agentfactory source (for building af)
echo "  Cloning agentfactory..."
docker exec -u dev "$CONTAINER_NAME" mkdir -p "$PROJECTS_DIR"
docker exec -u dev -w "$PROJECTS_DIR" "$CONTAINER_NAME" gh repo clone "$AF_REPO"

# Clone target project repo
echo "  Cloning $REPO_PATH..."
docker exec -u dev -w "$WORKSPACE_DIR" "$CONTAINER_NAME" gh repo clone "$REPO_PATH"

step_done

# ─── Step 6: Copy quickstart.sh and dependencies into container ──────────────

step 6 "Copying quickstart.sh and dependencies into container..."

# Copy quickstart.sh into the agentfactory source tree (overwrite with host version)
docker cp "$QUICKSTART_SRC" "${CONTAINER_NAME}:${PROJECTS_DIR}/${AF_DIR}/quickstart.sh"
docker exec "$CONTAINER_NAME" chown dev:dev "${PROJECTS_DIR}/${AF_DIR}/quickstart.sh"
docker exec "$CONTAINER_NAME" chmod +x "${PROJECTS_DIR}/${AF_DIR}/quickstart.sh"

# quickstart.sh installs Python from these hash locks by path, so they travel with the host copy
# (a clone of an older revision would pair the new script with stale locks).
for lock in py/requirements.txt py/litellm-requirements.txt; do
    docker cp "$SCRIPT_DIR/$lock" "${CONTAINER_NAME}:${PROJECTS_DIR}/${AF_DIR}/$lock"
    docker exec "$CONTAINER_NAME" chown dev:dev "${PROJECTS_DIR}/${AF_DIR}/$lock"
done

step_done

# ─── Step 7: Configure shell defaults ─────────────────────────────────────
# Kept before quickstart.sh (the ordering was load-bearing when quickstart.sh
# ended with `exec bash`; that exec is gone — order preserved as-is).

step 7 "Configuring shell defaults..."

# Set default working directory for direct bash sessions (not tmux)
docker exec -u dev "$CONTAINER_NAME" bash -c "cat >> ~/.bashrc << 'BASHRC_EOF'

# Auto-cd to project directory for direct bash sessions only
# Skip when inside tmux to allow agent sessions to keep their working directory
if [[ -z \"\$TMUX\" ]]; then
    cd ${WORKSPACE_DIR}/${REPO_NAME} 2>/dev/null || true
fi
BASHRC_EOF"

# Install the webui relaunch guard on a LOGIN-shell init path (~/.bash_profile).
# The container CMD is \`bash --login\`, which reads ~/.bash_profile / ~/.profile but NOT
# ~/.bashrc, so a relaunch placed only in ~/.bashrc would silently never fire on
# \`docker stop && docker start\` (Issue #425 CR H1). webui owns its own rendezvous +
# start-lock, so firing this guard on every login is idempotent (no double-bind). AF_ROOT
# is pinned to the known factory root (host-expanded below) because a login shell starts
# with CWD=\$HOME, not the repo dir, so \$PWD cannot be trusted at restart (Gap 8).
docker exec -u dev "$CONTAINER_NAME" bash -c "cat >> ~/.bash_profile << 'PROFILE_EOF'

# Source .bashrc for PATH and the auto-cd default in login shells.
if [ -f \"\$HOME/.bashrc\" ]; then . \"\$HOME/.bashrc\"; fi

# >>> phase4 webui login-init relaunch guard (~/.bash_profile) >>>
# Relaunch the optional web console on every login (incl. PID-1 bash --login after
# docker start). Pinned AF_ROOT keeps the served root and rendezvous file under the
# factory root even though a login shell starts with CWD=\$HOME, not the repo dir.
if [ -x \"\$HOME/.local/bin/webui\" ]; then
    AF_ROOT=\"\${AF_ROOT:-${WORKSPACE_DIR}/${REPO_NAME}}\" nohup \"\$HOME/.local/bin/webui\" >/tmp/webui.log 2>&1 &
fi
# <<< phase4 webui login-init relaunch guard (~/.bash_profile) <<<
PROFILE_EOF"

step_done

# ─── Step 8: Run quickstart.sh ──────────────────────────────────────────────

step 8 "Running quickstart.sh (this may take a few minutes)..."

docker exec -it -u dev -w "${PROJECTS_DIR}/${AF_DIR}" "$CONTAINER_NAME" \
    ./quickstart.sh

step_done

# ─── Step 8b: Link the memory vault to the host mount (optional) ────────────
# Runs after quickstart because `af install --init` is what creates .agentfactory/. Any notes
# quickstart happened to seed are moved onto the mount rather than shadowed by it, so nothing an
# operator can see is lost. Best-effort: the container is fully usable without the link, and the
# vault simply stays container-local — which is the default every other container already has.
if [[ -n "${AF_MEMORY_HOST_DIR:-}" ]]; then
    echo ""
    echo "  Linking the memory vault to $AF_MEMORY_HOST_DIR..."
    docker exec "$CONTAINER_NAME" chown -R dev:dev "$MEMORY_MOUNT_PATH" >/dev/null 2>&1 || true
    docker exec -u dev "$CONTAINER_NAME" bash -c "
        set -e
        vault='${WORKSPACE_DIR}/${REPO_NAME}/.agentfactory/memory'
        mkdir -p \"\$(dirname \"\$vault\")\" '${MEMORY_MOUNT_PATH}'
        if [ -d \"\$vault\" ] && [ ! -L \"\$vault\" ]; then
            # Two plain commands, so set -e stops at the first. Neither a swallowed copy nor an
            # AND-OR list would do: the first deletes a vault it failed to move, and the second
            # leaves errexit disabled for the copy (it is not the final command of the list), so
            # the run continues and links over a directory that is still there.
            cp -a \"\$vault/.\" '${MEMORY_MOUNT_PATH}/'
            rm -rf \"\$vault\"
        fi
        ln -sfn '${MEMORY_MOUNT_PATH}' \"\$vault\"
    " || echo "  WARNING: could not link the vault; it stays container-local (use 'af memory export')"
fi

if [[ "$PLATFORM" == "ios" ]]; then
    echo ""
    echo "  Configuring iOS build host..."
    docker exec -u dev -w "$WORKSPACE_DIR/$REPO_NAME" "$CONTAINER_NAME" af config build-host --mode ssh --host "$BUILD_HOST" --user "$BUILD_USER" --mount-path "${HOME}/.af-containers/${CONTAINER_NAME}" --skip-ssh-check || {
        echo "ERROR: af config build-host failed inside container" >&2
        exit 1
    }
    echo "  Verifying SSH connectivity..."
    docker exec -u dev "$CONTAINER_NAME" \
        ssh -o ConnectTimeout=5 -o BatchMode=yes -o StrictHostKeyChecking=accept-new \
            "$BUILD_USER@$BUILD_HOST" echo ok || {
        echo "ERROR: SSH connectivity verification failed from inside container." >&2
        echo "Check: network access, host key acceptance, key authorization on build host." >&2
        exit 1
    }
    echo "  -> iOS build host configured and verified"
fi

# ─── Success ──────────────────────────────────────────────────────────────

echo ""
echo "Container ready!"
echo ""
echo "=========================================="
echo "  Setup complete!"
echo "=========================================="
echo ""
echo "  Container: $CONTAINER_NAME"
echo "  Workspace: $WORKSPACE_DIR/$REPO_NAME"
if [[ "$PLATFORM" == "ios" ]]; then
    echo "  iOS build host: $BUILD_USER@$BUILD_HOST"
    echo "  SSH key-based auth: configured"
    echo "  Shared volume: ${HOME}/.af-containers/${CONTAINER_NAME}"
fi
echo ""
echo "  Connect:"
echo "    docker exec -it -u dev $CONTAINER_NAME bash"
echo "  Web console:"
echo "    printed above (re-open later with ${WEB_REOPEN})"
echo ""
echo "  Start agents:"
echo "    af up"
echo ""
echo "  If container stops, restart with:"
echo "    docker start $CONTAINER_NAME"
echo "=========================================="
echo ""

# Connect to the container
# Open the web console for this freshly-installed container, THEN drop the user into the
# shell (Issue #479). MUST be a subshell: _web_bridge has five `exit 1` paths and the
# script runs `set -euo pipefail`, so a non-subshell `exit` would abort setup before reaching
# the shell — and `_web_bridge … || true` would NOT save it (the shell exits before `||`).
# The subshell inherits `set -e`, so any non-zero command inside also trips the `if !`
# branch — which is fine: still non-fatal, the shell below always lands. Do not "tidy" the
# subshell away.
if ! ( _web_bridge "$CONTAINER_NAME" "${WORKSPACE_DIR}/${REPO_NAME}" "$NAME_ARG" ); then
    echo "  Web console not started — continuing to shell. Re-run '${WEB_REOPEN}' once the cause is fixed." >&2
fi
docker exec -it -u dev "$CONTAINER_NAME" bash
