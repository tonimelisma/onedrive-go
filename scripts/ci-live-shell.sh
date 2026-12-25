#!/usr/bin/env bash
# The shell of a live CI job's steps (defaults.run.shell in ci.yml and
# bench.yml): it runs the step's script and passes everything the step prints
# through testutil/redact, because the repository's logs are public and the
# job works on real test accounts.
#
#   bash scripts/ci-live-shell.sh STEP_SCRIPT
#
# It ends as the step's script does, or fails when the redaction does. When
# the filter cannot be built, the step still does its work, saving a rotated
# token included, but nothing it prints is shown and it fails.
set -o pipefail

script="${1:?the step\'s script}"
filter="${RUNNER_TEMP:?}/redact"

if ! go build -o "${filter}" ./testutil/redact; then
  echo "::error::testutil/redact does not build: this step prints nothing"
  bash -euo pipefail "${script}" >/dev/null 2>&1
  exit 1
fi
bash -euo pipefail "${script}" 2>&1 | "${filter}"
