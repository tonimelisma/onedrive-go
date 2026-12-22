#!/usr/bin/env bash
# Replaces every spelling of the test drives and accounts by *** in the files
# under a directory a CI job is about to upload: masking covers the log, not
# the artifacts.
#
#   bash scripts/ci-redact.sh DIRECTORY
#
# The spellings are the ones scripts/ci-mask-test-drives.sh listed. Without
# that list, or when a spelling is left afterwards, the script fails, and the
# job's upload steps run only when it succeeded: an artifact is public.
set -euo pipefail

dir="${1:?the directory to redact}"
masks="${RUNNER_TEMP:?}/onedrive-test-masks"

if [ ! -d "${dir}" ]; then
  echo "nothing to redact: no ${dir}"
  exit 0
fi

spellings="$(grep -v '^$' "${masks}" || true)"
if [ -z "${spellings}" ]; then
  echo "::error::no list of the spellings to redact: ${dir} is not uploaded"
  exit 1
fi

export spellings
find "${dir}" -type f -exec perl -pi -e '
  BEGIN {
    my @spellings = split /\n/, $ENV{spellings};
    $pattern = join "|", map { quotemeta } sort { length($b) <=> length($a) } @spellings;
  }
  s/$pattern/***/g;
' {} +

# perl only warns about a file it cannot rewrite. A file grep cannot read
# counts as one that holds a spelling: only its "found nothing" passes.
status=0
grep -rqF -e "${spellings}" "${dir}" || status=$?
if [ "${status}" -ne 1 ]; then
  echo "::error::a test drive or account is still named in ${dir}: it is not uploaded"
  exit 1
fi
