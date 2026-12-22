#!/usr/bin/env bash
# Cross-platform build script for UnRen-Go
# Builds for Windows, Linux, macOS on x64/x86/ARM architectures
set -euo pipefail

cd "$(dirname "$0")"

VERSION="${VERSION:-$(sed -n 's/^var version = "\(.*\)"/\1/p' main.go)}"
OUTPUT_DIR="dist"
BINARY_NAME="unren-go"

rm -rf "$OUTPUT_DIR"
mkdir -p "$OUTPUT_DIR"

echo "Building UnRen-Go v${VERSION} for all platforms..."
echo ""

TARGETS=(
    "windows/amd64:windows-x64.exe"
    "windows/386:windows-x86.exe"
    "windows/arm64:windows-arm64.exe"
    "linux/amd64:linux-x64"
    "linux/386:linux-x86"
    "linux/arm64:linux-arm64"
    "linux/arm:linux-arm"
    "darwin/amd64:macos-x64"
    "darwin/arm64:macos-arm64"
)

failures=0

for target in "${TARGETS[@]}"; do
    IFS=':' read -r platform suffix <<< "$target"
    IFS='/' read -r goos goarch <<< "$platform"

    output="${OUTPUT_DIR}/${BINARY_NAME}-${suffix}"
    echo "  Building ${output}..."

    if CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o "$output" .; then
        size=$(ls -lh "$output" | awk '{print $5}')
        echo "    OK ${output} (${size})"
    else
        echo "    FAIL ${output}" >&2
        failures=$((failures + 1))
    fi
done

echo ""
if [ "$failures" -gt 0 ]; then
    echo "Build failed for ${failures} target(s)." >&2
    exit 1
fi

cp LICENSE THIRD_PARTY_LICENSES.md "${OUTPUT_DIR}/"

(
    cd "$OUTPUT_DIR"
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum ${BINARY_NAME}-* LICENSE THIRD_PARTY_LICENSES.md > SHA256SUMS.txt
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 ${BINARY_NAME}-* LICENSE THIRD_PARTY_LICENSES.md > SHA256SUMS.txt
    fi
)

echo "Build complete! Artifacts in ${OUTPUT_DIR}/"
ls -la "$OUTPUT_DIR/"
