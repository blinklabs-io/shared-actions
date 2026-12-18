#!/usr/bin/env bash
set -euo pipefail

# Verify the tools before extraction or execution, even on a developer machine.
cd "$(dirname "$0")/../.."
tools=$(mktemp -d)
trap 'rm -rf "$tools"' EXIT
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64)
    zizmor_asset=x86_64-unknown-linux-gnu
    zizmor_sha=3e6a301c7a820a2501915f5a9de8c0486da82bdec7965f068477538a98743d43
    osv_asset=linux_amd64
    osv_sha=8ef2f8645e489d8801cfa658c6e7baca2a51e8972170a09e80bedd4ccb768494
    ;;
  Darwin-arm64)
    zizmor_asset=aarch64-apple-darwin
    zizmor_sha=68516d45723aac36e9c87c47d56e8418009fcb919c6ceb44514d85b9d0c1c011
    osv_asset=darwin_arm64
    osv_sha=43dae2cfd45e3ccddeef50218a098a89b35e6f72aad500b94095cea58fad3ee8
    ;;
  *) echo 'Unsupported scanner platform' >&2; exit 1 ;;
esac

download() {
  curl --fail --silent --show-error --location --retry 3 --proto '=https' --proto-redir '=https' \
    --output "$tools/$1" "https://github.com/$2"
  printf '%s  %s\n' "$3" "$tools/$1" | shasum -a 256 -c -
}

echo 'Auditing workflows and composite actions with zizmor'
download zizmor.tar.gz "zizmorcore/zizmor/releases/download/v1.33.1/zizmor-$zizmor_asset.tar.gz" "$zizmor_sha"
tar -xzf "$tools/zizmor.tar.gz" -C "$tools" zizmor
"$tools/zizmor" --offline --no-config --no-ignores --persona auditor \
  --min-severity medium --strict-collection --collect all -- .

echo 'Scanning dependency manifests with OSV'
download osv-scanner "google/osv-scanner/releases/download/v2.8.0/osv-scanner_$osv_asset" "$osv_sha"
chmod 700 "$tools/osv-scanner"
# Ignore repository-supplied exceptions, including in nested fixture modules.
touch "$tools/empty.toml"
"$tools/osv-scanner" scan source --config "$tools/empty.toml" --recursive --no-ignore .
