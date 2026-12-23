#!/bin/bash
# Runs in a firecracker sandbox, in the workspace. Variables: PRIVATE (the
# granted fake private host), PUBLIC_URL (a TLS host nothing claims) and
# PUBLIC_CA (its certificate, base64). HTTPS_PROXY and the CA variables come
# from the job's environment, as set by the worker.
set -euxo pipefail

# R10: docker build, host network, the proxy as a build arg, the bundle as a secret
for kind in uv:uvdep cargo:crabdep; do
  docker build --network host --build-arg HTTPS_PROXY \
    --build-arg DEP_URL="https://$PRIVATE/acme/${kind#*:}.git" \
    --secret id=ca,src="$ORC_CA_BUNDLE" \
    -f "accept/${kind%:*}.Dockerfile" -t "orc-accept-${kind%:*}" accept
done

# R10: docker run with the same variables and the bundle mounted
docker run --rm --network host -e HTTPS_PROXY -e SSL_CERT_FILE=/ca.pem -e CURL_CA_BUNDLE=/ca.pem \
  -v "$ORC_CA_BUNDLE:/ca.pem:ro" curlimages/curl -sS "https://$PRIVATE/plain" | grep -qx private-ok

# R15: unmodified tools against the granted host, through the CA
[ "$(curl -sS "https://$PRIVATE/plain")" = private-ok ]
git clone -q "https://$PRIVATE/acme/big.git" big
(
  cd big
  head -c 60M /dev/urandom > big.bin
  git add big.bin
  git -c user.name=t -c user.email=t@t commit -q -m big
  git push -q origin HEAD:refs/heads/big-push
)
(cd npmproj && npm ci --allow-remote=all --no-audit --no-fund && test -f node_modules/leftpad/package.json)

# R15: a public host nothing claims works undecrypted: the certificate seen
# is the host's own, which only its own CA verifies
echo "$PUBLIC_CA" | base64 -d > /tmp/public-ca.pem
[ "$(curl -sS --cacert /tmp/public-ca.pem "$PUBLIC_URL/plain")" = public-ok ]
# (`! cmd` does not stop a script under set -e, so the check is explicit)
if curl -sS --cacert "$ORC_CA_BUNDLE" -o /dev/null "$PUBLIC_URL/plain" 2>/dev/null; then
  echo "public host was decrypted: the sandbox CA vouched for it"
  exit 1
fi
