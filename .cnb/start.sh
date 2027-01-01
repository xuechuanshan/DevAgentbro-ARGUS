#!/usr/bin/env bash
set -eux
cd "$(dirname "$0")/.."
export OLLAMA_HOST="${OLLAMA_HOST:-127.0.0.1:11434}"
if ! curl -sf "http://${OLLAMA_HOST}/api/tags" >/dev/null 2>&1; then
  nohup ollama serve >/tmp/ollama.log 2>&1 &
  for i in $(seq 1 60); do
    curl -sf "http://${OLLAMA_HOST}/api/tags" >/dev/null 2>&1 && break
    sleep 2
  done
fi
ollama pull qwen2.5:7b
ollama create devagentbro:ds41 -f training/Modelfile.cnb
ollama run devagentbro:ds41 "请用一句话介绍你自己，并列出你吸收的代表书目。"
