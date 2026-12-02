#!/usr/bin/env bash
set -euo pipefail

sudo apt-get update
sudo apt-get install -y git-lfs librsvg2-bin python3
sudo git lfs install --system
npm install --global --ignore-scripts lefthook@2.2.4

curl -fsSL https://raw.githubusercontent.com/golangci/golangci-lint/25c5369a93aacb8cccea0d46e1569ca4a194564d/install.sh |
  sudo sh -s -- -b /usr/local/bin v2.15.0

case "$(uname -m)" in
  x86_64) arch=x86_64; checksum=b3334f08c692bb79c34e53bb7528666fa74726453723f5eed5b002f0118658d2 ;;
  aarch64) arch=arm64; checksum=e445b2d8a1dabe3b5172f4c9c914826c4b2c92ccabd3e8fc02f9d2a2dc978033 ;;
  *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac
archive=$(mktemp -d)
trap 'rm -rf "$archive"' EXIT
curl -fsSL "https://github.com/wyrd-company/intentional/releases/download/0.5.1/intentional-linux-${arch}.tar.gz" \
  -o "$archive/intentional.tar.gz"
echo "$checksum  $archive/intentional.tar.gz" | sha256sum --check
tar -xzf "$archive/intentional.tar.gz" -C "$archive"
sudo install "$archive/intentional-linux-${arch}/intentional" /usr/local/bin/intentional
lefthook install
