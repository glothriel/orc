# syntax=docker/dockerfile:1
# Fetches a private git dependency with cargo; see uv.Dockerfile for the
# docker build command.
FROM rust:1-bookworm
ARG DEP_URL
RUN --mount=type=secret,id=ca,target=/run/secrets/ca \
    SSL_CERT_FILE=/run/secrets/ca GIT_SSL_CAINFO=/run/secrets/ca \
    CARGO_HTTP_CAINFO=/run/secrets/ca CARGO_NET_GIT_FETCH_WITH_CLI=true \
    cargo install --git "${DEP_URL}" \
 && crabdep
