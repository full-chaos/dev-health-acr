#!/usr/bin/env bash
set -euo pipefail

# test-unit-split-partition.sh proves the devhealthsource unit legs (6, 8, 9 in
# ci.yml) and the devhealthfacts unit legs (5, 7, 10) run every test exactly once, and that the check saying so can fail.
# Controls run race-split.sh from a scratch copy of scripts/ci and ci.yml with
# the real module symlinked in, so each mutation touches only the copy.
#
# Usage: test-unit-split-partition.sh

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0
bad() { printf 'FAIL: %s\n' "$1" >&2; fails=$((fails + 1)); }

echo "positive: real tree"
"$root/scripts/ci/race-split.sh" devhealthsource partition

fixture() {
  local dir="$tmp/$1" entry
  mkdir -p "$dir/scripts" "$dir/.github"
  for entry in "$root"/* "$root"/.[!.]*; do
    case "$(basename "$entry")" in
      scripts | .github | .git) ;;
      *) ln -s "$entry" "$dir/$(basename "$entry")" ;;
    esac
  done
  cp -R "$root/scripts/ci" "$dir/scripts/ci"
  cp -R "$root/.github/workflows" "$dir/.github/workflows"
  printf '%s' "$dir"
}

expect_fail() {
  local label="$1" dir="$2" pkg="${3:-devhealthsource}"
  if "$dir/scripts/ci/race-split.sh" "$pkg" partition >"$tmp/out" 2>&1; then
    bad "NEGATIVE CONTROL: partition accepted: $label"
    return 0
  fi
  printf 'CONTROL OK: partition rejects %s\n' "$label"
}

# A leg dropped from ci.yml: the mid tests would run in no leg.
dir="$(fixture no-mid-leg)"
sed 's/race-split\.sh devhealthsource unit-mid)/race-split.sh devhealthsource unit-mid-gone)/' "$dir/.github/workflows/ci.yml" >"$dir/ci.new"
cmp -s "$dir/ci.new" "$dir/.github/workflows/ci.yml" && { echo "CONTROL SETUP FAILED: no-mid-leg" >&2; exit 1; }
mv "$dir/ci.new" "$dir/.github/workflows/ci.yml"
expect_fail 'a workflow with no unit-mid leg' "$dir"

# A leg wired twice: its tests would run twice.
dir="$(fixture doubled-leg)"
awk '{ print } /race-split\.sh devhealthsource unit-mid\)/ { print "          echo race-split.sh devhealthsource unit-mid)" }' "$dir/.github/workflows/ci.yml" >"$dir/ci.new"
cmp -s "$dir/ci.new" "$dir/.github/workflows/ci.yml" && { echo "CONTROL SETUP FAILED: doubled-leg" >&2; exit 1; }
mv "$dir/ci.new" "$dir/.github/workflows/ci.yml"
expect_fail 'a workflow wiring unit-mid twice' "$dir"

# A leg commented out: the text is in the file, the leg does not run.
dir="$(fixture commented-leg)"
sed 's/^\( *\)\(9) export GOFLAGS=.*devhealthsource unit-mid).*\)$/\1# \2/' "$dir/.github/workflows/ci.yml" >"$dir/ci.new"
cmp -s "$dir/ci.new" "$dir/.github/workflows/ci.yml" && { echo "CONTROL SETUP FAILED: commented-leg" >&2; exit 1; }
mv "$dir/ci.new" "$dir/.github/workflows/ci.yml"
expect_fail 'a workflow with the unit-mid leg commented out' "$dir"

# A comment that repeats a wired marker is not a second leg.
dir="$(fixture comment-repeat)"
awk '{ print } /race-split\.sh devhealthsource unit-mid\)/ { print "          # race-split.sh devhealthsource unit-mid)" }' "$dir/.github/workflows/ci.yml" >"$dir/ci.new"
cmp -s "$dir/ci.new" "$dir/.github/workflows/ci.yml" && { echo "CONTROL SETUP FAILED: comment-repeat" >&2; exit 1; }
mv "$dir/ci.new" "$dir/.github/workflows/ci.yml"
"$dir/scripts/ci/race-split.sh" devhealthsource partition >"$tmp/out" 2>&1 || bad "a comment repeating unit-mid counted as a second leg"

# A leg's -run swapped for -skip: the selector text stays, the tests double.
dir="$(fixture swapped-flag)"
sed 's/-run=\(.*devhealthsource unit-mid)\)/-skip=\1/' "$dir/.github/workflows/ci.yml" >"$dir/ci.new"
cmp -s "$dir/ci.new" "$dir/.github/workflows/ci.yml" && { echo "CONTROL SETUP FAILED: swapped-flag" >&2; exit 1; }
mv "$dir/ci.new" "$dir/.github/workflows/ci.yml"
expect_fail 'leg 9 using -skip instead of -run' "$dir"

# A mid list that names no real test: leg 9 would select nothing.
dir="$(fixture empty-mid)"
printf 'TestNoSuchTestExists\n' >"$dir/scripts/ci/devhealthsource-race-mid-tests.txt"
expect_fail 'a mid list that matches no test' "$dir"

# devhealthfacts runs the same three-way split: leg 5 skips heavy, mid and
# fourth, leg 7 runs heavy minus mid/fourth, leg 10 runs mid plus fourth.
echo "positive: real tree, devhealthfacts"
"$root/scripts/ci/race-split.sh" devhealthfacts partition || bad "devhealthfacts partition rejects the real tree"

split_entries="$("$root/scripts/ci/test-shard.sh" --print-unit-split-packages | tr ' ' '\n' | grep -c '/devhealthfacts$' || true)"
[ "$split_entries" -eq 2 ] || bad "unit_split_packages names devhealthfacts $split_entries time(s), want 2"

dir="$(fixture facts-no-mid-leg)"
sed 's/race-split\.sh devhealthfacts unit-mid)/race-split.sh devhealthfacts unit-mid-gone)/' "$dir/.github/workflows/ci.yml" >"$dir/ci.new"
cmp -s "$dir/ci.new" "$dir/.github/workflows/ci.yml" && bad "CONTROL SETUP: facts-no-mid-leg did not change the workflow (no devhealthfacts unit-mid leg to remove)"
mv "$dir/ci.new" "$dir/.github/workflows/ci.yml"
expect_fail 'a workflow with no devhealthfacts unit-mid leg' "$dir" devhealthfacts

# One test named in both the mid and the fourth list would run twice in the
# unit-mid leg's union with the heavy leg or in two race jobs.
dir="$(fixture facts-test-in-two-lists)"
dup="$(grep -v '^[[:space:]]*\(#\|$\)' "$dir/scripts/ci/devhealthfacts-race-mid-tests.txt" | head -n1)"
printf '%s\n' "$dup" >>"$dir/scripts/ci/devhealthfacts-race-fourth-tests.txt"
expect_fail 'a test named in both the mid and the fourth list' "$dir" devhealthfacts

# The unit-only extra list moves named mid/fourth tests from leg 10 to leg 7.
# A name outside the mid and fourth lists would run in leg 7 and again in leg 5
# or the heavy half; a name listed twice is a typo that hides a dropped test.
echo "positive: real tree, extra list"
[ -f "$root/scripts/ci/devhealthfacts-unit-heavy-extra-tests.txt" ] || bad "devhealthfacts-unit-heavy-extra-tests.txt is missing"
heavy_only="$(LC_ALL=C comm -23 <(grep -v '^[[:space:]]*\(#\|$\)' "$root/scripts/ci/devhealthfacts-heavy-tests.txt" | LC_ALL=C sort -u) <(cat "$root"/scripts/ci/devhealthfacts-race-mid-tests.txt "$root"/scripts/ci/devhealthfacts-race-fourth-tests.txt | grep -v '^[[:space:]]*\(#\|$\)' | LC_ALL=C sort -u) | head -n1)"
[ -n "$heavy_only" ] || bad "CONTROL SETUP: no heavy-only test name to use"

dir="$(fixture facts-extra-not-in-mid-fourth)"
printf '%s\n' "$heavy_only" >>"$dir/scripts/ci/devhealthfacts-unit-heavy-extra-tests.txt"
expect_fail 'an extra name that is in neither the mid nor the fourth list' "$dir" devhealthfacts
dir="$(fixture facts-extra-no-such-test)"
printf 'TestNoSuchTestExists\n' >>"$dir/scripts/ci/devhealthfacts-unit-heavy-extra-tests.txt"
expect_fail 'an extra name that is no real test' "$dir" devhealthfacts
dir="$(fixture facts-extra-twice)"
first="$(grep -v '^[[:space:]]*\(#\|$\)' "$dir/scripts/ci/devhealthfacts-unit-heavy-extra-tests.txt" | head -n1)"
printf '%s\n' "$first" >>"$dir/scripts/ci/devhealthfacts-unit-heavy-extra-tests.txt"
expect_fail 'an extra name listed twice' "$dir" devhealthfacts
dir="$(fixture facts-extra-and-mid-no-such-test)"
printf 'TestNoSuchTestExists\n' >>"$dir/scripts/ci/devhealthfacts-race-mid-tests.txt"
printf 'TestNoSuchTestExists\n' >>"$dir/scripts/ci/devhealthfacts-unit-heavy-extra-tests.txt"
expect_fail 'an extra name that is in the mid list but is no real test' "$dir" devhealthfacts

# CHAOS-12667: devhealthsource's rest list. With it, every test is in exactly one
# race list, so a new test is placed by its author and never lands in the rest
# job unseen. verify and race-partition both enforce it.
expect_fail_mode() {
  local label="$1" dir="$2" mode="$3" pkg="${4:-devhealthsource}"
  if "$dir/scripts/ci/race-split.sh" "$pkg" "$mode" >"$tmp/out" 2>&1; then
    bad "NEGATIVE CONTROL: $mode accepted: $label"
    return 0
  fi
  printf 'CONTROL OK: %s rejects %s\n' "$mode" "$label"
}
echo "positive: real tree, devhealthsource rest list"
"$root/scripts/ci/race-split.sh" devhealthsource verify
"$root/scripts/ci/race-split.sh" devhealthsource race-partition
rest="scripts/ci/devhealthsource-race-rest-tests.txt"
dir="$(fixture source-rest-missing-a-test)"
first="$(awk '!/^[[:space:]]*(#|$)/ { print; exit }' "$dir/$rest")"
grep -vxF -- "$first" "$dir/$rest" >"$dir/rest.new"
cmp -s "$dir/rest.new" "$dir/$rest" && { echo "CONTROL SETUP FAILED: source-rest-missing-a-test" >&2; exit 1; }
mv "$dir/rest.new" "$dir/$rest"
expect_fail_mode 'a test in no race list' "$dir" verify
expect_fail_mode 'a test in no race list' "$dir" race-partition
dir="$(fixture source-rest-and-fourth)"
awk '!/^[[:space:]]*(#|$)/ { print; exit }' "$dir/scripts/ci/devhealthsource-race-fourth-tests.txt" >>"$dir/$rest"
expect_fail_mode 'a rest name that is also in the fourth list' "$dir" verify
dir="$(fixture source-rest-no-such-test)"
printf 'TestNoSuchTestExists\n' >>"$dir/$rest"
expect_fail_mode 'a rest name that is no real test' "$dir" verify
# Codex #1967 r1: the race selectors' flags. -skip of race-mid keeps the selector
# text, but the mid job would run every non-mid test.
dir="$(fixture source-race-mid-skip)"
sed 's/-run=\(.*devhealthsource race-mid)\)/-skip=\1/' "$dir/.github/workflows/ci.yml" >"$dir/ci.new"
cmp -s "$dir/ci.new" "$dir/.github/workflows/ci.yml" && { echo "CONTROL SETUP FAILED: source-race-mid-skip" >&2; exit 1; }
mv "$dir/ci.new" "$dir/.github/workflows/ci.yml"
expect_fail_mode 'a race-mid selector passed to -skip' "$dir" race-partition

# devhealthfacts' fifth race list: each name runs in the fifth job only, so a
# fifth name in another race list, a stray name, or -skip of race-fifth fails.
echo "positive: real tree, devhealthfacts fifth list"
"$root/scripts/ci/race-split.sh" devhealthfacts verify
"$root/scripts/ci/race-split.sh" devhealthfacts race-partition
fifth="scripts/ci/devhealthfacts-race-fifth-tests.txt"
dir="$(fixture facts-fifth-and-mid)"
awk '!/^[[:space:]]*(#|$)/ { print; exit }' "$dir/$fifth" >>"$dir/scripts/ci/devhealthfacts-race-mid-tests.txt"
expect_fail_mode 'a fifth name that is also in the mid list' "$dir" verify devhealthfacts
expect_fail_mode 'a fifth name that is also in the mid list' "$dir" race-partition devhealthfacts
dir="$(fixture facts-fifth-no-such-test)"
printf 'TestNoSuchTestExists\n' >>"$dir/$fifth"
expect_fail_mode 'a fifth name that is no real test' "$dir" verify devhealthfacts
dir="$(fixture facts-race-fifth-skip)"
sed 's/-run=\(.*devhealthfacts race-fifth)\)/-skip=\1/' "$dir/.github/workflows/ci.yml" >"$dir/ci.new"
cmp -s "$dir/ci.new" "$dir/.github/workflows/ci.yml" && { echo "CONTROL SETUP FAILED: facts-race-fifth-skip" >&2; exit 1; }
mv "$dir/ci.new" "$dir/.github/workflows/ci.yml"
expect_fail_mode 'a race-fifth selector passed to -skip' "$dir" race-partition devhealthfacts
dir="$(fixture facts-fifth-not-wired)"
sed 's/race-split\.sh devhealthfacts race-fifth)/race-split.sh devhealthfacts race-fifth-gone)/' "$dir/.github/workflows/ci.yml" >"$dir/ci.new"
cmp -s "$dir/ci.new" "$dir/.github/workflows/ci.yml" && { echo "CONTROL SETUP FAILED: facts-fifth-not-wired" >&2; exit 1; }
mv "$dir/ci.new" "$dir/.github/workflows/ci.yml"
expect_fail_mode 'a fifth list with no race-fifth job' "$dir" race-partition devhealthfacts

# The unit-only rest-extra list moves named heavy/mid/fourth tests from leg 7 or
# 10 to leg 5 (race jobs unchanged). Each name must run in leg 5 and in neither
# -run leg; a name in no race list, named twice, or also in the
# unit-heavy extra list fails verify and partition.
echo "positive: real tree, rest-extra list"
rest_extra="scripts/ci/devhealthfacts-unit-rest-extra-tests.txt"
facts_pkg=./internal/contextfabric/devhealthfacts
facts_list() { (cd "$root" && go test -list "$1" "$facts_pkg") | grep -E '^(Test|Fuzz|Example)' | LC_ALL=C sort -u; }
rest_extra_names="$(grep -v '^[[:space:]]*\(#\|$\)' "$root/$rest_extra" 2>/dev/null || true)"
[ -n "$rest_extra_names" ] || bad "$rest_extra is missing or names no test"
leg5_skipped="$(facts_list "$("$root/scripts/ci/race-split.sh" devhealthfacts unit-rest)")"
leg7="$(facts_list "$("$root/scripts/ci/race-split.sh" devhealthfacts unit-heavy)")"
leg10="$(facts_list "$("$root/scripts/ci/race-split.sh" devhealthfacts unit-mid)")"
while IFS= read -r t; do
  [ -n "$t" ] || continue
  if grep -qxF -- "$t" <<<"$leg5_skipped"; then bad "rest-extra $t does not run in leg 5"; fi
  if grep -qxF -- "$t" <<<"$leg7"; then bad "rest-extra $t still runs in leg 7"; fi
  if grep -qxF -- "$t" <<<"$leg10"; then bad "rest-extra $t still runs in leg 10"; fi
done <<<"$rest_extra_names"
listed_facts="$(cat "$root"/scripts/ci/devhealthfacts-heavy-tests.txt "$root"/scripts/ci/devhealthfacts-race-mid-tests.txt "$root"/scripts/ci/devhealthfacts-race-fourth-tests.txt | grep -v '^[[:space:]]*\(#\|$\)' | LC_ALL=C sort -u)"
rest_only="$(LC_ALL=C comm -23 <(facts_list '.') <(printf '%s\n' "$listed_facts") | awk 'NR == 1')"
[ -n "$rest_only" ] || bad "CONTROL SETUP: no unlisted devhealthfacts test to use"
dir="$(fixture facts-rest-extra-in-no-list)"
printf '%s\n' "$rest_only" >>"$dir/$rest_extra"
expect_fail 'a rest-extra name in no heavy, mid or fourth list' "$dir" devhealthfacts
expect_fail_mode 'a rest-extra name in no heavy, mid or fourth list' "$dir" verify devhealthfacts
dir="$(fixture facts-rest-extra-twice)"
printf '%s\n' "$(head -n1 <<<"$rest_extra_names")" >>"$dir/$rest_extra"
expect_fail 'a rest-extra name listed twice' "$dir" devhealthfacts
expect_fail_mode 'a rest-extra name listed twice' "$dir" verify devhealthfacts
dir="$(fixture facts-rest-extra-and-heavy-extra)"
awk '!/^[[:space:]]*(#|$)/ { print; exit }' "$dir/scripts/ci/devhealthfacts-unit-heavy-extra-tests.txt" >>"$dir/$rest_extra"
expect_fail 'a rest-extra name that is also in the unit-heavy extra list' "$dir" devhealthfacts
expect_fail_mode 'a rest-extra name that is also in the unit-heavy extra list' "$dir" verify devhealthfacts
# Codex #1967 r3: a test function in a file built only under -race is invisible
# to `go test -list`. verify refuses one; a file with only constants (the
# raceDetectorEnabled pair) and a !race file stay allowed.
src="$tmp/race-only-src"
mkdir -p "$src"
printf '//go:build race\n\npackage x\n\nconst raceOn = true\n' >"$src/race_on_test.go"
printf '//go:build !race\n\npackage x\n\nfunc TestPlainOnly(t *testing.T) {}\n' >"$src/race_off_test.go"
if RACE_SPLIT_SOURCE_DIR="$src" "$root/scripts/ci/race-split.sh" devhealthsource verify >"$tmp/out" 2>&1; then
  echo "positive: a race file with constants only and a !race test file pass verify"
else
  bad "verify refused a race file with constants only:"; cat "$tmp/out" >&2
fi
printf '//go:build race && linux\n\npackage x\n\nfunc TestRaceOnly(t *testing.T) {}\n' >"$src/race_only_test.go"
if RACE_SPLIT_SOURCE_DIR="$src" "$root/scripts/ci/race-split.sh" devhealthsource verify >"$tmp/out" 2>&1; then
  bad "NEGATIVE CONTROL: verify accepted a test function in a race-only file"
elif grep -q 'race_only_test.go: TestRaceOnly' "$tmp/out"; then
  echo "CONTROL OK: verify rejects a test function in a race-only file"
else
  bad "verify failed for another reason:"; cat "$tmp/out" >&2
fi

[ "$fails" -eq 0 ] || { printf '%s violation(s)\n' "$fails" >&2; exit 1; }
echo "PASS: unit split partition and its negative controls"
