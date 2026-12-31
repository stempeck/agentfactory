#!/bin/bash
# Written by quickstart.sh's setup_telemetry() (fable-implement Step 2, issue #584).
# Relaunches the OpenObserve telemetry backend when its tmux session is absent.
# Best-effort and idempotent: every exit path is a silent or warned no-op, never a
# failure the caller must handle.
if ! command -v openobserve >/dev/null 2>&1 || [ ! -s "__FACTORY_ROOT__/.agentfactory/secrets/telemetry.auth" ]; then
    exit 0
fi
# The data dir is migrated forward by each release that opens it: never start an older binary on it.
oo_marker="__FACTORY_ROOT__/.agentfactory/telemetry/openobserve.version"
if [ -s "$oo_marker" ]; then
    oo_want="$(head -1 "$oo_marker")"
    oo_have="$(openobserve --version 2>/dev/null | awk 'NR==1{print $2}')"
    if ! printf '%s\n%s\n' "$oo_want" "$oo_have" | sort -V -C; then
        echo "warning: openobserve ${oo_have:-unknown} is older than $oo_want, the build that last opened the telemetry data dir — refusing to relaunch (factory unaffected)" >&2
        exit 0
    fi
fi
if tmux has-session -t telemetry 2>/dev/null; then
    exit 0
fi
if (exec 3<>"/dev/tcp/127.0.0.1/5080") 2>/dev/null; then
    exec 3>&-
    echo "warning: 127.0.0.1:5080 is occupied by a foreign process — refusing to relaunch (factory unaffected)" >&2
    exit 0
fi
# The flag order below is deliberate: do not normalise it to match the other tmux
# launches in this file. Those are written with the detach flag first; this one is
# written with the session name first. The two orders behave identically to tmux, but
# the install-ordering test in internal/cmd/telemetry_views_test.go anchors the real
# backend launch by taking the FIRST textual match of the detach-first spelling within
# setup_telemetry()'s body — and this line is inside that body, above the real launch.
# Spelling it the same way puts an earlier match ahead of the launch, and the test then
# fails claiming the view files are copied too late — a message about view seeding that
# points nowhere near the edit that caused it.
tmux new-session -s telemetry -d -c "__FACTORY_ROOT__" \
    'ZO_ROOT_USER_EMAIL="root@agentfactory.local" ZO_ROOT_USER_PASSWORD="$(cat .agentfactory/secrets/telemetry.root)" ZO_HTTP_ADDR="127.0.0.1" ZO_GRPC_ADDR="127.0.0.1" ZO_HTTP_PORT="5080" ZO_DATA_DIR="__FACTORY_ROOT__/.agentfactory/telemetry/openobserve" openobserve'
