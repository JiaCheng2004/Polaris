#!/usr/bin/env bash
# An answer, a streamed answer, an embedding, and the list of models from a running gateway.
set -euo pipefail

BASE="${POLARIS_BASE_URL:-http://localhost:8080}"
KEY="${POLARIS_API_KEY:-}"
MODEL="${POLARIS_MODEL:-default-chat}"
EMBEDDING_MODEL="${POLARIS_EMBEDDING_MODEL:-default-embed}"

for value in "$MODEL" "$EMBEDDING_MODEL"; do
  if [[ ! "$value" =~ ^[A-Za-z0-9._:/-]+$ ]]; then
    echo "model names may contain only letters, digits, dot, underscore, colon, slash, and hyphen" >&2
    exit 2
  fi
done

# request sends a request to the gateway, with the key if there is one.
request() {
  local path="$1"
  shift
  curl --fail-with-body --silent --show-error "$BASE$path" ${KEY:+-H "Authorization: Bearer $KEY"} "$@"
}

echo "== answer =="
request /v1/interactions \
  -H "Content-Type: application/json" \
  -H "Accept: application/json" \
  --data-binary @- <<JSON
{
  "protocol_version": "v1",
  "model": "$MODEL",
  "input": [{
    "id": "message_1",
    "type": "message",
    "message": {
      "role": "user",
      "content": [{"type": "input_text", "text": "Say hello in one word."}]
    }
  }],
  "output": {"modalities": ["text"], "text": {"format": "text"}},
  "execution": {"loss": {"mode": "error"}}
}
JSON
echo

echo "== streamed answer =="
request /v1/interactions --no-buffer \
  -H "Content-Type: application/json" \
  -H "Accept: text/event-stream" \
  --data-binary @- <<JSON
{
  "protocol_version": "v1",
  "model": "$MODEL",
  "input": [{
    "id": "message_1",
    "type": "message",
    "message": {
      "role": "user",
      "content": [{"type": "input_text", "text": "Count to three."}]
    }
  }],
  "output": {"modalities": ["text"], "text": {"format": "text"}},
  "execution": {"loss": {"mode": "error"}}
}
JSON
echo

echo "== embedding =="
request /v1/embeddings \
  -H "Content-Type: application/json" \
  --data-binary @- <<JSON
{"model":"$EMBEDDING_MODEL","input":"the quick brown fox"}
JSON
echo

echo "== models =="
request /v1/models
echo
