#!/usr/bin/env bash
# Runs the fake agent with the scenario copied by setup.sh (its state file
# lives next to it in ../.work/).
here="$(cd "$(dirname "$0")" && pwd)"
exec "$here/../../bin/fakeagent" --scenario "$here/../.work/scenario.json" "$@"
