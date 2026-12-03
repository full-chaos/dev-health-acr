#!/usr/bin/env bash
set -euo pipefail

# test-workflow-contract.sh makes offline, static assertions about the
# shape of .github/workflows/ci.yml's job graph: that a single `verify`
# job exists and depends on (`needs:`) every other job, that it can only
# read green when every dependency actually succeeded, that Go caching is
# on, and that the race-suite shard count agrees with what test-shard.sh
# is actually invoked with.
#
# Each assertion is paired with a negative control below that mutates a
# temp copy of the file and requires the SAME assertion to fail against
# the mutated copy -- proving the check can actually catch the defect it
# claims to catch, not just that the current file happens to pass it.
#
# Usage: test-workflow-contract.sh [path-to-workflow]
#   Defaults to <repo root>/.github/workflows/ci.yml. An explicit path lets
#   the negative controls below point this same script's checks at
#   mutated copies of the file.

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
default_workflow="$repo_root/.github/workflows/ci.yml"
workflow="${1:-$default_workflow}"

# The one runs-on form a job may use to reach the self-hosted pool: the
# CI_RACE_RUNNER variable only on a push or a pull request from this
# repository, so a fork pull request or any other event never runs on the pool.
# shellcheck disable=SC2016
routed_runs_on='    runs-on: ${{ (github.event_name == '"'"'push'"'"' || (github.event_name == '"'"'pull_request'"'"' && github.event.pull_request.head.repo.full_name == github.repository)) && vars.CI_RACE_RUNNER || '"'"'ubuntu-latest'"'"' }}'

test -r "$workflow" || {
  printf '%s: cannot read workflow file: %s\n' "${0##*/}" "$workflow" >&2
  exit 2
}

# ---- YAML helpers (offline, no yq dependency) ------------------------------

# Print the top-level job names: 2-space-indented keys directly under `jobs:`.
list_jobs() {
  awk '
    /^jobs:/ { in_jobs=1; next }
    in_jobs && /^[^[:space:]]/ { in_jobs=0 }
    in_jobs && /^  [A-Za-z0-9_-]+:/ {
      line=$0
      sub(/^  /, "", line)
      sub(/:.*/, "", line)
      print line
    }
  ' "$1"
}

# Print the lines of one top-level job block: its own header line through
# the line before the next top-level job (or EOF).
job_block() {
  local file="$1" job="$2"
  awk -v job="$job" '
    $0 ~ "^  " job ":" { grab=1; print; next }
    grab && /^  [A-Za-z0-9_-]+:/ { grab=0 }
    grab { print }
  ' "$file"
}

# Print the `needs:` list items from a job block piped in on stdin.
list_needs() {
  awk '
    /^ {4}needs:/ { in_needs=1; next }
    in_needs && /^ {6}- / {
      line=$0
      sub(/^ {6}- /, "", line)
      print line
      next
    }
    in_needs { in_needs=0 }
  '
}

# ---- checks -----------------------------------------------------------
# Each check prints a diagnostic to stderr and returns 1 on failure, or
# returns 0 silently on success.

check_verify_job_exists() {
  local file="$1" jobs
  jobs="$(list_jobs "$file")"
  grep -qx verify <<<"$jobs" || {
    printf 'no top-level "verify" job found in %s\n' "$file" >&2
    return 1
  }
}

check_needs_matches_jobs() {
  local file="$1"
  local all_jobs other_jobs verify_needs missing extra status
  all_jobs="$(list_jobs "$file")"
  other_jobs="$(printf '%s\n' "$all_jobs" | grep -vx verify || true)"
  verify_needs="$(job_block "$file" verify | list_needs)"

  missing="$(comm -23 <(printf '%s\n' "$other_jobs" | LC_ALL=C sort) <(printf '%s\n' "$verify_needs" | LC_ALL=C sort))"
  extra="$(comm -13 <(printf '%s\n' "$other_jobs" | LC_ALL=C sort) <(printf '%s\n' "$verify_needs" | LC_ALL=C sort))"

  status=0
  if [ -n "$missing" ]; then
    printf 'job(s) missing from verify.needs: %s\n' "$(printf '%s' "$missing" | tr '\n' ' ')" >&2
    status=1
  fi
  if [ -n "$extra" ]; then
    printf 'verify.needs names job(s) that do not exist: %s\n' "$(printf '%s' "$extra" | tr '\n' ' ')" >&2
    status=1
  fi
  return "$status"
}

check_verify_if_always() {
  local file="$1"
  # `!cancelled()`, not `always()`: verify must still run and report on a
  # lane that failed (that is the whole point of the gate), but must NOT
  # spin up on a run that was cancelled/superseded (#414's
  # cancel-in-progress) -- `always()` does not distinguish those two
  # cases, `!cancelled()` does.
  # Captured first, never piped into grep -q: grep -q exits on its first match,
  # and a writer still flushing then dies of SIGPIPE, which pipefail reports as
  # a missing condition (seen on hosted runners once this block grew).
  local block
  block="$(job_block "$file" verify)"
  grep -Eq "^ {4}if: '!cancelled\(\)'" <<<"$block" || {
    printf 'verify job is missing "if: '"'"'!cancelled()'"'"'"\n' >&2
    return 1
  }
}

# Scoped to the verify job block, not the whole file: a whole-file grep would
# keep passing if the gate's assertion step were gutted while either string
# survived somewhere else in the workflow (a comment, another job's script).
# The gate's own rejection logic is the thing under test, so only its block
# counts as evidence for it.
check_gate_rejects_nonsuccess() {
  local file="$1"
  local block status=0
  block="$(job_block "$file" verify)"
  grep -qF '!= success' <<<"$block" || {
    printf 'verify job is missing a "!= success" check\n' >&2
    status=1
  }
  grep -qF 'at least one lane did not succeed' <<<"$block" || {
    printf 'verify job is missing the "at least one lane did not succeed" failure message\n' >&2
    status=1
  }
  return "$status"
}

# container-scan reads the .tmp/container-oci/*.tar archives that
# container-oci publishes -- the single cross-step data dependency in this
# workflow. Separate runners get separate checkouts and separate .tmp/, so
# splitting these two into different jobs would leave scan hard-failing on a
# missing tarball at runtime. This pins them to one job.
check_container_oci_scan_same_job() {
  local file="$1"
  local job scan_job="" block
  while IFS= read -r job; do
    block="$(job_block "$file" "$job")"
    if grep -qF 'make container-scan' <<<"$block"; then
      scan_job="$job"
      break
    fi
  done < <(list_jobs "$file")

  if [ -z "$scan_job" ]; then
    printf 'no job runs "make container-scan"\n' >&2
    return 1
  fi

  block="$(job_block "$file" "$scan_job")"
  grep -qF 'make container-oci' <<<"$block" || {
    printf 'job "%s" runs "make container-scan" without "make container-oci": scan consumes the .tmp/container-oci/*.tar archives oci publishes, so they must stay in one job\n' \
      "$scan_job" >&2
    return 1
  }
}

# CHAOS-3974: scripts/ci/test-shard.sh excludes isolated_packages from the
# round-robin race matrix on the promise that they run in their own
# dedicated job with their own timeout instead. Nothing else enforces that
# promise -- a job rename or deletion that forgot to update the isolation
# list would silently drop the isolated package from CI coverage entirely,
# the exact failure mode test-shard-closure.sh's runtime proof does not
# catch (it proves the union is total; it can't tell a genuinely-run job
# apart from an isolation list edited to match one that no longer exists).
## CHAOS-5977: the isolated set can be split across MORE than one job --
# race-devhealthschema runs `isolated-shared` (devhealthschema,
# internal/contextfabric) and race-devhealthfacts runs `isolated-dedicated`
# (devhealthfacts), because devhealthfacts is HEAVY and cannot safely share a
# `go test` invocation with another isolated package (see
# dedicated_isolated_packages in test-shard.sh). A single "first job wins"
# scan cannot prove total coverage across a split set -- it would stop
# looking the moment ONE matching job is found, even if that job covers only
# part of the isolated set. This unions every matching job's ACTUAL package
# selection
# (by really invoking the subcommand each job's own line calls, the same
# discipline test-shard-closure.sh uses for the round-robin shards) and
# requires the union to equal `test-shard.sh isolated` exactly.
check_isolated_devhealthschema_job() {
  local file="$1" isolated job block subcmd
  local -a matched_jobs=()
  local found_any=0
  isolated="$("$repo_root/scripts/ci/test-shard.sh" isolated)"
  if [ -z "$isolated" ]; then
    printf 'scripts/ci/test-shard.sh isolated printed nothing\n' >&2
    return 1
  fi

  local union_file
  union_file="$(mktemp)"

  while IFS= read -r job; do
    block="$(job_block "$file" "$job")"
    # Subcommand PLUS its optional package-basename argument (CHAOS-6342:
    # `isolated-dedicated <basename>` selects ONE dedicated package per job).
    subcmd="$(grep -oE 'test-shard\.sh[[:space:]]+isolated(-[a-z]+)?([[:space:]]+[a-z0-9]+)?' <<<"$block" | head -n1 | awk '{$1=""; sub(/^ /,""); print}' || true)"
    if [ -z "$subcmd" ]; then
      continue
    fi
    found_any=1
    matched_jobs+=("$job")

    if ! grep -qE 'GOTEST_TIMEOUT=|-timeout[= ]' <<<"$block"; then
      printf 'job "%s" runs the isolated package(s) without its own explicit timeout override\n' \
        "$job" >&2
      rm -f "$union_file"
      return 1
    fi

    # shellcheck disable=SC2086 # subcmd is "<sub> [basename]", split on purpose
    "$repo_root/scripts/ci/test-shard.sh" $subcmd | tr ' ' '\n' >>"$union_file"
  done < <(list_jobs "$file")

  if [ "$found_any" -eq 0 ]; then
    rm -f "$union_file"
    printf 'no job in %s invokes "scripts/ci/test-shard.sh isolated" to run the isolated package(s): %s\n' \
      "$file" "$isolated" >&2
    return 1
  fi

  local missing
  missing="$(comm -23 \
    <(printf '%s\n' "$isolated" | tr ' ' '\n' | grep -v '^$' | LC_ALL=C sort -u) \
    <(grep -v '^$' "$union_file" | LC_ALL=C sort -u))"
  rm -f "$union_file"
  if [ -n "$missing" ]; then
    printf 'these isolated package(s) are covered by no job in %s: %s\n' \
      "$file" "$(printf '%s' "$missing" | tr '\n' ' ')" >&2
    return 1
  fi

  printf 'isolated package(s) run across job(s) %s: %s\n' \
    "$(printf '%s,' "${matched_jobs[@]}" | sed 's/,$//')" "$isolated"
}

# A main push whose run gets cancelled leaves that commit with NO terminal
# verdict, which is invisible: the run simply is not there to read, and a lane
# watching its own landing waits on nothing. This fired for real on 2026-09-05
# (four consecutive main runs cancelled, 53 minutes without a verdict) because
# the concurrency group fell back to `github.ref`, so every main push shared
# one group.
#
# The fix pins the fallback to `github.sha` -- one group per main commit, which
# cannot collide. This check exists because the alternative shape people reach
# for first, `cancel-in-progress: false` on a ref-keyed group, LOOKS correct
# and is not: GitHub holds at most one PENDING run per group, so a third
# landing cancels the second while it waits. Reverting the fallback to
# `github.ref` therefore has to fail here whether cancellation is on or off.
check_main_runs_get_a_verdict() {
  local file="$1" block group
  block="$(awk '
    /^concurrency:/ { grab=1; print; next }
    grab && /^[^[:space:]#]/ { grab=0 }
    grab { print }
  ' "$file")"

  if [ -z "$block" ]; then
    printf 'no top-level concurrency: block in %s\n' "$file" >&2
    return 1
  fi

  group="$(printf '%s\n' "$block" | sed -n -E 's/^[[:space:]]*group:[[:space:]]*(.*)$/\1/p' | head -n1)"
  if [ -z "$group" ]; then
    printf 'concurrency: block has no group:\n' >&2
    return 1
  fi

  case "$group" in
    *github.sha*) ;;
    *)
      printf 'concurrency group does not key main pushes on github.sha, so every main push shares one group and a landing can cancel the previous main commit'"'"'s run, leaving that sha with no terminal verdict: %s\n' \
        "$group" >&2
      return 1
      ;;
  esac

  case "$group" in
    *github.ref*)
      printf 'concurrency group still falls back to github.ref; main pushes must be keyed per-sha: %s\n' "$group" >&2
      return 1
      ;;
  esac
}

# A label change must start no run of a workflow whose checks gate a merge. A
# run started by a label posts a fresh `verify` for the same head -- `skipped`
# when its jobs are gated off (that reads as passing, so a red pull request
# turns mergeable), failed when verify runs over skipped lanes -- and its
# concurrency group cancels the run in progress. ci-full.yml is the only
# workflow a label starts; it calls ci.yml and fullstack-acceptance.yml, whose
# groups take a `-ci-full` suffix so that call never cancels the pull
# request's own run.
# shellcheck disable=SC2016
ci_full_group_suffix='${{ github.event.action == '"'"'labeled'"'"' && '"'"'-ci-full'"'"' || '"'"''"'"' }}'
ci_full_caller_if='    if: github.event.label.name == '"'"'ci-full'"'"' && github.event.pull_request.draft'

on_block() {
  awk '/^("on"|on|'"'"'on'"'"'):[[:space:]]*$/ { in_on=1; next } in_on && /^[^[:space:]#]/ { in_on=0 } in_on { print }' "$1" \
    | sed '/^[[:space:]]*#/d;/^[[:space:]]*$/d'
}

check_no_label_trigger() {
  local file="$1" status=0 on group
  on="$(on_block "$file")"
  if grep -qE '(^|[^a-z_])(un)?labeled([^a-z_]|$)' <<<"$on"; then
    printf '%s: a label change starts this workflow; only ci-full.yml may trigger on labeled\n' "${file##*/}" >&2
    status=1
  fi
  if ! grep -qE '^  workflow_call:[[:space:]]*$' <<<"$on"; then
    printf '%s: no workflow_call trigger, so ci-full.yml cannot run it\n' "${file##*/}" >&2
    status=1
  fi
  group="$(awk '/^concurrency:/ { g=1; next } g && /^[^[:space:]#]/ { g=0 } g' "$file" \
    | sed -n -E 's/^[[:space:]]*group:[[:space:]]*(.*[^[:space:]])[[:space:]]*$/\1/p' | head -n1)"
  if [ "${group%"$ci_full_group_suffix"}" = "$group" ]; then
    printf '%s: concurrency group does not end with the -ci-full suffix, so a ci-full run would cancel the pull request run: %s\n' \
      "${file##*/}" "$group" >&2
    status=1
  fi
  return "$status"
}

check_ci_full_caller() {
  local file="$1" status=0 on job block uses callees=""
  on="$(on_block "$file")"
  if [ "$on" != $'  pull_request:\n    types: [labeled]' ]; then
    printf '%s: must trigger on pull_request labeled only, got:\n%s\n' "${file##*/}" "$on" >&2
    status=1
  fi
  if grep -qE '^concurrency:' "$file"; then
    printf '%s: carries a top-level concurrency group; a skipped label run must join no group\n' "${file##*/}" >&2
    status=1
  fi
  while IFS= read -r job; do
    [ -n "$job" ] || continue
    block="$(job_block "$file" "$job" | grep -vE '^[[:space:]]*#')"
    if ! grep -qxF "$ci_full_caller_if" <<<"$block" || [ "$(grep -cE '^    if:' <<<"$block")" -ne 1 ]; then
      printf '%s: job %s does not run only for the ci-full label on a draft\n' "${file##*/}" "$job" >&2
      status=1
    fi
    if ! grep -qE '^    name: ci-full( [A-Za-z0-9_-]+)?[[:space:]]*$' <<<"$block"; then
      printf '%s: job %s is not named ci-full[ <word>], so its checks could take a required check name\n' "${file##*/}" "$job" >&2
      status=1
    fi
    uses="$(sed -n -E 's/^    uses:[[:space:]]*(.*[^[:space:]])[[:space:]]*$/\1/p' <<<"$block")"
    callees="$callees$uses "
  done < <(list_jobs "$file")
  if [ "$callees" != './.github/workflows/ci.yml ./.github/workflows/fullstack-acceptance.yml ' ]; then
    printf '%s: jobs must call exactly ci.yml then fullstack-acceptance.yml, got: %s\n' "${file##*/}" "$callees" >&2
    status=1
  fi
  return "$status"
}

check_go_cache() {
  local file="$1"
  local status=0
  # CHAOS-13609: the self-hosted pool is retired; every job runs on a
  # GitHub-hosted label, so every setup-go step keeps the literal
  # `cache: true` (gomodcache alone keeps `cache: false`). A self-hosted label
  # fails here and in check_runner_sources.
  # Every setup-go step must carry its own cache input: setup-go defaults it
  # to true, so an omitted input is the pool regression with no text to check.
  local job
  while IFS= read -r job; do
    local block
    block="$(job_block "$file" "$job")"
    if grep -qE 'runs-on: *\[self-hosted' <<<"$block"; then
      printf 'job "%s" targets a self-hosted runner by label; the self-hosted pool is retired, use a GitHub-hosted label\n' \
        "$job" >&2
      status=1
    fi
    local steps caches
    steps="$(grep -cE 'uses: *actions/setup-go@' <<<"$block" || true)"
    [ "$steps" -gt 0 ] || continue
    caches="$(grep -cE '^ +cache:' <<<"$block" || true)"
    if [ "$caches" -ne "$steps" ]; then
      printf 'job "%s" has %s setup-go step(s) but %s cache input(s); setup-go caches by default\n' "$job" "$steps" "$caches" >&2
      status=1
    fi
    local cache_lines
    cache_lines="$(grep -E '^ +cache:' <<<"$block" || true)"
    if [ "$job" = gomodcache ]; then
      if grep -vqE '^ +cache: false$' <<<"$cache_lines"; then
        printf 'job "gomodcache" must keep setup-go cache: false; its own module cache is the go-modcache action, and a second saver would put a partial set back under the shared key\n' >&2
        status=1
      fi
    elif grep -vqE '^ +cache: true$' <<<"$cache_lines"; then
      printf 'job "%s" runs hosted only, but its setup-go cache is not true\n' "$job" >&2
      status=1
    fi
  done < <(list_jobs "$file")
  if ! grep -q 'cache: true' "$file"; then
    printf 'no setup-go step has cache: true\n' >&2
    status=1
  fi
  return "$status"
}

# Both `race` and `unit` shard their suite with scripts/ci/test-shard.sh, so
# both can drift the same way: a matrix whose indices no longer match the
# `total` the script is invoked with runs a partition that is not a partition,
# and every job still reports success. The check is written once and applied
# to each sharded job by name.
#
# CHAOS-7282: an optional third argument names how many EXTRA matrix indices
# the job carries beyond `total` -- the unit matrix's dedicated legs, which
# test-shard.sh serves at indices total+1..total+N. The matrix must then be
# exactly 1..total+N, so a dedicated leg deleted from the matrix (its package
# silently running nowhere) fails here as well as in test-shard-closure.sh.
check_shard_agreement() {
  local file="$1" job="$2" extra="${3:-0}"
  local block shard_line shard_inside shard_count shard_call total
  block="$(job_block "$file" "$job")"

  shard_line="$(printf '%s\n' "$block" | grep -E 'shard: *\[' | head -n1 || true)"
  if [ -z "$shard_line" ]; then
    printf '%s job has no "shard: [...]" matrix\n' "$job" >&2
    return 1
  fi
  shard_inside="$(printf '%s' "$shard_line" | sed -E 's/.*\[([^]]*)\].*/\1/')"
  shard_count="$(printf '%s' "$shard_inside" | awk -F',' '{print NF}')"

  shard_call="$(printf '%s\n' "$block" | grep -E '^[[:space:]]*[a-z_]+="?\$\(scripts/ci/test-shard\.sh' | head -n1 || true)"
  if [ -z "$shard_call" ]; then
    printf '%s job does not invoke scripts/ci/test-shard.sh\n' "$job" >&2
    return 1
  fi
  total="$(printf '%s\n' "$shard_call" | grep -oE '[0-9]+' | tail -n1 || true)"

  if [ -z "$total" ] || [ "$shard_count" != "$((total + extra))" ]; then
    printf '%s matrix has %s shard(s) but test-shard.sh is called with total=%s (+%s dedicated leg(s))\n' \
      "$job" "$shard_count" "${total:-<none>}" "$extra" >&2
    return 1
  fi

  # Counting entries is not enough: `shard: [1, 2, 3, 3]` has four entries and
  # would satisfy a count check while running shard 3 twice and shard 4 never,
  # silently dropping that shard's packages from the suite with every job
  # still green. Require the matrix to be exactly the set 1..total.
  local expected actual
  expected="$(seq 1 "$((total + extra))" | LC_ALL=C sort)"
  actual="$(printf '%s' "$shard_inside" | tr ',' '\n' | tr -d '[:blank:]' | grep -v '^$' | LC_ALL=C sort)"
  if [ "$expected" != "$actual" ]; then
    printf '%s matrix indices must be exactly 1..%s, got: %s\n' \
      "$job" "$((total + extra))" "$(printf '%s' "$shard_inside" | tr -d '[:space:]')" >&2
    return 1
  fi
}

check_race_shard_agreement() {
  check_shard_agreement "$1" race
}

# `unit` is the non-race coverage suite. It must shard with --with-isolated:
# scripts/ci/test-shard.sh's default form EXCLUDES the isolated package(s),
# which exist only because their declaration walk is expensive under -race.
# The unsharded `./...` this matrix replaced covered them, and no other
# non-race job does, so a unit matrix on the default form would drop them
# from the coverage suite while staying green -- and test-shard-closure.sh's
# runtime union check would agree with it, because it reads the shape out of
# this same invocation.
check_unit_shard_agreement() {
  local file="$1" block shard_call dedicated
  dedicated="$("$repo_root/scripts/ci/test-shard.sh" --print-unit-dedicated-packages | wc -w | tr -d ' ')"
  dedicated=$((dedicated + $("$repo_root/scripts/ci/test-shard.sh" --print-unit-split-packages | wc -w | tr -d ' ')))
  check_shard_agreement "$file" unit "$dedicated" || return 1

  block="$(job_block "$file" unit)"
  shard_call="$(printf '%s\n' "$block" | grep -E '^[[:space:]]*[a-z_]+="?\$\(scripts/ci/test-shard\.sh' | head -n1 || true)"
  case "$shard_call" in
    *--with-isolated*) ;;
    *)
      printf 'unit job shards with test-shard.sh but without --with-isolated, so the isolated package(s) would run in no non-race job: %s\n' \
        "${shard_call:-<no invocation>}" >&2
      return 1
      ;;
  esac
}

# CHAOS-3895: the `unit` shards do not publish `go-coverage` / `go-junit`
# themselves (a matrix job uploading under one name collides across its own
# legs). Each uploads an intermediate go-unit-shard-<i>, and the `verify` job
# merges them with ci/mergetestreports and publishes the two names (CHAOS-9877:
# the merge was its own `reports` job; one job less is one queue wait less). Every link
# of that chain is a bare string no compiler reads, and each way of breaking one
# leaves the run green:
#   - the merge steps deleted, or verify not needing `unit`: no merged report.
#   - -expect disagreeing with the unit matrix: a matrix that shrank while
#     -expect stayed put fails at run time only as a "missing shard"; this
#     check names the real cause, and catches a -expect edited alone.
#   - the published names drifting: `go-coverage` and `go-junit` are the
#     artifact contract, so a rename is a contract change, not a refactor.
#   - the intermediate name or its file list drifting from what the merge tool
#     reads (its shardArtifactPrefix; cover.out, junit.xml, go-test.json).
#   - `if: !cancelled()` lost: the merged JUnit is then not published in
#     exactly the run where it is needed, the one with a failing shard.
check_reports_job() {
  local file="$1" status=0
  local reports_block unit_block prefix matrix_line matrix_count sub call expect want
  if ! list_jobs "$file" | grep -qx verify; then
    printf 'no verify job: the unit shards reports are never merged into go-coverage or go-junit\n' >&2
    return 1
  fi
  reports_block="$(job_block "$file" verify)"
  unit_block="$(job_block "$file" unit)"

  prefix="$(grep -oE 'shardArtifactPrefix = "[^"]+"' "$repo_root/ci/mergetestreports/main.go" | head -n1 | sed -E 's/.*"([^"]+)"/\1/' || true)"
  if [ -z "$prefix" ]; then
    printf 'cannot read shardArtifactPrefix from ci/mergetestreports/main.go\n' >&2
    return 1
  fi

  if ! list_needs <<<"$reports_block" | grep -qx unit; then
    printf 'verify does not need unit, so its merge could run before the shards have uploaded\n' >&2
    status=1
  fi
  if ! grep -qE '^ {4}if: .*!cancelled\(\)' <<<"$reports_block"; then
    printf 'reports has no if: condition with !cancelled(): a failing unit shard would then skip the merged JUnit that shows what failed\n' >&2
    status=1
  fi

  matrix_line="$(grep -E 'shard: *\[' <<<"$unit_block" | head -n1 || true)"
  matrix_count="$(printf '%s' "$matrix_line" | sed -E 's/.*\[([^]]*)\].*/\1/' | awk -F',' '{print NF}')"
  if [ -z "$matrix_line" ]; then
    printf 'unit job has no shard matrix to size the reports job'"'"'s -expect against\n' >&2
    return 1
  fi
  for sub in junit coverage failures crosscheck; do
    call="$(grep -E "mergetestreports $sub( |\$)" <<<"$reports_block" | head -n1 || true)"
    if [ -z "$call" ]; then
      printf 'reports never runs mergetestreports %s\n' "$sub" >&2
      status=1
      continue
    fi
    expect="$(grep -oE -- '-expect [0-9]+' <<<"$call" | awk '{print $2}' | head -n1 || true)"
    if [ "$expect" != "$matrix_count" ]; then
      printf 'reports runs mergetestreports %s with -expect %s but the unit matrix has %s shard(s)\n' \
        "$sub" "${expect:-<none>}" "$matrix_count" >&2
      status=1
    fi
  done

  # The behaviour check reads what `failures` wrote: the two must name the same file.
  if ! grep -qE 'mergetestreports failures .*-report \.tmp/coverage/failures\.json' <<<"$reports_block" \
     || ! grep -qE 'mergetestreports crosscheck .*-failures \.tmp/coverage/failures\.json' <<<"$reports_block"; then
    printf 'reports: failures must write -report .tmp/coverage/failures.json and crosscheck must read it with -failures\n' >&2
    status=1
  fi
  for want in go-coverage go-junit; do
    if ! grep -qE "^ {10}name: $want *\$" <<<"$reports_block"; then
      printf 'reports does not publish an artifact named exactly %s\n' "$want" >&2
      status=1
    fi
    if grep -qE "^ {10}name: $want *\$" <<<"$unit_block"; then
      printf 'the unit matrix uploads an artifact named %s from every leg; that name belongs to the merged report\n' "$want" >&2
      status=1
    fi
  done

  if ! grep -qE "^ {10}name: ${prefix}\\\$\\{\\{ matrix\\.shard \\}\\} *\$" <<<"$unit_block"; then
    printf 'unit does not upload its intermediate artifact as %s followed by the matrix shard index (the prefix ci/mergetestreports reads)\n' "$prefix" >&2
    status=1
  fi
  for want in cover.out junit.xml go-test.json; do
    if ! grep -qE "^ {12}\\.tmp/coverage/${want//./\\.} *\$" <<<"$unit_block"; then
      printf 'unit'"'"'s intermediate artifact does not carry .tmp/coverage/%s, which the merge reads\n' "$want" >&2
      status=1
    fi
  done
  if ! grep -qF "pattern: ${prefix}*" <<<"$reports_block"; then
    printf 'reports does not download pattern %s*\n' "$prefix" >&2
    status=1
  fi
  if grep -qE 'merge-multiple: *true' <<<"$reports_block"; then
    printf 'reports downloads with merge-multiple: true, which flattens the per-shard directories the merge tool requires\n' >&2
    status=1
  fi
  return "$status"
}

# The endpoint-profile contract gate is the one CI step that runs the
# real-tree auth-surface proof, and the proof's own fail-closed branch keys
# on the ACR_CONTRACT_GATE marker this step sets. That makes deleting or
# gutting the step invisible at runtime: with no step, nothing sets the
# marker, so the proof skips with a reason nobody reads and every job stays
# green while guardrail G-1 goes unenforced.
#
# The runtime guard proves the inputs ARRIVED where the gate runs. This
# check proves the step still EXISTS and still supplies all four values.
# Neither closes the class alone -- that is the whole reason both exist.
check_endpoint_profile_gate_step() {
  local file="$1" block
  block="$(awk '
    /Verify endpoint-profile inventory against the pinned ops contract/ { grab=1 }
    grab && /^      - / && !/Verify endpoint-profile inventory/ { grab=0 }
    grab { print }
  ' "$file")"

  if [ -z "$block" ]; then
    printf 'no "Verify endpoint-profile inventory against the pinned ops contract" step found in %s -- guardrail G-1 would go unenforced with every job green\n' "$file" >&2
    return 1
  fi

  local key
  for key in ACR_ENDPOINT_PROFILE_SCHEMA ACR_CREDENTIAL_CLASSES ACR_CREDENTIAL_CLASSES_SCHEMA; do
    if ! grep -q "$key:" <<<"$block"; then
      printf 'the endpoint-profile gate step does not set %s -- the gate cannot validate an input it is not given\n' "$key" >&2
      return 1
    fi
  done

  if ! grep -q 'ACR_CONTRACT_GATE: required' <<<"$block"; then
    printf 'the endpoint-profile gate step does not set ACR_CONTRACT_GATE: required -- without it the real-tree proof SKIPS instead of failing when its inputs are missing\n' >&2
    return 1
  fi

  if ! grep -q 'go test ./ci/checkendpointprofiles/' <<<"$block"; then
    printf 'the endpoint-profile gate step does not run go test ./ci/checkendpointprofiles/ -- it sets the environment for a proof it never invokes\n' >&2
    return 1
  fi

  # Running the gate is not enough: its FAILURE has to reach the job.
  # Merge-gate round 4 (EXECUTED): with only the text check above,
  # `go test ./ci/checkendpointprofiles/... || true` made a failing contract
  # gate exit 0 and this script still printed both PASS lines. Asserting the
  # command is PRESENT is not asserting the property HOLDS.
  if printf '%s' "$block" | grep -Eq '\|\|[[:space:]]*true|continue-on-error:[[:space:]]*true|;[[:space:]]*exit[[:space:]]+0|\|\|[[:space:]]*:'; then
    printf 'the endpoint-profile gate step swallows its own failure (|| true, continue-on-error, or an unconditional exit 0) -- a failing gate would leave the job green\n' >&2
    return 1
  fi
}

# The wrong-credential-class matrix skips wherever ACR_CONTRACT_GATE is not
# set, so a deleted, unwired or swallowed step leaves every job green with
# the matrix never run. This proves the step exists in the contract-gate job
# with both pinned inputs, the marker and the go test, and cannot swallow it.
check_wrong_class_gate_step() {
  local file="$1" block
  block="$(awk '
    /Run the wrong-credential-class matrix against the pinned ops contract/ { grab=1 }
    grab && /^      - / && !/Run the wrong-credential-class matrix/ { grab=0 }
    grab { print }
  ' "$file")"

  if [ -z "$block" ]; then
    printf 'no "Run the wrong-credential-class matrix against the pinned ops contract" step found in %s -- the matrix would skip with every job green\n' "$file" >&2
    return 1
  fi

  local key
  for key in ACR_ENDPOINT_PROFILE_SCHEMA ACR_CREDENTIAL_CLASSES; do
    if ! grep -q "$key: \${{ github.workspace }}/.ops-contract/" <<<"$block"; then
      printf 'the wrong-class matrix step does not set %s to the pinned ops checkout\n' "$key" >&2
      return 1
    fi
  done

  if ! grep -q 'ACR_CONTRACT_GATE: required' <<<"$block"; then
    printf 'the wrong-class matrix step does not set ACR_CONTRACT_GATE: required -- a missing input would SKIP the matrix instead of failing it\n' >&2
    return 1
  fi

  if ! grep -qF "run: go test -count=1 -v -run '^TestWrongClassGate' ./internal/api/" <<<"$block"; then
    printf 'the wrong-class matrix step does not run go test -count=1 -v -run '"'"'^TestWrongClassGate'"'"' ./internal/api/\n' >&2
    return 1
  fi

  if printf '%s' "$block" | grep -Eq '\|\|[[:space:]]*true|continue-on-error:[[:space:]]*true|;[[:space:]]*exit[[:space:]]+0|\|\|[[:space:]]*:'; then
    printf 'the wrong-class matrix step swallows its own failure (|| true, continue-on-error, or an unconditional exit 0)\n' >&2
    return 1
  fi
}

# ops' credential-classes.schema.json $refs jsonschema/endpoint-auth-profile
# .v1.schema.json. The gate compiles the schema from the files the sparse
# checkout delivers, so a list that carries the schema but not the file it
# references turns the next ops re-pin into a resolve failure that every
# earlier run hid (the pin predates the $ref).
check_ops_contract_sparse_list_carries_referenced_schemas() {
  local file="$1" block
  block="$(awk '
    /path: \.ops-contract/ { grab=1 }
    grab && /sparse-checkout: \|/ { inlist=1; next }
    inlist && /sparse-checkout-cone-mode/ { exit }
    inlist { print }
  ' "$file")"
  if [ -z "$block" ]; then
    printf 'no sparse-checkout list found for the ops-contract checkout in %s\n' "$file" >&2
    return 1
  fi
  local want
  for want in contracts/auth/v1/credential-classes.schema.json contracts/auth/v1/jsonschema/endpoint-auth-profile.v1.schema.json contracts/auth/v1/jsonschema/principal.v1.schema.json contracts/auth/v1/endpoint-profile.schema.json; do
    if ! grep -qxF "            $want" <<<"$block"; then
      printf 'the ops-contract sparse-checkout list does not carry %s -- the credential-classes schema references it, so the next ops re-pin fails to resolve\n' "$want" >&2
      return 1
    fi
  done
}

# workflow_step_block prints the lines of the one step named $3 in job $2 of
# workflow $1 (the step's "- name:" line and everything up to the next step).
workflow_step_block() {
  awk -v job="$2" -v name="      - name: $3" '
    /^  [A-Za-z0-9_-]+:[[:space:]]*$/ { current = $1; sub(/:$/, "", current); grab = 0; next }
    /^      - / { grab = (current == job && $0 == name) }
    grab { print }
  ' "$1"
}

# check_job_unconditional refuses a job-level continue-on-error on job $2, and a
# job-level if other than the single gate $3 (empty: none): either makes the job,
# and the steps the guard pins, a no-op or a green failure. A renamed or
# removed job is refused by check_named_step, which looks the step up inside it.
check_job_unconditional() {
  local file="$1" job="$2" allowed="$3" keys
  keys="$(awk -v header="  $job:" '
    /^  [A-Za-z0-9_-]+:[[:space:]]*$/ { grab = ($0 == header); next }
    grab && /^    (if|continue-on-error):/ { print }
  ' "$file")"
  if [ -n "$allowed" ]; then
    keys="$(grep -vxF "    if: $allowed" <<<"$keys" || true)"
  fi
  if [ -n "$keys" ]; then
    printf 'job %s must run unconditionally and fail on failure (found: %s)\n' "$job" "$keys" >&2
    return 1
  fi
}

# check_named_step requires the step $3 in job $2 to be one step whose only
# content, after its name line, is a run line equal to $4: nothing can append a
# status swallower, a condition, a wrapper or a continue-on-error to it, and a
# second step of the same name adds its own lines to the body and fails.
check_named_step() {
  local file="$1" job="$2" name="$3" run="$4" block body
  block="$(workflow_step_block "$file" "$job" "$name")"
  body="$(grep -vE '^[[:space:]]*(#.*)?$' <<<"$block" | tail -n +2)"
  if [ "$body" != "        run: $run" ]; then
    printf 'step "%s" in job %s must be one step whose only line after its name is "run: %s" (found: %s)\n' "$name" "$job" "$run" "$body" >&2
    return 1
  fi
}

# The vendored copy of the ops-owned acr credential lifecycle event contract
# is only a pin check if the sparse list delivers the pinned files and a step
# diffs them against the vendored tree; a deleted step or path leaves the copy
# unchecked with every job green.
check_vendored_lifecycle_contract_wiring() {
  local file="$1" block
  block="$(awk '
    /path: \.ops-contract/ { grab=1 }
    grab && /sparse-checkout: \|/ { inlist=1; next }
    inlist && /sparse-checkout-cone-mode/ { exit }
    inlist { print }
  ' "$file")"
  local want
  for want in contracts/auth/v1/jsonschema/acr-credential-lifecycle-event.v1.schema.json contracts/auth/v1/examples/acr-credential-lifecycle-event/; do
    if ! grep -qxF "            $want" <<<"$block"; then
      printf 'the ops-contract sparse list does not carry %s -- the vendored lifecycle contract would be compared with nothing\n' "$want" >&2
      return 1
    fi
  done
  check_job_unconditional "$file" contracts "needs.plan.outputs.heavy == 'true'" || return 1
  check_job_unconditional "$file" scripts "" || return 1
  check_named_step "$file" contracts 'Verify the vendored lifecycle contract against the pinned ops contract' 'scripts/ci/check-vendored-ops-contract.sh .ops-contract' || return 1
  check_named_step "$file" scripts 'Verify the vendored ops contract check' 'scripts/ci/test-vendored-ops-contract.sh' || return 1
}

# A pin that accepts a branch name is not a pin: the sparse checkout would
# follow ops's moving default branch with no acr commit recording it. The
# workflow must reject the shape BEFORE resolving the ref.
check_pin_requires_full_sha() {
  local file="$1" block
  # Anchored to the pin-validation STEP, not grepped from the whole document.
  # Merge-gate round 4 (EXECUTED): a document-wide grep was satisfied by a
  # decoy `# [0-9a-f]{40}` comment while the real command was loosened to
  # `^[a-z0-9]+$`, so the pin check passed and `main` in ci/ops-contract.pin
  # would have been accepted, fetched and checked out. The regex has to be
  # where the validation happens.
  block="$(awk '
    /Verify the pin names an immutable commit/ { grab=1 }
    grab && /^      - name: / && !/Verify the pin names an immutable commit/ { grab=0 }
    grab { print }
  ' "$file")"

  if [ -z "$block" ]; then
    printf 'no pin-shape validation step ("Verify the pin names an immutable commit") found in %s\n' "$file" >&2
    return 1
  fi
  # Strip comments so a decoy in a comment cannot satisfy the check.
  local stripped
  stripped="$(printf '%s' "$block" | sed 's/#.*$//')"
  if ! grep -qF '[0-9a-f]{40}' <<<"$stripped"; then
    printf 'the pin-validation step does not require a full 40-hex commit SHA in its own command (a comment does not count) -- a branch name would resolve and silently float\n' >&2
    return 1
  fi
}

# Enforcing the pin's SHAPE is worthless if the checkout does not USE it.
# Merge-gate round 3 (EXECUTED): check_pin_requires_full_sha only greps the
# workflow for the regex, so changing the sparse-checkout ref to `main` left
# BOTH workflow-contract PASS lines intact while CI would have validated
# against ops's moving default branch. The pin was enforced and bypassed at
# the same time.
#
# That is the same mistake as the check above it: keying on the presence of
# the guard rather than on the property the guard exists to deliver. Bind the
# ref to the validated pin output explicitly.
check_pin_binds_checkout_ref() {
  local file="$1" block
  block="$(awk '
    /repository: full-chaos\/dev-health-ops/ { grab=1 }
    grab && /^      - / { grab=0 }
    grab { print }
  ' "$file")"

  if [ -z "$block" ]; then
    printf 'no checkout step for full-chaos/dev-health-ops found in %s\n' "$file" >&2
    return 1
  fi
  # SC2016 is exactly what we want here: `${{ ... }}` is a GitHub Actions
  # expression that must be matched LITERALLY in the workflow text. Expanding
  # it in the shell would compare against an empty string and the check would
  # pass on any workflow at all -- the same "guard present but property not
  # held" failure this function exists to catch.
  # shellcheck disable=SC2016
  if ! grep -qF 'ref: ${{ steps.ops-pin.outputs.sha }}' <<<"$block"; then
    # shellcheck disable=SC2016
    printf 'the ops-contract checkout does not use the validated pin (expected ref: ${{ steps.ops-pin.outputs.sha }}) -- the full-SHA check would pass while CI followed a floating ref\n' >&2
    return 1
  fi
}


# CHAOS-5584: the race matrix job and its isolated-scope twin both die on
# `ubuntu-latest`'s 4 vCPU/~16 GB when a ClickHouse testcontainer OOMs under
# `go test -p 4 -race` (chris: "it needs more memory and cpu"). The fix moves
# both jobs to a CI_RACE_RUNNER repo variable with a hosted fallback -- but a
# hardcoded label creeping back in (a revert, a copy-paste onto a new race
# job) silently drops back to the runner that OOMs, with every other check
# in this file still green. This check requires BOTH race jobs to read the
# variable, with the documented `vars.X || 'default'` fallback form, never a
# bare literal.
check_race_runner_uses_variable() {
  # CHAOS-13609: the self-hosted pool is retired (the CI_RACE_RUNNER variable
  # is deleted). Every race-family job runs on the literal ubuntu-latest and
  # names no CI_RACE_RUNNER; the five named jobs must exist.
  local file="$1" job status=0 block
  for job in race race-devhealthschema race-devhealthfacts race-devhealthfacts-heavy race-devhealthsource-heavy; do
    [ -n "$(job_block "$file" "$job")" ] || { printf 'no top-level "%s" job found in %s\n' "$job" "$file" >&2; status=1; }
  done
  while IFS= read -r job; do
    case "$job" in race|race-*) ;; *) continue ;; esac
    block="$(job_block "$file" "$job")"
    if ! grep -qxF '    runs-on: ubuntu-latest' <<<"$block" || grep -qiE '^ +runs-on:.*CI_RACE_RUNNER' <<<"$block"; then
      printf 'job "%s" must run on ubuntu-latest: the self-hosted pool is retired\n' "$job" >&2
      status=1
    fi
    if grep -qE '^    continue-on-error:' <<<"$block"; then
      printf 'job "%s" carries a job-level continue-on-error: a failed race step would leave the job green\n' "$job" >&2
      status=1
    fi
  done < <(list_jobs "$file")
  return "$status"
}

# workflow_files <dir>: every .yml or .yaml file in <dir>, dotfiles and any
# case of the extension included.
workflow_files() {
  find "$1" -maxdepth 1 -type f \( -iname '*.yml' -o -iname '*.yaml' \) | LC_ALL=C sort
}

# The first-stage jobs (plan, mirror-preflight, lint) gate every
# race leg: on a hosted runner they wait behind the hosted queue while the
# CI_RACE_RUNNER pool idles. They read the same variable with the same hosted
# fallback, so the variable stays the one kill switch for all of them. The
# scripts job stays hosted: the pool image carries no shellcheck.
check_routed_jobs_fork_guarded() {
  # CHAOS-13609: the self-hosted pool is retired. No line outside a
  # whole-line comment names CI_RACE_RUNNER, in any form (a runs-on, a matrix
  # value, a job output, any case), in this workflow or any workflow beside
  # it: the repository is public, and a fork pull request routed to a
  # self-hosted runner would run untrusted code on that host.
  local file="$1" status=0 line other
  while IFS= read -r line; do
    printf 'a line names CI_RACE_RUNNER; the self-hosted pool is retired: %s\n' "$line" >&2
    status=1
  done < <(grep -iF 'CI_RACE_RUNNER' "$file" | grep -vE '^[[:space:]]*#')
  while IFS= read -r other; do
    if [ "$other" -ef "$file" ]; then
      continue
    fi
    if grep -iF 'CI_RACE_RUNNER' "$other" | grep -vE '^[[:space:]]*#' | grep -q .; then
      printf 'workflow %s names CI_RACE_RUNNER; the self-hosted pool is retired\n' "$other" >&2
      status=1
    fi
  done < <(workflow_files "$(dirname "$file")")
  return "$status"
}

check_routed_workflow_triggers() {
  # The fork guard trusts every event that is not pull_request. A workflow
  # that routes to the pool may therefore be triggered only by pull_request
  # and by a push to main; a new trigger (pull_request_target,
  # workflow_dispatch, issue_comment, a wider push) needs its own guard first.
  local file="$1" on events status=0
  grep -qE '^ *runs-on:.*CI_RACE_RUNNER' "$file" || return 0
  on="$(awk '/^("on"|on|'"'"'on'"'"'):[[:space:]]*$/ { in_on=1; next } in_on && /^[^[:space:]#]/ { in_on=0 } in_on { print }' "$file" | sed '/^[[:space:]]*#/d;/^[[:space:]]*$/d')"
  if [ -z "$on" ]; then
    printf 'workflow %s routes to CI_RACE_RUNNER but has no block-form "on:" trigger map\n' "$file" >&2
    return 1
  fi
  events="$(grep -E '^  [^[:space:]]' <<<"$on" | sed -E 's/^  ([^:]+):.*/\1/' | sort | tr '\n' ' ')"
  if [ "$events" != "pull_request push " ]; then
    printf 'workflow %s routes to CI_RACE_RUNNER and is triggered by [%s]; only pull_request and push to main are covered by the fork guard\n' "$file" "$events" >&2
    status=1
  fi
  if [ "$(awk '/^  push:/ { in_push=1; next } in_push && /^  [^[:space:]]/ { in_push=0 } in_push { print }' <<<"$on")" != "    branches: [main]" ]; then
    printf 'workflow %s routes to CI_RACE_RUNNER and its push trigger is not exactly "branches: [main]"\n' "$file" >&2
    status=1
  fi
  # A pull_request filter other than types (branches, paths, paths-ignore)
  # can stop the workflow, and the contract with it, from running at all.
  local pr_keys
  pr_keys="$(awk '/^  pull_request:/ { in_pr=1; next } in_pr && /^  [^[:space:]]/ { in_pr=0 } in_pr && /^    [^[:space:]]/ { print }' <<<"$on" | sed -E 's/^    ([^:]+):.*/\1/' | sort -u | tr '\n' ' ')"
  if [ -n "$pr_keys" ] && [ "$pr_keys" != "types " ]; then
    printf 'workflow %s routes to CI_RACE_RUNNER and its pull_request trigger carries filters [%s]; only types is allowed\n' "$file" "$pr_keys" >&2
    status=1
  fi
  return "$status"
}

# GitHub-hosted runner labels. A self-hosted runner always carries the
# self-hosted label and an ARC scale set its own name; neither matches.
hosted_label_re='^(ubuntu-(latest|slim|[0-9]{2}\.[0-9]{2})(-arm)?|macos-(latest|[0-9]{2})(-(large|xlarge|intel))?|windows-(latest|[0-9]{4}|11-arm))$'

# hosted_label <scalar>: the scalar, without a trailing comment and one pair
# of quotes, is a GitHub-hosted label.
hosted_label() {
  local v
  v="$(sed -E 's/[[:space:]]+#.*$//; s/^[[:space:]]+//; s/[[:space:]]+$//' <<<"$1")"
  if [[ "$v" =~ ^\"(.*)\"$ ]] || [[ "$v" =~ ^\'(.*)\'$ ]]; then
    v="${BASH_REMATCH[1]}"
  fi
  [[ "$v" =~ $hosted_label_re ]]
}

# workflow_shape_errors <file>: prints one line for each shape that would let
# a job key escape the line-based reads below: a jobs key that is not a bare
# block map, a job header that is quoted or carries an inline value (a flow
# map, an alias), a job body not at indent 4, or a job key at indent 4 that is
# not a bare name (quoted, escaped, a merge key). After jobs, a column-0 line
# must be a workflow key.
workflow_shape_errors() {
  awk '
    function ind(s) { match(s, /^ */); return RLENGTH }
    /^[[:space:]]*(#|$)/ { next }
    {
      i = ind($0)
      if (i == 0) {
        in_jobs = 0
        if (n && $0 !~ /^(name|run-name|["'"'"']?on["'"'"']?|permissions|env|defaults|concurrency|jobs)[[:space:]]*:/) print NR ": a column-0 line after jobs is not a workflow key (a continued scalar or flow collection would hide the jobs after it)"
        if ($0 ~ /^["'"'"']?jobs["'"'"']?[[:space:]]*:/) {
          if ($0 ~ /^jobs:[[:space:]]*(#.*)?$/) { in_jobs = 1; n++ }
          else print NR ": jobs is not a bare block map"
        }
        next
      }
      if (!in_jobs) next
      if (i == 2) {
        if ($0 !~ /^  [A-Za-z0-9_-]+:[[:space:]]*(#.*)?$/) print NR ": job header is not a bare name with a block body"
        body = 1
        next
      }
      if (body && i != 4) print NR ": job body does not start at indent 4"
      body = 0
      if (i < 4) print NR ": line at indent " i " inside jobs"
      if (i == 4 && $0 !~ /^    - / && $0 !~ /^    [A-Za-z0-9_-]+:([[:space:]]|$)/) print NR ": job key is not a bare name"
    }
    END { if (n != 1) print "the file has " n + 0 " bare jobs keys" }
  ' "$1"
}

# matrix_values <key>: reads a job strategy block on stdin and prints every
# value the matrix gives <key>: a block scalar, each item of a flow or block
# list, each flow-map entry (include and exclude entries too). A shape it
# cannot read prints <unparsed>, which no hosted label matches. Keys match in
# any case, as GitHub expressions do.
matrix_values() {
  awk -v key="$1" '
    function ind(s) { match(s, /^ */); return RLENGTH }
    function emit(v) { gsub(/^[[:space:]]+|[[:space:]]+$/, "", v); print v }
    { L[NR] = $0 }
    END {
      key = tolower(key)
      pat = "(^|[[:space:]{,])(-[[:space:]]+)?[\"'"'"']?" key "[\"'"'"']?[[:space:]]*:"
      for (i = 1; i <= NR; i++) {
        s = L[i]; done = ""
        while (match(tolower(s), pat)) {
          m = substr(s, RSTART, RLENGTH); k = m
          sub(/^[[:space:]{,]?(-[[:space:]]+)?/, "", k)
          kc = length(done) + RSTART - 1 + length(m) - length(k)
          done = done substr(s, 1, RSTART + RLENGTH - 1)
          rest = substr(s, RSTART + RLENGTH)
          sub(/^[[:space:]]+/, "", rest)
          opens = gsub(/\{/, "{", done); closes = gsub(/\}/, "}", done)
          if (rest ~ /^\[/) {
            e = index(rest, "]")
            if (!e) { emit("<unparsed>"); break }
            n = split(substr(rest, 2, e - 2), items, ",")
            for (x = 1; x <= n; x++) emit(items[x])
            done = done substr(rest, 1, e); s = substr(rest, e + 1)
          } else if (opens > closes) {
            if (match(rest, /[,}]/)) { emit(substr(rest, 1, RSTART - 1)); done = done substr(rest, 1, RSTART - 1); s = substr(rest, RSTART) }
            else { emit(rest); break }
          } else {
            sub(/[[:space:]]+#.*$/, "", rest)
            if (rest !~ /^[[:space:]]*$/) { emit(rest); break }
            for (j = i + 1; j <= NR; j++) {
              if (L[j] ~ /^[[:space:]]*(#|$)/) continue
              ij = ind(L[j])
              if (ij < kc || (ij == kc && L[j] !~ /^ *- /)) break
              if (L[j] ~ /^ *- /) { v = L[j]; sub(/^ *- */, "", v); sub(/[[:space:]]+#.*$/, "", v); emit(v) }
              else emit("<unparsed>")
            }
            break
          }
        }
      }
    }
  '
}

# check_runner_sources: in this workflow and every workflow beside it,
# whatever its triggers and whether or not it names CI_RACE_RUNNER, a job
# runs on one GitHub-hosted label (quoted or not) (CHAOS-13609: the
# fork-guarded pool line is retired), or on ${{ matrix.<key> }} where every value the matrix
# gives <key> is a GitHub-hosted label. A list, a group/labels map, a folded
# label, any other expression, self-hosted or a pool label fails. A job that
# calls a reusable workflow calls one in this directory, which this check
# reads too. The vars context is never indexed by a computed name. Together
# with check_routed_jobs_fork_guarded this leaves no runs-on that reaches a
# self-hosted runner without the fork guard.
check_runner_sources() {
  local file="$1" wf job block rec deeper line value key strategy shape v n status=0 wfs
  mapfile -t wfs < <(workflow_files "$(dirname "$file")")
  for wf in "$file" "${wfs[@]}"; do
    if [ ! -f "$wf" ] || { [ "$wf" != "$file" ] && [ "$wf" -ef "$file" ]; }; then
      continue
    fi
    if grep -vE '^[[:space:]]*#' "$wf" | grep -qiE 'vars[[:space:]]*\['; then
      printf 'workflow %s indexes the vars context by a computed name\n' "$wf" >&2
      status=1
    fi
    shape="$(workflow_shape_errors "$wf")"
    if [ -n "$shape" ]; then
      printf 'workflow %s has a shape the runner check cannot read:\n%s\n' "$wf" "$shape" >&2
      status=1
    fi
    while IFS= read -r job; do
      block="$(job_block "$wf" "$job")"
      while IFS= read -r line; do
        value="$(sed -E 's/^    uses:[[:space:]]*//; s/[[:space:]]+#.*$//; s/[[:space:]]+$//; s/^"(.*)"$/\1/; s/^'"'"'(.*)'"'"'$/\1/' <<<"$line")"
        if [[ "$value" =~ ^\./\.github/workflows/([A-Za-z0-9._-]+\.ya?ml)$ ]] && [ -f "$(dirname "$wf")/${BASH_REMATCH[1]}" ]; then
          continue
        fi
        printf 'job "%s" in %s calls workflow "%s": only a workflow beside it, which this check reads, may be called\n' "$job" "$wf" "$value" >&2
        status=1
      done < <(grep -E '^    uses:' <<<"$block")
      while IFS= read -r rec; do
        deeper="${rec%%$'\t'*}"
        line="${rec#*$'\t'}"
        value="$(sed -E 's/^[[:space:]]*runs-on:[[:space:]]*//; s/[[:space:]]+#.*$//; s/[[:space:]]+$//' <<<"$line")"
        if [ "$deeper" = 1 ] || [ -z "$value" ]; then
          printf 'job "%s" in %s continues runs-on on the next lines (a list, a group/labels map or a folded label): only one hosted label on the runs-on line is allowed\n' "$job" "$wf" >&2
          status=1
        elif [[ "$value" =~ ^\$\{\{\ matrix\.([A-Za-z0-9_-]+)\ \}\}$ ]]; then
          key="${BASH_REMATCH[1]}"
          strategy="$(awk '/^    strategy:/ { in_s=1; print; next } in_s && /^    [^[:space:]]/ { in_s=0 } in_s { print }' <<<"$block" | grep -vE '^[[:space:]]*#' || true)"
          # shellcheck disable=SC2016
          if grep -qF '${{' <<<"$strategy"; then
            printf 'job "%s" in %s runs on a matrix value and its matrix holds an expression\n' "$job" "$wf" >&2
            status=1
            continue
          fi
          if sed -E 's/[[:space:]]+#.*$//' <<<"$strategy" | grep -qE '<<|\\|(^|[[:space:],{}[])[&*!][^[:space:],{}[]|^[[:space:]]*(-[[:space:]]+)?\?([[:space:]]|$)'; then
            printf 'job "%s" in %s runs on a matrix value and its strategy holds an anchor, alias, merge key, tag, escape or complex key\n' "$job" "$wf" >&2
            status=1
            continue
          fi
          n=0
          while IFS= read -r v; do
            n=$((n + 1))
            if ! hosted_label "$v"; then
              printf 'job "%s" in %s runs on matrix.%s and the matrix gives it "%s": only GitHub-hosted labels (ubuntu-*, macos-*, windows-*) are allowed\n' "$job" "$wf" "$key" "$v" >&2
              status=1
            fi
          done < <(matrix_values "$key" <<<"$strategy")
          if [ "$n" = 0 ]; then
            printf 'job "%s" in %s runs on matrix.%s and its strategy gives that key no value this check can read\n' "$job" "$wf" "$key" >&2
            status=1
          fi
        elif ! hosted_label "$value"; then
          printf 'job "%s" in %s runs on "%s": only one GitHub-hosted label (ubuntu-*, macos-*, windows-*) or a matrix of hosted labels is allowed\n' "$job" "$wf" "$value" >&2
          status=1
        fi
      done < <(awk '
        function ind(s) { match(s, /^ */); return RLENGTH }
        { L[NR] = $0 }
        END {
          for (i = 1; i <= NR; i++) {
            if (L[i] !~ /^[[:space:]]+runs-on:/) continue
            d = 0
            for (j = i + 1; j <= NR; j++) {
              if (L[j] ~ /^[[:space:]]*(#|$)/) continue
              d = ind(L[j]) > ind(L[i]); break
            }
            print d "\t" L[i]
          }
        }
      ' <<<"$block")
    done < <(list_jobs "$wf")
  done
  return "$status"
}

check_first_stage_runner_uses_variable() {
  local file="$1" job status=0 block
  for job in plan mirror-preflight lint; do
    block="$(job_block "$file" "$job")"
    if [ -z "$block" ]; then
      printf 'no top-level "%s" job found in %s\n' "$job" "$file" >&2
      status=1
      continue
    fi
    if ! grep -qxF '    runs-on: ubuntu-latest' <<<"$block"; then
      printf 'first-stage job "%s" does not run on ubuntu-latest (the self-hosted pool is retired)\n' "$job" >&2
      status=1
    fi
  done
  return "$status"
}

# A job whose OWN env: sets TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX
# pulls a mirrored image, so it must not be able to start before
# mirror-preflight's "Verify every mirrored image is resolvable before any
# job pulls one" step has run -- every other image-pulling job (race, unit,
# build, container-*) already declares `needs: mirror-preflight`, and a new
# job that copies the env without the needs would race that preflight
# instead of waiting on it. Checked generically over every job, not a hand
# list of job names, so a future job with this env and no needs is caught
# the same way this one was.
# workflow_sets_testcontainers_prefix succeeds when the workflow's own
# top-level keys (outside jobs:) name the testcontainers mirror prefix outside
# a whole-line comment: a workflow-level env reaches every job.
workflow_sets_testcontainers_prefix() {
  awk '/^jobs:/ { in_jobs=1; next } in_jobs && /^[^[:space:]#]/ { in_jobs=0 } !in_jobs { print }' "$1" \
    | sed '/^[[:space:]]*#/d' | grep -qF 'TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX'
}

check_testcontainers_needs_mirror_preflight() {
  local file="$1" job block status=0 inherited=no
  workflow_sets_testcontainers_prefix "$file" && inherited=yes
  while IFS= read -r job; do
    [ "$job" = "mirror-preflight" ] && continue
    block="$(job_block "$file" "$job")"
    [ "$inherited" = yes ] || grep -qF 'TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX' <<<"$block" || continue
    if ! grep -qE '^ {4}needs: *mirror-preflight *$' <<<"$block" \
       && ! grep -qE '^ {6}- *mirror-preflight *$' <<<"$block"; then
      printf 'job "%s" sets TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX but does not declare "needs: mirror-preflight" -- it could start and pull a mirrored image before mirror-preflight confirms every mirrored image is resolvable\n' \
        "$job" >&2
      status=1
    fi
  done < <(list_jobs "$file")
  return "$status"
}

check_testcontainers_session_reap() {
  # A job that starts testcontainers runs with the ryuk reaper off and its own
  # session id, and removes that session's containers by id in a final
  # always() step (scripts/ci/reap-testcontainers-session.sh).
  local file="$1" job block status=0 inherited=no
  workflow_sets_testcontainers_prefix "$file" && inherited=yes
  while IFS= read -r job; do
    [ "$job" = "mirror-preflight" ] && continue
    block="$(job_block "$file" "$job")"
    # Any spelling outside a whole-line comment counts: a block or flow
    # mapping, a quoted key, a GITHUB_ENV write, or a workflow-level env that
    # every job inherits.
    [ "$inherited" = yes ] || sed '/^[[:space:]]*#/d' <<<"$block" | grep -qF 'TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX' || continue
    if grep -qE '^ {4}services:' <<<"$block"; then
      printf 'job "%s" starts testcontainers and declares service containers; the post-reap census fails on any container it did not reap\n' "$job" >&2
      status=1
    fi
    if ! grep -qxF "      TESTCONTAINERS_RYUK_DISABLED: 'true'" <<<"$block"; then
      printf 'job "%s" starts testcontainers without a job-level TESTCONTAINERS_RYUK_DISABLED: '"'"'true'"'"' (the reap step reads the job env)\n' "$job" >&2
      status=1
    fi
    # shellcheck disable=SC2016
    if ! grep -qxF '      TESTCONTAINERS_SESSION_ID: ci-${{ github.run_id }}-${{ github.run_attempt }}-${{ github.job }}-${{ strategy.job-index }}' <<<"$block"; then
      printf 'job "%s" has no job-level TESTCONTAINERS_SESSION_ID (the reap step reads the job env)\n' "$job" >&2
      status=1
    fi
    local last
    last="$(awk '/^      - (name|uses)/ { buf="" } /^      - (name|uses)/, 0 { buf = buf $0 "\n" } END { printf "%s", buf }' <<<"$block" | sed '/^ *$/d;/^  #/d')"
    if [ "$last" != "$(printf '%s\n' "      - name: Remove this job's testcontainers by session id" '        if: always()' '        run: scripts/ci/reap-testcontainers-session.sh')" ]; then
      printf 'job "%s" does not end with the always() testcontainers reap step\n' "$job" >&2
      status=1
    fi
  done < <(list_jobs "$file")
  return "$status"
}

# The steps of the reports job are PARSED, not grepped: a step whose text is
# present but which never runs (a false `if:`, `continue-on-error`, a command
# replaced by `true` with the old text left in a comment, `|| true` appended)
# reads green to a grep. Each step must carry exactly the allowed keys, the
# allowed `if:`, and exactly the expected command; the job itself may carry
# only the allowed keys and the exact `if:`.
#
# step_block prints one step of the job block piped in on stdin: its
# `      - name: NAME` line through the line before the next step or comment at
# step indent.
step_block() {
  awk -v n="$1" '
    $0 == "      - name: " n { grab=1; print; next }
    grab && /^      (- |#)/ { grab=0 }
    grab { print }
  '
}

# assert_step JOB_BLOCK NAME EXPECTED_IF EXPECTED_RUN
#   EXPECTED_IF   the exact `if:` line body ("" = the step must have none)
#   EXPECTED_RUN  the exact command; a value containing a newline is compared
#                 with the step's `run: |` block, one line per line.
assert_step() {
  local block="$1" name="$2" want_if="$3" want_run="$4"
  local step keys key ifs runs run_text want_line
  step="$(printf '%s\n' "$block" | step_block "$name")"
  if [ -z "$step" ]; then
    printf 'verify has no step named "%s"\n' "$name" >&2
    return 1
  fi
  keys="$(grep -oE '^ {8}[a-z-]+:' <<<"$step" | tr -d ' :' || true)"
  for key in $keys; do
    case "$key" in
      if | run) ;;
      *)
        printf 'verify step "%s" carries key "%s", which can make it not run or not fail the job (allowed: if, run)\n' "$name" "$key" >&2
        return 1
        ;;
    esac
  done
  ifs="$(grep -E '^ {8}if:' <<<"$step" || true)"
  if [ -n "$want_if" ]; then
    want_line="        if: $want_if"
    if [ "$ifs" != "$want_line" ]; then
      printf 'verify step "%s" has condition [%s], want exactly [%s]\n' "$name" "${ifs:-<none>}" "$want_line" >&2
      return 1
    fi
  elif [ -n "$ifs" ]; then
    printf 'verify step "%s" has a condition [%s]; it must run whenever the job does\n' "$name" "$ifs" >&2
    return 1
  fi
  runs="$(grep -cE '^ {8}run:' <<<"$step" || true)"
  if [ "$runs" != 1 ]; then
    printf 'verify step "%s" has %s run: keys, want exactly 1\n' "$name" "$runs" >&2
    return 1
  fi
  case "$want_run" in
    *$'\n'*)
      run_text="$(awk '/^ {8}run: \|$/ { g=1; next } g' <<<"$step" | sed -E 's/^ {10}//')"
      if [ "$run_text" != "$want_run" ]; then
        printf 'verify step "%s" runs a different script than expected\n--- got:\n%s\n--- want:\n%s\n' "$name" "$run_text" "$want_run" >&2
        return 1
      fi
      ;;
    *)
      want_line="        run: $want_run"
      if [ "$(grep -E '^ {8}run:' <<<"$step")" != "$want_line" ]; then
        printf 'verify step "%s" does not run exactly the expected command [%s]\n' "$name" "$want_run" >&2
        return 1
      fi
      ;;
  esac
}

check_reports_steps() {
  local file="$1" block matrix_line n status=0 key keys tool cancelled lane last
  if ! list_jobs "$file" | grep -qx verify; then
    printf 'no verify job\n' >&2
    return 1
  fi
  block="$(job_block "$file" verify)"
  matrix_line="$(job_block "$file" unit | grep -E 'shard: *\[' | head -n1 || true)"
  n="$(printf '%s' "$matrix_line" | sed -E 's/.*\[([^]]*)\].*/\1/' | awk -F',' '{print NF}')"
  tool='go run ./ci/mergetestreports'
  cancelled="\${{ !cancelled() && (needs.unit.result != 'skipped' || needs.unit-dedicated.result != 'skipped') }}"
  absent="-absent '\${{ steps.dedup.outputs.absent }}'"

  # Job level: only these keys, and this exact condition.
  keys="$(grep -oE '^ {4}[a-z-]+:' <<<"$block" | tr -d ' :' || true)"
  for key in $keys; do
    case "$key" in
      name | needs | if | runs-on | steps) ;;
      *)
        printf 'verify job carries key "%s" (allowed: name, needs, if, runs-on, steps)\n' "$key" >&2
        status=1
        ;;
    esac
  done
  if ! grep -qxF "    if: '!cancelled()'" <<<"$block"; then
    printf 'verify job condition is not exactly !cancelled()\n' >&2
    status=1
  fi

  # The lane check runs last and on !cancelled() alone: a failed merge step
  # before it must not stop it from printing every lane's result.
  lane="$(printf '%s\n' "$block" | step_block 'Assert every lane succeeded')"
  if [ "$(grep -E '^ {8}if:' <<<"$lane" || true)" != "        if: \${{ !cancelled() }}" ]; then
    printf 'verify lane check does not run on exactly the not-cancelled expression\n' >&2
    status=1
  fi
  last="$(grep -E '^      - ' <<<"$block" | tail -n1)"
  if [ "$last" != "      - name: Assert every lane succeeded" ]; then
    printf 'verify lane check is not the last step (last: %s)\n' "$last" >&2
    status=1
  fi
  if ! grep -qxF "        if: \${{ !cancelled() && (needs.unit.result != 'skipped' || needs.unit-dedicated.result != 'skipped') }}" <<<"$(printf '%s\n' "$block" | awk -v pat='pattern: go-unit-shard-' '/^ {6}(- |#)/ { if (buf ~ pat) printf "%s", buf; buf = "" } { buf = buf $0 "\n" } END { if (buf ~ pat) printf "%s", buf }')"; then
    printf 'verify download of the shard reports is not gated on the unit-or-unit-dedicated-not-skipped expression\n' >&2
    status=1
  fi

  assert_step "$block" 'Merge JUnit reports' "$cancelled" \
    "$tool junit -dir .tmp/unit-shards -expect $n -out .tmp/coverage/junit.xml $absent" || status=1
  assert_step "$block" 'Merge coverage profiles and convert to Cobertura once' "$cancelled" \
    "set -euo pipefail
$tool coverage -dir .tmp/unit-shards -expect $n -out .tmp/coverage/cover.out $absent
make coverage-cobertura" || status=1
  assert_step "$block" "List every shard's failed tests" "$cancelled" \
    "$tool failures -dir .tmp/unit-shards -expect $n -summary \"\$GITHUB_STEP_SUMMARY\" -report .tmp/coverage/failures.json $absent" || status=1
  assert_step "$block" 'Verify the merged reports against the shards' "$cancelled" \
    "$tool crosscheck -dir .tmp/unit-shards -expect $n -junit .tmp/coverage/junit.xml -cover .tmp/coverage/cover.out -cobertura .tmp/coverage/coverage.xml -failures .tmp/coverage/failures.json $absent" || status=1

  # The exact ordered step list: a step slipped in after the crosscheck (one that
  # rewrites a merged file the upload then publishes) is not caught by any single
  # step's own assertion. Action pins are normalised so a version bump is not a
  # contract change.
  steps_got="$(awk '/^ {4}steps:/ { g=1; next } g' <<<"$block" | grep -E '^ {6}- ' | sed -E -e 's/^ {6}- uses: ([^@ ]+)@.*/- uses: \1/' -e 's/^ {6}- /- /' || true)"
  steps_want="- uses: actions/checkout
- uses: actions/setup-go
- uses: ./.github/actions/go-modcache
- uses: actions/download-artifact
- uses: actions/download-artifact
- name: Recheck the dropped unit legs against the race jobs' observed results
- uses: actions/download-artifact
- name: Prune stale artifacts of dropped unit legs left by an earlier attempt
- name: Merge JUnit reports
- name: Merge coverage profiles and convert to Cobertura once
- name: List every shard's failed tests
- name: Verify the merged reports against the shards
- uses: actions/upload-artifact
- uses: actions/upload-artifact
- uses: actions/download-artifact
- name: Assert every lane succeeded"
  if [ "$steps_got" != "$steps_want" ]; then
    printf 'verify job step list is not the pinned ordered list\n--- got:\n%s\n--- want:\n%s\n' "$steps_got" "$steps_want" >&2
    status=1
  fi

  # Each published report is uploaded from exactly one path.
  for want in go-coverage:.tmp/coverage/coverage.xml go-junit:.tmp/coverage/junit.xml; do
    if [ "$(awk -v n="          name: ${want%%:*}" '
      /^ {6}- / { if (hit) print path; hit=0; path="" }
      $0 == n { hit=1 }
      /^ {10}path: / { path=$0 }
      END { if (hit) print path }' <<<"$block")" != "          path: ${want#*:}" ]; then
      printf 'verify does not upload %s from exactly path %s\n' "${want%%:*}" "${want#*:}" >&2
      status=1
    fi
  done
  return "$status"
}

# CHAOS-9950: draft PRs skip the heavy lanes. Every job NOT in the light set
# must `needs: plan` and carry exactly the plan-output `if:`, so a new job
# defaults to heavy (skipped on a draft) and cannot quietly run on every draft
# push; and verify must READ plan.outputs.heavy and reject a missing value.
light_jobs=' plan gomodcache mirror-preflight scripts lint docs-mermaid helm unit unit-dedup-plan unit-dedicated reports verify '
check_heavy_jobs_gated() {
  local file="$1" job block status=0
  while IFS= read -r job; do
    case "$light_jobs" in *" $job "*) continue ;; esac
    block="$(job_block "$file" "$job")"
    if { ! grep -qxF "    if: needs.plan.outputs.heavy == 'true'" <<<"$block" \
         && ! grep -qxF "    if: needs.plan.outputs.heavy == 'true' && !contains(fromJSON(needs.plan.outputs.skip_jobs), '$job')" <<<"$block"; } \
       || ! list_needs <<<"$block" | grep -qx plan; then
      printf 'heavy job "%s" is not gated on needs.plan.outputs.heavy\n' "$job" >&2
      status=1
    fi
  done < <(list_jobs "$file")
  return "$status"
}

check_verify_reads_plan() {
  local file="$1" block
  block="$(job_block "$file" verify)"
  grep -qF '.plan.outputs.heavy // "missing"' <<<"$block" || {
    printf 'verify does not read plan.outputs.heavy\n' >&2; return 1; }
  grep -qF 'plan output heavy is' <<<"$block" || {
    printf 'verify does not fail on a missing plan output\n' >&2; return 1; }
  # shellcheck disable=SC2016
  grep -qE '"\$result" = skipped' <<<"$block" || {
    printf 'verify has no draft-skip allowance\n' >&2; return 1; }
  # The allowance must hold ONLY when plan said heavy=false.
  # shellcheck disable=SC2016
  grep -qF 'if [ "$heavy" = false ] && [ "$result" = skipped ]' <<<"$block" || {
    printf 'verify skip allowance is not bound to heavy=false\n' >&2; return 1; }
}

# The reached-shard skips (scripts/ci/reached-shards.sh, run by the plan job).
# Every link is a bare string no compiler reads, and each way of breaking one
# leaves a run green while a shard silently runs nowhere -- or runs on main
# while reading as skipped:
#   - the plan step not running the selector, or its outputs not wired out.
#   - the unit/race matrix not excluding exactly the plan's legs, or a job
#     whose every leg is skipped not turned off by skip_jobs.
#   - an isolated race job gated on another job's key (or on none).
#   - verify not reading reach_mode, not binding the allowance to a
#     pull_request event, or not refusing a named job that ran anyway.
# The lane check's behaviour is proven by scripts/ci/test-reached-shards.sh,
# which runs its text from this file; this check keeps the wiring in place.
check_reach_gating() {
  local file="$1" block status=0 job key line want_exclude
  block="$(job_block "$file" plan)"
  for key in reach_mode reach_reason unit_skip race_skip; do
    grep -qxF "      $key: \${{ steps.reach.outputs.$key }}" <<<"$block" || {
      printf 'plan does not output %s from the reach step\n' "$key" >&2; status=1; }
  done
  for key in skip_jobs unit_defer unit_exclude; do
    grep -qxF "      $key: \${{ steps.defer.outputs.$key }}" <<<"$block" || {
      printf 'plan does not output %s from the defer step\n' "$key" >&2; status=1; }
  done
  grep -qxF '        id: defer' <<<"$block" || { printf 'plan has no step with id: defer\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qxF '        run: scripts/ci/observed-race-dedup.sh defer --event "$EVENT" --heavy "$HEAVY" --skip-jobs "$SKIP_JOBS" --unit-skip "$UNIT_SKIP" >> "$GITHUB_OUTPUT"' <<<"$block" || {
    printf 'plan does not run the defer step of scripts/ci/observed-race-dedup.sh into GITHUB_OUTPUT\n' >&2; status=1; }
  grep -qxF '        id: reach' <<<"$block" || { printf 'plan has no step with id: reach\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qxF '        run: scripts/ci/reached-shards.sh --event "$EVENT" >> "$GITHUB_OUTPUT"' <<<"$block" || {
    printf 'plan does not run scripts/ci/reached-shards.sh into GITHUB_OUTPUT\n' >&2; status=1; }
  # shellcheck disable=SC2016 # the literal GitHub expression text
  grep -qxF '          EVENT: ${{ github.event_name }}' <<<"$block" || {
    printf 'plan does not hand the selector the run event\n' >&2; status=1; }
  grep -qF 'fetch-depth: 2' <<<"$block" || {
    printf 'plan checkout lacks fetch-depth: 2, so the merge commit has no base parent to diff against\n' >&2; status=1; }

  for job in unit race; do
    block="$(job_block "$file" "$job")"
    want_exclude="${job}_skip"
    [ "$job" != unit ] || want_exclude=unit_exclude
    grep -qxF "        exclude: \${{ fromJSON(needs.plan.outputs.$want_exclude) }}" <<<"$block" || {
      printf '%s matrix does not exclude the plan job'"'"'s %s legs\n' "$job" "$want_exclude" >&2; status=1; }
    list_needs <<<"$block" | grep -qx plan || { printf '%s does not need plan\n' "$job" >&2; status=1; }
  done
  grep -qxF "    if: \${{ !contains(fromJSON(needs.plan.outputs.skip_jobs), 'unit') }}" <<<"$(job_block "$file" unit)" || {
    printf 'unit is not turned off when the plan skips every leg\n' >&2; status=1; }
  grep -qxF "    if: needs.plan.outputs.heavy == 'true' && !contains(fromJSON(needs.plan.outputs.skip_jobs), 'race')" <<<"$(job_block "$file" race)" || {
    printf 'race is not turned off when the plan skips every leg\n' >&2; status=1; }

  while IFS= read -r job; do
    block="$(job_block "$file" "$job")"
    grep -qE 'test-shard\.sh[[:space:]]+isolated' <<<"$block" || continue
    line="    if: needs.plan.outputs.heavy == 'true' && !contains(fromJSON(needs.plan.outputs.skip_jobs), '$job')"
    grep -qxF "$line" <<<"$block" || {
      printf 'isolated race job "%s" is not gated on its own key in skip_jobs\n' "$job" >&2; status=1; }
  done < <(list_jobs "$file")

  block="$(job_block "$file" verify)"
  grep -qF '.plan.outputs.reach_mode // "missing"' <<<"$block" || {
    printf 'verify does not read plan.outputs.reach_mode\n' >&2; status=1; }
  # shellcheck disable=SC2016 # the literal GitHub expression text
  grep -qxF '          EVENT: ${{ github.event_name }}' <<<"$block" || {
    printf 'verify lane check does not read the run event\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qF 'if [ "$reach" = reached ] && [ "$EVENT" != pull_request ]; then' <<<"$block" || {
    printf 'verify does not refuse reach_mode=reached outside a pull_request\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qF 'if [ "$declared" = yes ] && [ "$result" != skipped ]; then' <<<"$block" || {
    printf 'verify does not refuse a job the plan skipped that ran anyway\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qF 'if [ "$declared" = yes ] && [ "$result" = skipped ]; then' <<<"$block" || {
    printf 'verify has no reached-shard skip allowance\n' >&2; status=1; }
  grep -qF 'is skipped whole, but %s_skip excludes legs' <<<"$block" || {
    printf 'verify does not require a whole-matrix skip to exclude every leg\n' >&2; status=1; }
  return "$status"
}

# Observed race dedup (scripts/ci/observed-race-dedup.sh). The deferred unit
# legs, their plan job, and the race jobs' artifacts are wired by text no
# compiler reads; each link below, removed or crossed, leaves a run green while
# a unit leg is dropped on evidence nobody collected or a leg that should run
# never starts:
#   - unit-dedicated is not the same job as unit (its env and steps differ), or
#     its matrix is not the dedicated legs the selector names.
#   - unit-dedup-plan does not wait for every race job that covers the dedicated
#     packages, or the dedicated job does not wait for it and for the preflight.
#   - a covering race job that does not keep its test2json events and upload
#     them as race-json-<job key> on if: always().
#   - verify not rechecking the dropped legs from the artifacts, or its merge
#     steps expecting a different absent list than the confirmed drops.
check_observed_race_dedup() {
  local file="$1" status=0 unit ded plan_job job pkg legs matrix want step helper="$repo_root/scripts/ci/observed-race-dedup.sh"
  unit="$(job_block "$file" unit | awk '/^    env:$/ { g=1 } g && !/^  #/' | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}')"
  ded="$(job_block "$file" unit-dedicated | awk '/^    env:$/ { g=1 } g && !/^  #/' | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}')"
  if [ -z "$unit" ] || [ "$unit" != "$ded" ]; then
    printf 'unit-dedicated does not carry the same env and steps as unit\n' >&2
    status=1
  fi
  ded="$(job_block "$file" unit-dedicated)"
  legs="$("$helper" legs --workflow "$file" | awk -F'\t' '{ print $1 }' | paste -sd, - | sed 's/,/, /g')"
  if ! grep -qxF "        shard: [$legs]" <<<"$ded"; then
    printf 'unit-dedicated matrix is not the dedicated legs [%s]\n' "$legs" >&2
    status=1
  fi
  # shellcheck disable=SC2016 # the literal GitHub expression text
  grep -qxF "        exclude: \${{ fromJSON(needs.unit-dedup-plan.outputs.exclude || '[]') }}" <<<"$ded" || {
    printf 'unit-dedicated matrix does not exclude the legs unit-dedup-plan names\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qxF "    if: \${{ !cancelled() && needs.mirror-preflight.result == 'success' && needs.unit-dedup-plan.result == 'success' && needs.unit-dedup-plan.outputs.run == 'true' }}" <<<"$ded" || {
    printf 'unit-dedicated does not run exactly when unit-dedup-plan succeeded and left a leg to run\n' >&2; status=1; }
  for job in mirror-preflight plan unit-dedup-plan; do
    list_needs <<<"$ded" | grep -qx "$job" || { printf 'unit-dedicated does not need %s\n' "$job" >&2; status=1; }
  done
  # shellcheck disable=SC2016
  grep -qxF '    name: unit (shard ${{ matrix.shard }} of 10)' <<<"$ded" || {
    printf 'unit-dedicated is not named like the unit legs\n' >&2; status=1; }

  plan_job="$(job_block "$file" unit-dedup-plan)"
  # shellcheck disable=SC2016
  grep -qxF "    if: \${{ !cancelled() && needs.plan.outputs.unit_defer != '[]' }}" <<<"$plan_job" || {
    printf 'unit-dedup-plan does not run exactly when the plan deferred legs, whatever the race jobs ended as\n' >&2; status=1; }
  list_needs <<<"$plan_job" | grep -qx plan || { printf 'unit-dedup-plan does not need plan\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qF 'scripts/ci/observed-race-dedup.sh decide --event "$EVENT" --lists .tmp/dedup-lists --race-dir .tmp/race-json --needs .tmp/needs.json --defer "$DEFER" --unit-skip "$UNIT_SKIP"' <<<"$plan_job" || {
    printf 'unit-dedup-plan does not run the decision\n' >&2; status=1; }
  for pkg in devhealthfacts devhealthsource; do
    [ "$("$helper" covering --workflow "$file" "$pkg" | grep -c .)" -gt 0 ] || { printf 'no race job covers %s\n' "$pkg" >&2; status=1; }
    for job in $("$helper" covering --workflow "$file" "$pkg"); do
      list_needs <<<"$plan_job" | grep -qx "$job" || { printf 'unit-dedup-plan does not need %s, which covers %s\n' "$job" "$pkg" >&2; status=1; }
      grep -qE "^ {10}RACE_JSON_OUT=\.tmp/race-json/race\.json (GOTEST_TIMEOUT=[^ ]+ )?scripts/ci/run-isolated-budget\.sh " <<<"$(job_block "$file" "$job")" || {
        printf '%s does not keep its test2json events (RACE_JSON_OUT)\n' "$job" >&2; status=1; }
      step="$(job_block "$file" "$job" | awk -v n="name: race-json-$job" 'index($0, n) { found=1 } END { exit found ? 0 : 1 }' && echo yes || echo no)"
      [ "$step" = yes ] || { printf '%s does not upload race-json-%s\n' "$job" "$job" >&2; status=1; }
      awk -v n="name: race-json-$job" 'function end() { if (step ~ n && step !~ /\n        if: always\(\)\n/) bad=1; step="" } /^      - / { end() } { step = step "\n" $0 } END { end(); exit bad ? 1 : 0 }' <<<"$(job_block "$file" "$job")" || {
        printf '%s uploads its race-json artifact without if: always()\n' "$job" >&2; status=1; }
    done
  done

  matrix="$(job_block "$file" verify)"
  # shellcheck disable=SC2016
  grep -qF 'scripts/ci/observed-race-dedup.sh decide --event "$EVENT" --lists .tmp/dedup-lists --race-dir .tmp/race-json --needs .tmp/needs.json --defer "$DEFER" --unit-skip "$UNIT_SKIP"' <<<"$matrix" || {
    printf 'verify does not recheck the dropped legs from the race artifacts\n' >&2; status=1; }
  grep -qxF '        id: dedup' <<<"$matrix" || { printf 'verify has no recheck step with id: dedup\n' >&2; status=1; }
  for job in unit-dedup-plan unit-dedicated; do
    list_needs <<<"$matrix" | grep -qx "$job" || { printf 'verify does not need %s\n' "$job" >&2; status=1; }
  done
  return "$status"
}

# Every race job keeps its test2json events. Without them the per-test cost
# of a package under -race is unmeasurable (a timed-out package prints no
# per-test time). Each link, removed, leaves a run green. For EVERY job whose
# key is `race` or `race-*` (so a new race job is covered the day it is added):
#   - it must run scripts/ci/run-isolated-budget.sh with
#     RACE_JSON_OUT=.tmp/race-json/race.json;
#   - it must upload .tmp/race-json/race.json as race-json-<job key> (the
#     matrix job `race` as race-json-race-shard-<n>) on if: always().
check_race_json_all_jobs() {
  local file="$1" status=0 block job want n=0
  # shellcheck disable=SC2016
  while IFS= read -r job; do
    n=$((n + 1))
    block="$(job_block "$file" "$job")"
    want="race-json-$job"
    [ "$job" = race ] && want='race-json-race-shard-${{ matrix.shard }}'
    grep -qE '^ {10}RACE_JSON_OUT=\.tmp/race-json/race\.json (GOTEST_TIMEOUT=("[^"]+"|[^ ]+) )?scripts/ci/run-isolated-budget\.sh ' <<<"$block" || {
      printf '%s does not keep its test2json events (RACE_JSON_OUT)\n' "$job" >&2; status=1; }
    grep -qF "name: $want" <<<"$block" || {
      printf '%s does not upload %s\n' "$job" "$want" >&2; status=1; }
    awk -v n="name: $want" 'function end() { if (index(step, n) && step !~ /\n        if: always\(\)\n/) bad=1; step="" } /^      - / { end() } { step = step "\n" $0 } END { end(); exit bad ? 1 : 0 }' <<<"$block" || {
      printf '%s uploads its race-json artifact without if: always()\n' "$job" >&2; status=1; }
    grep -qF 'path: .tmp/race-json/race.json' <<<"$block" || {
      printf '%s does not upload .tmp/race-json/race.json\n' "$job" >&2; status=1; }
  done < <(grep -oE '^  race(-[a-z0-9-]+)?:' "$file" | sed -e 's/^  //' -e 's/:$//')
  [ "$n" -ge 11 ] || { printf 'expected at least 11 race job keys (race + 10 isolated), found %s\n' "$n" >&2; status=1; }
  return "$status"
}

# Go's default GOPROXY is "https://proxy.golang.org,direct". The comma falls
# back to `direct` only on a 404/410, so a proxy "stream error: INTERNAL_ERROR"
# fails the job with no fallback (acr lint and unit jobs, 2026-10-19/20). The
# pipe form falls back on any error; GOSUMDB stays default, so modules fetched
# directly are still hash-verified. The workflow-level env reaches every job,
# and no job or step may override it with another value.
check_gomod_proxy_fallback() {
  local file="$1" want status=0
  want='  GOPROXY: https://proxy.golang.org|direct'
  if ! awk -v want="$want" '
    /^env:/ { in_env=1; next }
    in_env && /^[^[:space:]#]/ { in_env=0 }
    in_env && $0 == want { found=1 }
    END { exit found ? 0 : 1 }
  ' "$file"; then
    printf '%s: workflow-level env lacks "%s" (the comma form never falls back on a stream error)\n' "${file##*/}" "${want#  }" >&2
    status=1
  fi
  if [ "$(grep -cE '^ *GOPROXY:' "$file" || true)" -ne 1 ]; then
    printf '%s: GOPROXY must be set exactly once, at the workflow level\n' "${file##*/}" >&2
    status=1
  fi
  return "$status"
}

# The shipped image's builder stage downloads modules too. The same pipe form
# must be set there (ENV in the build stage only; later stages must not carry it).
check_dockerfile_gomod_proxy_fallback() {
  local file="$1" status=0
  awk '
    /^FROM / { stage++ }
    stage == 1 && $0 == "ENV GOPROXY=https://proxy.golang.org|direct" { found=1 }
    stage == 1 && /^RUN .*go mod download/ { if (!found) early=1 }
    /GOPROXY/ && stage != 1 { other=1 }
    END { exit (found && !early && !other) ? 0 : 1 }
  ' "$file" || {
    printf '%s: build stage must set ENV GOPROXY=https://proxy.golang.org|direct before go mod download, and no other stage may set GOPROXY\n' "${file##*/}" >&2
    status=1; }
  return "$status"
}

# Container-starting tests run only under ACR_CONTAINER_TESTS=1
# (internal/chfixture RequireContainers), and a hosted job without it FAILS them.
# So every job that runs go tests (directly, or through make / the shard and
# battery scripts) must have the switch in scope as '1', set at the workflow
# level or in that job's own env; no occurrence may carry another value.
check_container_switch_in_scope() {
  local file="$1" status=0 job block workflow_level=0
  if awk '
    /^env:/ { in_env=1; next }
    in_env && /^[^[:space:]#]/ { in_env=0 }
    in_env && $0 == "  ACR_CONTAINER_TESTS: '"'"'1'"'"'" { found=1 }
    END { exit found ? 0 : 1 }
  ' "$file"; then
    workflow_level=1
  fi
  if grep -E '^ *ACR_CONTAINER_TESTS:' "$file" | grep -vqE "^ *ACR_CONTAINER_TESTS: '1'\$" ; then
    printf '%s: ACR_CONTAINER_TESTS must only ever be set to '"'"'1'"'"'\n' "${file##*/}" >&2
    status=1
  fi
  while IFS= read -r job; do
    [ -n "$job" ] || continue
    block="$(job_block "$file" "$job")"
    if grep -vE '^[[:space:]]*#' <<<"$block" | grep -qE '(go test|gotestsum|make (test|hosted-integration|clients-real|fullstack|fixture-graph|o4)[a-z-]*|test-shard\.sh|run-isolated-budget\.sh|run_arm\.sh)'; then
      if [ "$workflow_level" -ne 1 ] && ! grep -qE "^      ACR_CONTAINER_TESTS: '1'\$" <<<"$block"; then
        printf '%s: job %s runs go tests without ACR_CONTAINER_TESTS=1 in scope (workflow or job env)\n' "${file##*/}" "$job" >&2
        status=1
      fi
    fi
  done < <(list_jobs "$file")
  return "$status"
}

# The content sanity gate (CHAOS-4640) judges HEAD^1..HEAD of the checkout: the
# whole PR diff on a pull_request merge ref, the squash commit on a main push.
# That only holds with a depth-2 checkout, and the gate and its own test must
# both run in the `scripts` job (every event, no Go).
check_content_sanity_steps() {
  local file="$1" block status=0
  block="$(job_block "$file" scripts)"
  grep -qF 'fetch-depth: 2' <<<"$block" || {
    printf 'scripts job checkout lacks fetch-depth: 2, so HEAD^1 is missing for the content sanity range\n' >&2; status=1; }
  grep -qE '^ +run: scripts/ci/content-sanity\.sh HEAD\^1 HEAD$' <<<"$block" || {
    printf 'scripts job does not run scripts/ci/content-sanity.sh HEAD^1 HEAD\n' >&2; status=1; }
  grep -qE '^ +run: scripts/ci/test-content-sanity\.sh$' <<<"$block" || {
    printf 'scripts job does not run scripts/ci/test-content-sanity.sh\n' >&2; status=1; }
  return "$status"
}

# One Go module cache per run. setup-go keys one cache on go.sum and the first
# job to finish saves it, so the saved set was only what that job needed and
# every other job downloaded the rest from the proxy on every run (measured:
# 1423 module fetches per run over 35 jobs). The gomodcache job downloads the
# whole module and every pinned tool and is the only saver; every other job that
# installs Go (plan excepted: it downloads nothing) depends on it and restores
# in `restore` mode; a restore that brings nothing back downloads with a warning.
check_gomodcache_wiring() {
  local file="$1" status=0 job block
  block="$(job_block "$file" gomodcache)"
  if ! grep -qxF '      - uses: ./.github/actions/go-modcache' <<<"$block" \
     || ! grep -qxF '        with: {mode: warm}' <<<"$block"; then
    printf 'job "gomodcache" does not run the go-modcache action in warm mode\n' >&2
    status=1
  fi
  if [ "$(grep -cE 'mode: warm' "$file" || true)" -ne 1 ]; then
    printf 'exactly one job (gomodcache) may run the go-modcache action in warm mode\n' >&2
    status=1
  fi
  while IFS= read -r job; do
    case "$job" in plan|gomodcache) continue ;; esac
    block="$(job_block "$file" "$job")"
    grep -qE 'uses: *actions/setup-go@' <<<"$block" || continue
    if ! list_needs <<<"$block" | grep -qx gomodcache; then
      printf 'job "%s" installs Go but does not need gomodcache\n' "$job" >&2
      status=1
    fi
    if ! grep -qxF '      - uses: ./.github/actions/go-modcache' <<<"$block" \
       || ! grep -qxF '        with: {mode: restore}' <<<"$block"; then
      printf 'job "%s" installs Go but does not restore the module cache in restore mode\n' "$job" >&2
      status=1
    fi
  done < <(list_jobs "$file")
  return "$status"
}

# The action itself: only warm mode saves; a restore that brings nothing back
# (a miss, or a cache service error such as "Egress is over the account limit")
# downloads the modules and pinned tools with a warning annotation instead of
# failing the job; the module cache is checked against go.sum.
check_gomodcache_action() {
  local file="$1" status=0
  grep -qxF "        fail-on-cache-miss: false" "$file" || {
    printf 'go-modcache restore must not fail the job on a miss or a cache service error\n' >&2; status=1; }
  grep -qxF "      if: \${{ steps.restore.outputs.cache-hit != 'true' }}" "$file" || {
    printf 'go-modcache does not download the modules in every mode when the restore brought nothing back\n' >&2; status=1; }
  grep -qF "::warning title=go-modcache::" "$file" || {
    printf 'go-modcache restore fallback does not raise a warning annotation\n' >&2; status=1; }
  if ! grep -qxF "        MODE: \${{ inputs.mode }}" "$file" \
     || ! grep -qxF "        if [ \"\$MODE\" = restore ]; then" <<<"$(grep -B1 -F '::warning title=go-modcache::' "$file")"; then
    printf 'go-modcache restore fallback warning is not limited to restore mode\n' >&2; status=1
  fi
  [ "$(grep -cE 'uses: *actions/cache/save@' "$file" || true)" -eq 1 ] || {
    printf 'go-modcache must hold exactly one cache save step\n' >&2; status=1; }
  grep -qxF "      if: \${{ inputs.mode == 'warm' && steps.restore.outputs.cache-hit != 'true' }}" <<<"$(grep -B1 -A0 -E 'uses: *actions/cache/save@' "$file" | head -1; grep -E "^ +if: .*inputs.mode == 'warm' && steps.restore.outputs.cache-hit != 'true'" "$file" | tail -1)" || {
    printf 'go-modcache save is not limited to warm mode on a miss\n' >&2; status=1; }
  grep -qF 'RUNNER_TEMP/gomodcache" >> "' "$file" || {
    printf 'go-modcache does not move GOMODCACHE to its own directory (extracting over setup-go'"'"'s read-only module dir fails)\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qF 'cat go.mod go.sum "$root/scripts/ci/go-tool-pins.txt" | sha256sum' "$file" || {
    printf 'go-modcache key does not hash go.mod, go.sum and the tool pins together\n' >&2; status=1; }
  grep -qE '^ +run: go mod verify$' "$file" || {
    printf 'go-modcache does not run go mod verify\n' >&2; status=1; }
  grep -qF "printf 'key=gomod-v3-%s-%s-%s\\n'" "$file" || {
    printf 'go-modcache key is not the gomod-v3 prefix (a v2 entry holds the whole module cache, ~317 MB per restore)\n' >&2; status=1; }
  grep -qF "printf 'path=%s\\n' \"\$(go env GOMODCACHE)/cache/download\"" "$file" || {
    printf 'go-modcache saves and restores more than GOMODCACHE/cache/download (the extracted module trees double the entry)\n' >&2; status=1; }
  if ! grep -A1 -F '::warning title=go-modcache::' "$file" | grep -qF "\"\$KEY\" >> \"\$GITHUB_STEP_SUMMARY\""; then
    printf 'go-modcache restore fallback does not write its job-summary line with the cache key\n' >&2; status=1
  fi
  return "$status"
}

# The tools the warm step installs are the versions the jobs run.
check_gomodcache_pins() {
  local pins="$1" status=0 want got
  want="gotest.tools/gotestsum@$(sed -n 's/^GOTESTSUM_VERSION := //p' "$repo_root/Makefile")"
  grep -qxF "$want" "$pins" || { printf 'go-tool-pins.txt lacks %s (Makefile GOTESTSUM_VERSION)\n' "$want" >&2; status=1; }
  want="github.com/boumenot/gocover-cobertura@$(sed -n 's/^GOCOVER_COBERTURA_VERSION := //p' "$repo_root/Makefile")"
  grep -qxF "$want" "$pins" || { printf 'go-tool-pins.txt lacks %s (Makefile GOCOVER_COBERTURA_VERSION)\n' "$want" >&2; status=1; }
  got="$(grep -ohE 'golang.org/x/vuln/cmd/govulncheck@v[0-9.]+' "$default_workflow" | sort -u)"
  if [ -z "$got" ] || ! grep -qxF "$got" "$pins"; then
    printf 'go-tool-pins.txt lacks the govulncheck pin ci.yml runs (%s)\n' "$got" >&2; status=1
  fi
  return "$status"
}

# CHAOS-11974: fullstack-acceptance checks dev-health-ops out at a pinned
# commit (ci/fullstack-ops.pin) through ONE composite action, so an acr commit
# that changes nothing cannot go red because ops main moved. Only the nightly
# schedule floats (the drift canary), and every job names its ops commit when
# it fails.
check_fullstack_ops_pin() {
  local file="$1" content
  content="$(tr -d '[:space:]' < "$file")"
  if ! printf '%s' "$content" | grep -Eq '^[0-9a-f]{40}$'; then
    printf '%s must hold one full 40-hex commit SHA, not a branch, tag or abbreviation: %s\n' "$file" "$content" >&2
    return 1
  fi
}

check_ops_checkout_action() {
  local file="$1" status=0 choose stripped
  choose="$(awk '
    /name: Choose the ops ref/ { grab=1 }
    grab && /^    - / && !/name: Choose the ops ref/ { grab=0 }
    grab { print }
  ' "$file")"
  stripped="$(printf '%s' "$choose" | sed 's/#.*$//')"
  grep -qF '[0-9a-f]{40}' <<<"$stripped" || {
    printf 'ops-checkout: the choose step does not require a full 40-hex pin in its own command (a comment does not count)\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qxF '        ref: ${{ steps.choose.outputs.ref }}' "$file" || {
    # shellcheck disable=SC2016
    printf 'ops-checkout: the checkout does not use the chosen ref (expected ref: ${{ steps.choose.outputs.ref }})\n' >&2; status=1; }
  [ "$(grep -cF 'repository: full-chaos/dev-health-ops' "$file" || true)" -eq 1 ] || {
    printf 'ops-checkout: must hold exactly one dev-health-ops checkout\n' >&2; status=1; }
  # The only floating branch is the nightly schedule; everything else gets the pin.
  # shellcheck disable=SC2016
  if ! grep -A1 -xF '        elif [ "$GITHUB_EVENT_NAME" = schedule ]; then' <<<"$choose" | grep -qxF '          ref=""'; then
    printf 'ops-checkout: the empty (floating) ref is not limited to the schedule event\n' >&2; status=1
  fi
  [ "$(grep -cxF '          ref=""' <<<"$choose" || true)" -eq 1 ] || {
    printf 'ops-checkout: more than one branch floats on ops main\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qxF '          ref="$pin"' <<<"$choose" || {
    printf 'ops-checkout: the default branch does not check out the pin\n' >&2; status=1; }
  # shellcheck disable=SC2016
  grep -qxF '        if [ "$MODE" = pinned ] && [ "$sha" != "$PIN" ]; then' "$file" || {
    printf 'ops-checkout: a pinned run does not verify that it checked out the pin\n' >&2; status=1; }
  grep -qF 'GITHUB_STEP_SUMMARY' "$file" || {
    printf 'ops-checkout: the ops commit is not recorded in the job summary\n' >&2; status=1; }
  return "$status"
}

# Codex #1768 r1 P3: the text checks above can pass while the chooser floats a
# pull request. This EXECUTES the choose step's own script for every event and
# asserts the ref and mode it emits.
check_ops_checkout_chooser_behaviour() {
  local file="$1" pin="$2" status=0 dir script
  dir="$(mktemp -d)"
  script="$dir/choose.sh"
  awk '
    /name: Choose the ops ref/ { in_step=1 }
    in_step && /^      run: \|$/ { in_run=1; next }
    in_run && /^    - / { exit }
    in_run && NF > 0 && !/^        / { exit }
    in_run { sub(/^        /, ""); print }
  ' "$file" > "$script"
  if [ ! -s "$script" ]; then
    printf 'ops-checkout: could not extract the choose step script\n' >&2; rm -rf "$dir"; return 1
  fi
  mkdir -p "$dir/acr/ci"
  printf '%s\n' "$pin" > "$dir/acr/ci/fullstack-ops.pin"
  run_chooser() {
    local event="$1" dispatch="$2" out="$dir/out"
    : > "$out"
    env -i PATH="$PATH" ACR_PATH="$dir/acr" DISPATCH_REF="$dispatch" GITHUB_EVENT_NAME="$event" GITHUB_OUTPUT="$out" \
      bash -e "$script" >/dev/null 2>&1 || return 1
    printf '%s|%s' "$(sed -n 's/^ref=//p' "$out")" "$(sed -n 's/^mode=//p' "$out")"
  }
  local cell got want
  for cell in "pull_request||$pin|pinned" "push||$pin|pinned" "workflow_dispatch||$pin|pinned" \
              "schedule|||schedule_floating" "workflow_dispatch|feature/x|feature/x|dispatch_input"; do
    IFS='|' read -r event dispatch want_ref want_mode <<<"$cell"
    want="$want_ref|$want_mode"
    got="$(run_chooser "$event" "$dispatch")" || { printf 'ops-checkout chooser failed for %s\n' "$event" >&2; status=1; continue; }
    [ "$got" = "$want" ] || { printf 'ops-checkout chooser for %s (dispatch "%s") gave ref|mode %s, want %s\n' "$event" "$dispatch" "$got" "$want" >&2; status=1; }
  done
  printf 'main\n' > "$dir/acr/ci/fullstack-ops.pin"
  if run_chooser pull_request "" >/dev/null; then
    printf 'ops-checkout chooser accepted a branch name as the pin\n' >&2; status=1
  fi
  rm -rf "$dir"
  return "$status"
}

# Codex #1768 r3 P3: the throwaway commits of these checks must not inherit the
# caller's git config. Commit signing with no reachable signer, or a failing
# hook, would fail them, and a check would then report a wrong decision instead
# of failing to run.
throwaway_git() {
  git -c commit.gpgsign=false -c core.hooksPath=/dev/null -c user.email=t@t -c user.name=t "$@"
}

# Codex #1768 r1 P2 / r2 P3: a re-pin PR changes the product slice, so the PR
# browser agreement job must run on it. This EXECUTES the decide step's own
# script against a throwaway repository whose head commit changes only the
# candidate path, and asserts run=true; an unrelated change must give
# run=false, so the decision is shown to discriminate, not just to say yes.
check_web_agreement_selects_ops_pin() {
  local file="$1" status=0 dir script candidate got
  dir="$(mktemp -d)"
  script="$dir/decide.sh"
  # shellcheck disable=SC2016  # ${PR_BASE}/${PR_HEAD} below are literal text the extracted script expands
  awk '
    /id: decide/ { in_step=1 }
    in_step && /^        run: \|$/ { in_run=1; next }
    in_run && /^      - / { exit }
    in_run && NF > 0 && !/^          / { exit }
    in_run { sub(/^          /, ""); print }
  ' "$file" \
    | sed -e 's/\${{ github\.event\.pull_request\.base\.sha }}/${PR_BASE}/' \
          -e 's/\${{ github\.event\.pull_request\.head\.sha }}/${PR_HEAD}/' > "$script"
  # shellcheck disable=SC2016  # ${{ is the literal GitHub expression marker
  if [ ! -s "$script" ] || grep -qF '${{' "$script"; then
    printf 'could not extract an executable web-agreement decide step from %s\n' "$file" >&2; rm -rf "$dir"; return 1
  fi
  decide_for() {
    local changed="$1" repo="$dir/repo-${RANDOM}" out
    out="$repo.out"
    throwaway_git init -q "$repo" || return 1
    throwaway_git -C "$repo" commit -q --allow-empty -m base || return 1
    mkdir -p "$repo/$(dirname "$changed")"
    printf 'x\n' > "$repo/$changed"
    throwaway_git -C "$repo" add -A || return 1
    throwaway_git -C "$repo" commit -q -m head || return 1
    : > "$out"
    (cd "$repo" && env PR_BASE="$(git rev-parse HEAD~1)" PR_HEAD="$(git rev-parse HEAD)" GITHUB_OUTPUT="$out" bash -e "$script") >/dev/null 2>&1 || return 1
    sed -n 's/^run=//p' "$out"
  }
  for candidate in ci/fullstack-ops.pin .github/actions/ops-checkout/action.yml; do
    got="$(decide_for "$candidate")" || { printf 'the web-agreement decide step failed to run for %s\n' "$candidate" >&2; status=1; continue; }
    [ "$got" = true ] || {
      printf 'the web-agreement decide step gives run=%s for a PR that changes only %s: a re-pin PR would skip the browser agreement\n' "$got" "$candidate" >&2; status=1; }
  done
  got="$(decide_for docs/unrelated-note.md)" || got=failed
  [ "$got" = false ] || {
    printf 'the web-agreement decide step gives run=%s for an unrelated change: it does not discriminate\n' "$got" >&2; status=1; }
  rm -rf "$dir"
  return "$status"
}

# A job uses dev-health-ops when it runs the ops-checkout action, names the ops
# checkout path, or names the ops repository. Codex #1775 r1 P2: selecting on
# the checkout path alone let a job that checked ops out to another path fall
# out of both the wiring and the failure-step checks.
job_uses_ops() {
  grep -qE 'actions/ops-checkout|dev-health/ops|dev-health-ops' <<<"$1"
}

check_fullstack_ops_checkout_wiring() {
  local file="$1" status=0 job block
  if grep -qF 'repository: full-chaos/dev-health-ops' "$file"; then
    printf '%s checks dev-health-ops out directly; every ops checkout must go through .github/actions/ops-checkout\n' "$file" >&2; status=1
  fi
  while IFS= read -r job; do
    block="$(job_block "$file" "$job")"
    job_uses_ops "$block" || continue
    grep -qxF '        uses: ./dev-health-acr/.github/actions/ops-checkout' <<<"$block" || {
      printf 'job %s uses dev-health/ops without the ops-checkout action\n' "$job" >&2; status=1; continue; }
    grep -qxF '        id: ops' <<<"$block" || {
      printf 'job %s: the ops-checkout step has no id ops, so its outputs cannot be named\n' "$job" >&2; status=1; }
    # shellcheck disable=SC2016
    grep -qxF '          dispatch_ref: ${{ inputs.ops_ref }}' <<<"$block" || {
      printf 'job %s does not pass the ops_ref dispatch input\n' "$job" >&2; status=1; }
    local last
    last="$(grep -E '^      - ' <<<"$block" | tail -1)"
    [ "$last" = '      - name: Name the dev-health-ops commit of a failed run' ] || {
      printf 'job %s: its last step is not the failed-run ops naming step (found: %s)\n' "$job" "$last" >&2; status=1; }
    awk '/- name: Name the dev-health-ops commit of a failed run/ { grab=1 } grab' <<<"$block" | grep -qxF '        if: failure()' || {
      printf 'job %s: the ops naming step does not run on failure\n' "$job" >&2; status=1; }
    # Codex #1775 r3 P2: all three outputs, exactly. The behaviour check
    # injects them itself, so only this check sees a dropped mapping.
    local naming mapping
    naming="$(awk '/- name: Name the dev-health-ops commit of a failed run/ { grab=1 } grab' <<<"$block")"
    # shellcheck disable=SC2016  # the ${{ }} expressions are literal workflow text
    for mapping in 'OPS_SHA: ${{ steps.ops.outputs.sha }}' 'OPS_MODE: ${{ steps.ops.outputs.mode }}' 'OPS_PIN: ${{ steps.ops.outputs.pin }}'; do
      grep -qxF "          $mapping" <<<"$naming" || {
        printf 'job %s: the ops naming step does not map %s\n' "$job" "$mapping" >&2; status=1; }
    done
  done < <(awk '/^jobs:/ { in_jobs=1; next } in_jobs && /^  [A-Za-z0-9_-]+:$/ { sub(/:$/, ""); sub(/^  /, ""); print }' "$file")
  return "$status"
}

# Codex #1768 r3 P3: the record step names the ops commit a run used. This
# EXECUTES the record step's own script against a throwaway ops repository
# whose HEAD is not the pin. It asserts that a floating run records HEAD, never
# the pin, and that a pinned run that did not check out the pin fails.
check_ops_checkout_record_behaviour() {
  local file="$1" status=0 dir script ops ops_head other
  dir="$(mktemp -d)"
  script="$dir/record.sh"
  awk '
    /name: Record the ops commit this job uses/ { in_step=1 }
    in_step && /^      run: \|$/ { in_run=1; next }
    in_run && /^    - / { exit }
    in_run && NF > 0 && !/^        / { exit }
    in_run { sub(/^        /, ""); print }
  ' "$file" > "$script"
  if [ ! -s "$script" ]; then
    printf 'ops-checkout: could not extract the record step script\n' >&2; rm -rf "$dir"; return 1
  fi
  ops="$dir/ops"
  if ! { throwaway_git init -q "$ops" && throwaway_git -C "$ops" commit -q --allow-empty -m ops; }; then
    printf 'ops-checkout record check: could not build the throwaway ops repository\n' >&2; rm -rf "$dir"; return 1
  fi
  ops_head="$(git -C "$ops" rev-parse HEAD)"
  other=0123456789abcdef0123456789abcdef01234567
  run_record() {
    : > "$dir/output"; : > "$dir/env"; : > "$dir/summary"
    env -i PATH="$PATH" HOME="$dir" OPS_PATH="$ops" MODE="$1" PIN="$2" \
      GITHUB_OUTPUT="$dir/output" GITHUB_ENV="$dir/env" GITHUB_STEP_SUMMARY="$dir/summary" \
      bash -e "$script" > "$dir/stdout" 2>&1
  }
  # Every mode records the same three things (codex #1775 r2 P2): the step
  # output, both job environment variables, and the summary's commit, mode
  # and pin rows.
  record_names() {
    local mode="$1" pin="$2" recorded ok=0
    recorded="$(sed -n 's/^sha=//p' "$dir/output")"
    [ "$recorded" = "$ops_head" ] || {
      printf 'ops-checkout record step in %s mode recorded sha %s, not the commit checked out (%s)\n' "$mode" "$recorded" "$ops_head" >&2; ok=1; }
    if ! { grep -qxF "E2E_OPS_REF=$ops_head" "$dir/env" && grep -qxF "E2E_OPS_REF_MODE=$mode" "$dir/env"; }; then
      printf 'ops-checkout record step in %s mode did not export E2E_OPS_REF=%s and E2E_OPS_REF_MODE=%s\n' "$mode" "$ops_head" "$mode" >&2; ok=1
    fi
    if ! { grep -qxF -- "- commit: \`$ops_head\`" "$dir/summary" && grep -qxF -- "- chosen by: \`$mode\`" "$dir/summary" \
        && grep -qxF -- "- pin (ci/fullstack-ops.pin): \`$pin\`" "$dir/summary"; }; then
      printf 'ops-checkout record step in %s mode: the summary does not name commit %s, mode %s and pin %s\n' "$mode" "$ops_head" "$mode" "$pin" >&2; ok=1
    fi
    return "$ok"
  }
  local mode
  for mode in schedule_floating dispatch_input; do
    run_record "$mode" "$other" || { printf 'ops-checkout record step failed in %s mode\n' "$mode" >&2; status=1; continue; }
    record_names "$mode" "$other" || status=1
    grep -qF 'did NOT use the pin' "$dir/summary" || {
      printf 'ops-checkout record step in %s mode: the summary does not say the pin was not used\n' "$mode" >&2; status=1; }
  done
  if run_record pinned "$ops_head"; then
    record_names pinned "$ops_head" || status=1
    ! grep -qF 'did NOT use the pin' "$dir/summary" || {
      printf 'ops-checkout record step says a pinned run did not use the pin\n' >&2; status=1; }
  else
    printf 'ops-checkout record step failed for a pinned run that checked out the pin\n' >&2; status=1
  fi
  if run_record pinned "$other"; then
    printf 'ops-checkout record step passed a pinned run that checked out %s, not the pin %s\n' "$ops_head" "$other" >&2; status=1
  else
    grep -qF "::error title=ops checkout::checked out $ops_head, not the pinned $other" "$dir/stdout" || {
      printf 'ops-checkout record step refused a pin mismatch without naming both commits\n' >&2; status=1; }
    # A mismatch still fails, and its only output names the commit checked out
    # (never the pin), so the failed-run step names it.
    [ "$(cat "$dir/output")" = "sha=$ops_head" ] || {
      printf 'ops-checkout record step on a pin mismatch wrote outputs [%s], want exactly sha=%s (the commit checked out)\n' "$(tr '\n' ' ' < "$dir/output")" "$ops_head" >&2; status=1; }
  fi
  rm -rf "$dir"
  return "$status"
}

# A pinned run whose checkout mismatches the pin: the record step's own output,
# fed to a failed-run step as the workflow wires it, names the commit checked
# out, never "not checked out" and never the pin as the commit.
check_pin_mismatch_names_head() {
  local action="$1" workflow="$2" status=0 dir ops ops_head other sha
  dir="$(mktemp -d)"
  awk '
    /name: Record the ops commit this job uses/ { in_step=1 }
    in_step && /^      run: \|$/ { in_run=1; next }
    in_run && /^    - / { exit }
    in_run && NF > 0 && !/^        / { exit }
    in_run { sub(/^        /, ""); print }
  ' "$action" > "$dir/record.sh"
  # Every failed-run step of the workflow, one file each (codex #1829 r1 P3).
  awk -v dir="$dir" '
    /name: Name the dev-health-ops commit of a failed run/ { n++; in_step=1; in_run=0; next }
    in_step && /^        run: \|$/ { in_run=1; next }
    in_run && (/^      - / || (NF > 0 && !/^          /)) { in_step=0; in_run=0 }
    in_run { line=$0; sub(/^          /, "", line); print line > (dir "/failure-" n ".sh") }
  ' "$workflow"
  local want steps
  want="$(grep -c 'name: Name the dev-health-ops commit of a failed run' "$workflow")"
  steps="$(find "$dir" -name 'failure-*.sh' -size +0 | wc -l | tr -d ' ')"
  if [ ! -s "$dir/record.sh" ] || [ "$want" -eq 0 ] || [ "$steps" -ne "$want" ]; then
    printf 'pin mismatch check: extracted the record step and %s of %s failed-run steps\n' "$steps" "$want" >&2; rm -rf "$dir"; return 1
  fi
  ops="$dir/ops"
  if ! { throwaway_git init -q "$ops" && throwaway_git -C "$ops" commit -q --allow-empty -m ops; }; then
    printf 'pin mismatch check: could not build the throwaway ops repository\n' >&2; rm -rf "$dir"; return 1
  fi
  ops_head="$(git -C "$ops" rev-parse HEAD)"
  other=0123456789abcdef0123456789abcdef01234567
  : > "$dir/output"; : > "$dir/env"; : > "$dir/summary"
  if env -i PATH="$PATH" HOME="$dir" OPS_PATH="$ops" MODE=pinned PIN="$other" \
      GITHUB_OUTPUT="$dir/output" GITHUB_ENV="$dir/env" GITHUB_STEP_SUMMARY="$dir/summary" \
      bash -e "$dir/record.sh" > "$dir/record.out" 2>&1; then
    printf 'pin mismatch check: the record step passed a pin mismatch\n' >&2; status=1
  fi
  sha="$(sed -n 's/^sha=//p' "$dir/output")"
  local step
  for step in "$dir"/failure-*.sh; do
    : > "$dir/summary"
    env -i PATH="$PATH" OPS_SHA="$sha" OPS_MODE=pinned OPS_PIN="$other" GITHUB_STEP_SUMMARY="$dir/summary" \
      bash -e "$step" > "$dir/failure.out" 2>&1 || { printf 'pin mismatch check: failed-run step %s itself failed\n' "${step##*/}" >&2; status=1; continue; }
    grep -qF "::error title=fullstack-acceptance failed::with dev-health-ops $ops_head (chosen by pinned; ci/fullstack-ops.pin $other)" "$dir/failure.out" || {
      printf 'pin mismatch check: failed-run step %s does not name the commit checked out (%s): %s\n' "${step##*/}" "$ops_head" "$(grep '^::error' "$dir/failure.out")" >&2; status=1; }
    ! grep -qF 'not checked out' "$dir/failure.out" || { printf 'pin mismatch check: failed-run step %s says "not checked out"\n' "${step##*/}" >&2; status=1; }
  done
  rm -rf "$dir"
  return "$status"
}

# Codex #1768 r3 P3: the wiring check proves each failure step is given the ops
# commit, not that it says it. This EXECUTES every ops job's failure step with
# the ops outputs set, and asserts its ::error line and its summary line carry
# the commit, the mode and the pin.
check_fullstack_failure_step_behaviour() {
  local file="$1" status=0 dir job block script checked=0
  local sha=fedcba9876543210fedcba9876543210fedcba98 pin=0123456789abcdef0123456789abcdef01234567 mode=schedule_floating
  dir="$(mktemp -d)"
  while IFS= read -r job; do
    block="$(job_block "$file" "$job")"
    job_uses_ops "$block" || continue
    script="$dir/$job.sh"
    awk '
      /- name: Name the dev-health-ops commit of a failed run/ { in_step=1 }
      in_step && /^        run: \|$/ { in_run=1; next }
      in_run && /^      - / { exit }
      in_run && NF > 0 && !/^          / { exit }
      in_run { sub(/^          /, ""); print }
    ' <<<"$block" > "$script"
    if [ ! -s "$script" ]; then
      printf 'job %s: could not extract the failed-run ops naming step script\n' "$job" >&2; status=1; continue
    fi
    : > "$dir/summary"
    if ! env -i PATH="$PATH" OPS_SHA="$sha" OPS_MODE="$mode" OPS_PIN="$pin" GITHUB_STEP_SUMMARY="$dir/summary" \
      bash -e "$script" > "$dir/stdout" 2>&1; then
      printf 'job %s: the failed-run ops naming step itself failed\n' "$job" >&2; status=1; continue
    fi
    checked=$((checked + 1))
    # Order matters (codex #1775 r1 P2): the commit comes right after
    # "dev-health-ops ", then the mode, then the pin, so swapped labels fail.
    awk -v s="$sha" -v m="$mode" -v p="$pin" '/^::error / && index($0, "dev-health-ops " s " ") && index($0, s) < index($0, m) && index($0, m) < index($0, p) { found=1 } END { exit !found }' "$dir/stdout" || {
      printf 'job %s: the failed-run step emits no ::error line naming ops %s (%s, pin %s)\n' "$job" "$sha" "$mode" "$pin" >&2; status=1; }
    awk -v s="$sha" -v m="$mode" -v p="$pin" 'index($0, "dev-health-ops " s " ") && index($0, s) < index($0, m) && index($0, m) < index($0, p) { found=1 } END { exit !found }' "$dir/summary" || {
      printf 'job %s: the failed-run step writes no summary line naming ops %s (%s, pin %s)\n' "$job" "$sha" "$mode" "$pin" >&2; status=1; }
  done < <(awk '/^jobs:/ { in_jobs=1; next } in_jobs && /^  [A-Za-z0-9_-]+:$/ { sub(/:$/, ""); sub(/^  /, ""); print }' "$file")
  [ "$checked" -gt 0 ] || { printf 'no failed-run ops naming step was executed in %s\n' "$file" >&2; status=1; }
  rm -rf "$dir"
  return "$status"
}


run_all_checks() {
  local file="$1"
  check_verify_job_exists "$file"
  check_needs_matches_jobs "$file"
  check_verify_if_always "$file"
  check_gate_rejects_nonsuccess "$file"
  check_go_cache "$file"
  check_gomodcache_wiring "$file"
  check_main_runs_get_a_verdict "$file"
  check_race_shard_agreement "$file"
  check_unit_shard_agreement "$file"
  check_reports_job "$file"
  check_reports_steps "$file"
  check_container_oci_scan_same_job "$file"
  check_isolated_devhealthschema_job "$file"
  check_endpoint_profile_gate_step "$file"
  check_wrong_class_gate_step "$file"
  check_pin_requires_full_sha "$file"
  check_pin_binds_checkout_ref "$file"
  check_ops_contract_sparse_list_carries_referenced_schemas "$file"
  check_vendored_lifecycle_contract_wiring "$file"
  check_race_runner_uses_variable "$file"
  check_first_stage_runner_uses_variable "$file"
  check_routed_jobs_fork_guarded "$file"
  check_routed_workflow_triggers "$file"
  check_runner_sources "$file"
  check_testcontainers_needs_mirror_preflight "$file"
  check_testcontainers_session_reap "$file"
  check_heavy_jobs_gated "$file"
  check_verify_reads_plan "$file"
  check_reach_gating "$file"
  check_observed_race_dedup "$file"
  check_race_json_all_jobs "$file"
  check_gomod_proxy_fallback "$file"
  check_container_switch_in_scope "$file"
  check_content_sanity_steps "$file"
}

# ---- positive run -------------------------------------------------------

run_all_checks "$workflow"
printf 'PASS: %s satisfies all workflow contract checks\n' "$workflow"
modcache_action="$repo_root/.github/actions/go-modcache/action.yml"
modcache_pins="$repo_root/scripts/ci/go-tool-pins.txt"
check_gomodcache_action "$modcache_action"
check_gomodcache_pins "$modcache_pins"
printf 'PASS: go-modcache action and tool pins satisfy the module cache checks\n'
fullstack_workflow="$repo_root/.github/workflows/fullstack-acceptance.yml"
check_gomod_proxy_fallback "$fullstack_workflow"
printf 'PASS: %s carries the GOPROXY fallback\n' "$fullstack_workflow"
mutation_workflow="$repo_root/.github/workflows/mutation-battery.yml"
check_gomod_proxy_fallback "$mutation_workflow"
printf 'PASS: %s carries the GOPROXY fallback\n' "$mutation_workflow"
dockerfile="$repo_root/Dockerfile"
check_dockerfile_gomod_proxy_fallback "$dockerfile"
printf 'PASS: %s carries the GOPROXY fallback in the build stage\n' "$dockerfile"
ci_full_workflow="$repo_root/.github/workflows/ci-full.yml"
check_no_label_trigger "$workflow"
check_no_label_trigger "$fullstack_workflow"
check_ci_full_caller "$ci_full_workflow"
printf 'PASS: only ci-full.yml starts on a label, only for ci-full on a draft, and the runs it calls cancel no pull request run\n'
ops_checkout_action="$repo_root/.github/actions/ops-checkout/action.yml"
fullstack_ops_pin="$repo_root/ci/fullstack-ops.pin"
check_fullstack_ops_pin "$fullstack_ops_pin"
check_ops_checkout_action "$ops_checkout_action"
check_fullstack_ops_checkout_wiring "$fullstack_workflow"
check_ops_checkout_chooser_behaviour "$ops_checkout_action" "$(tr -d '[:space:]' < "$fullstack_ops_pin")"
check_web_agreement_selects_ops_pin "$fullstack_workflow"
check_ops_checkout_record_behaviour "$ops_checkout_action"
check_fullstack_failure_step_behaviour "$fullstack_workflow"
check_pin_mismatch_names_head "$ops_checkout_action" "$fullstack_workflow"
printf 'PASS: fullstack-acceptance checks dev-health-ops out at the pin through one action and names it on failure\n'
printf 'PASS: the ops chooser, executed, pins PR/push/dispatch runs, floats only the schedule, and refuses a branch pin; a re-pin PR runs the browser agreement\n'
printf 'PASS: the ops record step, executed, records the commit checked out and refuses a pin mismatch; every failed-run step, executed, names the ops commit\n'
printf 'PASS: on a pin mismatch the record step still fails, outputs only the commit checked out, and a failed-run step fed that output names it\n'
for other_workflow in "$repo_root"/.github/workflows/*.yml; do
  check_container_switch_in_scope "$other_workflow"
done
printf 'PASS: every workflow that runs go tests carries ACR_CONTAINER_TESTS=1\n'

# The live-schema-parity job builds the ops go-worker image from the ops
# checkout with a plain `docker build`; a mirror.gcr.io blob 404 on its
# digest-pinned base image must not fail the job. The build runs in a bounded
# retry (3 tries, 10 s then 30 s) that fires only on that one transient line.
check_live_parity_build_retry() {
  local file="$1" script fake out rc tries
  script="$(awk '
    /^          build_log=/ { on = 1 }
    on { sub(/^          /, ""); print }
    on && /^done$/ { exit }
  ' "$file")"
  [ -n "$script" ] || { printf '%s: no build retry block in the live parity job\n' "${file##*/}" >&2; return 1; }
  grep -q 'docker build -q -f dev-health/ops/docker/go-worker.Dockerfile' <<<"$script" || {
    printf '%s: the retry block does not run the ops go-worker docker build\n' "${file##*/}" >&2; return 1; }
  [ "$(grep -c 'docker build -q -f dev-health/ops/docker/go-worker.Dockerfile' "$file")" -eq 1 ] || {
    printf '%s: the ops go-worker docker build must appear once, inside the retry\n' "${file##*/}" >&2; return 1; }
  fake="$(mktemp -d)"
  # shellcheck disable=SC2016
  printf '#!/usr/bin/env bash\necho "$1" >> "$FAKE_DIR/sleeps"\n' >"$fake/sleep"
  # shellcheck disable=SC2016
  printf '#!/usr/bin/env bash\nn=$(( $(cat "$FAKE_DIR/n" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$FAKE_DIR/n"\ncat "$FAKE_DIR/out.$n" 2>/dev/null || cat "$FAKE_DIR/out.last"\nexit "$(cat "$FAKE_DIR/rc.$n" 2>/dev/null || cat "$FAKE_DIR/rc.last")"\n' >"$fake/docker"
  chmod +x "$fake/sleep" "$fake/docker"
  local t1='#9 ERROR: failed to copy: httpReadSeeker: failed open: could not fetch content descriptor sha256:0000000000000000000000000000000000000000000000000000000000000000 (application/vnd.oci.image.layer.v1.tar+gzip) from remote: not found'
  run_case() { # name, expected rc, expected tries, expected sleeps, out.1, out.2, out.3
    rm -f "$fake"/n "$fake"/sleeps "$fake"/out.* "$fake"/rc.*
    [ -n "${5-}" ] && printf '%s\n' "$5" >"$fake/out.1"
    [ -n "${6-}" ] && printf '%s\n' "$6" >"$fake/out.2"
    [ -n "${7-}" ] && printf '%s\n' "$7" >"$fake/out.3"
    printf 1 >"$fake/rc.1"; printf 1 >"$fake/rc.2"; printf 1 >"$fake/rc.3"; printf 1 >"$fake/rc.last"; printf 'x' >"$fake/out.last"
    [ -n "${6-}" ] && [ "$6" = ok ] && { printf 0 >"$fake/rc.2"; : >"$fake/out.2"; }
    rc=0
    FAKE_DIR="$fake" PATH="$fake:$PATH" RUNNER_TEMP="$fake" net=n bash -c "set -euo pipefail; $script" >/dev/null 2>&1 || rc=$?
    tries="$(cat "$fake/n" 2>/dev/null || echo 0)"
    out="$(tr '\n' ' ' <"$fake/sleeps" 2>/dev/null || true)"
    if [ "$rc" -eq "$2" ] && [ "$tries" -eq "$3" ] && [ "$out" = "$4" ]; then return 0; fi
    printf '%s: %s: rc=%s tries=%s sleeps="%s" (want rc=%s tries=%s sleeps="%s")\n' "${file##*/}" "$1" "$rc" "$tries" "$out" "$2" "$3" "$4" >&2
    return 1
  }
  local status=0
  run_case 'blob 404 then success' 0 2 '10 ' "$t1" ok || status=1
  run_case 'blob 404 three times' 1 3 '10 30 ' "$t1" "$t1" "$t1" || status=1
  run_case 'other error fails at once' 1 1 '' 'ERROR: failed to solve: something else' || status=1
  run_case 'blob 404 plus an unrelated ERROR line fails at once' 1 1 '' "$t1"$'\n''ERROR: failed to solve: dial tcp: lookup registry: no such host' || status=1
  run_case 'blob 404 with a benign denied word outside the ERROR lines is retried' 0 2 '10 ' "$t1"$'\n''#4 note: access denied for a cache hint, ignored' ok || status=1
  run_case 'the two ERROR lines of one blob 404 are retried' 0 2 '10 ' "$t1"$'\n''ERROR: failed to build: failed to solve: failed to copy: httpReadSeeker: failed open: could not fetch content descriptor sha256:0000000000000000000000000000000000000000000000000000000000000000 (application/vnd.oci.image.layer.v1.tar+gzip) from remote: not found' ok || status=1
  run_case 'permanent line vetoes the 404' 1 1 '' "$t1"$'\n''ERROR: failed to solve: pull access denied' || status=1
  rm -rf "$fake"
  return "$status"
}
live_parity_build_retry_workflow="$fullstack_workflow"
check_live_parity_build_retry "$live_parity_build_retry_workflow"
printf 'PASS: the live parity job retries a mirror blob 404 on the ops image build (3 tries, 10 s / 30 s) and fails at once on anything else\n'

# CHAOS-14820: the web agreement job pre-pulls the stack base images in a
# bounded retry (3 tries, 10 s then 30 s) that fires only on a registry resolve
# error (one mirror.gcr.io HEAD error failed the whole gate).
check_web_prepull_retry() {
  local file="$1" script fake out rc
  script="$(awk '
    /name: Pre-pull the stack base images/ { seen = 1 }
    seen && /^          set -euo pipefail$/ { on = 1 }
    on { sub(/^          /, ""); print }
    on && /^done <<<"\$images"$/ { exit }
  ' "$file")"
  [ -n "$script" ] || { printf '%s: no pre-pull retry block in the web agreement job\n' "${file##*/}" >&2; return 1; }
  [ "$(grep -c 'docker pull -q' "$file")" -eq 1 ] || {
    printf '%s: the base image docker pull must appear once, inside the retry\n' "${file##*/}" >&2; return 1; }
  fake="$(mktemp -d)"
  mkdir -p "$fake/w/dev-health/ops" "$fake/w/dev-health-acr/.github/fullstack"
  printf 'services:\n  auth-issuer-tls-init:\n    image: mirror.gcr.io/library/golang:1.27.4-alpine@sha256:0000000000000000000000000000000000000000000000000000000000000000\n  other:\n    image: x\n' >"$fake/w/dev-health/ops/compose.yml"
  cp "$repo_root/.github/fullstack/compose.ci.yml" "$fake/w/dev-health-acr/.github/fullstack/compose.ci.yml"
  # shellcheck disable=SC2016
  printf '#!/usr/bin/env bash\necho "$1" >> "$FAKE_DIR/sleeps"\n' >"$fake/sleep"
  # shellcheck disable=SC2016
  printf '#!/usr/bin/env bash\nn=$(( $(cat "$FAKE_DIR/n" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$FAKE_DIR/n"\ncat "$FAKE_DIR/out.$n" 2>/dev/null || true\nexit "$(cat "$FAKE_DIR/rc.$n" 2>/dev/null || echo 0)"\n' >"$fake/docker"
  chmod +x "$fake/sleep" "$fake/docker"
  local head_err='Error response from daemon: failed to resolve reference "mirror.gcr.io/library/golang@sha256:0a5f7fe796599ff487605987432e7619ae45beeb2fba4c2ce0b907879932aebf": unexpected status from HEAD request to https://mirror.gcr.io/v2/library/golang/manifests/sha256:0a5f7fe796599ff487605987432e7619ae45beeb2fba4c2ce0b907879932aebf: 503 Service Unavailable'
  run_case() { # name, expected rc, expected sleeps, failing pull out, count of failing pulls
    rm -f "$fake"/n "$fake"/sleeps "$fake"/out.* "$fake"/rc.*
    local i
    for i in $(seq 1 "$5"); do printf '%s\n' "$4" >"$fake/out.$i"; printf 1 >"$fake/rc.$i"; done
    rc=0
    (cd "$fake/w" && FAKE_DIR="$fake" PATH="$fake:$PATH" RUNNER_TEMP="$fake" bash -c "set -euo pipefail; $script") >/dev/null 2>&1 || rc=$?
    out="$(tr '\n' ' ' <"$fake/sleeps" 2>/dev/null || true)"
    if [ "$rc" -eq "$2" ] && [ "$out" = "$3" ]; then return 0; fi
    printf '%s: %s: rc=%s sleeps="%s" (want rc=%s sleeps="%s")\n' "${file##*/}" "$1" "$rc" "$out" "$2" "$3" >&2
    return 1
  }
  local status=0
  run_case 'HEAD error then success' 0 '10 ' "$head_err" 1 || status=1
  run_case 'HEAD error twice then success' 0 '10 30 ' "$head_err" 2 || status=1
  run_case 'HEAD error three times' 1 '10 30 ' "$head_err" 3 || status=1
  run_case 'other error fails at once' 1 '' 'Error response from daemon: pull access denied for x, repository does not exist' 3 || status=1
  run_case 'HEAD error plus an unrelated Error line fails at once' 1 '' "$head_err"$'\n''Error response from daemon: pull access denied for x' 3 || status=1
  rm -rf "$fake"
  return "$status"
}
check_web_prepull_retry "$fullstack_workflow"
printf 'PASS: the web agreement job pre-pulls the stack base images with a bounded retry on a registry resolve error only\n'

# CHAOS-11151: fullstack-acceptance and mutation-battery restore the one Go
# module cache through the go-modcache action; neither keeps a cache of its own
# (setup-go `cache: true`, or actions/cache). release.yml keeps its exact-key
# cache: CodeQL flags a go-modcache restore in a job that publishes a release
# (actions/cache-poisoning/poisonable-step).
check_no_own_go_cache() {
  local file="$1" code
  code="$(grep -vE '^[[:space:]]*#' "$file")"
  if grep -qE 'cache:[[:space:]]*true|cache-dependency-path:|uses:[[:space:]]*actions/cache@' <<<"$code"; then
    printf '%s: carries its own Go cache step (setup-go cache or actions/cache)\n' "${file##*/}" >&2
    return 1
  fi
  grep -q 'uses: .*\.github/actions/go-modcache' <<<"$code" || {
    printf '%s: does not use the go-modcache action\n' "${file##*/}" >&2
    return 1
  }
}
for own_cache_file in fullstack-acceptance mutation-battery; do
  check_no_own_go_cache "$repo_root/.github/workflows/$own_cache_file.yml"
done
printf 'PASS: fullstack-acceptance and mutation-battery use the go-modcache action and keep no cache of their own\n'

# ---- negative controls ---------------------------------------------------
# Each mutation below must make its corresponding check FAIL. mktemp -d
# output is cleaned up on exit regardless of how the script ends.

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

assert_check_fails() {
  local desc="$1" fn="$2" file="$3"
  if "$fn" "$file" 2>/dev/null; then
    printf 'NEGATIVE CONTROL FAILED: %s -- "%s" passed on a mutated file that should have failed it\n' \
      "$desc" "$fn" >&2
    exit 1
  fi
}

# (live-parity-retry) the ops image build goes back to a bare docker build.
live_parity_bare_build="$tmpdir/live-parity-bare-build.yml"
awk '
  /^          build_log=/ { skip = 1 }
  skip && /^          done$/ { skip = 0
    print "          docker build -q -f dev-health/ops/docker/go-worker.Dockerfile --target dho -t \"${net}-dho\" dev-health/ops"; next }
  !skip { print }
' "$fullstack_workflow" > "$live_parity_bare_build"
assert_check_fails 'bare docker build in the live parity job' check_live_parity_build_retry "$live_parity_bare_build"

# (a) drop one job name from verify's needs.
needs_missing_job="$tmpdir/needs-missing-job.yml"
awk '/^ {6}- build$/ { next } { print }' "$workflow" > "$needs_missing_job"
assert_check_fails 'dropped "build" from verify.needs' check_needs_matches_jobs "$needs_missing_job"

# (b) remove "if: '!cancelled()'" from verify.
missing_if_always="$tmpdir/missing-if-always.yml"
awk '!done && /^ {4}if: .!cancelled\(\)./ { done=1; next } { print }' "$workflow" > "$missing_if_always"
assert_check_fails 'removed if: !cancelled() from verify' check_verify_if_always "$missing_if_always"

# (b2) verify reverts to the older `always()` gate -- would spin up (and,
# via its own steps, potentially report on) a cancelled/superseded run.
verify_uses_always="$tmpdir/verify-uses-always.yml"
awk '!done && /^ {4}if: .!cancelled\(\)./ { sub(/if: .!cancelled\(\)./, "if: always()"); done=1 } { print }' \
  "$workflow" > "$verify_uses_always"
assert_check_fails 'verify reverted to if: always()' check_verify_if_always "$verify_uses_always"

# (c) flip a HOSTED job's "cache: true" to "cache: false" -- hosted legs
# have no shared mount and should keep using setup-go's own cache.
cache_false="$tmpdir/cache-false.yml"
awk '!done && /cache: true/ { sub(/cache: true/, "cache: false"); done=1 } { print }' "$workflow" > "$cache_false"
assert_check_fails 'flipped a hosted job'"'"'s cache: true to cache: false' check_go_cache "$cache_false"

# (gomodcache) a consumer that restores in warm mode (a second saver), one that
# no longer needs gomodcache, one with no restore step, an action whose restore
# falls back with no warning or fails on a cache service error again, an action
# that downloads in warm mode only, an action that saves in every mode, and a stale pin.
modcache_two_savers="$tmpdir/modcache-two-savers.yml"
awk '/^        with: \{mode: restore\}$/ && !done { sub(/restore/, "warm"); done=1 } { print }' "$workflow" > "$modcache_two_savers"
cmp -s "$workflow" "$modcache_two_savers" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_two_savers did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'a second job warms the module cache' check_gomodcache_wiring "$modcache_two_savers"
modcache_no_needs="$tmpdir/modcache-no-needs.yml"
awk '/^ {6}- gomodcache$/ && ++n == 5 { next } { print }' "$workflow" > "$modcache_no_needs"
cmp -s "$workflow" "$modcache_no_needs" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_no_needs did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'a Go job stopped needing gomodcache' check_gomodcache_wiring "$modcache_no_needs"
modcache_no_restore="$tmpdir/modcache-no-restore.yml"
awk '/^      - uses: .\/.github\/actions\/go-modcache$/ { n++ } n == 4 && /^      - uses: .\/.github\/actions\/go-modcache$/ { getline; getline; next } { print }' "$workflow" > "$modcache_no_restore"
cmp -s "$workflow" "$modcache_no_restore" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_no_restore did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'a Go job dropped its module cache restore' check_gomodcache_wiring "$modcache_no_restore"
modcache_silent_miss="$tmpdir/modcache-silent-miss.yml"
sed '/::warning title=go-modcache::/d' "$modcache_action" > "$modcache_silent_miss"
cmp -s "$modcache_action" "$modcache_silent_miss" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_silent_miss did not change the action\n' >&2; exit 1; }
assert_check_fails 'the restore fallback downloads with no warning' check_gomodcache_action "$modcache_silent_miss"
modcache_fail_on_miss="$tmpdir/modcache-fail-on-miss.yml"
sed "s/^        fail-on-cache-miss: false\$/        fail-on-cache-miss: \${{ inputs.mode == 'restore' }}/" "$modcache_action" > "$modcache_fail_on_miss"
cmp -s "$modcache_action" "$modcache_fail_on_miss" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_fail_on_miss did not change the action\n' >&2; exit 1; }
assert_check_fails 'the restore fails the job on a cache service error again' check_gomodcache_action "$modcache_fail_on_miss"
modcache_warm_only_download="$tmpdir/modcache-warm-only-download.yml"
sed "s/^      if: \${{ steps.restore.outputs.cache-hit != 'true' }}\$/      if: \${{ inputs.mode == 'warm' \&\& steps.restore.outputs.cache-hit != 'true' }}/" "$modcache_action" > "$modcache_warm_only_download"
cmp -s "$modcache_action" "$modcache_warm_only_download" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_warm_only_download did not change the action\n' >&2; exit 1; }
assert_check_fails 'the download runs in warm mode only again' check_gomodcache_action "$modcache_warm_only_download"
modcache_warn_every_mode="$tmpdir/modcache-warn-every-mode.yml"
sed "s/^        if \\[ \"\\\$MODE\" = restore \\]; then\$/        if true; then/" "$modcache_action" > "$modcache_warn_every_mode"
cmp -s "$modcache_action" "$modcache_warn_every_mode" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_warn_every_mode did not change the action\n' >&2; exit 1; }
assert_check_fails 'the fallback warning fires in warm mode too' check_gomodcache_action "$modcache_warn_every_mode"
modcache_save_always="$tmpdir/modcache-save-always.yml"
sed "s/^      if: \${{ inputs.mode == 'warm' \&\& steps.restore.outputs.cache-hit != 'true' }}\$/      if: \${{ true }}/" "$modcache_action" > "$modcache_save_always"
cmp -s "$modcache_action" "$modcache_save_always" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_save_always did not change the action\n' >&2; exit 1; }
assert_check_fails 'every mode saves the module cache' check_gomodcache_action "$modcache_save_always"
modcache_key_no_gomod="$tmpdir/modcache-key-no-gomod.yml"
sed 's/cat go.mod go.sum /cat go.sum /' "$modcache_action" > "$modcache_key_no_gomod"
cmp -s "$modcache_action" "$modcache_key_no_gomod" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_key_no_gomod did not change the action\n' >&2; exit 1; }
assert_check_fails 'the cache key stopped hashing go.mod' check_gomodcache_action "$modcache_key_no_gomod"
modcache_shared_dir="$tmpdir/modcache-shared-dir.yml"
sed '/GITHUB_ENV/d' "$modcache_action" > "$modcache_shared_dir"
cmp -s "$modcache_action" "$modcache_shared_dir" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_shared_dir did not change the action\n' >&2; exit 1; }
assert_check_fails 'the restore targets setup-go'"'"'s module directory again' check_gomodcache_action "$modcache_shared_dir"
modcache_key_no_pins="$tmpdir/modcache-key-no-pins.yml"
# shellcheck disable=SC2016
sed 's/ go.sum "$root\/scripts\/ci\/go-tool-pins.txt" | sha256sum/ go.sum | sha256sum/' "$modcache_action" > "$modcache_key_no_pins"
cmp -s "$modcache_action" "$modcache_key_no_pins" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_key_no_pins did not change the action\n' >&2; exit 1; }
assert_check_fails 'the cache key stopped hashing the tool pins' check_gomodcache_action "$modcache_key_no_pins"
modcache_no_summary="$tmpdir/modcache-no-summary.yml"
sed '/GITHUB_STEP_SUMMARY/d' "$modcache_action" > "$modcache_no_summary"
cmp -s "$modcache_action" "$modcache_no_summary" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_no_summary did not change the action\n' >&2; exit 1; }
assert_check_fails 'the restore fallback writes no job-summary line' check_gomodcache_action "$modcache_no_summary"
modcache_summary_no_key="$tmpdir/modcache-summary-no-key.yml"
sed "s/ \"\\\$KEY\" >> \"\\\$GITHUB_STEP_SUMMARY\"/ >> \"\\\$GITHUB_STEP_SUMMARY\"/" "$modcache_action" > "$modcache_summary_no_key"
cmp -s "$modcache_action" "$modcache_summary_no_key" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_summary_no_key did not change the action\n' >&2; exit 1; }
assert_check_fails 'the job-summary line stopped naming the cache key' check_gomodcache_action "$modcache_summary_no_key"
modcache_key_v2="$tmpdir/modcache-key-v2.yml"
sed 's/key=gomod-v3-/key=gomod-v2-/' "$modcache_action" > "$modcache_key_v2"
cmp -s "$modcache_action" "$modcache_key_v2" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_key_v2 did not change the action\n' >&2; exit 1; }
assert_check_fails 'the cache key went back to the whole-cache v2 prefix' check_gomodcache_action "$modcache_key_v2"
modcache_whole_dir="$tmpdir/modcache-whole-dir.yml"
sed 's#(go env GOMODCACHE)/cache/download"#(go env GOMODCACHE)"#' "$modcache_action" > "$modcache_whole_dir"
cmp -s "$modcache_action" "$modcache_whole_dir" && { printf 'NEGATIVE CONTROL SETUP FAILED: modcache_whole_dir did not change the action\n' >&2; exit 1; }
assert_check_fails 'the module cache entry holds the extracted module trees again' check_gomodcache_action "$modcache_whole_dir"

# CHAOS-11974 negative controls. Each mutation must change its file and fail its check.
mutate_or_die() {
  local src="$1" dst="$2" desc="$3"
  cmp -s "$src" "$dst" && { printf 'NEGATIVE CONTROL SETUP FAILED: %s did not change the file\n' "$desc" >&2; exit 1; }
  return 0
}
pin_branch="$tmpdir/fullstack-ops-pin-branch"
printf 'main\n' > "$pin_branch"
assert_check_fails 'the fullstack ops pin names a branch' check_fullstack_ops_pin "$pin_branch"
pin_short="$tmpdir/fullstack-ops-pin-short"
cut -c1-12 "$fullstack_ops_pin" > "$pin_short"
assert_check_fails 'the fullstack ops pin is abbreviated' check_fullstack_ops_pin "$pin_short"
action_loose_regex="$tmpdir/ops-checkout-loose-regex.yml"
sed 's/\^\[0-9a-f\]{40}\$/^[a-z0-9]+$/' "$ops_checkout_action" > "$action_loose_regex"
mutate_or_die "$ops_checkout_action" "$action_loose_regex" 'action_loose_regex'
assert_check_fails 'the ops pin check accepts a branch name' check_ops_checkout_action "$action_loose_regex"
action_floating_checkout="$tmpdir/ops-checkout-floating.yml"
sed 's/ref: ${{ steps.choose.outputs.ref }}/ref: main/' "$ops_checkout_action" > "$action_floating_checkout"
mutate_or_die "$ops_checkout_action" "$action_floating_checkout" 'action_floating_checkout'
assert_check_fails 'the ops checkout follows main while the pin is validated' check_ops_checkout_action "$action_floating_checkout"
action_pr_floats="$tmpdir/ops-checkout-pr-floats.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
sed 's/\[ "\$GITHUB_EVENT_NAME" = schedule \]/[ "$GITHUB_EVENT_NAME" = pull_request ]/' "$ops_checkout_action" > "$action_pr_floats"
mutate_or_die "$ops_checkout_action" "$action_pr_floats" 'action_pr_floats'
assert_check_fails 'pull requests float on ops main' check_ops_checkout_action "$action_pr_floats"
action_no_verify="$tmpdir/ops-checkout-no-verify.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
sed 's/if \[ "\$MODE" = pinned \] && \[ "\$sha" != "\$PIN" \]; then/if false; then/' "$ops_checkout_action" > "$action_no_verify"
mutate_or_die "$ops_checkout_action" "$action_no_verify" 'action_no_verify'
assert_check_fails 'a pinned run no longer verifies the pin it checked out' check_ops_checkout_action "$action_no_verify"
wiring_direct="$tmpdir/fullstack-direct-ops.yml"
awk '{ print } /uses: .\/dev-health-acr\/.github\/actions\/ops-checkout/ && !done { print "      - uses: actions/checkout@9c091bb21b7c1c1d1991bb908d89e4e9dddfe3e0"; print "        with:"; print "          repository: full-chaos/dev-health-ops"; print "          path: dev-health/ops2"; done=1 }' "$fullstack_workflow" > "$wiring_direct"
mutate_or_die "$fullstack_workflow" "$wiring_direct" 'wiring_direct'
assert_check_fails 'a job checks dev-health-ops out directly again' check_fullstack_ops_checkout_wiring "$wiring_direct"
wiring_no_failure_step="$tmpdir/fullstack-no-failure-step.yml"
awk '/- name: Name the dev-health-ops commit of a failed run/ && !done { skip=1; done=1; next } skip && /^      - |^  [A-Za-z0-9_-]+:$|^$/ { skip=0 } !skip { print }' "$fullstack_workflow" > "$wiring_no_failure_step"
mutate_or_die "$fullstack_workflow" "$wiring_no_failure_step" 'wiring_no_failure_step'
assert_check_fails 'a job lost the failed-run ops naming step' check_fullstack_ops_checkout_wiring "$wiring_no_failure_step"
wiring_always="$tmpdir/fullstack-naming-always.yml"
sed 's/^        if: failure()$/        if: always()/' "$fullstack_workflow" > "$wiring_always"
mutate_or_die "$fullstack_workflow" "$wiring_always" 'wiring_always'
assert_check_fails 'the ops naming step runs on success too' check_fullstack_ops_checkout_wiring "$wiring_always"
chooser_pr_floats="$tmpdir/ops-checkout-chooser-pr-floats.yml"
awk '{ print } /^          ref="\$pin"$/ && !done { print "          ref=\"\""; print "          mode=schedule_floating"; done=1 }' "$ops_checkout_action" > "$chooser_pr_floats"
mutate_or_die "$ops_checkout_action" "$chooser_pr_floats" 'chooser_pr_floats'
check_ops_checkout_action "$chooser_pr_floats" 2>/dev/null && printf 'NOTE: the text check alone passes this mutation (codex #1768 r1 P3); the behaviour check must not\n'
behaviour_check() { check_ops_checkout_chooser_behaviour "$1" "$(tr -d '[:space:]' < "$fullstack_ops_pin")"; }
assert_check_fails 'the chooser overwrites the pinned ref with a float' behaviour_check "$chooser_pr_floats"
chooser_schedule_pinned="$tmpdir/ops-checkout-chooser-schedule-pinned.yml"
awk '/^          ref=""$/ && !done { print "          ref=\"$pin\""; done=1; next } { print }' "$ops_checkout_action" > "$chooser_schedule_pinned"
mutate_or_die "$ops_checkout_action" "$chooser_schedule_pinned" 'chooser_schedule_pinned'
assert_check_fails 'the schedule canary no longer floats' behaviour_check "$chooser_schedule_pinned"
chooser_dispatch_ignored="$tmpdir/ops-checkout-chooser-dispatch-ignored.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
sed 's/^        if \[ -n "\$DISPATCH_REF" \]; then$/        if false; then/' "$ops_checkout_action" > "$chooser_dispatch_ignored"
mutate_or_die "$ops_checkout_action" "$chooser_dispatch_ignored" 'chooser_dispatch_ignored'
assert_check_fails 'the dispatch ops_ref is ignored' behaviour_check "$chooser_dispatch_ignored"
selector_no_pin="$tmpdir/fullstack-selector-no-pin.yml"
awk '!/paths="\$\{paths\}\|ci\/fullstack-ops\\.pin"/' "$fullstack_workflow" > "$selector_no_pin"
mutate_or_die "$fullstack_workflow" "$selector_no_pin" 'selector_no_pin'
assert_check_fails 'the browser agreement selector lost the ops pin' check_web_agreement_selects_ops_pin "$selector_no_pin"
selector_no_action="$tmpdir/fullstack-selector-no-action.yml"
awk '!/paths="\$\{paths\}\|\\.github\/actions\/ops-checkout\/"/' "$fullstack_workflow" > "$selector_no_action"
mutate_or_die "$fullstack_workflow" "$selector_no_action" 'selector_no_action'
assert_check_fails 'the browser agreement selector lost the ops-checkout action' check_web_agreement_selects_ops_pin "$selector_no_action"
decide_forced_false="$tmpdir/fullstack-decide-forced-false.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the workflow
sed 's/^          if git diff --name-only "\$base" "\$head" | grep -Eq "\$paths"; then$/          if false; then/' "$fullstack_workflow" > "$decide_forced_false"
mutate_or_die "$fullstack_workflow" "$decide_forced_false" 'decide_forced_false'
assert_check_fails 'the browser agreement decision is forced false' check_web_agreement_selects_ops_pin "$decide_forced_false"
decide_forced_true="$tmpdir/fullstack-decide-forced-true.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the workflow
sed 's/^          if git diff --name-only "\$base" "\$head" | grep -Eq "\$paths"; then$/          if true; then/' "$fullstack_workflow" > "$decide_forced_true"
mutate_or_die "$fullstack_workflow" "$decide_forced_true" 'decide_forced_true'
assert_check_fails 'the browser agreement decision no longer discriminates' check_web_agreement_selects_ops_pin "$decide_forced_true"
record_sha_is_pin="$tmpdir/ops-checkout-record-sha-is-pin.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
sed 's/^        sha="\$(git -C "\$OPS_PATH" rev-parse HEAD)"$/        sha="$PIN"/' "$ops_checkout_action" > "$record_sha_is_pin"
mutate_or_die "$ops_checkout_action" "$record_sha_is_pin" 'record_sha_is_pin'
assert_check_fails 'the record step reports the pin as the commit it used' check_ops_checkout_record_behaviour "$record_sha_is_pin"
# One clause at a time: the step output, the job environment and the summary
# each name the pin instead of the commit checked out. The lines are matched
# and replaced literally (ENVIRON, so awk applies no escapes).
replace_literal_line() {
  FROM="$3" TO="$4" awk '$0 == ENVIRON["FROM"] && !done { print ENVIRON["TO"]; done=1; next } { print }' "$1" > "$2"
}
record_output_is_pin="$tmpdir/ops-checkout-record-output-is-pin.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
replace_literal_line "$ops_checkout_action" "$record_output_is_pin" \
  "        printf 'sha=%s\n' \"\$sha\" >> \"\$GITHUB_OUTPUT\"" \
  "        printf 'sha=%s\n' \"\$PIN\" >> \"\$GITHUB_OUTPUT\""
mutate_or_die "$ops_checkout_action" "$record_output_is_pin" 'record_output_is_pin'
assert_check_fails 'the record step output names the pin' check_ops_checkout_record_behaviour "$record_output_is_pin"
record_env_is_pin="$tmpdir/ops-checkout-record-env-is-pin.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
replace_literal_line "$ops_checkout_action" "$record_env_is_pin" \
  "        printf 'E2E_OPS_REF=%s\nE2E_OPS_REF_MODE=%s\n' \"\$sha\" \"\$MODE\" >> \"\$GITHUB_ENV\"" \
  "        printf 'E2E_OPS_REF=%s\nE2E_OPS_REF_MODE=%s\n' \"\$PIN\" \"\$MODE\" >> \"\$GITHUB_ENV\""
mutate_or_die "$ops_checkout_action" "$record_env_is_pin" 'record_env_is_pin'
assert_check_fails 'the record step exports the pin as E2E_OPS_REF' check_ops_checkout_record_behaviour "$record_env_is_pin"
record_summary_is_pin="$tmpdir/ops-checkout-record-summary-is-pin.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
replace_literal_line "$ops_checkout_action" "$record_summary_is_pin" \
  '          echo "- commit: \`$sha\`"' \
  '          echo "- commit: \`$PIN\`"'
mutate_or_die "$ops_checkout_action" "$record_summary_is_pin" 'record_summary_is_pin'
assert_check_fails 'the record step summary names the pin as the commit' check_ops_checkout_record_behaviour "$record_summary_is_pin"
record_env_skips_pinned="$tmpdir/ops-checkout-record-env-skips-pinned.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
replace_literal_line "$ops_checkout_action" "$record_env_skips_pinned" \
  "        printf 'E2E_OPS_REF=%s\nE2E_OPS_REF_MODE=%s\n' \"\$sha\" \"\$MODE\" >> \"\$GITHUB_ENV\"" \
  "        [ \"\$MODE\" = pinned ] || printf 'E2E_OPS_REF=%s\nE2E_OPS_REF_MODE=%s\n' \"\$sha\" \"\$MODE\" >> \"\$GITHUB_ENV\""
mutate_or_die "$ops_checkout_action" "$record_env_skips_pinned" 'record_env_skips_pinned'
assert_check_fails 'a pinned run no longer exports E2E_OPS_REF' check_ops_checkout_record_behaviour "$record_env_skips_pinned"
record_summary_no_mode="$tmpdir/ops-checkout-record-summary-no-mode.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
replace_literal_line "$ops_checkout_action" "$record_summary_no_mode" '          echo "- chosen by: \`$MODE\`"' '          :'
mutate_or_die "$ops_checkout_action" "$record_summary_no_mode" 'record_summary_no_mode'
assert_check_fails 'the record step summary lost the mode row' check_ops_checkout_record_behaviour "$record_summary_no_mode"
record_summary_no_pin="$tmpdir/ops-checkout-record-summary-no-pin.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
replace_literal_line "$ops_checkout_action" "$record_summary_no_pin" '          echo "- pin (ci/fullstack-ops.pin): \`$PIN\`"' '          :'
mutate_or_die "$ops_checkout_action" "$record_summary_no_pin" 'record_summary_no_pin'
assert_check_fails 'the record step summary lost the pin row' check_ops_checkout_record_behaviour "$record_summary_no_pin"
record_mismatch_passes="$tmpdir/ops-checkout-record-mismatch-passes.yml"
awk '/not the pinned %s/ { flag=1; print; next } flag && /^          exit 1$/ { flag=0; next } { flag=0; print }' "$ops_checkout_action" > "$record_mismatch_passes"
mutate_or_die "$ops_checkout_action" "$record_mismatch_passes" 'record_mismatch_passes'
check_ops_checkout_action "$record_mismatch_passes" 2>/dev/null && printf 'NOTE: the text check alone passes a pin mismatch that does not exit (codex #1768 r3 P3); the behaviour check must not\n'
assert_check_fails 'a pinned run that did not check out the pin no longer fails' check_ops_checkout_record_behaviour "$record_mismatch_passes"
# The old behaviour: a pin mismatch writes no output, so the failed-run step
# says "not checked out". assert_check_fails passes one file, so the plants run
# the mismatch check through a wrapper bound to the real workflow.
check_pin_mismatch_names_head_in_fullstack() { check_pin_mismatch_names_head "$1" "$fullstack_workflow"; }
record_mismatch_no_output="$tmpdir/ops-checkout-record-mismatch-no-output.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
replace_literal_line "$ops_checkout_action" "$record_mismatch_no_output" \
  "          printf 'sha=%s\n' \"\$sha\" >> \"\$GITHUB_OUTPUT\"" \
  '          :'
mutate_or_die "$ops_checkout_action" "$record_mismatch_no_output" 'record_mismatch_no_output'
assert_check_fails 'a pin mismatch writes no output again' check_ops_checkout_record_behaviour "$record_mismatch_no_output"
assert_check_fails 'a pin mismatch writes no output again (fed to the failed-run step)' check_pin_mismatch_names_head_in_fullstack "$record_mismatch_no_output"
record_mismatch_output_is_pin="$tmpdir/ops-checkout-record-mismatch-output-is-pin.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the action file
replace_literal_line "$ops_checkout_action" "$record_mismatch_output_is_pin" \
  "          printf 'sha=%s\n' \"\$sha\" >> \"\$GITHUB_OUTPUT\"" \
  "          printf 'sha=%s\n' \"\$PIN\" >> \"\$GITHUB_OUTPUT\""
mutate_or_die "$ops_checkout_action" "$record_mismatch_output_is_pin" 'record_mismatch_output_is_pin'
assert_check_fails 'a pin mismatch outputs the pin as the commit' check_ops_checkout_record_behaviour "$record_mismatch_output_is_pin"
assert_check_fails 'a pin mismatch outputs the pin as the commit (fed to the failed-run step)' check_pin_mismatch_names_head_in_fullstack "$record_mismatch_output_is_pin"
# Only the LAST job's failed-run step names the pin as the commit: the mismatch
# check runs every failed-run step, not only the first (codex #1829 r1 P3).
failure_step_last_swapped="$tmpdir/fullstack-failure-step-last-swapped.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the workflow
FROM='          echo "::error title=fullstack-acceptance failed::with dev-health-ops $sha (chosen by $mode; ci/fullstack-ops.pin $pin)"' \
TO='          echo "::error title=fullstack-acceptance failed::with dev-health-ops $pin (chosen by $mode; ci/fullstack-ops.pin $sha)"' \
  awk 'NR == FNR { if ($0 == ENVIRON["FROM"]) last = FNR; next } FNR == last { print ENVIRON["TO"]; next } { print }' \
  "$fullstack_workflow" "$fullstack_workflow" > "$failure_step_last_swapped"
mutate_or_die "$fullstack_workflow" "$failure_step_last_swapped" 'failure_step_last_swapped'
check_pin_mismatch_names_head_last_swapped() { check_pin_mismatch_names_head "$1" "$failure_step_last_swapped"; }
assert_check_fails 'the last failed-run step names the pin as the commit on a pin mismatch' check_pin_mismatch_names_head_last_swapped "$ops_checkout_action"
failure_step_no_error="$tmpdir/fullstack-failure-step-no-error.yml"
awk '/^          echo "::error title=fullstack-acceptance failed::/ && !done { print "          :"; done=1; next } { print }' "$fullstack_workflow" > "$failure_step_no_error"
mutate_or_die "$fullstack_workflow" "$failure_step_no_error" 'failure_step_no_error'
check_fullstack_ops_checkout_wiring "$failure_step_no_error" 2>/dev/null && printf 'NOTE: the wiring check alone passes a failure step that emits nothing (codex #1768 r3 P3); the behaviour check must not\n'
assert_check_fails 'the first job'"'"'s failure step emits no ::error line' check_fullstack_failure_step_behaviour "$failure_step_no_error"
failure_step_swapped="$tmpdir/fullstack-failure-step-swapped.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the workflow
replace_literal_line "$fullstack_workflow" "$failure_step_swapped" \
  '          echo "::error title=fullstack-acceptance failed::with dev-health-ops $sha (chosen by $mode; ci/fullstack-ops.pin $pin)"' \
  '          echo "::error title=fullstack-acceptance failed::with dev-health-ops $pin (chosen by $mode; ci/fullstack-ops.pin $sha)"'
mutate_or_die "$fullstack_workflow" "$failure_step_swapped" 'failure_step_swapped'
assert_check_fails 'the first job'"'"'s failure step names the pin as the commit' check_fullstack_failure_step_behaviour "$failure_step_swapped"
failure_summary_swapped="$tmpdir/fullstack-failure-summary-swapped.yml"
# shellcheck disable=SC2016  # the $ names are literal text in the workflow
replace_literal_line "$fullstack_workflow" "$failure_summary_swapped" \
  "          printf '\\n**Failed with dev-health-ops %s (chosen by %s; pin %s).**\\n' \"\$sha\" \"\$mode\" \"\$pin\" >> \"\$GITHUB_STEP_SUMMARY\"" \
  "          printf '\\n**Failed with dev-health-ops %s (chosen by %s; pin %s).**\\n' \"\$pin\" \"\$mode\" \"\$sha\" >> \"\$GITHUB_STEP_SUMMARY\""
mutate_or_die "$fullstack_workflow" "$failure_summary_swapped" 'failure_summary_swapped'
assert_check_fails 'the first job'"'"'s failure summary names the pin as the commit' check_fullstack_failure_step_behaviour "$failure_summary_swapped"
job_other_path="$tmpdir/fullstack-job-other-ops-path.yml"
awk '
  /^  [A-Za-z0-9_-]+:$/ { in_job = ($0 == "  web-contract-changed:") }
  in_job && $0 == "          path: dev-health/ops" && !moved { print "          path: ops"; moved=1; next }
  in_job && /^          echo "::error title=fullstack-acceptance failed::/ { print "          :"; next }
  in_job && /Failed with dev-health-ops/ { print "          :"; next }
  { print }
' "$fullstack_workflow" > "$job_other_path"
mutate_or_die "$fullstack_workflow" "$job_other_path" 'job_other_path'
assert_check_fails 'a job that checks ops out to another path has a silent failure step' check_fullstack_failure_step_behaviour "$job_other_path"
wiring_other_path="$tmpdir/fullstack-wiring-other-ops-path.yml"
awk '
  /^  [A-Za-z0-9_-]+:$/ { in_job = ($0 == "  web-contract-changed:") }
  in_job && $0 == "          path: dev-health/ops" && !moved { print "          path: ops"; moved=1; next }
  in_job && $0 == "        uses: ./dev-health-acr/.github/actions/ops-checkout" { print "        uses: ./dev-health-acr/.github/actions/ops-checkout-fork"; next }
  { print }
' "$fullstack_workflow" > "$wiring_other_path"
mutate_or_die "$fullstack_workflow" "$wiring_other_path" 'wiring_other_path'
assert_check_fails 'a job that checks ops out to another path through another action escapes the wiring check' check_fullstack_ops_checkout_wiring "$wiring_other_path"
wiring_no_mode="$tmpdir/fullstack-wiring-no-mode.yml"
# shellcheck disable=SC2016  # the ${{ }} expression is literal workflow text
replace_literal_line "$fullstack_workflow" "$wiring_no_mode" '          OPS_MODE: ${{ steps.ops.outputs.mode }}' '          OPS_MODE_UNUSED: none'
mutate_or_die "$fullstack_workflow" "$wiring_no_mode" 'wiring_no_mode'
check_fullstack_failure_step_behaviour "$wiring_no_mode" 2>/dev/null && printf 'NOTE: the behaviour check alone passes a dropped OPS_MODE mapping (codex #1775 r3 P2); the wiring check must not\n'
assert_check_fails 'the first job'"'"'s failure step lost its OPS_MODE mapping' check_fullstack_ops_checkout_wiring "$wiring_no_mode"
wiring_no_pin="$tmpdir/fullstack-wiring-no-pin.yml"
# shellcheck disable=SC2016  # the ${{ }} expression is literal workflow text
pin_lines="$(grep -cxF '          OPS_PIN: ${{ steps.ops.outputs.pin }}' "$fullstack_workflow")"
# shellcheck disable=SC2016  # the ${{ }} expression is literal workflow text
awk -v last="$pin_lines" '$0 == "          OPS_PIN: ${{ steps.ops.outputs.pin }}" { n++; if (n == last) { print "          OPS_PIN_UNUSED: none"; next } } { print }' "$fullstack_workflow" > "$wiring_no_pin"
mutate_or_die "$fullstack_workflow" "$wiring_no_pin" 'wiring_no_pin'
assert_check_fails 'the last job'"'"'s failure step lost its OPS_PIN mapping' check_fullstack_ops_checkout_wiring "$wiring_no_pin"
failure_step_no_summary="$tmpdir/fullstack-failure-step-no-summary.yml"
summary_lines="$(grep -c 'Failed with dev-health-ops' "$fullstack_workflow")"
awk -v last="$summary_lines" '/Failed with dev-health-ops/ { n++; if (n == last) { print "          :"; next } } { print }' "$fullstack_workflow" > "$failure_step_no_summary"
mutate_or_die "$fullstack_workflow" "$failure_step_no_summary" 'failure_step_no_summary'
assert_check_fails 'the last job'"'"'s failure step writes no summary line' check_fullstack_failure_step_behaviour "$failure_step_no_summary"

# Codex #1768 r3 P3: the executed checks must hold under a caller git config
# that signs every commit with a signer that always fails, and under one whose
# pre-commit hook always fails. Each config must first be shown to fail a plain
# commit, so the pass below is not vacuous.
hostile_hooks="$tmpdir/hostile-hooks"
mkdir -p "$hostile_hooks"
printf '#!/bin/sh\nexit 1\n' > "$hostile_hooks/pre-commit"
chmod +x "$hostile_hooks/pre-commit"
with_signing_that_fails() {
  GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=commit.gpgsign GIT_CONFIG_VALUE_0=true \
    GIT_CONFIG_KEY_1=gpg.program GIT_CONFIG_VALUE_1=false "$@"
}
with_hook_that_fails() {
  GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0="$hostile_hooks" "$@"
}
for hostile in with_signing_that_fails with_hook_that_fails; do
  probe="$tmpdir/probe-$hostile"
  git init -q "$probe"
  if "$hostile" git -C "$probe" -c user.email=t@t -c user.name=t commit -q --allow-empty -m probe >/dev/null 2>&1; then
    printf 'NEGATIVE CONTROL SETUP FAILED: %s did not stop a plain commit\n' "$hostile" >&2; exit 1
  fi
  "$hostile" check_web_agreement_selects_ops_pin "$fullstack_workflow" || {
    printf 'FAIL: the browser agreement decision check does not hold %s in the caller git config\n' "$hostile" >&2; exit 1; }
  "$hostile" check_ops_checkout_record_behaviour "$ops_checkout_action" || {
    printf 'FAIL: the ops record check does not hold %s in the caller git config\n' "$hostile" >&2; exit 1; }
  if ! (
    # shellcheck disable=SC2329  # redefined on purpose; check_web_agreement_selects_ops_pin calls it
    throwaway_git() { git -c user.email=t@t -c user.name=t "$@"; }
    if "$hostile" check_web_agreement_selects_ops_pin "$fullstack_workflow" 2>"$tmpdir/inherit.err"; then exit 1; fi
    grep -qF 'the web-agreement decide step failed to run' "$tmpdir/inherit.err"
  ); then
    printf 'NEGATIVE CONTROL FAILED: throwaway commits that inherit %s did not make the decision check fail to run\n' "$hostile" >&2; exit 1
  fi
done
printf 'PASS: the executed ops checks hold under a failing signer and a failing hook, and fail to run, loudly, without their git overrides\n'
printf 'PASS: the CHAOS-11974 ops pin checks reject a branch pin, a short pin, a loose regex, a floating checkout, a floating pull request, a missing pin verification, a direct ops checkout, a missing and an always-on failure step\n'
modcache_stale_pin="$tmpdir/modcache-stale-pin.txt"
sed 's/^gotest.tools\/gotestsum@.*/gotest.tools\/gotestsum@v0.0.1/' "$modcache_pins" > "$modcache_stale_pin"
assert_check_fails 'a tool pin drifted from the Makefile' check_gomodcache_pins "$modcache_stale_pin"

# (c1) CHAOS-13609: a hosted job back on the retired pool cache expression, and
# a setup-go step with no cache input (setup-go would default it).
routed_cache_true="$tmpdir/routed-cache-true.yml"
awk '!done && /^ +cache: true$/ { sub(/cache: true/, "cache: ${{ runner.environment == '"'"'github-hosted'"'"' }}"); done=1 } { print }' \
  "$workflow" > "$routed_cache_true"
cmp -s "$workflow" "$routed_cache_true" && { printf 'NEGATIVE CONTROL SETUP FAILED: routed_cache_true did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'put a hosted job back on the retired pool cache expression' check_go_cache "$routed_cache_true"
routed_cache_missing="$tmpdir/routed-cache-missing.yml"
awk '!done && /^ +cache: true$/ { done=1; next } { print }' \
  "$workflow" > "$routed_cache_missing"
cmp -s "$workflow" "$routed_cache_missing" && { printf 'NEGATIVE CONTROL SETUP FAILED: routed_cache_missing did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'dropped the cache input from a hosted setup-go step' check_go_cache "$routed_cache_missing"
matrix_routed="$tmpdir/matrix-routed.yml"
awk '
  /^  scripts:$/ { in_job=1 }
  in_job && /^  [A-Za-z0-9_-]+:/ && !/^  scripts:$/ { in_job=0 }
  in_job && /^    runs-on: ubuntu-latest$/ { print "    runs-on: ${{ matrix.runner }}"; next }
  { print }
' "$workflow" > "$matrix_routed"
cmp -s "$workflow" "$matrix_routed" && { printf 'NEGATIVE CONTROL SETUP FAILED: matrix_routed did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'routed a hosted job through a matrix runs-on with no matrix' check_runner_sources "$matrix_routed"

# (c2) point a job at the ARC pool again. The pool is gone; a job that targets
# it would queue forever rather than fail, which is the worst shape of red --
# invisible. This is the control for the self-hosted assertion that replaced
# the old hosted/pool cache split.
pool_job_returns="$tmpdir/pool-job-returns.yml"
awk '!done && /^    runs-on: ubuntu-latest$/ { sub(/runs-on: ubuntu-latest/, "runs-on: [self-hosted, oci-arc-runners]"); done=1 } { print }' \
  "$workflow" > "$pool_job_returns"
assert_check_fails 'pointed a job back at the removed ARC pool' \
  check_go_cache "$pool_job_returns"

# (c3) the Go module proxy fallback. Each mutation puts back a shape that
# fails on a proxy stream error: the comma form, no GOPROXY at all, a job-level
# override, and the same for the second workflow that downloads modules.
proxy_comma="$tmpdir/proxy-comma.yml"
sed 's/^  GOPROXY: https:\/\/proxy.golang.org|direct$/  GOPROXY: https:\/\/proxy.golang.org,direct/' "$workflow" > "$proxy_comma"
cmp -s "$workflow" "$proxy_comma" && { printf 'NEGATIVE CONTROL SETUP FAILED: proxy_comma did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'put the comma form back on the workflow GOPROXY' check_gomod_proxy_fallback "$proxy_comma"
proxy_dropped="$tmpdir/proxy-dropped.yml"
sed '/^  GOPROXY: /d' "$workflow" > "$proxy_dropped"
cmp -s "$workflow" "$proxy_dropped" && { printf 'NEGATIVE CONTROL SETUP FAILED: proxy_dropped did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'dropped GOPROXY from the workflow env' check_gomod_proxy_fallback "$proxy_dropped"
proxy_job_override="$tmpdir/proxy-job-override.yml"
awk '!done && /^    steps:$/ { print "    env:"; print "      GOPROXY: https://proxy.golang.org,direct"; done=1 } { print }' "$workflow" > "$proxy_job_override"
cmp -s "$workflow" "$proxy_job_override" && { printf 'NEGATIVE CONTROL SETUP FAILED: proxy_job_override did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'overrode GOPROXY with the comma form in one job' check_gomod_proxy_fallback "$proxy_job_override"
fullstack_comma="$tmpdir/fullstack-comma.yml"
sed 's/^  GOPROXY: https:\/\/proxy.golang.org|direct$/  GOPROXY: https:\/\/proxy.golang.org,direct/' "$fullstack_workflow" > "$fullstack_comma"
cmp -s "$fullstack_workflow" "$fullstack_comma" && { printf 'NEGATIVE CONTROL SETUP FAILED: fullstack_comma did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'put the comma form back on fullstack-acceptance GOPROXY' check_gomod_proxy_fallback "$fullstack_comma"
mutation_comma="$tmpdir/mutation-comma.yml"
sed 's/^  GOPROXY: https:\/\/proxy.golang.org|direct$/  GOPROXY: https:\/\/proxy.golang.org,direct/' "$mutation_workflow" > "$mutation_comma"
cmp -s "$mutation_workflow" "$mutation_comma" && { printf 'NEGATIVE CONTROL SETUP FAILED: mutation_comma did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'put the comma form back on mutation-battery GOPROXY' check_gomod_proxy_fallback "$mutation_comma"
docker_comma="$tmpdir/Dockerfile.comma"
sed 's/^ENV GOPROXY=https:\/\/proxy.golang.org|direct$/ENV GOPROXY=https:\/\/proxy.golang.org,direct/' "$dockerfile" > "$docker_comma"
cmp -s "$dockerfile" "$docker_comma" && { printf 'NEGATIVE CONTROL SETUP FAILED: docker_comma did not change the Dockerfile\n' >&2; exit 1; }
assert_check_fails 'put the comma form back on the Dockerfile GOPROXY' check_dockerfile_gomod_proxy_fallback "$docker_comma"
docker_dropped="$tmpdir/Dockerfile.dropped"
sed '/^ENV GOPROXY=/d' "$dockerfile" > "$docker_dropped"
cmp -s "$dockerfile" "$docker_dropped" && { printf 'NEGATIVE CONTROL SETUP FAILED: docker_dropped did not change the Dockerfile\n' >&2; exit 1; }
assert_check_fails 'dropped GOPROXY from the Dockerfile build stage' check_dockerfile_gomod_proxy_fallback "$docker_dropped"

# (c3b) the container switch: dropped, set to another value, or moved to one
# job (the other go-test jobs then run without it), in ci.yml and in the
# other workflows that run go tests.
switch_dropped="$tmpdir/switch-dropped.yml"
sed '/^  ACR_CONTAINER_TESTS: /d' "$workflow" > "$switch_dropped"
cmp -s "$workflow" "$switch_dropped" && { printf 'NEGATIVE CONTROL SETUP FAILED: switch_dropped did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'dropped ACR_CONTAINER_TESTS from the workflow env' check_container_switch_in_scope "$switch_dropped"
switch_zero="$tmpdir/switch-zero.yml"
sed "s/^  ACR_CONTAINER_TESTS: '1'\$/  ACR_CONTAINER_TESTS: '0'/" "$workflow" > "$switch_zero"
cmp -s "$workflow" "$switch_zero" && { printf 'NEGATIVE CONTROL SETUP FAILED: switch_zero did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'set ACR_CONTAINER_TESTS to 0' check_container_switch_in_scope "$switch_zero"
switch_one_job="$tmpdir/switch-one-job.yml"
awk '/^  ACR_CONTAINER_TESTS: / { next } !done && /^    steps:$/ { print "    env:"; print "      ACR_CONTAINER_TESTS: '"'"'1'"'"'"; done=1 } { print }' "$workflow" > "$switch_one_job"
cmp -s "$workflow" "$switch_one_job" && { printf 'NEGATIVE CONTROL SETUP FAILED: switch_one_job did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'kept ACR_CONTAINER_TESTS on one job only' check_container_switch_in_scope "$switch_one_job"
for other_workflow in "$repo_root"/.github/workflows/mutation-battery.yml "$fullstack_workflow"; do
  switch_other="$tmpdir/switch-other-${other_workflow##*/}"
  sed '/^  ACR_CONTAINER_TESTS: /d' "$other_workflow" > "$switch_other"
  cmp -s "$other_workflow" "$switch_other" && { printf 'NEGATIVE CONTROL SETUP FAILED: switch_other did not change %s\n' "${other_workflow##*/}" >&2; exit 1; }
  assert_check_fails "dropped ACR_CONTAINER_TESTS from ${other_workflow##*/}" check_container_switch_in_scope "$switch_other"
done

# (c4) the content sanity gate loses its depth, its run step or its own test.
cs_shallow="$tmpdir/cs-shallow.yml"
sed 's/fetch-depth: 2}/fetch-depth: 1}/' "$workflow" > "$cs_shallow"
cmp -s "$workflow" "$cs_shallow" && { printf 'NEGATIVE CONTROL SETUP FAILED: cs_shallow did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'dropped the scripts job to a depth-1 checkout' check_content_sanity_steps "$cs_shallow"
cs_no_run="$tmpdir/cs-no-run.yml"
sed 's/run: scripts\/ci\/content-sanity.sh HEAD^1 HEAD/run: true/' "$workflow" > "$cs_no_run"
cmp -s "$workflow" "$cs_no_run" && { printf 'NEGATIVE CONTROL SETUP FAILED: cs_no_run did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'replaced the content sanity run step with true' check_content_sanity_steps "$cs_no_run"
cs_no_test="$tmpdir/cs-no-test.yml"
sed 's/run: scripts\/ci\/test-content-sanity.sh/run: true/' "$workflow" > "$cs_no_test"
cmp -s "$workflow" "$cs_no_test" && { printf 'NEGATIVE CONTROL SETUP FAILED: cs_no_test did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'replaced the content sanity test step with true' check_content_sanity_steps "$cs_no_test"

# (c3) testcontainers jobs: reaper back on, session id dropped, reap step
# gated off or moved before the tests.
tc_ryuk_on="$tmpdir/tc-ryuk-on.yml"
awk '!done && /TESTCONTAINERS_RYUK_DISABLED/ { done=1; next } { print }' "$workflow" > "$tc_ryuk_on"
cmp -s "$workflow" "$tc_ryuk_on" && { printf 'NEGATIVE CONTROL SETUP FAILED: tc_ryuk_on did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'dropped TESTCONTAINERS_RYUK_DISABLED from one testcontainers job' check_testcontainers_session_reap "$tc_ryuk_on"
tc_no_session="$tmpdir/tc-no-session.yml"
awk '!done && /TESTCONTAINERS_SESSION_ID: ci-/ { done=1; next } { print }' "$workflow" > "$tc_no_session"
cmp -s "$workflow" "$tc_no_session" && { printf 'NEGATIVE CONTROL SETUP FAILED: tc_no_session did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'dropped the per-job TESTCONTAINERS_SESSION_ID' check_testcontainers_session_reap "$tc_no_session"
tc_reap_gated="$tmpdir/tc-reap-gated.yml"
awk 'prev ~ /Remove this job.s testcontainers by session id/ && !done { sub(/if: always\(\)/, "if: success()"); done=1 } { print; prev=$0 }' "$workflow" > "$tc_reap_gated"
cmp -s "$workflow" "$tc_reap_gated" && { printf 'NEGATIVE CONTROL SETUP FAILED: tc_reap_gated did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'gated the testcontainers reap step on success()' check_testcontainers_session_reap "$tc_reap_gated"
tc_reap_dropped="$tmpdir/tc-reap-dropped.yml"
awk '/Remove this job.s testcontainers by session id/ && !done { skip=3; done=1 } skip > 0 { skip--; next } { print }' "$workflow" > "$tc_reap_dropped"
cmp -s "$workflow" "$tc_reap_dropped" && { printf 'NEGATIVE CONTROL SETUP FAILED: tc_reap_dropped did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'dropped the testcontainers reap step from one job' check_testcontainers_session_reap "$tc_reap_dropped"

# (c4) CHAOS-13609: race legs stay on ubuntu-latest: a heavy leg back on the
# retired pool variable, and another race leg moved off ubuntu-latest.
pinned_routed="$tmpdir/pinned-routed.yml"
awk -v routed="$routed_runs_on" '
  /^  race-devhealthfacts-heavy:$/ { in_job=1 }
  in_job && /^  [A-Za-z0-9_-]+:/ && !/^  race-devhealthfacts-heavy:$/ { in_job=0 }
  in_job && /^    runs-on: ubuntu-latest$/ { print routed; next }
  { print }
' "$workflow" > "$pinned_routed"
cmp -s "$workflow" "$pinned_routed" && { printf 'NEGATIVE CONTROL SETUP FAILED: pinned_routed did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'routed a pinned heavy race leg back through CI_RACE_RUNNER' check_race_runner_uses_variable "$pinned_routed"
other_pinned="$tmpdir/other-pinned.yml"
awk '
  /^  race-factoracle:$/ { in_job=1 }
  in_job && /^  [A-Za-z0-9_-]+:/ && !/^  race-factoracle:$/ { in_job=0 }
  in_job && /^    runs-on: ubuntu-latest$/ { print "    runs-on: ubuntu-24.04"; next }
  { print }
' "$workflow" > "$other_pinned"
cmp -s "$workflow" "$other_pinned" && { printf 'NEGATIVE CONTROL SETUP FAILED: other_pinned did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'moved a race leg off ubuntu-latest' check_race_runner_uses_variable "$other_pinned"
# (c4b) a race leg that carries a job-level continue-on-error: a failed race
# step would leave the job green.
for race_job in race race-api race-devhealthfacts-heavy; do
  race_nonfatal="$tmpdir/race-nonfatal-$race_job.yml"
  awk -v job="  $race_job:" '
    { print }
    $0 == job { in_job=1; next }
    in_job && /^    name: / { print "    continue-on-error: true"; in_job=0 }
  ' "$workflow" > "$race_nonfatal"
  cmp -s "$workflow" "$race_nonfatal" && { printf 'NEGATIVE CONTROL SETUP FAILED: race_nonfatal %s did not change the workflow\n' "$race_job" >&2; exit 1; }
  assert_check_fails "added job-level continue-on-error to $race_job" check_race_runner_uses_variable "$race_nonfatal"
done
# (c5) a testcontainers job whose image prefix is set in a step-level env
# and that carries no ryuk override, session id or reap step.
step_env_tc="$tmpdir/step-env-tc.yml"
cat "$workflow" > "$step_env_tc"
cat >> "$step_env_tc" <<'YAML'
  session-probe:
    runs-on: ubuntu-latest
    steps:
      - name: probe
        env:
          TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX: ghcr.io/example
        run: go test ./internal/runtime/postgres
YAML
assert_check_fails 'added a testcontainers job with the prefix in a step-level env and no reap' check_testcontainers_session_reap "$step_env_tc"

# (c7) the review r1 shapes: a fitting race leg hardcoded hosted with the
# expected expression left in a comment; a quoted step-level prefix with no
# reap; the session id only in a step env; a service container beside the
# census.
comment_routed="$tmpdir/comment-routed.yml"
awk '
  /^  race-factoracle:$/ { in_job=1 }
  in_job && /^  [A-Za-z0-9_-]+:/ && !/^  race-factoracle:$/ { in_job=0 }
  in_job && /^    runs-on: / { print "    # the pool is retired (CHAOS-13609)"; print "    runs-on: ${{ vars.CI_RACE_RUNNER || '"'"'ubuntu-latest'"'"' }}"; next }
  { print }
' "$workflow" > "$comment_routed"
cmp -s "$workflow" "$comment_routed" && { printf 'NEGATIVE CONTROL SETUP FAILED: comment_routed did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'put a race leg back on the unguarded pool variable form beside a comment' check_race_runner_uses_variable "$comment_routed"
quoted_step_env="$tmpdir/quoted-step-env.yml"
cat "$workflow" > "$quoted_step_env"
cat >> "$quoted_step_env" <<'YAML'
  session-probe:
    runs-on: ubuntu-latest
    steps:
      - name: probe
        env:
          "TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX": ghcr.io/example
        run: go test ./internal/runtime/postgres
YAML
assert_check_fails 'added a testcontainers job with a quoted step-level prefix and no reap' check_testcontainers_session_reap "$quoted_step_env"
flow_env="$tmpdir/flow-env.yml"
cat "$workflow" > "$flow_env"
cat >> "$flow_env" <<'YAML'
  session-probe:
    runs-on: ubuntu-latest
    env: { TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX: ghcr.io/example }
    steps:
      - name: probe
        run: go test ./internal/runtime/postgres
YAML
assert_check_fails 'added a testcontainers job with a flow-style env mapping and no reap' check_testcontainers_session_reap "$flow_env"
env_file_prefix="$tmpdir/env-file-prefix.yml"
cat "$workflow" > "$env_file_prefix"
cat >> "$env_file_prefix" <<'YAML'
  session-probe:
    runs-on: ubuntu-latest
    steps:
      - name: export the mirror prefix
        run: echo "TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX=ghcr.io/example" >> "$GITHUB_ENV"
      - name: probe
        run: go test ./internal/runtime/postgres
YAML
assert_check_fails 'added a testcontainers job that sets the prefix through GITHUB_ENV and no reap' check_testcontainers_session_reap "$env_file_prefix"
workflow_env_prefix="$tmpdir/workflow-env-prefix.yml"
awk '!done && /^env:$/ { print; print "  TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX: ghcr.io/example"; done=1; next } { print }' "$workflow" > "$workflow_env_prefix"
cmp -s "$workflow" "$workflow_env_prefix" && { printf 'NEGATIVE CONTROL SETUP FAILED: workflow_env_prefix did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'set the testcontainers prefix in the workflow-level env, which every job inherits' check_testcontainers_session_reap "$workflow_env_prefix"
assert_check_fails 'set the testcontainers prefix in the workflow-level env, which every job inherits' check_testcontainers_needs_mirror_preflight "$workflow_env_prefix"
step_session="$tmpdir/step-session.yml"
awk -v line="      TESTCONTAINERS_SESSION_ID: ci-\${{ github.run_id }}-\${{ github.run_attempt }}-\${{ github.job }}-\${{ strategy.job-index }}" '!done && $0 == line { sub(/^      /, "          "); done=1 } { print }' "$workflow" > "$step_session"
cmp -s "$workflow" "$step_session" && { printf 'NEGATIVE CONTROL SETUP FAILED: step_session did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'moved a job session id into a step env' check_testcontainers_session_reap "$step_session"
service_beside="$tmpdir/service-beside.yml"
awk '!done && /^  race:$/ { print; print "    services:"; print "      redis:"; print "        image: redis"; done=1; next } { print }' "$workflow" > "$service_beside"
cmp -s "$workflow" "$service_beside" && { printf 'NEGATIVE CONTROL SETUP FAILED: service_beside did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'declared a service container in a job with the post-reap census' check_testcontainers_session_reap "$service_beside"

# (c6) CHAOS-13609: no job names the retired pool variable, guarded or not.
unguarded="$tmpdir/unguarded.yml"
awk '!done && /^    runs-on: ubuntu-latest$/ { print "    runs-on: ${{ vars.CI_RACE_RUNNER || '"'"'ubuntu-latest'"'"' }}"; done=1; next } { print }' \
  "$workflow" > "$unguarded"
cmp -s "$workflow" "$unguarded" && { printf 'NEGATIVE CONTROL SETUP FAILED: unguarded did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'routed a job to CI_RACE_RUNNER without the fork guard' check_routed_jobs_fork_guarded "$unguarded"
guard_dropped="$tmpdir/guard-dropped.yml"
awk -v routed="$routed_runs_on" '!done && /^    runs-on: ubuntu-latest$/ { print routed; done=1; next } { print }' "$workflow" > "$guard_dropped"
cmp -s "$workflow" "$guard_dropped" && { printf 'NEGATIVE CONTROL SETUP FAILED: guard_dropped did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'put the retired fork-guarded pool line back on a job' check_routed_jobs_fork_guarded "$guard_dropped"
assert_check_fails 'put the retired fork-guarded pool line back on a job (runner sources)' check_runner_sources "$guard_dropped"
negated_guard="$tmpdir/negated-guard.yml"
awk '!done && /^    runs-on: ubuntu-latest$/ { print "    runs-on: ${{ (github.event_name != '"'"'pull_request'"'"' || github.event.pull_request.head.repo.full_name == github.repository) && vars.CI_RACE_RUNNER || '"'"'ubuntu-latest'"'"' }}"; done=1; next } { print }' \
  "$workflow" > "$negated_guard"
cmp -s "$workflow" "$negated_guard" && { printf 'NEGATIVE CONTROL SETUP FAILED: negated_guard did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'routed a job with the guard that trusts every event other than pull_request' check_routed_jobs_fork_guarded "$negated_guard"
folded_runs_on="$tmpdir/folded-runs-on.yml"
awk '!done && /^    runs-on: ubuntu-latest$/ { print "    runs-on: >-"; print "      ${{ vars.CI_RACE_RUNNER || '"'"'ubuntu-latest'"'"' }}"; done=1; next } { print }' \
  "$workflow" > "$folded_runs_on"
cmp -s "$workflow" "$folded_runs_on" && { printf 'NEGATIVE CONTROL SETUP FAILED: folded_runs_on did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'routed a job through a folded runs-on without the fork guard' check_routed_jobs_fork_guarded "$folded_runs_on"
matrix_runner="$tmpdir/matrix-runner.yml"
cat "$workflow" > "$matrix_runner"
cat >> "$matrix_runner" <<'YAML'
  runner-probe:
    strategy:
      matrix:
        runner: ["${{ vars.ci_race_runner }}"]
    runs-on: ${{ matrix.runner }}
    steps:
      - run: true
YAML
assert_check_fails 'routed a job through a matrix value that names the variable in lower case' check_routed_jobs_fork_guarded "$matrix_runner"
other_dir="$tmpdir/other-workflows"
mkdir -p "$other_dir"
cp "$workflow" "$other_dir/ci.yml"
# shellcheck disable=SC2016
printf 'jobs:\n  probe:\n    runs-on: ${{ vars.CI_RACE_RUNNER }}\n' > "$other_dir/side.yml"
assert_check_fails 'routed a job of another workflow file through the variable' check_routed_jobs_fork_guarded "$other_dir/ci.yml"
# CHAOS-13609: no workflow routes to the pool now, so check_routed_workflow_triggers
# is exercised on a copy that routes one job through the retired fork-guarded line
# (a copy every other check above rejects); that copy must itself pass it.
routed_base="$tmpdir/routed-base.yml"
# The routed copy keeps only the pull_request and push triggers the guard
# covers; ci.yml's workflow_call (ci-full.yml) is not one of them.
awk -v routed="$routed_runs_on" '!done && /^    runs-on: ubuntu-latest$/ { print routed; done=1; next } /^  workflow_call:[[:space:]]*$/ { next } { print }' "$workflow" > "$routed_base"
cmp -s "$workflow" "$routed_base" && { printf 'NEGATIVE CONTROL SETUP FAILED: routed_base did not change the workflow\n' >&2; exit 1; }
check_routed_workflow_triggers "$routed_base" || { printf 'NEGATIVE CONTROL SETUP FAILED: the routed copy does not pass the trigger check\n' >&2; exit 1; }
for trigger in 'pull_request_target:' 'workflow_dispatch:' 'issue_comment:'; do
  extra_trigger="$tmpdir/extra-trigger.yml"
  awk -v t="  $trigger" '!done && /^"on":$/ { print; print t; done=1; next } { print }' "$routed_base" > "$extra_trigger"
  cmp -s "$routed_base" "$extra_trigger" && { printf 'NEGATIVE CONTROL SETUP FAILED: extra_trigger did not change the workflow\n' >&2; exit 1; }
  assert_check_fails "added the $trigger trigger to a workflow that routes to the pool" check_routed_workflow_triggers "$extra_trigger"
done
wide_push="$tmpdir/wide-push.yml"
sed 's/^    branches: \[main\]$/    branches: [main, '"'"'release\/**'"'"']/' "$routed_base" > "$wide_push"
cmp -s "$routed_base" "$wide_push" && { printf 'NEGATIVE CONTROL SETUP FAILED: wide_push did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'widened the push trigger past main in a workflow that routes to the pool' check_routed_workflow_triggers "$wide_push"
flow_on="$tmpdir/flow-on.yml"
awk '/^"on":$/ { print "\"on\": [push, pull_request, workflow_dispatch]"; skip=1; next } skip && /^[^[:space:]]/ { skip=0 } skip { next } { print }' "$routed_base" > "$flow_on"
cmp -s "$routed_base" "$flow_on" && { printf 'NEGATIVE CONTROL SETUP FAILED: flow_on did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'replaced the trigger map with a flow list in a workflow that routes to the pool' check_routed_workflow_triggers "$flow_on"
for filter in "paths-ignore: ['**']" "branches: [main]" "paths: ['docs/**']"; do
  pr_filter="$tmpdir/pr-filter.yml"
  awk -v f="    $filter" '!done && /^  pull_request:$/ { print; print f; done=1; next } { print }' "$routed_base" > "$pr_filter"
  cmp -s "$routed_base" "$pr_filter" && { printf 'NEGATIVE CONTROL SETUP FAILED: pr_filter did not change the workflow\n' >&2; exit 1; }
  assert_check_fails "added a pull_request filter ($filter) to a workflow that routes to the pool" check_routed_workflow_triggers "$pr_filter"
done
computed_vars="$tmpdir/computed-vars.yml"
awk '/^  docs-mermaid:$/ { in_job=1 } in_job && /^  [A-Za-z0-9_-]+:/ && !/^  docs-mermaid:$/ { in_job=0 } in_job && /^    runs-on: / && !done { print "    runs-on: ${{ vars[format('"'"'CI_{0}'"'"', '"'"'RACE_RUNNER'"'"')] || '"'"'ubuntu-latest'"'"' }}"; done=1; next } { print }' "$workflow" > "$computed_vars"
cmp -s "$workflow" "$computed_vars" && { printf 'NEGATIVE CONTROL SETUP FAILED: computed_vars did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'routed a job through a computed vars index' check_runner_sources "$computed_vars"
expr_runner="$tmpdir/expr-runner.yml"
awk '/^  docs-mermaid:$/ { in_job=1 } in_job && /^  [A-Za-z0-9_-]+:/ && !/^  docs-mermaid:$/ { in_job=0 } in_job && /^    runs-on: / && !done { print "    runs-on: ${{ needs.plan.outputs.runner }}"; done=1; next } { print }' "$workflow" > "$expr_runner"
cmp -s "$workflow" "$expr_runner" && { printf 'NEGATIVE CONTROL SETUP FAILED: expr_runner did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'routed a job through a job output' check_runner_sources "$expr_runner"
matrix_expr="$tmpdir/matrix-expr.yml"
cat "$workflow" > "$matrix_expr"
cat >> "$matrix_expr" <<'YAML'
  matrix-probe:
    strategy:
      matrix:
        runner: ["${{ vars.OTHER_RUNNER }}"]
    runs-on: ${{ matrix.runner }}
    steps:
      - run: true
YAML
assert_check_fails 'ran a job on a matrix value that holds an expression' check_runner_sources "$matrix_expr"
side_dir="$tmpdir/side-workflows"
mkdir -p "$side_dir"
cp "$workflow" "$side_dir/ci.yml"
# shellcheck disable=SC2016
printf 'jobs:\n  probe:\n    runs-on: ${{ vars[format('"'"'CI_{0}'"'"', '"'"'RACE_RUNNER'"'"')] }}\n' > "$side_dir/side.yml"
assert_check_fails 'routed a job of another workflow file through a computed vars index' check_runner_sources "$side_dir/ci.yml"

# (c8) the review r3 shapes: a sibling pull_request workflow that never names
# CI_RACE_RUNNER and reaches a self-hosted runner through a literal label, a
# literal matrix value, or any other runs-on form. Each must fail
# check_runner_sources on its own; the hosted shapes after them must pass.
side_n=0
side_workflow() {
  side_n=$((side_n + 1))
  side_wf_dir="$tmpdir/side-runner-$side_n"
  mkdir -p "$side_wf_dir"
  cp "$workflow" "$side_wf_dir/ci.yml"
  printf '%s\n' "$1" > "$side_wf_dir/${2:-unsafe-pool.yml}"
}
assert_side_fails() {
  side_workflow "$2" "${3:-}"
  assert_check_fails "$1" check_runner_sources "$side_wf_dir/ci.yml"
}
pr_head=$'"on":\n  pull_request:\njobs:\n  probe:\n'
pr_steps=$'    steps:\n      - run: true'
assert_side_fails 'ran a pull_request job on the literal self-hosted label' "${pr_head}    runs-on: self-hosted
$pr_steps"
assert_side_fails 'ran a pull_request job on a literal matrix value [self-hosted]' "${pr_head}    strategy:
      matrix:
        runner: [self-hosted]
    runs-on: \${{ matrix.runner }}
$pr_steps"
assert_side_fails 'ran a pull_request_target job on the self-hosted label' "\"on\":
  pull_request_target:
jobs:
  probe:
    runs-on: self-hosted
$pr_steps"
assert_side_fails 'ran a job on a quoted self-hosted label' "${pr_head}    runs-on: 'self-hosted'
$pr_steps"
assert_side_fails 'ran a job on an ARC pool label' "${pr_head}    runs-on: \"oci-arc-runners\"
$pr_steps"
assert_side_fails 'ran a job on a label that only starts like a hosted one' "${pr_head}    runs-on: ubuntu-latest-arc
$pr_steps"
assert_side_fails 'ran a job on a flow list of labels' "${pr_head}    runs-on: [ubuntu-latest, self-hosted]
$pr_steps"
assert_side_fails 'ran a job on a block list of labels' "${pr_head}    runs-on:
      - self-hosted
$pr_steps"
assert_side_fails 'ran a job on a runner group map' "${pr_head}    runs-on:
      group: arc
$pr_steps"
assert_side_fails 'ran a job on a flow runner group map' "${pr_head}    runs-on: {group: arc}
$pr_steps"
assert_side_fails 'ran a job on a folded label' "${pr_head}    runs-on: >-
      self-hosted
$pr_steps"
assert_side_fails 'ran a job on an expression with a literal self-hosted branch' "${pr_head}    runs-on: \${{ github.event_name == 'push' && 'self-hosted' || 'ubuntu-latest' }}
$pr_steps"
assert_side_fails 'ran a job on an alias' "${pr_head}    runs-on: *pool
$pr_steps"
assert_side_fails 'ran a job on a matrix block list that holds self-hosted' "${pr_head}    strategy:
      matrix:
        runner:
          - ubuntu-latest
          - 'self-hosted'
    runs-on: \${{ matrix.runner }}
$pr_steps"
assert_side_fails 'ran a job on a matrix include flow entry that holds self-hosted' "${pr_head}    strategy:
      matrix:
        include:
          - {leg: a, runner: ubuntu-24.04}
          - {leg: b, \"runner\": self-hosted}
    runs-on: \${{ matrix.runner }}
$pr_steps"
assert_side_fails 'ran a job on a matrix include block entry that holds self-hosted' "${pr_head}    strategy:
      matrix:
        include:
          - leg: a
            runner: self-hosted
    runs-on: \${{ matrix.runner }}
$pr_steps"
assert_side_fails 'ran a job on a matrix key the strategy never sets' "${pr_head}    strategy:
      matrix:
        leg: [a]
    runs-on: \${{ matrix.runner }}
$pr_steps"
assert_side_fails 'ran a job on a matrix entry with an escaped key' "${pr_head}    strategy:
      matrix:
        runner: [ubuntu-latest]
        include:
          - {\"runn\\u0065r\": self-hosted}
    runs-on: \${{ matrix.runner }}
$pr_steps"
assert_side_fails 'called a reusable workflow of another repository' "${pr_head}    uses: some-org/some-repo/.github/workflows/pool.yml@main"
assert_side_fails 'wrote a job as a flow map' "${pr_head%  probe:*}  probe: {runs-on: self-hosted, steps: [{run: 'true'}]}"
assert_side_fails 'wrote the runs-on key with an escape' "${pr_head}    \"runs\\u002Don\": self-hosted
$pr_steps"
assert_side_fails 'put the fork-guarded line in another workflow' "${pr_head}${routed_runs_on}
$pr_steps"
# The delta-read shapes: a column-0 line inside jobs that would end the jobs
# block for a line-based read, a matrix key in another case, and a workflow
# file the shell glob skips.
assert_side_fails 'hid a later job behind a quoted scalar continued at column 0' "${pr_head%  probe:*}  first:
    runs-on: ubuntu-latest
    steps:
      - run: \"echo
x\"
  probe:
    runs-on: self-hosted
$pr_steps"
assert_side_fails 'hid a later job behind a flow sequence closed at column 0' "${pr_head%  probe:*}  first:
    runs-on: ubuntu-latest
    steps: [{run: 'true'}
]
  probe:
    runs-on: self-hosted
$pr_steps"
assert_side_fails 'gave matrix.runner self-hosted through an include key in another case' "${pr_head}    strategy:
      matrix:
        runner: [ubuntu-latest]
        include:
          - Runner: self-hosted
    runs-on: \${{ matrix.runner }}
$pr_steps"
assert_side_fails 'gave matrix.RUNNER self-hosted through an include key in lower case' "${pr_head}    strategy:
      matrix:
        RUNNER: [ubuntu-latest]
        include:
          - runner: self-hosted
    runs-on: \${{ matrix.RUNNER }}
$pr_steps"
assert_side_fails 'ran a job on self-hosted from a dotfile workflow' "${pr_head}    runs-on: self-hosted
$pr_steps" .evil.yml
assert_side_fails 'ran a job on self-hosted from a workflow with an upper-case extension' "${pr_head}    runs-on: self-hosted
$pr_steps" evil.YML
side_workflow "${pr_head}    runs-on: ubuntu-latest # hosted
$pr_steps
  quoted:
    runs-on: \"ubuntu-24.04\"
$pr_steps
  matrixed:
    strategy:
      matrix:
        runner: [ubuntu-latest, 'ubuntu-24.04-arm']
        include:
          - {leg: a, runner: macos-15}
          - leg: b
            runner: windows-2025
    runs-on: \${{ matrix.runner }}
$pr_steps
  called:
    uses: ./.github/workflows/ci.yml"
if ! check_runner_sources "$side_wf_dir/ci.yml"; then
  printf 'POSITIVE CONTROL FAILED: check_runner_sources rejected hosted labels, a hosted matrix and a local reusable workflow\n' >&2
  exit 1
fi

# (d) shrink the race matrix to 3 shards while test-shard.sh is still
# called with total 4.
mismatched_shards="$tmpdir/mismatched-shards.yml"
sed 's/shard: \[1, 2, 3, 4\]/shard: [1, 2, 3]/' "$workflow" > "$mismatched_shards"
assert_check_fails 'shrank race matrix to 3 shards without updating test-shard.sh total' \
  check_race_shard_agreement "$mismatched_shards"

# (e) gut the gate's non-success rejection while leaving the job in place.
gate_accepts_anything="$tmpdir/gate-accepts-anything.yml"
awk '
  /^ {2}verify:/ { in_verify=1 }
  in_verify && /^ {2}[A-Za-z0-9_-]+:/ && !/^ {2}verify:/ { in_verify=0 }
  in_verify && /!= success/ { next }
  in_verify && /at least one lane did not succeed/ { next }
  { print }
' "$workflow" > "$gate_accepts_anything"
assert_check_fails 'stripped the non-success rejection out of the verify job' \
  check_gate_rejects_nonsuccess "$gate_accepts_anything"

# (f) rename the verify job away entirely.
no_verify_job="$tmpdir/no-verify-job.yml"
sed 's/^  verify:$/  verify-old:/' "$workflow" > "$no_verify_job"
assert_check_fails 'renamed the verify job away' check_verify_job_exists "$no_verify_job"

# (g) split container-oci out of the job that runs container-scan.
oci_split_from_scan="$tmpdir/oci-split-from-scan.yml"
awk '/make container-oci$/ { next } { print }' "$workflow" > "$oci_split_from_scan"
assert_check_fails 'removed "make container-oci" from the job that runs container-scan' \
  check_container_oci_scan_same_job "$oci_split_from_scan"

# (h) duplicate a shard index: same entry count, but one shard runs twice and
# another never runs, so its packages silently leave the race suite.
duplicate_shard="$tmpdir/duplicate-shard.yml"
sed 's/shard: \[1, 2, 3, 4\]/shard: [1, 2, 3, 3]/' "$workflow" > "$duplicate_shard"
assert_check_fails 'duplicated a shard index, dropping another shard entirely' \
  check_race_shard_agreement "$duplicate_shard"

# (i) shard indices outside 1..total.
out_of_range_shard="$tmpdir/out-of-range-shard.yml"
sed 's/shard: \[1, 2, 3, 4\]/shard: [1, 2, 5, 9]/' "$workflow" > "$out_of_range_shard"
assert_check_fails 'used shard indices outside 1..total' \
  check_race_shard_agreement "$out_of_range_shard"

# (i4) revert the concurrency group's fallback to github.ref while LEAVING
# cancel-in-progress: true -- the exact shape that cancelled four consecutive
# main runs on 2026-09-05.
# NOTE on the sed form: the group line contains `||`, so `|` cannot be the
# sed delimiter here. Address the group: line and swap only the token.
main_group_by_ref="$tmpdir/main-group-by-ref.yml"
sed '/^  group: ci-/ s/github\.sha/github.ref/' "$workflow" > "$main_group_by_ref"
assert_check_fails 'reverted the concurrency group to a shared github.ref key for main' \
  check_main_runs_get_a_verdict "$main_group_by_ref"

# (i5) the same revert, but with cancellation turned OFF -- the shape that
# looks like a fix and is not, because GitHub keeps only one PENDING run per
# group and a third landing cancels the second while it waits. This control
# is the reason the check keys on the group expression rather than on
# cancel-in-progress.
main_group_by_ref_no_cancel="$tmpdir/main-group-by-ref-no-cancel.yml"
sed -e '/^  group: ci-/ s/github\.sha/github.ref/' \
    -e 's/^  cancel-in-progress: true$/  cancel-in-progress: false/' \
  "$workflow" > "$main_group_by_ref_no_cancel"
assert_check_fails 'shared main group with cancellation merely disabled (still drops a pending run)' \
  check_main_runs_get_a_verdict "$main_group_by_ref_no_cancel"

# (i6) delete the concurrency block entirely.
no_concurrency="$tmpdir/no-concurrency.yml"
awk '
  /^concurrency:/ { skip=1; next }
  skip && /^[^[:space:]#]/ { skip=0 }
  !skip { print }
' "$workflow" > "$no_concurrency"
assert_check_fails 'removed the concurrency block' \
  check_main_runs_get_a_verdict "$no_concurrency"

# (i7) a label starts ci.yml or fullstack-acceptance.yml again, a called run
# shares the pull request group, or the workflow is no longer callable. A sed
# that matches nothing leaves a passing file, so an inert mutation fails here.
for base in "$workflow" "$fullstack_workflow"; do
  name="${base##*/}"
  for types_edit in 'ready_for_review, labeled]' 'ready_for_review, unlabeled]' 'ready_for_review, labeled, unlabeled]'; do
    mutated="$tmpdir/label-trigger-$name"
    sed -E "/^    types: \[opened, synchronize, reopened, ready_for_review\]/ s/ready_for_review\]/$types_edit/" "$base" > "$mutated"
    assert_check_fails "re-added a label type ($types_edit) to $name" check_no_label_trigger "$mutated"
  done
  mutated="$tmpdir/no-suffix-$name"
  sed -E '/^  group: / s/\$\{\{ github\.event\.action == .labeled. && .-ci-full. \|\| .. \}\}$//' "$base" > "$mutated"
  assert_check_fails "dropped the -ci-full group suffix from $name" check_no_label_trigger "$mutated"
  mutated="$tmpdir/no-call-$name"
  awk '!/^  workflow_call:[[:space:]]*$/' "$base" > "$mutated"
  assert_check_fails "removed workflow_call from $name" check_no_label_trigger "$mutated"
done

# (i8) the ci-full caller widens what a label starts or what it may post.
mutated="$tmpdir/ci-full-unlabeled.yml"
sed 's/^    types: \[labeled\]$/    types: [labeled, unlabeled]/' "$ci_full_workflow" > "$mutated"
assert_check_fails 'ci-full.yml also starts on unlabeled' check_ci_full_caller "$mutated"
mutated="$tmpdir/ci-full-synchronize.yml"
sed 's/^    types: \[labeled\]$/    types: [labeled, synchronize]/' "$ci_full_workflow" > "$mutated"
assert_check_fails 'ci-full.yml also starts on synchronize' check_ci_full_caller "$mutated"
mutated="$tmpdir/ci-full-any-label.yml"
sed '0,/^    if: / s/^    if: .*/    if: github.event.pull_request.draft/' "$ci_full_workflow" > "$mutated"
assert_check_fails 'ci-full.yml runs for any label' check_ci_full_caller "$mutated"
mutated="$tmpdir/ci-full-no-draft-gate.yml"
sed '0,/^    if: / s/ && github\.event\.pull_request\.draft$//' "$ci_full_workflow" > "$mutated"
assert_check_fails 'ci-full.yml runs for ci-full on a ready pull request' check_ci_full_caller "$mutated"
mutated="$tmpdir/ci-full-named-verify.yml"
sed '0,/^    name: / s/^    name: .*/    name: verify/' "$ci_full_workflow" > "$mutated"
assert_check_fails 'ci-full.yml names a caller job verify' check_ci_full_caller "$mutated"
mutated="$tmpdir/ci-full-concurrency.yml"
# shellcheck disable=SC2016
sed 's/^jobs:$/concurrency:\n  group: ci-${{ github.event.pull_request.number }}\n  cancel-in-progress: true\njobs:/' "$ci_full_workflow" > "$mutated"
assert_check_fails 'ci-full.yml carries a top-level concurrency group' check_ci_full_caller "$mutated"
mutated="$tmpdir/ci-full-no-fullstack.yml"
sed 's#^    uses: ./.github/workflows/fullstack-acceptance.yml$#    uses: ./.github/workflows/ci.yml#' "$ci_full_workflow" > "$mutated"
assert_check_fails 'ci-full.yml no longer calls fullstack-acceptance.yml' check_ci_full_caller "$mutated"

# (i2) shrink the UNIT matrix to 3 shards while test-shard.sh is still called
# with total 4. Mutating only the unit job's own line matters here: the (d)/
# (h)/(i) controls above rewrite every "shard: [1, 2, 3, 4]" line in the file
# and are only ever handed to the race check, so they would not show that the
# unit check reads the unit job rather than the first matrix in the file.
unit_mismatched_shards="$tmpdir/unit-mismatched-shards.yml"
awk '
  /^  unit:/ { in_unit=1 }
  in_unit && /^  [A-Za-z0-9_-]+:/ && !/^  unit:/ { in_unit=0 }
  in_unit && /shard: \[1, 2, 3, 4, 5, 6, 7, 8, 9, 10\]/ { sub(/shard: \[1, 2, 3, 4, 5, 6, 7, 8, 9, 10\]/, "shard: [1, 2, 3]") }
  { print }
' "$workflow" > "$unit_mismatched_shards"
assert_check_fails 'shrank the unit matrix to 3 shards without updating test-shard.sh total' \
  check_unit_shard_agreement "$unit_mismatched_shards"

# (i2b) CHAOS-7282: delete ONLY the dedicated leg (5) from the unit matrix.
# The remaining [1, 2, 3, 4] still equals the round-robin total, so a check
# that only compared matrix size to `total` would accept it -- and
# devhealthfacts would run in no leg at all with every job green.
unit_drops_dedicated_leg="$tmpdir/unit-drops-dedicated-leg.yml"
awk '
  /^  unit:/ { in_unit=1 }
  in_unit && /^  [A-Za-z0-9_-]+:/ && !/^  unit:/ { in_unit=0 }
  in_unit && /shard: \[1, 2, 3, 4, 5, 6, 7, 8, 9, 10\]/ { sub(/shard: \[1, 2, 3, 4, 5, 6, 7, 8, 9, 10\]/, "shard: [1, 2, 3, 4, 6, 7, 8, 9, 10]") }
  { print }
' "$workflow" > "$unit_drops_dedicated_leg"
cmp -s "$workflow" "$unit_drops_dedicated_leg" && { printf 'NEGATIVE CONTROL SETUP FAILED: unit_drops_dedicated_leg did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'removed the unit matrix'"'"'s dedicated leg (shard 5), leaving the round-robin legs intact' \
  check_unit_shard_agreement "$unit_drops_dedicated_leg"

# (i2c) drop ONLY the heavy-half leg (8): devhealthfacts would then run its
# rest half alone and the heavy tests in no non-race leg, every job green.
unit_drops_heavy_half_leg="$tmpdir/unit-drops-heavy-half-leg.yml"
awk '
  /^  unit:/ { in_unit=1 }
  in_unit && /^  [A-Za-z0-9_-]+:/ && !/^  unit:/ { in_unit=0 }
  in_unit && /shard: \[1, 2, 3, 4, 5, 6, 7, 8, 9, 10\]/ { sub(/shard: \[1, 2, 3, 4, 5, 6, 7, 8, 9, 10\]/, "shard: [1, 2, 3, 4, 5, 6, 7, 9, 10]") }
  { print }
' "$workflow" > "$unit_drops_heavy_half_leg"
cmp -s "$workflow" "$unit_drops_heavy_half_leg" && { printf 'NEGATIVE CONTROL SETUP FAILED: unit_drops_heavy_half_leg did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'removed the unit matrix'"'"'s heavy-half leg (shard 8)' \
  check_unit_shard_agreement "$unit_drops_heavy_half_leg"

# (i3) drop --with-isolated from the unit job's invocation. The matrix still
# agrees with the total, so the shape check above is the only thing standing
# between this and a coverage suite that silently stops running the isolated
# package(s) -- test-shard-closure.sh reads the shape from this same line, so
# it would call the shrunken union total and agree.
unit_without_isolated="$tmpdir/unit-without-isolated.yml"
sed 's|test-shard\.sh --with-isolated|test-shard.sh|' "$workflow" > "$unit_without_isolated"
assert_check_fails 'dropped --with-isolated from the unit job'"'"'s test-shard.sh invocation' \
  check_unit_shard_agreement "$unit_without_isolated"

# (r) CHAOS-3895: each link of the unit-shards -> verify merge -> go-coverage/go-junit
# chain is a bare string, so each gets its own mutation. All of them leave the
# workflow otherwise valid, so a red here is the reports check and nothing else.
reports_job_removed="$tmpdir/reports-job-removed.yml"
awk '
  $0 == "      - name: Merge JUnit reports" { skip=1; next }
  skip && /^      (- |#)/ { skip=0 }
  !skip { print }
' "$workflow" > "$reports_job_removed"
cmp -s "$workflow" "$reports_job_removed" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_job_removed did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'removed the JUnit merge step from verify' check_reports_job "$reports_job_removed"

reports_without_needs="$tmpdir/reports-without-needs.yml"
awk '
  /^  verify:/ { in_job=1 }
  in_job && /^  [A-Za-z0-9_-]+:/ && !/^  verify:/ { in_job=0 }
  in_job && /^ {6}- unit *$/ { next }
  { print }
' "$workflow" > "$reports_without_needs"
cmp -s "$workflow" "$reports_without_needs" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_without_needs did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'dropped unit from verify.needs' check_reports_job "$reports_without_needs"

reports_success_only="$tmpdir/reports-success-only.yml"
sed "s/^    if: '!cancelled()'\$/    if: success()/" "$workflow" > "$reports_success_only"
cmp -s "$workflow" "$reports_success_only" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_success_only did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'gated verify on success(), so a failing shard skips the merged JUnit' \
  check_reports_job "$reports_success_only"

# One subcommand's -expect edited alone.
reports_expect_drift="$tmpdir/reports-expect-drift.yml"
sed 's/mergetestreports coverage -dir .tmp\/unit-shards -expect 10/mergetestreports coverage -dir .tmp\/unit-shards -expect 9/' \
  "$workflow" > "$reports_expect_drift"
cmp -s "$workflow" "$reports_expect_drift" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_expect_drift did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'changed only the coverage merge'"'"'s -expect' check_reports_job "$reports_expect_drift"

# The unit matrix changes size and the reports job does not follow.
assert_check_fails 'shrank the unit matrix to 3 shards while reports still expects 9' \
  check_reports_job "$unit_mismatched_shards"

# The behaviour step deleted: only the greps would be left standing guard.
reports_without_crosscheck="$tmpdir/reports-without-crosscheck.yml"
awk '
  /Verify the merged reports against the shards/ { skip=1 }
  skip && /^      # actions\/upload-artifact/ { skip=0 }
  !skip { print }
' "$workflow" > "$reports_without_crosscheck"
cmp -s "$workflow" "$reports_without_crosscheck" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_without_crosscheck did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'deleted the crosscheck step from the reports job' check_reports_job "$reports_without_crosscheck"

reports_crosscheck_expect_drift="$tmpdir/reports-crosscheck-expect-drift.yml"
sed 's/mergetestreports crosscheck -dir .tmp\/unit-shards -expect 10/mergetestreports crosscheck -dir .tmp\/unit-shards -expect 9/' \
  "$workflow" > "$reports_crosscheck_expect_drift"
cmp -s "$workflow" "$reports_crosscheck_expect_drift" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_crosscheck_expect_drift did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'changed only the crosscheck step'"'"'s -expect' check_reports_job "$reports_crosscheck_expect_drift"

reports_failures_without_report="$tmpdir/reports-failures-without-report.yml"
sed 's/ -report .tmp\/coverage\/failures.json//' "$workflow" > "$reports_failures_without_report"
cmp -s "$workflow" "$reports_failures_without_report" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_failures_without_report did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'stopped the failures step writing the report the crosscheck reads' check_reports_job "$reports_failures_without_report"

# The parsed-step controls: each leaves the step's TEXT in the file and changes
# only whether it runs, which is all a grep cannot see.
reports_crosscheck_if_false="$tmpdir/reports-crosscheck-if-false.yml"
awk '
  /Verify the merged reports against the shards/ { in_step=1 }
  in_step && /^ {8}if: / { sub(/if: .*/, "if: ${{ false }}"); in_step=0 }
  { print }
' "$workflow" > "$reports_crosscheck_if_false"
cmp -s "$workflow" "$reports_crosscheck_if_false" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_crosscheck_if_false did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'set the crosscheck step condition to false (text intact, never runs)' check_reports_steps "$reports_crosscheck_if_false"

reports_crosscheck_true="$tmpdir/reports-crosscheck-true.yml"
sed 's|^        run: go run ./ci/mergetestreports crosscheck |        run: true # go run ./ci/mergetestreports crosscheck |' "$workflow" > "$reports_crosscheck_true"
cmp -s "$workflow" "$reports_crosscheck_true" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_crosscheck_true did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'replaced the crosscheck command with true plus a comment holding the old command' check_reports_steps "$reports_crosscheck_true"

reports_crosscheck_or_true="$tmpdir/reports-crosscheck-or-true.yml"
sed 's|^\( *run: go run ./ci/mergetestreports crosscheck .*failures.json.*\)$|\1 \|\| true|' "$workflow" > "$reports_crosscheck_or_true"
cmp -s "$workflow" "$reports_crosscheck_or_true" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_crosscheck_or_true did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'appended || true to the crosscheck command' check_reports_steps "$reports_crosscheck_or_true"

reports_crosscheck_continue="$tmpdir/reports-crosscheck-continue.yml"
awk '{ print } /Verify the merged reports against the shards/ { print "        continue-on-error: true" }' "$workflow" > "$reports_crosscheck_continue"
assert_check_fails 'added continue-on-error: true to the crosscheck step' check_reports_steps "$reports_crosscheck_continue"

reports_failures_true="$tmpdir/reports-failures-true.yml"
sed 's|^        run: go run ./ci/mergetestreports failures .*$|        run: true|' "$workflow" > "$reports_failures_true"
cmp -s "$workflow" "$reports_failures_true" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_failures_true did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'replaced the failures command with true' check_reports_steps "$reports_failures_true"

reports_junit_gated="$tmpdir/reports-junit-gated.yml"
awk '{ print } /- name: Merge JUnit reports/ { print "        if: ${{ false }}" }' "$workflow" > "$reports_junit_gated"
assert_check_fails 'gated the JUnit merge step off' check_reports_steps "$reports_junit_gated"

reports_coverage_true="$tmpdir/reports-coverage-true.yml"
sed 's|^          go run ./ci/mergetestreports coverage .*$|          true|' "$workflow" > "$reports_coverage_true"
cmp -s "$workflow" "$reports_coverage_true" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_coverage_true did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'replaced the coverage merge command inside its script with true' check_reports_steps "$reports_coverage_true"

reports_job_continue="$tmpdir/reports-job-continue.yml"
awk '{ print } /^  verify:$/ { print "    continue-on-error: true" }' "$workflow" > "$reports_job_continue"
assert_check_fails 'added continue-on-error: true to the verify job' check_reports_steps "$reports_job_continue"

reports_job_if_true="$tmpdir/reports-job-if-true.yml"
sed "s/^    if: '!cancelled()'\$/    if: '!cancelled() \&\& false'/" "$workflow" > "$reports_job_if_true"
cmp -s "$workflow" "$reports_job_if_true" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_job_if_true did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'made the verify job condition always false' check_reports_steps "$reports_job_if_true"

# CHAOS-9877: the lane check must run last and on !cancelled() alone, and the
# shard download must be gated like the merge steps.
lane_check_on_success="$tmpdir/lane-check-on-success.yml"
awk '
  $0 == "      - name: Assert every lane succeeded" { in_step=1; print; next }
  in_step && /^ {8}if: / { in_step=0; next }
  { print }
' "$workflow" > "$lane_check_on_success"
cmp -s "$workflow" "$lane_check_on_success" && { printf 'NEGATIVE CONTROL SETUP FAILED: lane_check_on_success did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'dropped the lane check condition, so a failed merge step skips it' check_reports_steps "$lane_check_on_success"

lane_check_not_last="$tmpdir/lane-check-not-last.yml"
awk '
  { print }
  $0 == "      - name: Assert every lane succeeded" { lane=1 }
  lane && /at least one lane did not succeed/ { print "      - name: After the lane check"; print "        run: echo late"; lane=0 }
' "$workflow" > "$lane_check_not_last"
cmp -s "$workflow" "$lane_check_not_last" && { printf 'NEGATIVE CONTROL SETUP FAILED: lane_check_not_last did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'added a step after the lane check' check_reports_steps "$lane_check_not_last"

download_ungated="$tmpdir/download-ungated.yml"
awk '
  /^ {6}- uses: actions\/download-artifact/ { in_step=1; print; next }
  in_step && /^ {8}if: / { in_step=0; next }
  { print }
' "$workflow" > "$download_ungated"
cmp -s "$workflow" "$download_ungated" && { printf 'NEGATIVE CONTROL SETUP FAILED: download_ungated did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'removed the unit-not-skipped gate from the shard download' check_reports_steps "$download_ungated"

reports_extra_step="$tmpdir/reports-extra-step.yml"
awk '{ print } /^ {8}run: go run .\/ci\/mergetestreports crosscheck / { print "      - name: Corrupt the merged JUnit"; print "        run: printf corrupt > .tmp/coverage/junit.xml" }' "$workflow" > "$reports_extra_step"
cmp -s "$workflow" "$reports_extra_step" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_extra_step did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'inserted a step between the crosscheck and the uploads' check_reports_steps "$reports_extra_step"

reports_coverage_path="$tmpdir/reports-coverage-path.yml"
sed 's|^\( \{10\}\)path: .tmp/coverage/coverage.xml$|\1path: .tmp/coverage/cover.out|' "$workflow" > "$reports_coverage_path"
cmp -s "$workflow" "$reports_coverage_path" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_coverage_path did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'changed the go-coverage upload path' check_reports_steps "$reports_coverage_path"

reports_junit_path="$tmpdir/reports-junit-path.yml"
sed 's|^\( \{10\}\)path: .tmp/coverage/junit.xml$|\1path: .tmp/coverage/failures.json|' "$workflow" > "$reports_junit_path"
cmp -s "$workflow" "$reports_junit_path" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_junit_path did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'changed the go-junit upload path' check_reports_steps "$reports_junit_path"

reports_coverage_renamed="$tmpdir/reports-coverage-renamed.yml"
sed 's/^\( \{10\}\)name: go-coverage$/\1name: go-coverage-merged/' "$workflow" > "$reports_coverage_renamed"
cmp -s "$workflow" "$reports_coverage_renamed" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_coverage_renamed did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'renamed the published go-coverage artifact' check_reports_job "$reports_coverage_renamed"

reports_junit_renamed="$tmpdir/reports-junit-renamed.yml"
sed 's/^\( \{10\}\)name: go-junit$/\1name: go-junit-merged/' "$workflow" > "$reports_junit_renamed"
cmp -s "$workflow" "$reports_junit_renamed" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_junit_renamed did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'renamed the published go-junit artifact' check_reports_job "$reports_junit_renamed"

# A matrix leg uploading under the published name: four legs, one name.
unit_uploads_published_name="$tmpdir/unit-uploads-published-name.yml"
sed 's/^\( \{10\}\)name: go-unit-shard-\${{ matrix.shard }}$/\1name: go-junit/' "$workflow" > "$unit_uploads_published_name"
cmp -s "$workflow" "$unit_uploads_published_name" && { printf 'NEGATIVE CONTROL SETUP FAILED: unit_uploads_published_name did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'made every unit leg upload under the published go-junit name' \
  check_reports_job "$unit_uploads_published_name"

unit_prefix_drift="$tmpdir/unit-prefix-drift.yml"
sed 's/^\( \{10\}\)name: go-unit-shard-\${{ matrix.shard }}$/\1name: go-unit-part-${{ matrix.shard }}/' "$workflow" > "$unit_prefix_drift"
cmp -s "$workflow" "$unit_prefix_drift" && { printf 'NEGATIVE CONTROL SETUP FAILED: unit_prefix_drift did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'renamed the unit shard artifact away from the merge tool'"'"'s prefix' \
  check_reports_job "$unit_prefix_drift"

unit_drops_go_test_json="$tmpdir/unit-drops-go-test-json.yml"
awk '/^ {12}\.tmp\/coverage\/go-test\.json *$/ { next } { print }' "$workflow" > "$unit_drops_go_test_json"
cmp -s "$workflow" "$unit_drops_go_test_json" && { printf 'NEGATIVE CONTROL SETUP FAILED: unit_drops_go_test_json did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'stopped uploading go-test.json from the unit shards' check_reports_job "$unit_drops_go_test_json"

unit_drops_cover_out="$tmpdir/unit-drops-cover-out.yml"
awk '/^ {12}\.tmp\/coverage\/cover\.out *$/ { next } { print }' "$workflow" > "$unit_drops_cover_out"
cmp -s "$workflow" "$unit_drops_cover_out" && { printf 'NEGATIVE CONTROL SETUP FAILED: unit_drops_cover_out did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'stopped uploading cover.out from the unit shards' check_reports_job "$unit_drops_cover_out"

reports_wrong_pattern="$tmpdir/reports-wrong-pattern.yml"
sed 's/^\( \{10\}\)pattern: go-unit-shard-\*$/\1pattern: go-unit-*/' "$workflow" > "$reports_wrong_pattern"
cmp -s "$workflow" "$reports_wrong_pattern" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_wrong_pattern did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'pointed the reports download at a different pattern' check_reports_job "$reports_wrong_pattern"

reports_flattens_shards="$tmpdir/reports-flattens-shards.yml"
awk '{ print } /^ {10}pattern: go-unit-shard-\*$/ { print "          merge-multiple: true" }' "$workflow" > "$reports_flattens_shards"
cmp -s "$workflow" "$reports_flattens_shards" && { printf 'NEGATIVE CONTROL SETUP FAILED: reports_flattens_shards did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'set merge-multiple: true on the reports download' check_reports_job "$reports_flattens_shards"

# (j) remove the race-devhealthschema job so the isolated package's dedicated
# scope silently disappears while test-shard.sh still excludes it from the
# round-robin shards.
isolated_job_removed="$tmpdir/isolated-job-removed.yml"
awk '
  /^  race-devhealthschema:/ { skip=1 }
  skip && /^  [A-Za-z0-9_-]+:/ && !/^  race-devhealthschema:/ { skip=0 }
  !skip { print }
' "$workflow" > "$isolated_job_removed"
assert_check_fails 'removed the race-devhealthschema job entirely' \
  check_isolated_devhealthschema_job "$isolated_job_removed"

# (k) keep the job but drop its explicit timeout override, so it would
# silently fall back to the shared race-matrix default this isolation
# exists to stop growing.
isolated_job_no_timeout="$tmpdir/isolated-job-no-timeout.yml"
sed 's/ GOTEST_TIMEOUT=900s//' "$workflow" > "$isolated_job_no_timeout"
assert_check_fails 'dropped the isolated job'"'"'s explicit GOTEST_TIMEOUT override' \
  check_isolated_devhealthschema_job "$isolated_job_no_timeout"

# (l) delete the endpoint-profile gate step. Nothing then sets
# ACR_CONTRACT_GATE, so the real-tree proof skips rather than fails and the
# build stays green with the auth-surface contract unchecked.
gate_step_removed="$tmpdir/gate-step-removed.yml"
awk '
  /Verify endpoint-profile inventory against the pinned ops contract/ { skip=1 }
  skip && /^      - / && !/Verify endpoint-profile inventory/ { skip=0 }
  !skip { print }
' "$workflow" > "$gate_step_removed"
assert_check_fails 'deleted the endpoint-profile gate step' \
  check_endpoint_profile_gate_step "$gate_step_removed"

# (m) keep the step but drop the ACR_CONTRACT_GATE marker, which downgrades
# the real-tree proof from FAIL to SKIP exactly where it is meant to run.
gate_marker_removed="$tmpdir/gate-marker-removed.yml"
awk '/ACR_CONTRACT_GATE: required/ { next } { print }' "$workflow" > "$gate_marker_removed"
assert_check_fails 'dropped ACR_CONTRACT_GATE: required from the gate step' \
  check_endpoint_profile_gate_step "$gate_marker_removed"

# (n) keep the step and the marker but stop supplying the credential-class
# schema, so the vocabulary document goes back to being unvalidated.
gate_input_removed="$tmpdir/gate-input-removed.yml"
awk '/ACR_CREDENTIAL_CLASSES_SCHEMA:/ { next } { print }' "$workflow" > "$gate_input_removed"
assert_check_fails 'dropped ACR_CREDENTIAL_CLASSES_SCHEMA from the gate step' \
  check_endpoint_profile_gate_step "$gate_input_removed"

# (n1) the wrong-class matrix step: deleted, its marker or an input dropped,
# its test unwired, or its failure swallowed -- each leaves the matrix unrun
# with the job green.
wrong_class_step_removed="$tmpdir/wrong-class-step-removed.yml"
awk '
  /Run the wrong-credential-class matrix against the pinned ops contract/ { skip=1 }
  skip && /^      - / && !/Run the wrong-credential-class matrix/ { skip=0 }
  !skip { print }
' "$workflow" > "$wrong_class_step_removed"
assert_check_fails 'deleted the wrong-class matrix step' \
  check_wrong_class_gate_step "$wrong_class_step_removed"

wrong_class_marker_removed="$tmpdir/wrong-class-marker-removed.yml"
awk '
  /Run the wrong-credential-class matrix against the pinned ops contract/ { grab=1 }
  grab && /^      - / && !/Run the wrong-credential-class matrix/ { grab=0 }
  grab && /ACR_CONTRACT_GATE: required/ { next }
  { print }
' "$workflow" > "$wrong_class_marker_removed"
assert_check_fails 'dropped ACR_CONTRACT_GATE: required from the wrong-class matrix step' \
  check_wrong_class_gate_step "$wrong_class_marker_removed"

wrong_class_input_removed="$tmpdir/wrong-class-input-removed.yml"
awk '
  /Run the wrong-credential-class matrix against the pinned ops contract/ { grab=1 }
  grab && /^      - / && !/Run the wrong-credential-class matrix/ { grab=0 }
  grab && /ACR_CREDENTIAL_CLASSES:/ { next }
  { print }
' "$workflow" > "$wrong_class_input_removed"
assert_check_fails 'dropped ACR_CREDENTIAL_CLASSES from the wrong-class matrix step' \
  check_wrong_class_gate_step "$wrong_class_input_removed"

wrong_class_unwired="$tmpdir/wrong-class-unwired.yml"
sed "s|run: go test -count=1 -v -run '^TestWrongClassGate' ./internal/api/|run: go test -count=1 -v -run '^TestNothing' ./internal/api/|" \
  "$workflow" > "$wrong_class_unwired"
assert_check_fails 'pointed the wrong-class matrix step at another test' \
  check_wrong_class_gate_step "$wrong_class_unwired"

wrong_class_swallowed="$tmpdir/wrong-class-swallowed.yml"
sed "s|run: go test -count=1 -v -run '^TestWrongClassGate' ./internal/api/|& \|\| true|" \
  "$workflow" > "$wrong_class_swallowed"
assert_check_fails 'made the wrong-class matrix step swallow its own failure with || true' \
  check_wrong_class_gate_step "$wrong_class_swallowed"

# (n2) drop the referenced schema from the sparse list while keeping the
# schema that references it: the gate then cannot resolve the $ref.
sparse_ref_removed="$tmpdir/sparse-ref-removed.yml"
grep -vF 'jsonschema/endpoint-auth-profile.v1.schema.json' "$workflow" > "$sparse_ref_removed"
assert_check_fails 'dropped the endpoint-auth-profile schema from the ops-contract sparse list' \
  check_ops_contract_sparse_list_carries_referenced_schemas "$sparse_ref_removed"

sparse_closure_removed="$tmpdir/sparse-closure-removed.yml"
grep -vF 'contracts/auth/v1/endpoint-profile.schema.json' "$workflow" > "$sparse_closure_removed"
assert_check_fails 'dropped endpoint-profile.schema.json, which the referenced schema itself references, from the ops-contract sparse list' \
  check_ops_contract_sparse_list_carries_referenced_schemas "$sparse_closure_removed"

sparse_transitive_removed="$tmpdir/sparse-transitive-removed.yml"
grep -vF 'jsonschema/principal.v1.schema.json' "$workflow" > "$sparse_transitive_removed"
assert_check_fails 'dropped the schema the referenced schema itself references from the ops-contract sparse list' \
  check_ops_contract_sparse_list_carries_referenced_schemas "$sparse_transitive_removed"

# (n3) the vendored lifecycle contract is compared with the pinned ops tree:
# drop either sparse path, the step, or let the step swallow a failure.
vendored_schema_path_removed="$tmpdir/vendored-schema-path-removed.yml"
grep -vF 'jsonschema/acr-credential-lifecycle-event.v1.schema.json' "$workflow" > "$vendored_schema_path_removed"
assert_check_fails 'dropped the lifecycle schema from the ops-contract sparse list' \
  check_vendored_lifecycle_contract_wiring "$vendored_schema_path_removed"

vendored_examples_path_removed="$tmpdir/vendored-examples-path-removed.yml"
grep -vxF '            contracts/auth/v1/examples/acr-credential-lifecycle-event/' "$workflow" > "$vendored_examples_path_removed"
assert_check_fails 'dropped the lifecycle examples from the ops-contract sparse list' \
  check_vendored_lifecycle_contract_wiring "$vendored_examples_path_removed"

vendored_step_removed="$tmpdir/vendored-step-removed.yml"
awk '
  /Verify the vendored lifecycle contract against the pinned ops contract/ { skip=1 }
  skip && /^      - / && !/Verify the vendored lifecycle contract/ { skip=0 }
  !skip { print }
' "$workflow" > "$vendored_step_removed"
assert_check_fails 'deleted the vendored lifecycle contract step' \
  check_vendored_lifecycle_contract_wiring "$vendored_step_removed"

vendored_step_swallowed="$tmpdir/vendored-step-swallowed.yml"
awk '
  /scripts\/ci\/check-vendored-ops-contract.sh/ { print $0 " || true"; next }
  { print }
' "$workflow" > "$vendored_step_swallowed"
assert_check_fails 'let the vendored lifecycle contract step swallow its failure' \
  check_vendored_lifecycle_contract_wiring "$vendored_step_swallowed"

vendored_test_removed="$tmpdir/vendored-test-removed.yml"
grep -vF 'scripts/ci/test-vendored-ops-contract.sh' "$workflow" > "$vendored_test_removed"
assert_check_fails 'dropped the vendored contract check test from the scripts job' \
  check_vendored_lifecycle_contract_wiring "$vendored_test_removed"

# (n4) each named step is validated by its name, job and exact command: no
# suffix that swallows its exit status, no condition, no wrapper, no extra key.
cmp_name='Verify the vendored lifecycle contract against the pinned ops contract'
cmp_run='        run: scripts/ci/check-vendored-ops-contract.sh .ops-contract'
neg_name='Verify the vendored ops contract check'
neg_run='        run: scripts/ci/test-vendored-ops-contract.sh'
mutate_line() { # in out exact-line replacement
  awk -v want="$3" -v repl="$4" '$0 == want { print repl; next } { print }' "$1" > "$2"
}
after_name_line() { # in out step-name inserted-line
  awk -v name="      - name: $3" -v add="$4" '{ print } $0 == name { print add }' "$1" > "$2"
}
vm="$tmpdir/vm-compare-true.yml"; mutate_line "$workflow" "$vm" "$cmp_run" "$cmp_run || true"
assert_check_fails 'comparison step swallows its status with || true' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-compare-colon.yml"; mutate_line "$workflow" "$vm" "$cmp_run" "$cmp_run || :"
assert_check_fails 'comparison step swallows its status with || :' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-compare-exit0.yml"; mutate_line "$workflow" "$vm" "$cmp_run" "$cmp_run; exit 0"
assert_check_fails 'comparison step ends with ; exit 0' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-compare-if.yml"; after_name_line "$workflow" "$vm" "$cmp_name" '        if: false'
assert_check_fails 'comparison step is disabled by if: false' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-test-colon.yml"; mutate_line "$workflow" "$vm" "$neg_run" "$neg_run || :"
assert_check_fails 'negative-control step swallows its status with || :' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-test-echo.yml"; mutate_line "$workflow" "$vm" "$neg_run" '        run: echo scripts/ci/test-vendored-ops-contract.sh'
assert_check_fails 'negative-control step only echoes its script name' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-test-coe.yml"; after_name_line "$workflow" "$vm" "$neg_name" '        continue-on-error: true'
assert_check_fails 'negative-control step has continue-on-error' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-compare-wrong-job.yml"
awk -v name="      - name: $cmp_name" -v run="$cmp_run" '
  $0 == name { skip = 2 } skip > 0 { skip--; next } { print }
  /^  container-contract-smoke:/ && !done { }
' "$workflow" > "$vm"
awk -v name="      - name: $cmp_name" -v run="$cmp_run" '
  /^  container-contract-smoke:/ && !done { print "  scratch-job-for-the-control:"; print "    steps:"; print name; print run; done=1 } { print }
' "$vm" > "$vm.2"
assert_check_fails 'comparison step moved to another job' check_vendored_lifecycle_contract_wiring "$vm.2"

vm="$tmpdir/vm-compare-args.yml"; mutate_line "$workflow" "$vm" "$cmp_run" "$cmp_run --extra-argument"
assert_check_fails 'comparison step run line only starts with the script call (extra argument)' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-test-args.yml"; mutate_line "$workflow" "$vm" "$neg_run" "$neg_run --extra-argument"
assert_check_fails 'negative-control step run line only starts with the script call (extra argument)' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-test-exit0.yml"; mutate_line "$workflow" "$vm" "$neg_run" "$neg_run; exit 0"
assert_check_fails 'negative-control step ends with ; exit 0' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-compare-and.yml"; mutate_line "$workflow" "$vm" "$cmp_run" "$cmp_run && echo done"
assert_check_fails 'comparison step run line only starts with the script call (&& suffix)' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-compare-duplicate.yml"
awk -v name="      - name: $cmp_name" -v run="$cmp_run" '{ print } $0 == run { print name; print "        run: echo second step with the same name" }' "$workflow" > "$vm"
assert_check_fails 'a second step carries the comparison step name' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-test-duplicate.yml"
awk -v name="      - name: $neg_name" -v run="$neg_run" '{ print } $0 == run { print name; print "        run: echo second step with the same name" }' "$workflow" > "$vm"
assert_check_fails 'a second step carries the negative-control step name' check_vendored_lifecycle_contract_wiring "$vm"

# (n5) the jobs that hold the two named steps must run them unconditionally and
# fail on their failure: no job-level continue-on-error, no job-level if.
after_job_header() { # in out job inserted-line
  awk -v header="  $3:" -v add="$4" '{ print } $0 == header { print add }' "$1" > "$2"
}
for job in scripts contracts; do
  vm="$tmpdir/vm-job-$job-coe.yml"; after_job_header "$workflow" "$vm" "$job" '    continue-on-error: true'
  assert_check_fails "the $job job has continue-on-error: true" check_vendored_lifecycle_contract_wiring "$vm"
  vm="$tmpdir/vm-job-$job-if.yml"; after_job_header "$workflow" "$vm" "$job" '    if: false'
  assert_check_fails "the $job job has if: false" check_vendored_lifecycle_contract_wiring "$vm"
done

vm="$tmpdir/vm-job-contracts-if-replaced.yml"
awk '/^  contracts:/ { in_job = 1; print; next } /^  [A-Za-z0-9_-]+:[[:space:]]*$/ { in_job = 0 } in_job && $0 == "    if: needs.plan.outputs.heavy == '"'"'true'"'"'" { print "    if: false"; next } { print }' "$workflow" > "$vm"
assert_check_fails 'the contracts job heavy gate is replaced by if: false' check_vendored_lifecycle_contract_wiring "$vm"
vm="$tmpdir/vm-job-scripts-if-added.yml"; after_job_header "$workflow" "$vm" scripts "    if: needs.plan.outputs.heavy == 'true'"
assert_check_fails 'the scripts job gains the heavy gate' check_vendored_lifecycle_contract_wiring "$vm"

for job in scripts contracts; do
  vm="$tmpdir/vm-job-$job-renamed.yml"
  awk -v header="  $job:" -v renamed="  ${job}-renamed:" '$0 == header { print renamed; next } { print }' "$workflow" > "$vm"
  assert_check_fails "the $job job holding the pinned step is renamed" check_vendored_lifecycle_contract_wiring "$vm"
done

# (o) remove the pin's full-SHA requirement, restoring the floating-ref hole.
pin_regex_removed="$tmpdir/pin-regex-removed.yml"
grep -vF '[0-9a-f]{40}' "$workflow" > "$pin_regex_removed"
assert_check_fails 'removed the full-SHA requirement on ci/ops-contract.pin' \
  check_pin_requires_full_sha "$pin_regex_removed"

# (p) keep the pin regex but point the checkout at a floating ref. The
# shape check still passes; the checkout no longer uses the thing it checked.
checkout_floating_ref="$tmpdir/checkout-floating-ref.yml"
sed 's/ref: ${{ steps.ops-pin.outputs.sha }}/ref: main/' "$workflow" > "$checkout_floating_ref"
assert_check_fails 'pointed the ops-contract checkout at a floating ref while keeping the pin regex' \
  check_pin_binds_checkout_ref "$checkout_floating_ref"

# (q) keep the gate step but swallow its failure, so a failing contract gate
# leaves the job green.
gate_swallows_failure="$tmpdir/gate-swallows-failure.yml"
sed 's|run: go test ./ci/checkendpointprofiles/...|run: go test ./ci/checkendpointprofiles/... \|\| true|' \
  "$workflow" > "$gate_swallows_failure"
assert_check_fails 'made the gate step swallow its own failure with || true' \
  check_endpoint_profile_gate_step "$gate_swallows_failure"

# (q2) the other forms of the same class: a gate whose failure cannot fail the job.
gate_swallows_colon="$tmpdir/gate-swallows-colon.yml"
sed 's|run: go test ./ci/checkendpointprofiles/...|run: go test ./ci/checkendpointprofiles/... \|\| :|' \
  "$workflow" > "$gate_swallows_colon"
assert_check_fails 'made the gate step swallow its own failure with || :' \
  check_endpoint_profile_gate_step "$gate_swallows_colon"

gate_swallows_exit0="$tmpdir/gate-swallows-exit0.yml"
sed 's|run: go test ./ci/checkendpointprofiles/...|run: go test ./ci/checkendpointprofiles/...; exit 0|' \
  "$workflow" > "$gate_swallows_exit0"
assert_check_fails 'made the gate step swallow its own failure with ; exit 0' \
  check_endpoint_profile_gate_step "$gate_swallows_exit0"

gate_continue_on_error="$tmpdir/gate-continue-on-error.yml"
sed 's|^\( *\)- name: Verify endpoint-profile inventory against the pinned ops contract|&\n\1  continue-on-error: true|' \
  "$workflow" > "$gate_continue_on_error"
assert_check_fails 'made the gate step continue-on-error: true' \
  check_endpoint_profile_gate_step "$gate_continue_on_error"

# (r) loosen the real pin regex but leave a decoy in a comment, which is what
# defeated the document-wide grep.
pin_decoy_comment="$tmpdir/pin-decoy-comment.yml"
sed "s|grep -Eq '\^\[0-9a-f\]{40}\$'|grep -Eq '^[a-z0-9]+\$' # [0-9a-f]{40}|" \
  "$workflow" > "$pin_decoy_comment"
assert_check_fails 'loosened the pin regex while leaving a decoy [0-9a-f]{40} in a comment' \
  check_pin_requires_full_sha "$pin_decoy_comment"

# (s) CHAOS-13609: the `race` job back on the retired fork-guarded pool line.
race_runner_hardcoded="$tmpdir/race-runner-hardcoded.yml"
awk -v routed="$routed_runs_on" '
  /^  race:$/ { in_race=1 }
  in_race && /^  [A-Za-z0-9_-]+:/ && !/^  race:$/ { in_race=0 }
  in_race && /^    runs-on: ubuntu-latest$/ {
    print routed
    next
  }
  { print }
' "$workflow" > "$race_runner_hardcoded"
cmp -s "$workflow" "$race_runner_hardcoded" && { printf 'NEGATIVE CONTROL SETUP FAILED: race_runner_hardcoded did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'put the race job back on the retired pool line' \
  check_race_runner_uses_variable "$race_runner_hardcoded"

# (t) same, on the isolated-scope twin only -- proves the check reads every
# race job rather than being satisfied once one is right.
isolated_runner_hardcoded="$tmpdir/isolated-runner-hardcoded.yml"
awk -v routed="$routed_runs_on" '
  /^  race-devhealthschema:$/ { in_job=1 }
  in_job && /^  [A-Za-z0-9_-]+:/ && !/^  race-devhealthschema:$/ { in_job=0 }
  in_job && /^    runs-on: ubuntu-latest$/ {
    print routed
    next
  }
  { print }
' "$workflow" > "$isolated_runner_hardcoded"
cmp -s "$workflow" "$isolated_runner_hardcoded" && { printf 'NEGATIVE CONTROL SETUP FAILED: isolated_runner_hardcoded did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'put the race-devhealthschema job back on the retired pool line' \
  check_race_runner_uses_variable "$isolated_runner_hardcoded"

# (u) a race job on another repository variable with a hosted fallback: any
# variable-driven runs-on can reach a self-hosted runner again.
race_runner_wrong_var="$tmpdir/race-runner-wrong-var.yml"
awk '/^  race:$/ { in_race=1 } in_race && /^  [A-Za-z0-9_-]+:/ && !/^  race:$/ { in_race=0 } in_race && /^    runs-on: ubuntu-latest$/ { print "    runs-on: ${{ vars.CI_RUNNER_RACE || '"'"'ubuntu-latest'"'"' }}"; next } { print }' "$workflow" > "$race_runner_wrong_var"
cmp -s "$workflow" "$race_runner_wrong_var" && { printf 'NEGATIVE CONTROL SETUP FAILED: race_runner_wrong_var did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'routed the race job through another repository variable' \
  check_race_runner_uses_variable "$race_runner_wrong_var"

# (w) CHAOS-9950: a heavy job loses its plan gate; verify stops reading plan.
heavy_ungated="$tmpdir/heavy-ungated.yml"
awk '
  /^  build:$/ { in_job=1 }
  in_job && /^  [A-Za-z0-9_-]+:/ && !/^  build:$/ { in_job=0 }
  in_job && /needs\.plan\.outputs\.heavy/ { next }
  { print }
' "$workflow" > "$heavy_ungated"
assert_check_fails 'removed the plan gate from the build job' check_heavy_jobs_gated "$heavy_ungated"
verify_ignores_plan="$tmpdir/verify-ignores-plan.yml"
sed 's/plan\.outputs\.heavy \/\/ "missing"/plan.outputs.other \/\/ "missing"/' "$workflow" > "$verify_ignores_plan"
assert_check_fails 'verify stopped reading plan.outputs.heavy' check_verify_reads_plan "$verify_ignores_plan"
verify_skip_polarity="$tmpdir/verify-skip-polarity.yml"
# shellcheck disable=SC2016
sed 's/if \[ "\$heavy" = false \] && \[ "\$result" = skipped \]/if [ "$heavy" = true ] \&\& [ "$result" = skipped ]/' "$workflow" > "$verify_skip_polarity"
cmp -s "$workflow" "$verify_skip_polarity" && { printf 'polarity mutation did not apply\n' >&2; exit 1; }
assert_check_fails 'verify allows skipped heavy lanes when heavy=true' check_verify_reads_plan "$verify_skip_polarity"

# (v0) CHAOS-13609: a first-stage job back on the retired pool line.
first_stage_hardcoded="$tmpdir/first-stage-hardcoded.yml"
awk -v routed="$routed_runs_on" '
  /^  plan:$/ { in_job=1 }
  in_job && /^  [A-Za-z0-9_-]+:/ && !/^  plan:$/ { in_job=0 }
  in_job && /^    runs-on: ubuntu-latest$/ { print routed; next }
  { print }
' "$workflow" > "$first_stage_hardcoded"
cmp -s "$workflow" "$first_stage_hardcoded" && { printf 'NEGATIVE CONTROL SETUP FAILED: first_stage_hardcoded did not change the workflow\n' >&2; exit 1; }
assert_check_fails 'put the plan job back on the retired pool line' \
  check_first_stage_runner_uses_variable "$first_stage_hardcoded"

# (v) drop race-devhealthfacts's `needs: mirror-preflight` while leaving its
# TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX env in place -- the exact shape that
# lets a job pull a mirrored image before the preflight confirms it resolves.
dedicated_job_missing_needs="$tmpdir/dedicated-job-missing-needs.yml"
awk '
  /^  race-devhealthfacts:$/ { in_job=1 }
  in_job && /^  [A-Za-z0-9_-]+:/ && !/^  race-devhealthfacts:$/ { in_job=0 }
  in_job && /^ {4}needs: *mirror-preflight *$/ { next }
  in_job && /^ {6}- *mirror-preflight *$/ { next }
  { print }
' "$workflow" > "$dedicated_job_missing_needs"
assert_check_fails 'dropped race-devhealthfacts'"'"'s needs: mirror-preflight while keeping its TESTCONTAINERS env' \
  check_testcontainers_needs_mirror_preflight "$dedicated_job_missing_needs"

# (x) the reached-shard wiring: each link removed or crossed must fail.
mutate_reach() { # NAME OLD NEW -> path of a copy with the first OLD replaced
  local out="$tmpdir/reach-$1.yml"
  awk -v old="$2" -v new="$3" '!done && index($0, old) { $0 = substr($0, 1, index($0, old) - 1) new substr($0, index($0, old) + length(old)); done=1 } { print }' "$workflow" >"$out"
  cmp -s "$workflow" "$out" && { printf 'NEGATIVE CONTROL SETUP FAILED: reach mutation %s did not change the workflow\n' "$1" >&2; exit 1; }
  printf '%s' "$out"
}
# shellcheck disable=SC2016
assert_check_fails 'plan stopped running the selector' check_reach_gating \
  "$(mutate_reach no-selector 'run: scripts/ci/reached-shards.sh --event "$EVENT"' 'run: true --event "$EVENT"')"
# shellcheck disable=SC2016 # the literal GitHub expression text
assert_check_fails 'plan stopped exporting unit_skip' check_reach_gating \
  "$(mutate_reach no-output 'unit_skip: ${{ steps.reach.outputs.unit_skip }}' 'unit_skip: "[]"')"
assert_check_fails 'plan checkout lost fetch-depth 2' check_reach_gating \
  "$(mutate_reach shallow 'fetch-depth: 2' 'fetch-depth: 1')"
# shellcheck disable=SC2016 # the literal GitHub expression text
assert_check_fails 'unit matrix excludes the race legs' check_reach_gating \
  "$(mutate_reach unit-crossed 'exclude: ${{ fromJSON(needs.plan.outputs.unit_exclude) }}' 'exclude: ${{ fromJSON(needs.plan.outputs.race_skip) }}')"
# shellcheck disable=SC2016 # the literal GitHub expression text
assert_check_fails 'race matrix lost its exclude' check_reach_gating \
  "$(mutate_reach race-no-exclude 'exclude: ${{ fromJSON(needs.plan.outputs.race_skip) }}' 'exclude: []')"
assert_check_fails 'unit no longer turned off by skip_jobs' check_reach_gating \
  "$(mutate_reach unit-no-if "if: \${{ !contains(fromJSON(needs.plan.outputs.skip_jobs), 'unit') }}" "if: \${{ true }}")"
assert_check_fails 'race-devhealthfacts-heavy gated on race-devhealthfacts'"'"'s key' check_reach_gating \
  "$(mutate_reach crossed-key "skip_jobs), 'race-devhealthfacts-heavy')" "skip_jobs), 'race-devhealthfacts')")"
assert_check_fails 'race-factoracle gated on another key fails the heavy gate too' check_heavy_jobs_gated \
  "$(mutate_reach crossed-heavy "skip_jobs), 'race-factoracle')" "skip_jobs), 'race-factoracle-heavy')")"
assert_check_fails 'verify stopped reading reach_mode' check_reach_gating \
  "$(mutate_reach verify-no-reach '.plan.outputs.reach_mode // "missing"' '.plan.outputs.other // "missing"')"
# shellcheck disable=SC2016
assert_check_fails 'verify accepts reach_mode=reached on any event' check_reach_gating \
  "$(mutate_reach verify-any-event 'if [ "$reach" = reached ] && [ "$EVENT" != pull_request ]; then' 'if false; then')"
assert_check_fails 'verify stopped checking whole-matrix skips against their legs' check_reach_gating \
  "$(mutate_reach verify-whole 'is skipped whole, but %s_skip excludes legs' 'is skipped whole')"
# shellcheck disable=SC2016
assert_check_fails 'verify accepts a skipped job that ran anyway' check_reach_gating \
  "$(mutate_reach verify-ran 'if [ "$declared" = yes ] && [ "$result" != skipped ]; then' 'if false; then')"

# (y) observed race dedup wiring: each link removed or crossed must fail.
mutate_dedup() { # NAME OLD NEW [all] -> path of a copy with OLD replaced (first occurrence, or all)
  local out="$tmpdir/dedup-$1.yml"
  python3 - "$workflow" "$out" "$2" "$3" "${4:-first}" <<'PY'
import sys
src, dst, old, new, how = sys.argv[1:6]
text = open(src).read()
if old not in text:
    sys.exit(3)
open(dst, "w").write(text.replace(old, new) if how == "all" else text.replace(old, new, 1))
PY
  cmp -s "$workflow" "$out" && { printf 'NEGATIVE CONTROL SETUP FAILED: dedup mutation %s did not change the workflow\n' "$1" >&2; exit 1; }
  printf '%s' "$out"
}
# shellcheck disable=SC2016
assert_check_fails 'unit-dedicated drifts from unit: one step command differs' check_observed_race_dedup \
  "$(python3 - "$workflow" "$tmpdir/dedup-drift.yml" <<'PY'
import re, sys
text = open(sys.argv[1]).read()
a = text.index("\n  unit-dedicated:\n")
b = text.index("make test-coverage GOTEST_PKGS=\"$packages\" GOTEST_PLAIN_TIMEOUT", a)
text = text[:b] + "make test-coverage GOTEST_PKGS=\"$packages\" -run=NONE GOTEST_PLAIN_TIMEOUT" + text[b + len("make test-coverage GOTEST_PKGS=\"$packages\" GOTEST_PLAIN_TIMEOUT"):]
open(sys.argv[2], "w").write(text)
print(sys.argv[2], end="")
PY
)"
assert_check_fails 'unit-dedicated matrix lost a dedicated leg' check_observed_race_dedup \
  "$(mutate_dedup matrix 'shard: [5, 6, 7, 8, 9, 10]' 'shard: [5, 6, 7, 8]')"
# shellcheck disable=SC2016
assert_check_fails 'unit-dedicated stopped excluding the dropped legs' check_observed_race_dedup \
  "$(mutate_dedup exclude "fromJSON(needs.unit-dedup-plan.outputs.exclude || '[]')" "fromJSON(needs.plan.outputs.unit_skip)")"
# shellcheck disable=SC2016
assert_check_fails 'unit-dedicated runs without unit-dedup-plan having succeeded' check_observed_race_dedup \
  "$(mutate_dedup ded-if " && needs.unit-dedup-plan.result == 'success' && needs.unit-dedup-plan.outputs.run == 'true' }}" " }}")"
assert_check_fails 'unit-dedup-plan stopped waiting for a covering race job' check_observed_race_dedup \
  "$(python3 - "$workflow" "$tmpdir/dedup-plan-needs.yml" <<'PY'
import sys
text = open(sys.argv[1]).read()
a = text.index("\n  unit-dedup-plan:\n")
b = text.index("      - race-devhealthsource-mid\n", a)
open(sys.argv[2], "w").write(text[:b] + text[b + len("      - race-devhealthsource-mid\n"):])
print(sys.argv[2], end="")
PY
)"
# shellcheck disable=SC2016
assert_check_fails 'unit-dedup-plan skipped when a race job failed' check_observed_race_dedup \
  "$(mutate_dedup plan-if "if: \${{ !cancelled() && needs.plan.outputs.unit_defer != '[]' }}" "if: \${{ success() && needs.plan.outputs.unit_defer != '[]' }}")"
assert_check_fails 'a covering race job stopped keeping its test2json events' check_observed_race_dedup \
  "$(mutate_dedup no-json 'RACE_JSON_OUT=.tmp/race-json/race.json GOTEST_TIMEOUT=20m scripts/ci/run-isolated-budget.sh '"'"'devhealthfacts (mid third)'"'"'' 'GOTEST_TIMEOUT=20m scripts/ci/run-isolated-budget.sh '"'"'devhealthfacts (mid third)'"'"'')"
assert_check_fails 'a covering race job stopped uploading its events' check_observed_race_dedup \
  "$(mutate_dedup no-upload 'name: race-json-race-devhealthsource-heavy' 'name: race-json-other')"
assert_check_fails 'a covering race job keeps its events only when it succeeds' check_observed_race_dedup \
  "$(mutate_dedup upload-success $'        if: always()\n        with:\n          name: race-json-race-devhealthsource-heavy' $'        if: success()\n        with:\n          name: race-json-race-devhealthsource-heavy')"
# shellcheck disable=SC2016
assert_check_fails 'verify stopped rechecking the dropped legs' check_observed_race_dedup \
  "$(mutate_dedup no-recheck 'again="$(scripts/ci/observed-race-dedup.sh decide' 'again="$(true decide')"
# shellcheck disable=SC2016
assert_check_fails 'verify merge expects the plan unit_skip, not the confirmed drops' check_reports_steps \
  "$(mutate_dedup absent "-absent '\${{ steps.dedup.outputs.absent }}'" "-absent '\${{ needs.plan.outputs.unit_skip }}'" all)"

# shellcheck disable=SC2016
assert_check_fails 'the race shards stopped keeping their test2json events' check_race_json_all_jobs \
  "$(mutate_dedup shard-no-json 'RACE_JSON_OUT=.tmp/race-json/race.json GOTEST_TIMEOUT="$(make -s print-gotest-timeout)" scripts/ci/run-isolated-budget.sh' 'GOTEST_TIMEOUT="$(make -s print-gotest-timeout)" scripts/ci/run-isolated-budget.sh')"
# shellcheck disable=SC2016
assert_check_fails 'the race shards stopped uploading their events' check_race_json_all_jobs \
  "$(mutate_dedup shard-no-upload 'name: race-json-race-shard-${{ matrix.shard }}' 'name: race-json-other')"
# shellcheck disable=SC2016
assert_check_fails 'the race shards keep their events only when they succeed' check_race_json_all_jobs \
  "$(mutate_dedup shard-upload-success $'        if: always()\n        with:\n          name: race-json-race-shard-${{ matrix.shard }}' $'        if: success()\n        with:\n          name: race-json-race-shard-${{ matrix.shard }}')"
assert_check_fails 'race-devhealthschema went back to plain make test-race' check_race_json_all_jobs \
  "$(mutate_dedup schema-plain "RACE_JSON_OUT=.tmp/race-json/race.json GOTEST_TIMEOUT=900s scripts/ci/run-isolated-budget.sh 'devhealthschema (isolated scope)'" "GOTEST_TIMEOUT=900s scripts/ci/run-isolated-budget.sh 'devhealthschema (isolated scope)'")"
assert_check_fails 'a factoracle race job stopped uploading its events' check_race_json_all_jobs \
  "$(mutate_dedup factoracle-no-upload 'name: race-json-race-factoracle-heavy' 'name: race-json-other')"
assert_check_fails 'a NEW race job without -json capture and upload' check_race_json_all_jobs \
  "$(mutate_dedup new-race-job $'\n  build:\n    runs-on: ubuntu-latest' $'\n  race-newpkg:\n    runs-on: ubuntu-latest\n    steps:\n      - run: make test-race GOTEST_PKGS=./x\n\n  build:\n    runs-on: ubuntu-latest')"

# (z) one workflow keeps its own Go cache again.
own_cache_setup_go="$tmpdir/own-cache-setup-go.yml"
sed '0,/cache: false/s//cache: true/' "$repo_root/.github/workflows/mutation-battery.yml" > "$own_cache_setup_go"
assert_check_fails 'setup-go cache: true is back' check_no_own_go_cache "$own_cache_setup_go"
own_cache_actions="$tmpdir/own-cache-actions.yml"
{ cat "$repo_root/.github/workflows/mutation-battery.yml"; printf '      - uses: actions/cache@0000000000000000000000000000000000000000\n'; } > "$own_cache_actions"
assert_check_fails 'mutation-battery carries actions/cache again' check_no_own_go_cache "$own_cache_actions"
own_cache_no_action="$tmpdir/own-cache-no-action.yml"
sed 's#uses: \./.*go-modcache#uses: ./.github/actions/other#' "$repo_root/.github/workflows/fullstack-acceptance.yml" > "$own_cache_no_action"
assert_check_fails 'fullstack-acceptance stopped using go-modcache' check_no_own_go_cache "$own_cache_no_action"

printf 'PASS: all negative controls correctly failed their check\n'

# ---- SIGPIPE/pipefail regression control ---------------------------------
# Every `job_block ... | grep -q ...` pipeline used to feed the awk writer
# straight into grep -q's stdin. grep -q exits on its FIRST match and closes
# the pipe; if the matched job block is bigger than the 64KB pipe buffer and
# the match falls early in it, awk can still be writing when the pipe closes,
# gets SIGPIPE, and (under `set -o pipefail`) turns a MATCHING check into a
# false failure (pipeline status 141) -- a race, not a deterministic bug, so
# it reproduced only on large blocks (e.g. PR #424 tip 4f9748e8) and never on
# main's smaller ones. The fix captures each job block into a variable first
# ($(...) always reads to EOF, no early-exit reader) and greps the variable
# via a here-string. This proves that shape holds on a block far bigger than
# the 64KB pipe buffer with the pattern on the block's FIRST line -- the
# shape most likely to race -- run repeatedly to rule out a lucky pass.
assert_check_passes() {
  local desc="$1" fn="$2" file="$3" runs="$4" i rc
  for ((i = 1; i <= runs; i++)); do
    if ! "$fn" "$file" 2>/dev/null; then
      rc=$?
      printf 'REGRESSION CONTROL FAILED: %s -- "%s" failed on run %d/%d (rc=%d) against a file it must deterministically PASS\n' \
        "$desc" "$fn" "$i" "$runs" "$rc" >&2
      exit 1
    fi
  done
}

large_block_early_match="$tmpdir/large-block-early-match.yml"
{
  # Strip the real job that runs container-scan/-oci so the synthetic job
  # below is the only one check_container_oci_scan_same_job can match.
  awk '/make container-scan/ { next } /make container-oci/ { next } { print }' "$workflow"
  printf '  zzz-oversized-scan-regression:\n'
  printf '    runs-on: ubuntu-24.04\n'
  printf '    steps:\n'
  # Pattern on the block's FIRST content line: grep -q can match and exit
  # almost immediately, before the rest of the >64KB block is written.
  printf '      - run: make container-scan\n'
  printf '      - run: make container-oci\n'
  for ((i = 1; i <= 20000; i++)); do
    printf '      # padding line %d xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\n' "$i"
  done
} > "$large_block_early_match"

block_size="$(job_block "$large_block_early_match" zzz-oversized-scan-regression | wc -c | tr -d '[:space:]')"
if [ "$block_size" -le 65536 ]; then
  printf 'REGRESSION CONTROL SETUP FAILED: synthetic job block is only %s bytes, need > 65536 to cross the pipe buffer\n' \
    "$block_size" >&2
  exit 1
fi

assert_check_passes \
  ">64KB job block (${block_size} bytes) with an early-line match must PASS check_container_oci_scan_same_job on every run, not just most" \
  check_container_oci_scan_same_job "$large_block_early_match" 20

printf 'PASS: >64KB early-match job block passed check_container_oci_scan_same_job deterministically across 20 runs (%s bytes)\n' \
  "$block_size"
