#!/bin/sh
set -eu

if [ "$(uname -s)" != Darwin ]; then
    echo 'This signing helper requires macOS.' >&2
    exit 1
fi

identity=${ZENLOOP_SIGN_IDENTITY:-}
case $(printf '%s' "$identity" | tr -d '[:space:]') in
    ''|-)
        echo 'Set ZENLOOP_SIGN_IDENTITY to an existing code-signing certificate name or fingerprint; ad-hoc signing is unsupported.' >&2
        exit 1
        ;;
esac

cd "$(dirname "$0")/../.."
mkdir -p bin
if [ -d bin/zlc ]; then
    echo 'Cannot replace bin/zlc: the destination is a directory.' >&2
    exit 1
fi
build_dir=$(mktemp -d bin/.zenloop-build.XXXXXX)
trap 'rm -rf "$build_dir"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

CGO_ENABLED=1 GOOS=darwin go build "$@" -o "$build_dir/zlc" ./code/cmd/zlc
codesign --force --sign "$identity" --identifier com.zenloop.cli \
    --timestamp=none "$build_dir/zlc"
codesign --verify --strict "$build_dir/zlc"
codesign -d -r- "$build_dir/zlc"
mv -f "$build_dir/zlc" bin/zlc
echo 'Built and verified bin/zlc. Reuse this signing identity for future builds.'
