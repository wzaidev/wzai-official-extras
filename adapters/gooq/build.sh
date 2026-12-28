#!/usr/bin/env sh
# Build the optional gooq external adapter plugin for Linux (.so) / macOS (.dylib).
# Requires Go 1.26+ with CGO_ENABLED=1 and a C compiler.
set -eu

cd "$(dirname "$0")"

case "$(uname -s)" in
    Darwin) ext="dylib"; platform="darwin-arm64" ;;
    *)      ext="so"; platform="linux-amd64" ;;
esac

mkdir -p "../../dist/gooq/$platform"
CGO_ENABLED=1 go build -buildmode=c-shared -o "../../dist/gooq/$platform/gooq.$ext" .
echo "built ../../dist/gooq/$platform/gooq.$ext"
