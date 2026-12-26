# Images for scripts/test-container.py, which runs the Go test suites in
# containers. Each stage is built and tagged by the script.

# PostgreSQL 17 for the PostgreSQL suite. Stay on 17: it is the version
# Gelato's PostgreSQL support is tested against.
FROM postgres:17@sha256:00bac32e99d4924150fa2a55aa5ae7ef0cea493b04f9484af55219ca20152a57 AS postgres

# The Go toolchain and Git LFS the tests need: several suites run real git and
# git-lfs processes.
FROM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS runner
RUN apt-get update \
    && apt-get install -y --no-install-recommends git-lfs \
    && git lfs install --system \
    && rm -rf /var/lib/apt/lists/*
