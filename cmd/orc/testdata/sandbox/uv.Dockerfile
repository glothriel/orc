# syntax=docker/dockerfile:1
# Fetches a private git dependency with uv. Built with:
#   docker build --network host --build-arg HTTPS_PROXY \
#     --secret id=ca,src=$ORC_CA_BUNDLE
# HTTPS_PROXY is a predefined build argument: BuildKit keeps it out of the
# image history and the cache key. The bundle is a secret, never a layer.
FROM python:3.12-bookworm
COPY --from=ghcr.io/astral-sh/uv:latest /uv /usr/local/bin/uv
ARG DEP_URL
RUN --mount=type=secret,id=ca,target=/run/secrets/ca \
    SSL_CERT_FILE=/run/secrets/ca GIT_SSL_CAINFO=/run/secrets/ca \
    uv pip install --system "git+${DEP_URL}" \
 && python -c "import uvdep; print(uvdep.NAME)"
