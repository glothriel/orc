#!/bin/bash
# Runs inside the sandbox: a private repository, Docker, and both model APIs,
# all through HTTPS_PROXY to the CP. Nothing here holds a real credential: the
# keys are dummies (orc-sandbox), and the CP adds the real ones.
set -uo pipefail
REPO=${1:-acme/orc}
fail=0
step() { echo; echo "== $*"; }

step "git clone https://github.com/$REPO"
if git clone -q --depth 1 "https://github.com/$REPO" repo; then
  git -C repo log -1 --format='%h %s'
else fail=1; fi

step "docker run hello-world"
docker run --rm hello-world 2>&1 | grep -m1 'Hello from Docker' || fail=1

step "anthropic: POST /v1/messages"
curl -sS "https://api.anthropic.com/v1/messages" -H "x-api-key: $ANTHROPIC_API_KEY" \
  -H 'anthropic-version: 2023-06-01' -H 'content-type: application/json' \
  -d '{"model":"claude-haiku-5-5","max_tokens":20,"messages":[{"role":"user","content":"Say hello in Polish, one word."}]}' -w '\nHTTP %{http_code}\n'

step "openai: GET /v1/models"
curl -sS "https://api.openai.com/v1/models" -H "Authorization: Bearer $OPENAI_API_KEY" -w '\nHTTP %{http_code}\n' | tail -c 400

step "github.com without HTTPS_PROXY (git has no credentials of its own: expect a failure)"
env -u HTTPS_PROXY -u https_proxy -u GIT_CONFIG_COUNT GIT_TERMINAL_PROMPT=0 git ls-remote "https://github.com/$REPO" >/dev/null 2>&1 \
  && echo "UNEXPECTED: reached the private repository without the entrance" && fail=1 || echo "refused, as expected"

exit $fail
