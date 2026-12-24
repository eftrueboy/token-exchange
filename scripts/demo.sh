#!/bin/sh
# Repeatable M1 gateway smoke/demo with optional bounded performance sampling.
# Dev/demo credentials only; never use production API keys here.
set -eu

GATEWAY_URL="${GATEWAY_URL:-http://127.0.0.1:18090}"
DEMO_API_KEY="${DEMO_API_KEY:-sk-demo-123456}"
MODEL_ALIAS="${MODEL_ALIAS:-chat-default}"
MAX_TOKENS="${MAX_TOKENS:-1}"
PROMPT="${PROMPT:-Explain what an LLM Gateway is in one sentence.}"
ADMIN_TOKEN="${ADMIN_TOKEN:-}"
RUN_PERF="${RUN_PERF:-0}"
PERF_REQUESTS="${PERF_REQUESTS:-10}"
PERF_CONCURRENCY="${PERF_CONCURRENCY:-4}"

curl -fsS "$GATEWAY_URL/healthz" >/dev/null
echo "[1/4] healthz: ok"

payload() {
    if [ "${1:-}" = "stream" ]; then
        printf '{"model":"%s","max_tokens":%s,"stream":true,"messages":[{"role":"user","content":"%s"}]}' \
            "$MODEL_ALIAS" "$MAX_TOKENS" "$PROMPT"
    else
        printf '{"model":"%s","max_tokens":%s,"messages":[{"role":"user","content":"%s"}]}' \
            "$MODEL_ALIAS" "$MAX_TOKENS" "$PROMPT"
    fi
}

echo "[2/4] non-stream chat completions"
curl -sS -w '\nHTTP %{http_code}\n' \
    -X POST "$GATEWAY_URL/v1/chat/completions" \
    -H "Authorization: Bearer $DEMO_API_KEY" \
    -H 'Content-Type: application/json' \
    -d "$(payload)"

echo "[3/4] SSE stream (data chunks and [DONE] marker)"
sse_file="$(mktemp)"
cookie_jar=""
perf_dir=""
trap 'rm -f "${sse_file:-}" "${cookie_jar:-}"; rm -rf "${perf_dir:-}"' EXIT INT TERM
curl -sS -N -o "$sse_file" -w 'HTTP %{http_code} elapsed=%{time_total}s\n' \
    -X POST "$GATEWAY_URL/v1/chat/completions" \
    -H "Authorization: Bearer $DEMO_API_KEY" \
    -H 'Accept: text/event-stream' \
    -H 'Content-Type: application/json' \
    -d "$(payload stream)"
echo "data_chunks=$(grep -c '^data:' "$sse_file" || true) done_marker=$(grep -c '^data: \[DONE\]' "$sse_file" || true)"

echo "[4/4] admin overview (facts from PostgreSQL)"
if [ -n "$ADMIN_TOKEN" ]; then
    cookie_jar="$(mktemp)"
    curl -fsS -c "$cookie_jar" -X POST "$GATEWAY_URL/admin/login" \
        -H 'Content-Type: application/json' \
        -H "Origin: $(printf '%s' "$GATEWAY_URL" | sed -E 's#(https?://[^/]+).*#\1#')" \
        -d "{\"token\":\"$ADMIN_TOKEN\"}" >/dev/null
    curl -fsS -b "$cookie_jar" "$GATEWAY_URL/admin/overview"
    echo
else
    echo "ADMIN_TOKEN not set; skipped (set it to inspect request/usage facts)"
fi

if [ "$RUN_PERF" = "1" ]; then
    echo "[perf] $PERF_REQUESTS requests, concurrency=$PERF_CONCURRENCY, max_tokens=$MAX_TOKENS"
    perf_dir="$(mktemp -d)"
    i=0
    while [ "$i" -lt "$PERF_REQUESTS" ]; do
        batch=0
        while [ "$i" -lt "$PERF_REQUESTS" ] && [ "$batch" -lt "$PERF_CONCURRENCY" ]; do
            (
                code="$(curl -sS -o /dev/null -w '%{http_code} %{time_total}' \
                    -X POST "$GATEWAY_URL/v1/chat/completions" \
                    -H "Authorization: Bearer $DEMO_API_KEY" \
                    -H 'Content-Type: application/json' \
                    -d "$(payload)" || echo '000 0')"
                echo "$code" >> "$perf_dir/samples"
            ) &
            i=$((i + 1))
            batch=$((batch + 1))
        done
        wait
    done
    PYTHON=""
    for candidate in python3 python; do
        if command -v "$candidate" >/dev/null 2>&1 && "$candidate" -c 'print(1)' >/dev/null 2>&1; then
            PYTHON="$candidate"
            break
        fi
    done
    if [ -z "$PYTHON" ]; then
        echo "[perf] python not available; raw samples at $perf_dir/samples" >&2
        exit 1
    fi
    "$PYTHON" - "$perf_dir/samples" <<'PY'
import sys
rows = [line.split() for line in open(sys.argv[1], encoding='utf-8') if line.strip()]
ok = [float(r[1]) for r in rows if r[0] == '200']
fail = [r[0] for r in rows if r[0] != '200']
ok.sort()
def pct(p):
    if not ok:
        return 0.0
    idx = min(len(ok) - 1, int((len(ok) - 1) * p))
    return ok[idx] * 1000
print(f"perf: total={len(rows)} ok={len(ok)} failed={len(fail)} "
      f"avg_ms={sum(ok)/len(ok)*1000 if ok else 0:.1f} "
      f"p50_ms={pct(0.5):.1f} p95_ms={pct(0.95):.1f} max_ms={pct(1.0):.1f}")
if fail:
    print("non_200_statuses=" + ",".join(sorted(set(fail))))
PY
fi
