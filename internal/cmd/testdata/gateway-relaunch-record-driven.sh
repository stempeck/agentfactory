#!/bin/bash
# Written by quickstart.sh's setup_litellm() (PR #688 Phase 3, issue #686). Relaunches the
# LiteLLM gateway when its tmux session is absent. Best-effort and idempotent.
umask 077
FACTORY_ROOT="__FACTORY_ROOT__"
LITELLM_PORT="4000"
# Auth mode comes from the record .agentfactory/litellm-auth-mode at RUN time (K10/BODY-4), never a
# write-time baked value: three homes for one fact drift. Missing/invalid ⇒ warn + exit 0 (never
# launch under an unknown mode). setup_litellm stamps the record before writing this script.
LITELLM_AUTH_MODE="$(cat "$FACTORY_ROOT/.agentfactory/litellm-auth-mode" 2>/dev/null)" || LITELLM_AUTH_MODE=""
# credential_ref marks the credential's version, never its bytes, their hash, or its path, so a
# rotation changes the identity and the next reconcile restarts the gateway. Subscription uses the
# state record's imported_at, which only `af gateway auth import` writes: LiteLLM rewrites the
# handle itself on every token refresh, and that must not restart it. Unreadable ⇒ empty ⇒ unknown.
case "$LITELLM_AUTH_MODE" in
    api-key)
        _gw_config_file="$FACTORY_ROOT/.agentfactory/litellm.yaml"
        _gw_credential_ref="$(date -r "$FACTORY_ROOT/.agentfactory/secrets/openai.key" +%s 2>/dev/null)"
        ;;
    codex-subscription)
        _gw_config_file="$FACTORY_ROOT/.agentfactory/litellm.codex-subscription.yaml"
        _gw_credential_ref="$(jq -r '.imported_at // empty' "$FACTORY_ROOT/.runtime/gateway_auth/codex-subscription.json" 2>/dev/null)"
        ;;
    "")
        echo "warning: no .agentfactory/litellm-auth-mode record; refusing to relaunch the gateway (factory unaffected)" >&2
        exit 0
        ;;
    *)
        echo "error: .agentfactory/litellm-auth-mode names an unknown mode '$LITELLM_AUTH_MODE'; refusing to relaunch" >&2
        exit 0
        ;;
esac
# One identity computation feeds --identity, launch.json, AND (by mode) the launch line, so the
# config file is named and hashed identically at every site (BODY-5); a single source makes the
# name/hash-drift class of bug structurally impossible. sha256sum is a coreutil the image
# guarantees; openssl is not (BODY-6). grep -m1 . skips litellm --version's leading blank line (T3).
_gw_litellm_version="$(litellm --version 2>/dev/null | grep -m1 .)"
_gw_config_sha256="$(sha256sum "$_gw_config_file" 2>/dev/null)"
_gw_config_sha256="${_gw_config_sha256%% *}"
if [ "$1" = "--identity" ]; then
    jq -n \
        --arg mode "$LITELLM_AUTH_MODE" \
        --arg config_sha256 "$_gw_config_sha256" \
        --arg litellm_version "$_gw_litellm_version" \
        --arg credential_ref "$_gw_credential_ref" \
        --argjson port "$LITELLM_PORT" \
        --arg factory_root "$FACTORY_ROOT" \
        '{"v":1,"mode":$mode,"config_sha256":$config_sha256,"litellm_version":$litellm_version,"credential_ref":$credential_ref,"port":$port,"factory_root":$factory_root}'
    exit 0
fi
if ! command -v litellm >/dev/null 2>&1 || [ ! -s "$FACTORY_ROOT/.agentfactory/secrets/litellm.key" ]; then
    exit 0
fi
if tmux has-session -t =litellm 2>/dev/null; then
    exit 0
fi
launched=0
if [ "$LITELLM_AUTH_MODE" = "api-key" ]; then
    if [ ! -s "$FACTORY_ROOT/.agentfactory/secrets/openai.key" ]; then
        echo "warning: OpenAI API key handle missing — refusing to relaunch (factory unaffected)" >&2
        exit 0
    fi
    if tmux new-session -d -s litellm -c "$FACTORY_ROOT" \
        'OPENAI_API_KEY="$(cat .agentfactory/secrets/openai.key)" LITELLM_MASTER_KEY="$(cat .agentfactory/secrets/litellm.key)" LITELLM_LOCAL_MODEL_COST_MAP=True env -u DATABASE_URL -u DIRECT_URL -u DATABASE_HOST -u DATABASE_PORT -u DATABASE_USER -u DATABASE_USERNAME -u DATABASE_PASSWORD -u DATABASE_NAME -u DATABASE_SCHEMA -u IAM_TOKEN_DB_AUTH litellm --port '"$LITELLM_PORT"' --config .agentfactory/litellm.yaml'; then
        launched=1
    fi
elif [ "$LITELLM_AUTH_MODE" = "codex-subscription" ]; then
    if [ ! -s "$FACTORY_ROOT/.agentfactory/secrets/chatgpt/auth.json" ]; then
        echo "warning: ChatGPT-subscription handle missing — refusing to relaunch into the device-code path (factory unaffected)" >&2
        exit 0
    fi
    if tmux new-session -d -s litellm -c "$FACTORY_ROOT" \
        'CHATGPT_TOKEN_DIR="'"$FACTORY_ROOT"'/.agentfactory/secrets/chatgpt" CHATGPT_DEFAULT_INSTRUCTIONS="You are a helpful coding assistant." LITELLM_MASTER_KEY="$(cat .agentfactory/secrets/litellm.key)" LITELLM_LOCAL_MODEL_COST_MAP=True env -u DATABASE_URL -u DIRECT_URL -u DATABASE_HOST -u DATABASE_PORT -u DATABASE_USER -u DATABASE_USERNAME -u DATABASE_PASSWORD -u DATABASE_NAME -u DATABASE_SCHEMA -u IAM_TOKEN_DB_AUTH litellm --port '"$LITELLM_PORT"' --config .agentfactory/litellm.codex-subscription.yaml'; then
        launched=1
    fi
fi
if [ "$launched" = "1" ]; then
    mkdir -p "$FACTORY_ROOT/.runtime/gateway"
    pane_pid="$(tmux list-panes -t =litellm -F '#{pane_pid}' 2>/dev/null | head -1)"
    (
        umask 077
        jq -n \
            --arg mode "$LITELLM_AUTH_MODE" \
            --arg config_sha256 "$_gw_config_sha256" \
            --arg litellm_version "$_gw_litellm_version" \
            --arg credential_ref "$_gw_credential_ref" \
            --argjson port "$LITELLM_PORT" \
            --arg factory_root "$FACTORY_ROOT" \
            --argjson launched_at "$(date +%s)" \
            --arg pane_pid "$pane_pid" \
            '{"v":1,"mode":$mode,"config_sha256":$config_sha256,"litellm_version":$litellm_version,"credential_ref":$credential_ref,"port":$port,"factory_root":$factory_root,"launched_at":$launched_at,"pane_pid":$pane_pid}' \
            > "$FACTORY_ROOT/.runtime/gateway/launch.json"
    )
fi
tmux set-environment -g -u OPENAI_API_KEY
tmux set-environment -g -u CHATGPT_TOKEN_DIR
tmux set-environment -g -u CHATGPT_AUTH_FILE
tmux set-environment -g -u CHATGPT_API_BASE
tmux set-environment -g -u CODEX_HOME
