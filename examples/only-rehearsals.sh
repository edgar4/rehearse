#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# A forced command for authorized_keys. It limits an SSH key to what a rehearsal
# sends: to run a registered plan, with the program and the state folder that
# are fixed here.
set -f
refuse() {
  echo "error POLICY_DENIED: this key can only run registered plans for a rehearsal" >&2
  exit 5
}

# shellcheck disable=SC2086 # The words are split, and nothing else happens to them.
set -- ${SSH_ORIGINAL_COMMAND:-}
[ $# -ge 7 ] && [ "$2 $3 $5 $6 $7" = "plans run --attached --format json" ] || refuse
plan=$4
shift 7
case $plan in -*) refuse ;; esac
for word; do
  case $word in
    --expect-sha256 | --target-time) ;;
    -*) refuse ;;
  esac
done
exec thawtest plans run "$plan" --attached --format json "$@"
