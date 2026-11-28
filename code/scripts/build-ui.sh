#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
npm --prefix code/ui/web ci
npm --prefix code/ui/web run build
mkdir -p bin
go build -tags zenloop_ui -o bin/zlc-ui ./code/cmd/zlc-ui
