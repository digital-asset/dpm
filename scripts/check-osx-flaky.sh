#!/usr/bin/env bash
# Dispatches the CI workflow N times on a branch and reports pass/fail of the
# macOS (osx) job in each run, to help spot flaky tests.
#
# Requirements: gh (authenticated), jq, and the workflow must have a
# `workflow_dispatch:` trigger.
#
# Usage:
#   scripts/check-osx-flaky.sh
#   RUNS=20 BRANCH=main WORKFLOW=ci.yml JOB_PATTERN='macos|osx' scripts/check-osx-flaky.sh
set -euo pipefail

REPO="${REPO:-digital-asset/dpm}"
WORKFLOW="${WORKFLOW:-build.yml}"          # workflow file name or ID (adjust to the real one)
BRANCH="${BRANCH:-main}"
RUNS="${RUNS:-10}"
JOB_PATTERN="${JOB_PATTERN:-osx|macos}" # case-insensitive regex matched against job names

for cmd in gh jq; do
  command -v "$cmd" >/dev/null || { echo "missing dependency: $cmd" >&2; exit 1; }
done

start="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "Dispatching $RUNS runs of $WORKFLOW on $REPO@$BRANCH ..."
for i in $(seq 1 "$RUNS"); do
  gh workflow run "$WORKFLOW" --repo "$REPO" --ref "$BRANCH"
  sleep 2
done

echo "Waiting for runs to appear ..."
run_ids=""
for _ in $(seq 1 30); do
  run_ids="$(gh run list --repo "$REPO" --workflow "$WORKFLOW" --branch "$BRANCH" \
    --event workflow_dispatch --limit 100 --json databaseId,createdAt \
    --jq "[.[] | select(.createdAt >= \"$start\")] | sort_by(.createdAt) | .[].databaseId")"
  [ "$(echo "$run_ids" | grep -c .)" -ge "$RUNS" ] && break
  sleep 5
done
run_ids="$(echo "$run_ids" | head -n "$RUNS")"
[ -n "$run_ids" ] || { echo "no runs found" >&2; exit 1; }

echo "Watching runs (this can take a while) ..."
for id in $run_ids; do
  gh run watch "$id" --repo "$REPO" >/dev/null 2>&1 || true
done

pass=0; fail=0
echo
printf '%-12s %-12s %s\n' RUN RESULT URL
for id in $run_ids; do
  result="$(gh run view "$id" --repo "$REPO" --json jobs \
    --jq "[.jobs[] | select(.name | test(\"$JOB_PATTERN\"; \"i\")) | .conclusion] | if length==0 then \"no-match\" elif all(.==\"success\") then \"success\" else \"failure\" end")"
  printf '%-12s %-12s %s\n' "$id" "$result" "https://github.com/$REPO/actions/runs/$id"
  if [ "$result" = success ]; then pass=$((pass+1)); else fail=$((fail+1)); fi
done

echo
echo "osx job: $pass passed, $fail failed/other out of $RUNS"
[ "$fail" -eq 0 ] || exit 1
