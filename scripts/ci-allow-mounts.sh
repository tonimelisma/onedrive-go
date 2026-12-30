#!/usr/bin/env bash
# ci-allow-mounts.sh lets the tests with real mounts run on a Linux CI runner, and
# fails when they still can't: by themselves they are skipped where mounts are refused.
#
# A test makes its mounts in a user and a mount namespace of its own
# (internal/synctest, RunWithMounts). Ubuntu lets anybody make those and then refuses
# every mount in them while kernel.apparmor_restrict_unprivileged_userns is 1. One
# such test is the proof, before the setting changes and after it, so the log shows
# whether the setting is what refuses them. The proof is no command such as unshare,
# which can have an AppArmor profile of its own.
set -euo pipefail

setting=kernel.apparmor_restrict_unprivileged_userns
proof=TestRunWithMounts_MountsAFolderAndADisk

mounts() {
  local output
  output="$(go test -count=1 -v -run "^${proof}\$" ./internal/synctest 2>&1)" || true
  printf '%s\n' "${output}"
  grep -q "^--- PASS: ${proof} " <<< "${output}"
}

echo "${setting} is $(sysctl -n "${setting}" 2>/dev/null || echo unknown)"
if mounts; then
  echo "a test can mount here as it is"
  exit 0
fi

sudo sysctl -w "${setting}=0"
if ! mounts; then
  echo "::error::A test can't mount anything on this runner with ${setting}=0 either, so every test with real mounts would be skipped. Find out what refuses it now (scripts/ci-allow-mounts.sh)."
  exit 1
fi
