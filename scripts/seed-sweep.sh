#!/usr/bin/env bash
# seed-sweep.sh: the two steps of the seed sweep (.github/workflows/seed-sweep.yml, R-6.10.43).
#
#   seed-sweep.sh search <branch|main> <shard> <start> [named seeds]
#       runs this shard's seeds through every seeded family and leaves the
#       replay lines of the failing ones in results/<side>-<shard>.txt. A
#       failing seed is a result, not an error: the step fails only when the
#       search did not run to its end, ran no test, or met a failure that
#       names no seed.
#   seed-sweep.sh compare [named seeds]
#       compares the results of both sides. A range fails when the branch alone
#       fails a seed; named seeds, which are asked for to know whether they
#       pass, fail when the branch fails any.
set -euo pipefail

shards=6

fail() {
  echo "::error::$1"
  exit 1
}

# run <go test arguments>: one go test over seeds, its output added to ${log}
run() {
  local status=0 test
  go test -count=1 -timeout=40m "$@" > "${work}/run.log" 2>&1 || status=$?
  cat "${work}/run.log" >> "${log}"
  if grep -q 'no tests to run' "${work}/run.log"; then
    fail "the search ran no test: $*"
  fi
  [ "${status}" -ne 0 ] || return 0
  if grep -q 'panic: test timed out' "${work}/run.log" || ! grep -q '^--- FAIL: ' "${work}/run.log"; then
    tail -n 100 "${work}/run.log"
    fail "the search ended without a result"
  fi
  for test in $(sed -nE 's/^--- FAIL: ([A-Za-z0-9_]+).*/\1/p' "${work}/run.log" | sort -u); do
    if ! grep -qE "seed-replay: .*\\^${test}\\\$" "${work}/run.log"; then
      tail -n 100 "${work}/run.log"
      fail "${test} failed and names no seed"
    fi
  done
}

search() {
  local side=$1 shard=$2 start=$3 named=${4:-}
  [[ "${start}" =~ ^[0-9]+$ && "${named}" =~ ^[0-9\ ]*$ ]] || fail "start is a number and seeds are numbers separated by spaces"

  work=$(mktemp -d)
  log="${work}/sweep.log"
  mkdir -p results
  : > "${log}"
  local engine='^(TestModel_WatchModeConverges|TestModel_WatchWithSlowTransfersConverges|TestRunOnce_RandomizedBidirectionalEditsConverge|TestModel_CrashAtSeededPointsRecovers|TestModel_ChaosGraphConverges)$'
  local decide='^TestModel_RandomHistories$'
  if [ -n "${named// /}" ]; then
    local index=0 seed
    for seed in ${named}; do
      if [ $((index % shards)) -eq "${shard}" ]; then
        export ONEDRIVE_GO_MODEL_SEED="${seed}" ONEDRIVE_GO_DECIDE_SEED="${seed}"
        run -run "${engine}" ./internal/sync
        run -run "${decide}" ./internal/sync/internal/syncdecide
      fi
      index=$((index + 1))
    done
  else
    local first=$((start + shard * 10000))
    export ONEDRIVE_GO_MODEL_SEED_START="${first}" ONEDRIVE_GO_MODEL_SEEDS=250
    export ONEDRIVE_GO_WATCH_SEED_START="${first}" ONEDRIVE_GO_WATCH_SEEDS=40
    export ONEDRIVE_GO_CHAOS_SEED_START="${first}" ONEDRIVE_GO_CHAOS_SEEDS=40
    export ONEDRIVE_GO_DECIDE_SEED_START="${first}" ONEDRIVE_GO_DECIDE_SEEDS=5000
    run -run "${engine}" ./internal/sync
    run -run "${decide}" ./internal/sync/internal/syncdecide
  fi

  local failing="results/${side}-${shard}.txt"
  { grep -oE 'seed-replay: .*' "${log}" || true; } | sort -u > "${failing}"
  echo "failing seeds: $(count "${failing}")"
  cat "${failing}"
  gzip -c "${log}" > "results/${side}-${shard}.log.gz"
}

# count prints the lines of a file as a bare number: macOS's wc pads it.
count() { echo "$(($(wc -l < "$1")))"; }

compare() {
  local named=${1:-}
  cat results/branch-*.txt | sort -u > branch.txt
  cat results/main-*.txt | sort -u > main.txt
  comm -23 branch.txt main.txt > new.txt
  {
    echo "Failing seeds: $(count branch.txt) on the branch, $(count main.txt) on main."
    echo
    echo "Only on the branch:"; echo '```'; cat new.txt; echo '```'
    echo "Only on main:"; echo '```'; comm -13 branch.txt main.txt; echo '```'
    echo "On both:"; echo '```'; comm -12 branch.txt main.txt; echo '```'
  } | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
  if [ -s new.txt ]; then
    fail "the branch fails a seed that main passes"
  fi
  if [ -s branch.txt ] && [ -n "${named// /}" ]; then
    fail "a named seed still fails"
  fi
  if [ -s branch.txt ]; then
    echo "::warning::$(count branch.txt) seeds fail on both sides; this sweep does not say that every seed passes"
  fi
}

command=${1:?search or compare}
shift
case "${command}" in
  search) search "$@" ;;
  compare) compare "$@" ;;
  *) fail "unknown command ${command}" ;;
esac
