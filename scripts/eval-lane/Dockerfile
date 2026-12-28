# The eval lane image: every toolchain internal/eval/task's fixtures run
# their hidden tests with — go, cargo and rustc, node with a global tsc —
# in one image, so a host that lacks one of them (macOS has no node and no
# cargo) still runs the toolchain-dependent tests for real instead of
# failing with a Missing (docs/eval.md, "The toolchain lane"). Built by
# scripts/eval-lane (make test-eval-task) the way the e2e browser image is
# built: multi-stage from official Docker Hub images, each pinned by its
# multi-arch index digest (the same digest serves the arm64 macOS host and
# amd64 CI), and tagged by this file's content hash.
#
# The digests were looked up through the registry HTTP API, which pulls
# nothing: hub.docker.com/v2/repositories/library/<image>/tags/<tag>,
# re-checked at the registry manifest endpoint, on 2026-12-28.
#
# rust: the toolchain the lead first named (1.101.0, the one the harness
# image shows working) has no Docker Hub tag — 1.101.0-slim-bookworm,
# 1.101.0 and 1.101-slim-bookworm all answer 404 at both the Hub API and
# the registry manifest endpoint, and the newest published slim-bookworm
# tag is 1.100.1. The substitute is owner-approved (owner approval
# 2026-12-28), on top of the image's own approval of the same date.

FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS go
FROM rust:1.100.1-slim-bookworm@sha256:47145dcd375f5f2a29b245a79009b5a341c6001cf42e9bff5f5e5ab9f4abf16a AS rust
FROM node:24.22.1-bookworm-slim@sha256:be8204d4bd327363357f532187b752ff62759c31bedf98e9e18fc08c9cbd605c AS ts
RUN npm install -g --no-audit --no-fund typescript@7.1.2

FROM go
# The rust toolchain's own trees: rustup homes the toolchains and cargo is
# beside them, and the base image names both in its environment, which a
# later stage does not inherit.
COPY --from=rust /usr/local/rustup /usr/local/rustup
COPY --from=rust /usr/local/cargo /usr/local/cargo
ENV RUSTUP_HOME=/usr/local/rustup \
    CARGO_HOME=/usr/local/cargo \
    PATH=/usr/local/cargo/bin:${PATH}
# node, and the TypeScript compiler the npm install laid beside it: tsc is
# a node script, so the interpreter travels with it. The tsc entry is a
# symlink (COPY dereferences one, and the shim's import "../lib/tsc.js"
# resolves against the file's own path — copied flat it looked for
# /usr/local/lib/tsc.js), so it is re-linked, not copied:
COPY --from=ts /usr/local/bin/node /usr/local/bin/node
COPY --from=ts /usr/local/lib/node_modules/typescript /usr/local/lib/node_modules/typescript
RUN ln -s /usr/local/lib/node_modules/typescript/bin/tsc /usr/local/bin/tsc
