# Images for scripts/test-container.sh, which runs the Go test suites in
# containers. Each stage is built and tagged by the script.

# PostgreSQL 17 for the PostgreSQL suite. Stay on 17: it is the version
# Gelato's PostgreSQL support is tested against.
FROM postgres:17@sha256:97fb53376be3e4fb1a8a61421daa69dcc3bf2fa39bda3259f5245f9a455af1a9 AS postgres

# The Go toolchain and Git LFS the tests need: several suites run real git and
# git-lfs processes.
FROM golang:1.27.4@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS runner
RUN apt-get update \
    && apt-get install -y --no-install-recommends git-lfs \
    && git lfs install --system \
    && rm -rf /var/lib/apt/lists/*
