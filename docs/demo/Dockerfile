# The recorder for `task demo` adds OpenSSH, Git and the OpenBao CLI to the VHS image.
# The Debian snapshot moves with the package pins.
FROM openbao/openbao:2.7.4@sha256:6e7c059d654591ae0bc342e9d86d7f8e8c63ecc3353d1b7ea9087da302969908 AS openbao

FROM ghcr.io/charmbracelet/vhs:v2.0.1@sha256:fa3ee7d3a83ff04336b62cb9071ba81ad6a8ef3f55942d15b3d3cc40252b961c

# Use the pinned OpenBao image's CA bundle for the Debian snapshot's HTTPS endpoint.
COPY --from=openbao /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ENV SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt

# The VHS image is Debian trixie. APT reads only the trixie archives as they
# were at DEBIAN_SNAPSHOT on snapshot.debian.org, so the two clients and every
# package they pull in are fixed, and nothing comes from the live archive.
# Renovate proposes new client versions from trixie's main archive. Move
# DEBIAN_SNAPSHOT to a snapshot that has them in the same change: the install
# fails until it does.
ARG DEBIAN_SNAPSHOT=20261127T000000Z
# renovate: datasource=deb depName=openssh-client
ARG OPENSSH_CLIENT_VERSION=1:10.0p1-7+deb13u4
# renovate: datasource=deb depName=git
ARG GIT_VERSION=1:2.47.3-0+deb13u1

# A snapshot's Release files are signed but expire, so their age is not checked.
RUN printf '%s\n' \
    'Types: deb' \
    "URIs: https://snapshot.debian.org/archive/debian/${DEBIAN_SNAPSHOT}" \
    'Suites: trixie trixie-updates' \
    'Components: main' \
    'Signed-By: /usr/share/keyrings/debian-archive-keyring.pgp' \
    '' \
    'Types: deb' \
    "URIs: https://snapshot.debian.org/archive/debian-security/${DEBIAN_SNAPSHOT}" \
    'Suites: trixie-security' \
    'Components: main' \
    'Signed-By: /usr/share/keyrings/debian-archive-keyring.pgp' \
    >/etc/apt/sources.list.d/debian.sources \
  && apt-get -o Acquire::Check-Valid-Until=false update \
  && apt-get install --yes --no-install-recommends \
    "openssh-client=${OPENSSH_CLIENT_VERSION}" \
    "git=${GIT_VERSION}" \
  && rm -rf /var/lib/apt/lists/*

COPY --from=openbao /usr/bin/bao /usr/local/bin/bao

ENTRYPOINT ["/bin/bash", "/demo/run.sh"]
