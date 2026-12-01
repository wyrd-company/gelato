#!/usr/bin/env bash
set -euo pipefail

sudo apt-get update
sudo apt-get install -y git-lfs
sudo git lfs install --system
sudo npm install --global lefthook@1.12.3

curl -fsSL https://raw.githubusercontent.com/golangci/golangci-lint/25c5369a93aacb8cccea0d46e1569ca4a194564d/install.sh |
  sudo sh -s -- -b /usr/local/bin v2.15.0

archive=$(mktemp -d)
trap 'rm -rf "$archive"' EXIT
curl -fsSL https://github.com/wyrd-company/intentional/releases/download/0.5.1/intentional-linux-x86_64.tar.gz \
  -o "$archive/intentional.tar.gz"
echo "b3334f08c692bb79c34e53bb7528666fa74726453723f5eed5b002f0118658d2  $archive/intentional.tar.gz" | sha256sum --check
tar -xzf "$archive/intentional.tar.gz" -C "$archive"
sudo install "$archive/intentional-linux-x86_64/intentional" /usr/local/bin/intentional
lefthook install
