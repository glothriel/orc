#!/usr/bin/env bash
# Prepares examples/.work for "make dev": a fresh data dir, the local bare
# repositories of the demo (demo/api, demo/web, demo/worker) with their
# manifests (also read by cmd/fakeservices for the fake GitHub), and the
# fake agent scenario.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
work="$here/../.work"
rm -rf "$work"
for repo in api web worker; do
  seed="$work/seed/demo/$repo"
  mkdir -p "$seed/.orc" "$work/remotes/demo"
  git -C "$seed" init -q -b main
  printf 'description: demo %s repository\nbase: main\nvalidate: [grep -qx ready CHANGES.md]\n' "$repo" > "$seed/.orc/repo.yaml"
  printf '# demo/%s\n' "$repo" > "$seed/README.md"
  git -C "$seed" add -A
  git -C "$seed" -c user.name=orc -c user.email=orc@localhost commit -q -m init
  git clone -q --bare "$seed" "$work/remotes/demo/$repo.git"
done
cp "$here/scenario.json" "$work/scenario.json"
echo "prepared $(cd "$work" && pwd)"
