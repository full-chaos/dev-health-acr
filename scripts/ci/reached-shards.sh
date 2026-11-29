#!/usr/bin/env bash
set -euo pipefail

# reached-shards.sh decides which `unit` and `race*` shards of ci.yml a
# pull request runs. A shard runs when its package list -- the one
# scripts/ci/test-shard.sh already prints for it, never a second partition --
# holds at least one package the change REACHES. The whole shard then runs, so
# shard budgets and test-shard-closure.sh's union proof are unchanged.
#
# The rule, in order:
#   1. FULL (every shard) for any event other than pull_request; for a change
#      to go.mod, go.sum, go.work*, Makefile, or anything under .github/,
#      scripts/ci/, ci/, internal/testsupport/, contracts/, testdata/ (the
#      repository root's) or clients/; for a Go file in a directory that is no
#      listed package; for an empty change list; and whenever this script
#      cannot finish (fail open: an error is FULL, never an empty selection).
#   2. A Go file in package P changes P. A non-Go file changes P when it sits
#      under P/.../testdata/, is one of P's //go:embed inputs, or no longer
#      exists (a deleted or renamed-away file under P may have been an embed
#      input or a file P's tests read, and the current tree cannot say).
#   3. A package is reached when its test binary (`go list -test` Deps of
#      P.test, plus P) holds a changed package.
#   4. Reads the build graph cannot see, derived from test source on every run:
#      a package whose test file both names a root outside its directory
#      (repopath, "go.mod", os.Getwd, a ".." literal) and enumerates files
#      (Walk, WalkDir, ReadDir, Glob, ParseDir, DirFS, `go list`) walks the
#      tree, and any change reaches it; the enumeration may sit in the test
#      source or in a non-test file of the same package (a helper the guard
#      calls); a helper in another package is not seen, so a guard must
#      enumerate in its own package; every changed file reaches the
#      packages whose test source names the file's base name as a literal;
#      and a package whose test source holds a relative path literal
#      (`../../cmd/tool`) to another listed package, which it runs, is
#      reached by a change to that package or to anything it imports.
#   A test that opens a file by a COMPUTED name outside rules 1-4 is not seen;
#   main pushes run every shard, so such a miss fails there, not silently.
#
# Output (stdout, GITHUB_OUTPUT lines):
#   reach_mode=full|reached   reached only for a pull_request
#   reach_reason=<one line>
#   skip_jobs=<JSON list>     job keys to skip whole: an isolated race job
#                             whose packages are not reached, plus `unit` /
#                             `race` when every leg of that matrix is skipped
#   unit_skip=<JSON list>     matrix exclude entries {"shard":N} for `unit`
#   race_skip=<JSON list>     the same for `race`
# FULL prints [] for all three lists. A report goes to stderr: every changed
# package with the file that changed it, every reached package with the rule
# that reached it, and every shard decision with a reached package it holds.
#
# Usage: reached-shards.sh --event NAME [--changed FILE] [--reached-out FILE] [--workflow FILE]
#   --changed      one changed path per line; default: the diff of the pull
#                  request merge commit (HEAD^1..HEAD) actions/checkout makes
#   --reached-out  also write the reached packages, one per line

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
workflow="$repo_root/.github/workflows/ci.yml"
event=""
changed_file=""
reached_out=""

full_files=(go.mod go.sum go.work go.work.sum Makefile)
full_prefixes=(.github/ scripts/ci/ ci/ internal/testsupport/ contracts/ testdata/ clients/)
root_ref='repopath\.Root\(|repopath\.Path\(|"go\.mod"|os\.Getwd\(\)|"\.\."|"\.\./'
enumerates='filepath\.WalkDir\(|filepath\.Walk\(|fs\.WalkDir\(|os\.ReadDir\(|filepath\.Glob\(|parser\.ParseDir\(|os\.DirFS\(|packages\.Load\(|"go", "list"'
computed_root_path='repopath\.Path\(t, [^"]'

usage() {
  printf 'usage: %s --event NAME [--changed FILE] [--reached-out FILE] [--workflow FILE]\n' "${0##*/}" >&2
}

emit() { # mode reason skip_jobs unit_skip race_skip
  printf 'reach_mode=%s\nreach_reason=%s\nskip_jobs=%s\nunit_skip=%s\nrace_skip=%s\n' "$1" "$2" "$3" "$4" "$5"
}

emit_full() {
  printf 'reached-shards: FULL: %s\n' "$1" >&2
  emit full "$1" '[]' '[]' '[]'
}

job_block() {
  awk -v job="$1" '
    $0 ~ "^  " job ":" { grab=1; print; next }
    grab && /^  [A-Za-z0-9_-]+:/ { grab=0 }
    grab { print }
  ' "$workflow"
}

list_jobs() {
  awk '
    /^jobs:/ { in_jobs=1; next }
    in_jobs && /^[^[:space:]]/ { in_jobs=0 }
    in_jobs && /^  [A-Za-z0-9_-]+:/ { line=$0; sub(/^  /, "", line); sub(/:.*/, "", line); print line }
  ' "$workflow"
}

has_testdata_dir() { # path: true when a directory component is testdata
  case "/$1" in */testdata/*) return 0 ;; esac
  return 1
}

# go_list ARGS... -> stdout; on failure prints go's stderr and returns 1.
go_list() {
  local out err status=0
  err="$(mktemp)"
  out="$(cd "$repo_root" && go list "$@" 2>"$err")" || status=$?
  if [ "$status" -ne 0 ]; then
    printf 'reached-shards: go list %s failed (exit %s)\n' "$*" "$status" >&2
    cat "$err" >&2
    rm -f "$err"
    return 1
  fi
  rm -f "$err"
  printf '%s\n' "$out"
}

select_shards() {
  local -a changed=()
  local list line
  if [ -n "$changed_file" ]; then
    [ -r "$changed_file" ] || { printf 'reached-shards: cannot read %s\n' "$changed_file" >&2; return 1; }
    list="$(cat "$changed_file")"
  else
    git -C "$repo_root" rev-parse --verify -q 'HEAD^2' >/dev/null \
      || { printf 'reached-shards: HEAD is not a pull request merge commit\n' >&2; return 1; }
    list="$(git -C "$repo_root" diff --name-only --no-renames 'HEAD^1' HEAD)"
  fi
  while IFS= read -r line; do
    [ -n "$line" ] && changed+=("$line")
  done <<<"$list"
  if [ "${#changed[@]}" -eq 0 ]; then
    emit_full "no changed file was read"
    return 0
  fi

  local f p
  for f in "${changed[@]}"; do
    for p in "${full_files[@]}"; do
      [ "$f" = "$p" ] && { emit_full "shared input changed: $f"; return 0; }
    done
    for p in "${full_prefixes[@]}"; do
      case "$f" in "$p"*) emit_full "shared input changed: $f"; return 0 ;; esac
    done
  done

  local module_path
  module_path="$(awk '/^module / { print $2; exit }' "$repo_root/go.mod")"
  [ -n "$module_path" ] || { printf 'reached-shards: no module path in go.mod\n' >&2; return 1; }

  local listing ip rel
  local -A dir_pkg=() embed=() test_files=() has_tests=() deps_of=()
  listing="$(go_list -f '{{.ImportPath}}' ./...)" || return 1
  while IFS= read -r ip; do
    [ -n "$ip" ] || continue
    case "$ip" in
      "$module_path") rel=. ;;
      "$module_path"/*) rel="${ip#"$module_path"/}" ;;
      *) printf 'reached-shards: go list printed a package outside %s: %s\n' "$module_path" "$ip" >&2; return 1 ;;
    esac
    dir_pkg[$rel]="$ip"
  done <<<"$listing"
  [ "${#dir_pkg[@]}" -gt 0 ] || { printf 'reached-shards: go list printed no package\n' >&2; return 1; }

  local -a fields
  listing="$(go_list -f '{{.ImportPath}}{{range .EmbedFiles}}|{{.}}{{end}}{{range .TestEmbedFiles}}|{{.}}{{end}}{{range .XTestEmbedFiles}}|{{.}}{{end}}' ./...)" || return 1
  while IFS='|' read -r -a fields; do
    [ "${#fields[@]}" -gt 1 ] || continue
    for f in "${fields[@]:1}"; do embed["${fields[0]}|$f"]=1; done
  done <<<"$listing"

  listing="$(go_list -f '{{.ImportPath}}|{{.Dir}}{{range .TestGoFiles}}|{{.}}{{end}}{{range .XTestGoFiles}}|{{.}}{{end}}' ./...)" || return 1
  while IFS='|' read -r -a fields; do
    [ "${#fields[@]}" -gt 2 ] || continue
    for f in "${fields[@]:2}"; do test_files[${fields[0]}]+="${fields[1]}/$f"$'\n'; done
  done <<<"$listing"

  local -A src_files=()
  listing="$(go_list -f '{{.ImportPath}}|{{.Dir}}{{range .GoFiles}}|{{.}}{{end}}' ./...)" || return 1
  while IFS='|' read -r -a fields; do
    [ "${#fields[@]}" -gt 2 ] || continue
    for f in "${fields[@]:2}"; do src_files[${fields[0]}]+="${fields[1]}/$f"$'\n'; done
  done <<<"$listing"

  local owner dep deps
  listing="$(go_list -test -f '{{.ImportPath}}{{range .Deps}}|{{.}}{{end}}' ./...)" || return 1
  while IFS='|' read -r -a fields; do
    owner="${fields[0]}"
    case "$owner" in *' '* | *_test) continue ;; *.test) owner="${owner%.test}" ;; *) continue ;; esac
    deps=" $owner "
    for dep in "${fields[@]:1}"; do
      dep="${dep%% \[*}"
      case "$dep" in "$module_path" | "$module_path"/*) deps+="$dep " ;; esac
    done
    deps_of[$owner]="$deps"
    has_tests[$owner]=1
  done <<<"$listing"

  local -A changed_pkg=()
  local d
  for f in "${changed[@]}"; do
    if [[ "$f" == *.go ]] && ! has_testdata_dir "${f%/*}/"; then
      d=.
      [[ "$f" == */* ]] && d="${f%/*}"
      ip="${dir_pkg[$d]:-}"
      [ -n "$ip" ] || { emit_full "Go file outside every listed package: $f"; return 0; }
      changed_pkg[$ip]=1
      printf 'reached-shards: changed package %s (%s)\n' "$ip" "$f" >&2
      continue
    fi
    d="$f"
    while :; do
      if [[ "$d" == */* ]]; then d="${d%/*}"; else d=.; fi
      ip="${dir_pkg[$d]:-}"
      if [ -n "$ip" ]; then
        if [ "$d" = . ]; then rel="$f"; else rel="${f#"$d"/}"; fi
        if { [[ "$rel" == */* ]] && has_testdata_dir "${rel%/*}/"; } || [ -n "${embed[$ip|$rel]:-}" ] || [ ! -e "$repo_root/$f" ]; then
          changed_pkg[$ip]=1
          printf 'reached-shards: changed package %s (%s)\n' "$ip" "$f" >&2
        fi
        break
      fi
      [ "$d" = . ] && break
    done
  done

  local -A reached=() basis=()
  for owner in "${!deps_of[@]}"; do
    for ip in "${!changed_pkg[@]}"; do
      case "${deps_of[$owner]}" in
        *" $ip "*)
          reached[$owner]=1
          if [ "$owner" = "$ip" ]; then basis[$owner]="changed"; else basis[$owner]="test binary imports $ip"; fi
          break
          ;;
      esac
    done
  done

  # grep_files GREP-ARGS... -> the test files that match; no match is not an error.
  grep_files() {
    local status=0 out
    out="$(grep -l "$@" -- "${all_test_files[@]}")" || status=$?
    [ "$status" -le 1 ] || { printf 'reached-shards: grep %s failed (exit %s)\n' "$*" "$status" >&2; return 1; }
    printf '%s\n' "$out"
  }

  # One grep per question over every test file, not one per file: the
  # answers map back to packages through file_pkg.
  local tf patterns base walkers=0 literal=0
  local -a all_test_files=()
  local -A file_pkg=() has_root=() has_enum=() has_enum_src=()
  local -a all_src_files=()
  local -A src_pkg=()
  for ip in "${!test_files[@]}"; do
    [ -n "${has_tests[$ip]:-}" ] || continue
    while IFS= read -r tf; do
      [ -n "$tf" ] || continue
      all_test_files+=("$tf")
      file_pkg[$tf]="$ip"
    done <<<"${test_files[$ip]}"
  done
  [ "${#all_test_files[@]}" -gt 0 ] || { printf 'reached-shards: no test file listed\n' >&2; return 1; }
  # The non-test Go files of every package that has tests: a helper the test calls may hold the enumeration.
  for ip in "${!src_files[@]}"; do
    [ -n "${has_tests[$ip]:-}" ] || continue
    while IFS= read -r tf; do
      [ -n "$tf" ] || continue
      all_src_files+=("$tf")
      src_pkg[$tf]="$ip"
    done <<<"${src_files[$ip]}"
  done
  local matched status=0
  if [ "${#all_src_files[@]}" -gt 0 ]; then
    matched="$(grep -l -E "$enumerates" -- "${all_src_files[@]}")" || status=$?
    [ "$status" -le 1 ] || { printf 'reached-shards: grep %s failed (exit %s)\n' "$enumerates" "$status" >&2; return 1; }
    while IFS= read -r tf; do [ -z "$tf" ] || has_enum_src[${src_pkg[$tf]}]=1; done <<<"$matched"
  fi
  matched="$(grep_files -E "$root_ref")"
  while IFS= read -r tf; do [ -z "$tf" ] || has_root[$tf]=1; done <<<"$matched"
  matched="$(grep_files -E "$enumerates")"
  while IFS= read -r tf; do [ -z "$tf" ] || has_enum[$tf]=1; done <<<"$matched"
  matched="$(grep_files -E "$computed_root_path")"
  while IFS= read -r tf; do [ -z "$tf" ] || has_root[$tf]=2; done <<<"$matched"
  for tf in "${!has_root[@]}"; do
    if [ "${has_root[$tf]}" = 2 ] || [ -n "${has_enum[$tf]:-}" ] || [ -n "${has_enum_src[${file_pkg[$tf]}]:-}" ]; then
      ip="${file_pkg[$tf]}"
      [ -n "${reached[$ip]:-}" ] || { walkers=$((walkers + 1)); basis[$ip]="tests walk the module tree (${tf#"$repo_root"/})"; }
      reached[$ip]=1
    fi
  done

  patterns="$(mktemp)"
  for f in "${changed[@]}"; do
    base="${f##*/}"
    printf '"%s"\n/%s"\n' "$base" "$base" >>"$patterns"
  done
  matched="$(grep_files -F -f "$patterns")"
  while IFS= read -r tf; do
    [ -n "$tf" ] || continue
    ip="${file_pkg[$tf]}"
    [ -n "${reached[$ip]:-}" ] || { literal=$((literal + 1)); basis[$ip]="test source names a changed file (${tf#"$repo_root"/})"; }
    reached[$ip]=1
  done <<<"$matched"
  rm -f "$patterns"

  # Rule 4c: a test that runs another package by a relative directory path
  # (`go run ../../cmd/tool`) reaches that package's own build graph, which
  # `go list -test` does not show. Each `../...` literal in test source is
  # resolved against the test file's directory; when it names (or sits under)
  # a listed package other than the root, a change to that package or to any
  # package it imports reaches the package whose test holds the literal.
  local -A exec_deps=()
  local exec_loaded=0 exec_edges=0 edge lit norm target hit
  local -a parts stack
  local part
  matched="$(grep -o -H -E '(\.\./)+[A-Za-z0-9_][A-Za-z0-9_./-]*' -- "${all_test_files[@]}")" && status=0 || status=$?
  [ "$status" -le 1 ] || { printf 'reached-shards: grep for relative package paths failed (exit %s)\n' "$status" >&2; return 1; }
  while IFS= read -r edge; do
    [ -n "$edge" ] || continue
    tf="${edge%%:*}"
    lit="${edge#*:}"
    ip="${file_pkg[$tf]:-}"
    [ -n "$ip" ] || continue
    stack=()
    IFS=/ read -r -a parts <<<"${tf%/*}/$lit"
    for part in "${parts[@]}"; do
      case "$part" in
        '' | .) ;;
        ..) [ "${#stack[@]}" -gt 0 ] && unset 'stack[${#stack[@]}-1]' ;;
        *) stack+=("$part") ;;
      esac
    done
    norm="/$(IFS=/; printf '%s' "${stack[*]}")"
    case "$norm" in "$repo_root"/*) norm="${norm#"$repo_root"/}" ;; *) continue ;; esac
    target=""
    while [ -n "$norm" ]; do
      if [ -n "${dir_pkg[$norm]:-}" ]; then target="${dir_pkg[$norm]}"; break; fi
      if [[ "$norm" == */* ]]; then norm="${norm%/*}"; else norm=""; fi
    done
    [ -n "$target" ] && [ "$target" != "$ip" ] || continue
    [ -z "${reached[$ip]:-}" ] || continue
    if [ "$exec_loaded" -eq 0 ]; then
      exec_loaded=1
      listing="$(go_list -f '{{.ImportPath}}{{range .Deps}}|{{.}}{{end}}' ./...)" || return 1
      while IFS='|' read -r -a fields; do
        [ "${#fields[@]}" -gt 0 ] || continue
        deps=" ${fields[0]} "
        for dep in "${fields[@]:1}"; do
          case "$dep" in "$module_path" | "$module_path"/*) deps+="$dep " ;; esac
        done
        exec_deps[${fields[0]}]="$deps"
      done <<<"$listing"
    fi
    hit=""
    for dep in "${!changed_pkg[@]}"; do
      case "${exec_deps[$target]:-}" in *" $dep "*) hit="$dep"; break ;; esac
    done
    [ -n "$hit" ] || continue
    exec_edges=$((exec_edges + 1))
    reached[$ip]=1
    basis[$ip]="test source runs $target, which reaches $hit (${tf#"$repo_root"/})"
  done <<<"$matched"

  if [ -n "$reached_out" ]; then
    printf '%s\n' "${!reached[@]}" | LC_ALL=C sort >"$reached_out"
  fi
  for ip in "${!reached[@]}"; do
    printf 'reached-shards: reached %s (%s)\n' "$ip" "${basis[$ip]:-}"
  done | LC_ALL=C sort >&2
  printf 'reached-shards: %s changed file(s), %s changed package(s), %s reached package(s) (%s by tree walk, %s by a literal file name, %s by a run package path)\n' \
    "${#changed[@]}" "${#changed_pkg[@]}" "${#reached[@]}" "$walkers" "$literal" "$exec_edges" >&2

  # holds_reached PACKAGE... -> true when any argument is reached; sets
  # held to the first reached one for the decision log.
  local held=""
  holds_reached() {
    local pkg
    for pkg in "$@"; do [ -n "${reached[$pkg]:-}" ] && { held="$pkg"; return 0; }; done
    return 1
  }

  # Every shard's package list comes from the job's own test-shard.sh line.
  # The calls run in parallel (each one runs `go list ./...`), and each
  # call's exit status is checked: a failed listing fails the selection.
  local job block shards call n subcmd key legdir
  local -a keys=() pids=()
  local -A args_of=() matrix_legs=()
  for job in unit race; do
    block="$(job_block "$job")"
    shards="$(grep -E '^ {8}shard: *\[' <<<"$block" | head -n1 | sed -E 's/.*\[([^]]*)\].*/\1/' | tr ',' ' ')"
    call="$(grep -oE 'scripts/ci/test-shard\.sh [^)]*' <<<"$block" | head -n1)"
    if [ -z "$shards" ] || [ -z "$call" ]; then
      printf 'reached-shards: %s has no shard matrix or test-shard.sh call\n' "$job" >&2
      return 1
    fi
    call="${call#scripts/ci/test-shard.sh }"
    for n in $shards; do
      keys+=("$job:$n")
      # shellcheck disable=SC2016 # the literal GitHub expression text
      args_of[$job:$n]="${call//'${{ matrix.shard }}'/$n}"
      matrix_legs[$job]+="$n "
    done
  done
  local all_jobs
  all_jobs="$(list_jobs)"
  [ -n "$all_jobs" ] || { printf 'reached-shards: %s lists no job\n' "$workflow" >&2; return 1; }
  while IFS= read -r job; do
    block="$(job_block "$job")"
    subcmd="$(grep -oE 'test-shard\.sh[[:space:]]+isolated(-[a-z]+)?([[:space:]]+[a-z0-9]+)?' <<<"$block" | head -n1 | awk '{$1=""; sub(/^ /,""); print}' || true)"
    [ -n "$subcmd" ] || continue
    keys+=("$job")
    args_of[$job]="$subcmd"
  done <<<"$all_jobs"

  legdir="$(mktemp -d)"
  for key in "${keys[@]}"; do
    # shellcheck disable=SC2086 # the job's own argument list, split on purpose
    (cd "$repo_root" && scripts/ci/test-shard.sh ${args_of[$key]}) >"$legdir/${key//:/.}" 2>"$legdir/${key//:/.}.err" &
    pids+=("$!")
  done
  local i failed=0
  for i in "${!pids[@]}"; do
    if ! wait "${pids[$i]}"; then
      printf 'reached-shards: test-shard.sh %s failed for %s\n' "${args_of[${keys[$i]}]}" "${keys[$i]}" >&2
      cat "$legdir/${keys[$i]//:/.}.err" >&2
      failed=1
    fi
  done
  [ "$failed" -eq 0 ] || { rm -rf "$legdir"; return 1; }

  local skip_jobs="" unit_skip="" race_skip="" skips all_skipped
  local -a pkgs
  for key in "${keys[@]}"; do
    read -r -a pkgs <"$legdir/${key//:/.}" || true
    [ "${#pkgs[@]}" -gt 0 ] || { printf 'reached-shards: %s selects no package\n' "$key" >&2; rm -rf "$legdir"; return 1; }
    if holds_reached "${pkgs[@]}"; then
      printf 'reached-shards: run  %s (holds %s)\n' "$key" "$held" >&2
      continue
    fi
    printf 'reached-shards: skip %s (holds no reached package)\n' "$key" >&2
    case "$key" in
      unit:*) unit_skip+="${unit_skip:+,}{\"shard\":${key#unit:}}" ;;
      race:*) race_skip+="${race_skip:+,}{\"shard\":${key#race:}}" ;;
      *) skip_jobs+="${skip_jobs:+,}\"$key\"" ;;
    esac
  done
  rm -rf "$legdir"
  for job in unit race; do
    case "$job" in unit) skips="$unit_skip" ;; race) skips="$race_skip" ;; esac
    all_skipped=1
    for n in ${matrix_legs[$job]}; do
      case ",$skips," in *",{\"shard\":$n},"*) ;; *) all_skipped=0 ;; esac
    done
    [ "$all_skipped" -eq 0 ] || skip_jobs="\"$job\"${skip_jobs:+,}$skip_jobs"
  done

  emit reached "${#changed_pkg[@]} changed package(s) reach ${#reached[@]} package(s)" \
    "[$skip_jobs]" "[$unit_skip]" "[$race_skip]"
}

main() {
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --event) event="${2-}"; shift 2 ;;
      --changed) changed_file="${2-}"; shift 2 ;;
      --reached-out) reached_out="${2-}"; shift 2 ;;
      --workflow) workflow="${2-}"; shift 2 ;;
      *) usage; exit 2 ;;
    esac
  done
  [ -n "$event" ] || { usage; exit 2; }
  [ -z "$reached_out" ] || : >"$reached_out"

  if [ "$event" != pull_request ]; then
    emit_full "event $event runs every shard"
    return 0
  fi

  local out status
  out="$(mktemp)"
  set +e
  (
    set -e
    select_shards >"$out"
  )
  status=$?
  set -e
  if [ "$status" -ne 0 ] || ! grep -q '^reach_mode=' "$out"; then
    rm -f "$out"
    [ -z "$reached_out" ] || : >"$reached_out"
    emit_full "selection failed (exit $status); every shard runs"
    return 0
  fi
  cat "$out"
  rm -f "$out"
}

main "$@"
