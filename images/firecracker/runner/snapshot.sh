#!/bin/bash
# Pauses the VM and writes its full snapshot to /vm/snapshot (state and mem,
# the worker creates the directory). The files get their final names only when
# both are complete, so run.sh never loads a partial snapshot. On a failure
# the VM resumes and no snapshot stays.
set -euo pipefail

api() { curl -sS --fail-with-body --unix-socket /vm/api.sock -X "$1" "http://localhost$2" -H 'Content-Type: application/json' -d "$3"; }

api PATCH /vm '{"state":"Paused"}'
if ! api PUT /snapshot/create '{"snapshot_type":"Full","snapshot_path":"/vm/snapshot/state.tmp","mem_file_path":"/vm/snapshot/mem.tmp"}'; then
  rm -f /vm/snapshot/state.tmp /vm/snapshot/mem.tmp
  api PATCH /vm '{"state":"Resumed"}' || true
  exit 1
fi
mv /vm/snapshot/mem.tmp /vm/snapshot/mem
mv /vm/snapshot/state.tmp /vm/snapshot/state
