#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
npm --prefix ui/web ci
npm --prefix ui/web run build
mkdir -p bin
go build -tags zenloop_ui -o bin/zlc-ui ./ui/cli
