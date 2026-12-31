#!/bin/bash
# Written by quickstart.sh's setup_litellm() (PR #688 Phase 3, issue #686). Relaunches the
# LiteLLM gateway when its tmux session is absent. Best-effort and idempotent.
umask 077
FACTORY_ROOT="__FACTORY_ROOT__"
LITELLM_PORT="4000"
LITELLM_AUTH_MODE="api-key"
if ! command -v litellm >/dev/null 2>&1 || [ ! -s "$FACTORY_ROOT/.agentfactory/secrets/litellm.key" ]; then
    exit 0
fi
if tmux has-session -t litellm 2>/dev/null; then
    exit 0
fi
if [ "$LITELLM_AUTH_MODE" = "api-key" ]; then
    if [ ! -s "$FACTORY_ROOT/.agentfactory/secrets/openai.key" ]; then
        echo "warning: OpenAI API key handle missing — refusing to relaunch (factory unaffected)" >&2
        exit 0
    fi
    tmux new-session -d -s litellm -c "$FACTORY_ROOT" \
        'OPENAI_API_KEY="$(cat .agentfactory/secrets/openai.key)" LITELLM_MASTER_KEY="$(cat .agentfactory/secrets/litellm.key)" litellm --port '"$LITELLM_PORT"' --config .agentfactory/litellm.yaml'
elif [ "$LITELLM_AUTH_MODE" = "codex-subscription" ]; then
    if [ ! -s "$FACTORY_ROOT/.agentfactory/secrets/chatgpt/auth.json" ]; then
        echo "warning: ChatGPT-subscription handle missing — refusing to relaunch into the device-code path (factory unaffected)" >&2
        exit 0
    fi
    tmux new-session -d -s litellm -c "$FACTORY_ROOT" \
        'CHATGPT_TOKEN_DIR="'"$FACTORY_ROOT"'/.agentfactory/secrets/chatgpt" CHATGPT_DEFAULT_INSTRUCTIONS="You are a helpful coding assistant." LITELLM_MASTER_KEY="$(cat .agentfactory/secrets/litellm.key)" litellm --port '"$LITELLM_PORT"' --config .agentfactory/litellm.yaml'
fi
tmux set-environment -g -u OPENAI_API_KEY
tmux set-environment -g -u CHATGPT_TOKEN_DIR
tmux set-environment -g -u CHATGPT_AUTH_FILE
tmux set-environment -g -u CHATGPT_API_BASE
tmux set-environment -g -u CODEX_HOME
