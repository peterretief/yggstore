#!/bin/sh
# Puts the big files the tab page needs next to it (they are not in git):
#   unkernel/        the kernel and its browser SDK, from the npm package
#   alpine.erofs     the Alpine image, from that version's GitHub release
#   yggstack         Yggdrasil without TUN, for linux/arm64
#   xterm/           the terminal (xterm.js), from npm
#
#   sh assets.sh OUTDIR [YGGSTACK_SRC]
# OUTDIR gets index.html and app.mjs too: copy it to the box, and start
# yggstore-wisp with -www OUTDIR. Beside them, write box.json: the box
# whose files the tab opens, {"name": "localbox-003", "addr": "201:…"}.
set -e
here=$(cd "$(dirname "$0")" && pwd)
out=${1:?usage: assets.sh OUTDIR [YGGSTACK_SRC]}
src=${2:-$HOME/src/yggstack}
ver=0.2.0-261127-3b71fa5
mkdir -p "$out/unkernel/_chunks"
cp "$here/index.html" "$here/app.mjs" "$out/"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
(cd "$tmp" && npm pack --silent "unkernel@$ver" >/dev/null && tar xzf unkernel-*.tgz)
cp "$tmp/package/dist/web.mjs" "$tmp/package/dist/unkernel.wasm" "$out/unkernel/"
cp "$tmp/package/dist/_chunks/"*.mjs "$out/unkernel/_chunks/"

# The terminal: xterm.js and its fit addon.
mkdir -p "$out/xterm"
(cd "$tmp" && npm pack --silent @xterm/xterm@6.0.0 @xterm/addon-fit@0.11.0 >/dev/null \
  && mkdir x f && tar xzf xterm-xterm-*.tgz -C x && tar xzf xterm-addon-fit-*.tgz -C f)
cp "$tmp/x/package/lib/xterm.mjs" "$tmp/x/package/css/xterm.css" "$tmp/f/package/lib/addon-fit.mjs" "$out/xterm/"

img="$HOME/.cache/unkernel/v$ver/alpine.erofs"
[ -f "$img" ] || curl -fsSL -o "$img" --create-dirs "https://github.com/pithings/unkernel/releases/download/v$ver/alpine.erofs"
cp "$img" "$out/alpine.erofs"

(cd "$src" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o "$out/yggstack" ./cmd/yggstack)
du -sh "$out"
