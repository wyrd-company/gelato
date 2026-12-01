# The recorder for `task demo`. The VHS image brings VHS, ttyd, ffmpeg,
# Chromium and the DejaVu Sans Mono font. This image adds the clients the
# recording and the seed run: OpenSSH, Git and the OpenBao CLI. Every input is
# pinned, and Renovate updates the pins.
FROM openbao/openbao:2.7.3@sha256:ba4b133eb9586630024e71a617e66f37f29cc3534cdd46a6233e098ceded8dc9 AS openbao

FROM ghcr.io/charmbracelet/vhs:v0.12.1@sha256:ea49a6a1c529be83153e88321892b5585964418f0b9055e8c1e0d732194234a3

# The VHS image is Debian trixie. Renovate reads these versions from trixie's
# main archive.
# renovate: datasource=deb depName=openssh-client
ARG OPENSSH_CLIENT_VERSION=1:10.0p1-7+deb13u4
# renovate: datasource=deb depName=git
ARG GIT_VERSION=1:2.47.3-0+deb13u1

RUN apt-get update \
  && apt-get install --yes --no-install-recommends \
    "openssh-client=${OPENSSH_CLIENT_VERSION}" \
    "git=${GIT_VERSION}" \
  && rm -rf /var/lib/apt/lists/*

COPY --from=openbao /usr/bin/bao /usr/local/bin/bao

ENTRYPOINT ["/bin/bash", "/demo/run.sh"]
