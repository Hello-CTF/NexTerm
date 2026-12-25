#!/usr/bin/env bash
# Prints "true" when a nightly run on master checked exactly the commit $GITHUB_SHA and its own ci-ok succeeded, else
# "false". A night without a change is green too but checked nothing, so the result of the run alone does not count.
# A failed request prints "false": the caller then runs the checks. Needs GH_TOKEN and GH_REPO.
set -uo pipefail
ids="$(gh api "repos/$GH_REPO/actions/workflows/nightly.yml/runs?branch=master&status=success&head_sha=$GITHUB_SHA" --jq '.workflow_runs[].id')" || ids=""
for id in $ids; do
  result="$(gh api --paginate "repos/$GH_REPO/actions/runs/$id/jobs?per_page=100" --jq '.jobs[] | select(.name | endswith("ci-ok")) | .conclusion')" || result=""
  if [ "$result" = success ]; then
    echo "Nightly run $id already checked $GITHUB_SHA" >&2
    echo true
    exit 0
  fi
done
echo false
