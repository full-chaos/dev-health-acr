#!/usr/bin/env bash
set -euo pipefail

expected_repo="full-chaos/dev-health-acr"

fail() {
  printf 'release publication: %s\n' "$*" >&2
  exit 1
}

# gh_release_retry wraps the Releases API calls that publication cannot survive
# losing. It exists because of one measured incident and nothing more:
#
#   2026-09-06T01:40:45Z  main Release run 34002287512, tip 1fc4f157
#     HTTP 403: Resource not accessible by integration
#     (https://api.github.com/repos/full-chaos/dev-health-acr/releases)
#
# That 403 arrived on a byte-identical script and identical job permissions
# (contents: write), with a successful publish of a DIFFERENT tip in between
# its two attempts and seven other main pushes publishing normally on either
# side. The cause is outside this repository and remains unproven; this wrapper
# does not claim to fix it. What it fixes is the CONSEQUENCE: a single refused
# API call discarded roughly fifty minutes of already built, scanned, signed
# and digest-verified assets, because there was no retry anywhere in this
# script.
#
# Deliberately narrow:
#   * Only the calls that CREATE or MUTATE the release are wrapped. The probing
#     reads (`gh release view ... || true`) must keep failing fast and quietly;
#     retrying those would turn "no release exists yet", the normal case, into
#     a two-minute stall on every run.
#   * The HTTP status is logged on every failed attempt, so a recurrence is
#     diagnosable from the run log alone rather than needing a re-run to
#     observe. A retry that hides what it retried past is worse than no retry.
#   * It fails LOUD after the last attempt. A publication that silently gave up
#     would be the same class of defect as the outcome this repository's
#     grouping work has spent the week removing: a failure that leaves no
#     positive trace of itself.
gh_release_retry() {
  # SIX attempts, waiting 5s, 15s, 45s, 90s, 180s -- about 5.5 minutes of
  # patience in the worst case.
  #
  # It was four attempts (65s) until 2026-09-06, and that budget was MEASURED
  # to be too short: the Release runs for d4a89e02 and e9345c01 both exhausted
  # all four attempts against a continuous 403 and still failed, while
  # 4247e92c published normally between them. So the denial window is real,
  # intermittent, and longer than 65s. 5.5 minutes is the trade against the
  # ~50 minutes of build, scan, sign and verify that a give-up discards.
  #
  # Six attempts consume FIVE waits and there are five delays, so no configured
  # value is unreachable -- the property that made four the right number when
  # there were three delays.
  local -a delays=(5 15 45 90 180)
  local max=6 attempt=1 rc out status label
  label="gh ${1:-} ${2:-}"
  while :; do
    rc=0
    out="$(gh "$@" 2>&1)" || rc=$?
    if ((rc == 0)); then
      [[ -n "$out" ]] && printf '%s\n' "$out"
      if ((attempt > 1)); then
        printf 'release publication: %s succeeded on attempt %d of %d\n' "$label" "$attempt" "$max" >&2
      fi
      return 0
    fi
    status="$(printf '%s' "$out" | grep -oE 'HTTP [0-9]{3}' | head -n 1 || true)"
    printf 'release publication: %s FAILED attempt %d of %d (rc=%d, %s)\n' \
      "$label" "$attempt" "$max" "$rc" "${status:-no HTTP status in output}" >&2
    printf '%s\n' "$out" >&2
    if ((attempt >= max)); then
      fail "$label failed after $max attempts (last rc=$rc, ${status:-no HTTP status})"
    fi
    printf 'release publication: retrying %s in %ds\n' "$label" "${delays[attempt-1]}" >&2
    sleep "${delays[attempt-1]}"
    ((attempt++))
  done
}

derive_main_version() {
  local commit="$1"
  local tag highest_core major minor patch
  local -a cores=()

  [[ "$commit" =~ ^[0-9a-f]{40}$ ]] \
    || fail "main version requires a full Git commit SHA"
  git cat-file -e "$commit^{commit}" 2>/dev/null \
    || fail "main version commit is not available in the checkout: $commit"

  while IFS= read -r tag; do
    if [[ "$tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(dev|beta)\.(1|[1-9][0-9]*))?$ ]]; then
      cores+=("${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.${BASH_REMATCH[3]}")
    fi
  done < <(git tag --merged "$commit" --list 'v*')

  if ((${#cores[@]} == 0)); then
    highest_core="1.0.0"
  else
    highest_core="$(printf '%s\n' "${cores[@]}" | LC_ALL=C sort -Vu | tail -n 1)"
  fi
  IFS=. read -r major minor patch <<<"$highest_core"
  patch=$((10#$patch + 1))
  printf '%s.%s.%s-main.%s\n' "$major" "$minor" "$patch" "$commit"
}

if [[ "${1:-}" == --derive-main-version ]]; then
  (($# == 2)) || fail "--derive-main-version requires exactly one commit argument"
  derive_main_version "$2"
  exit 0
fi

release_dir=""
tag=""
version=""
commit=""

while (($#)); do
  case "$1" in
    --dir) release_dir="${2:?}"; shift 2 ;;
    --tag) tag="${2:?}"; shift 2 ;;
    --version) version="${2:?}"; shift 2 ;;
    --commit) commit="${2:?}"; shift 2 ;;
    *) printf 'unsupported argument: %s\n' "$1" >&2; exit 2 ;;
  esac
done

[[ -n "$release_dir" && -d "$release_dir" ]] \
  || fail "--dir must name the assembled release directory"
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] \
  || fail "--commit must be a full Git commit SHA"

channel=""
if [[ "$tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(dev|beta)\.(1|[1-9][0-9]*))?$ ]] \
  && [[ "$version" == "${tag#v}" ]]; then
  channel=versioned
elif [[ "$tag" == "$commit" ]] \
  && [[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-main\.[0-9a-f]{40}$ ]] \
  && [[ "$version" == *"-main.$commit" ]]; then
  channel=main
else
  fail "--tag/--version must identify either a canonical version release or the matching main commit"
fi

if [[ "$channel" == main ]]; then
  # GitHub rejects branch or tag names that consist of exactly 40 or 64
  # hexadecimal characters. Keep the immutable GHCR image tag as the full
  # SHA, but prefix the GitHub Release tag so it is a valid Git ref.
  release_tag="main-$commit"
else
  release_tag="$tag"
fi

[[ "${GITHUB_REPOSITORY:-}" == "$expected_repo" ]] \
  || fail "unexpected repository: ${GITHUB_REPOSITORY:-unset}"
[[ -n "${GITHUB_ACTOR:-}" ]] || fail "GITHUB_ACTOR is required"
[[ -n "${GH_TOKEN:-}" ]] || fail "GH_TOKEN is required"

for command in cosign gh jq skopeo; do
  command -v "$command" >/dev/null 2>&1 || fail "required command is unavailable: $command"
done
cosign version | grep -F 'GitVersion:' | grep -F 'v3.0.6' >/dev/null \
  || fail "Cosign v3.0.6 is required"
skopeo copy --help | grep -F -- '--all' >/dev/null \
  || fail "Skopeo does not support multi-platform copies"
skopeo copy --help | grep -F -- '--digestfile' >/dev/null \
  || fail "Skopeo does not support digest verification"
skopeo copy --help | grep -F -- '--preserve-digests' >/dev/null \
  || fail "Skopeo does not support digest-preserving copies"

release_dir="$(cd "$release_dir" && pwd -P)"
issuer="https://token.actions.githubusercontent.com"
identity_regexp='^https://github\.com/full-chaos/dev-health-acr/\.github/workflows/release\.yml@refs/(heads/main|tags/v[0-9]+\.[0-9]+\.[0-9]+(-(dev|beta)\.[0-9]+)?)$'
bundle_name="SHA256SUMS.sigstore.json"
bundle="$release_dir/$bundle_name"
# CHAOS-6236: per-product manifests, each signed with the same keyless flow as
# the combined SHA256SUMS. Their lines are a subset of the combined manifest
# (assemble-release-assets.sh derives them from it), which
# verify_downloaded_release re-checks on every download.
products=(acr-api acr-mcp)
tmp="$(mktemp -d)"
draft_created=false
draft_release_id=""

cleanup() {
  local release_json release_id release_state
  if "$draft_created"; then
    release_json="$(gh release view "$release_tag" --repo "$expected_repo" --json databaseId,isDraft 2>/dev/null || true)"
    release_id="$(jq -r '.databaseId // empty' <<<"$release_json" 2>/dev/null || true)"
    release_state="$(jq -r '.isDraft // empty' <<<"$release_json" 2>/dev/null || true)"
    if [[ -n "$draft_release_id" && "$release_id" == "$draft_release_id" && "$release_state" == true ]]; then
      gh release delete "$release_tag" --repo "$expected_repo" --yes >/dev/null 2>&1 || true
    else
      printf 'leaving Release untouched because its identity and draft state could not be verified: %s\n' "$release_tag" >&2
    fi
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT

checksum_file() {
  sha256sum "$1" | awk '{print $1}'
}

checksum_stdin() {
  sha256sum | awk '{print $1}'
}

check_sums() {
  local dir="$1"
  (cd "$dir" && sha256sum --check SHA256SUMS)
}

verify_downloaded_release() {
  local dir="$1"
  local label="$2"
  local expected="$tmp/${label}-expected-assets"
  local actual="$tmp/${label}-actual-assets"

  test -f "$dir/SHA256SUMS" || fail "$label is missing SHA256SUMS"
  test -f "$dir/$bundle_name" || fail "$label is missing $bundle_name"
  cosign verify-blob "$dir/SHA256SUMS" \
    --bundle "$dir/$bundle_name" \
    --certificate-identity-regexp "$identity_regexp" \
    --certificate-oidc-issuer "$issuer" >/dev/null
  check_sums "$dir"
  local product
  for product in "${products[@]}"; do
    test -f "$dir/${product}-SHA256SUMS" || fail "$label is missing ${product}-SHA256SUMS"
    test -f "$dir/${product}-SHA256SUMS.sigstore.json" \
      || fail "$label is missing ${product}-SHA256SUMS.sigstore.json"
    cosign verify-blob "$dir/${product}-SHA256SUMS" \
      --bundle "$dir/${product}-SHA256SUMS.sigstore.json" \
      --certificate-identity-regexp "$identity_regexp" \
      --certificate-oidc-issuer "$issuer" >/dev/null
    (cd "$dir" && sha256sum --check "${product}-SHA256SUMS")
    test -s "$dir/${product}-SHA256SUMS" || fail "$label ${product}-SHA256SUMS is empty"
    # The manifest must be EXACTLY the product's lines of the combined
    # manifest: no extra line, no other product's file, and no omitted file.
    "$(dirname "$0")/product-manifest.sh" "$product" "$dir/SHA256SUMS" >"$tmp/${label}-${product}-expected" \
      || fail "$label combined SHA256SUMS has no ${product} files"
    cmp "$tmp/${label}-${product}-expected" "$dir/${product}-SHA256SUMS" >/dev/null \
      || fail "$label ${product}-SHA256SUMS is not exactly the ${product} lines of the combined SHA256SUMS"
  done
  {
    printf '%s\n' SHA256SUMS "$bundle_name"
    for product in "${products[@]}"; do
      printf '%s\n' "${product}-SHA256SUMS" "${product}-SHA256SUMS.sigstore.json"
    done
    awk '{print $2}' "$dir/SHA256SUMS"
  } | LC_ALL=C sort -u >"$expected"
  find "$dir" -maxdepth 1 -type f -printf '%f\n' | LC_ALL=C sort >"$actual"
  cmp "$expected" "$actual" >/dev/null \
    || fail "$label contains a missing or unexpected asset"
}

manifest_digest() {
  local reference="$1"
  local raw
  raw="$(skopeo inspect --raw --authfile "$authfile" "docker://$reference")" || return 1
  printf 'sha256:%s\n' "$(printf '%s' "$raw" | checksum_stdin)"
}

test -f "$release_dir/SHA256SUMS" || fail "SHA256SUMS is missing"
test -f "$release_dir/release-manifest.json" || fail "release-manifest.json is missing"
test -f "$release_dir/container-release-manifest.json" || fail "container-release-manifest.json is missing"
check_sums "$release_dir"
for product in "${products[@]}"; do
  test -f "$release_dir/${product}-SHA256SUMS" || fail "${product}-SHA256SUMS is missing"
  (cd "$release_dir" && sha256sum --check "${product}-SHA256SUMS")
  "$(dirname "$0")/product-manifest.sh" "$product" "$release_dir/SHA256SUMS" >"$tmp/${product}-local-expected" \
    || fail "combined SHA256SUMS has no ${product} files"
  cmp "$tmp/${product}-local-expected" "$release_dir/${product}-SHA256SUMS" >/dev/null \
    || fail "${product}-SHA256SUMS is not exactly the ${product} lines of the combined SHA256SUMS"
done

jq -e --arg version "$version" --arg commit "$commit" '
  .schema_version == "release_manifest.v1" and
  .version == $version and
  .commit == $commit and
  ([.artifacts[].name] | sort) == ([
    "acr-api_" + $version + "_linux_amd64.tar.gz",
    "acr-api_" + $version + "_linux_arm64.tar.gz",
    "acr-api_" + $version + "_darwin_amd64.tar.gz",
    "acr-api_" + $version + "_darwin_arm64.tar.gz",
    "acr-api_" + $version + "_windows_amd64.zip",
    "acr-mcp_" + $version + "_linux_amd64.tar.gz",
    "acr-mcp_" + $version + "_linux_arm64.tar.gz",
    "acr-mcp_" + $version + "_darwin_amd64.tar.gz",
    "acr-mcp_" + $version + "_darwin_arm64.tar.gz",
    "acr-mcp_" + $version + "_windows_amd64.zip",
    "acr-mcp_" + $version + "_windows_arm64.zip"
  ] | sort) and
  all(.artifacts[]; (.sha256 | test("^[0-9a-f]{64}$")))
' "$release_dir/release-manifest.json" >/dev/null \
  || fail "binary release manifest does not match the requested release"
jq -r '.artifacts[] | "\(.sha256)  \(.name)"' \
  "$release_dir/release-manifest.json" >"$tmp/binary-manifest-SHA256SUMS"
(cd "$release_dir" && sha256sum --check "$tmp/binary-manifest-SHA256SUMS") \
  || fail "binary release manifest checksums do not match the archives"

jq -e --arg tag "$tag" --arg version "$version" --arg commit "$commit" '
  .schema_version == "container_release_manifest.v1" and
  .tag == $tag and
  .version == $version and
  .commit == $commit and
  ([.images[].product] | sort == ["acr-api", "acr-mcp"]) and
  all(.images[];
    . as $image |
    $image.repository == ("ghcr.io/full-chaos/dev-health-acr/" + $image.product) and
    $image.archive == ($image.product + "_" + $version + "_linux_multiarch.oci.tar") and
    ($image.archive_sha256 | test("^[0-9a-f]{64}$")) and
    ($image.digest | test("^sha256:[0-9a-f]{64}$")) and
    $image.platforms == ["linux/amd64", "linux/arm64"])
' "$release_dir/container-release-manifest.json" >/dev/null \
  || fail "container release manifest does not match the requested release"

install -d -m 700 "$tmp/docker"
authfile="$tmp/docker/config.json"
export DOCKER_CONFIG="$tmp/docker"
printf '%s' "$GH_TOKEN" \
  | skopeo login --authfile "$authfile" --username "$GITHUB_ACTOR" --password-stdin ghcr.io >/dev/null

while IFS=$'\t' read -r product repository archive image_digest archive_sha256; do
  test -f "$release_dir/$archive" || fail "container archive is missing: $archive"
  test "$(checksum_file "$release_dir/$archive")" = "$archive_sha256" \
    || fail "container archive checksum mismatch: $archive"

  tag_reference="${repository}:${tag}"
  digest_reference="${repository}@${image_digest}"
  existing_raw="$tmp/$product-existing-manifest.json"
  existing_error="$tmp/$product-existing-manifest.err"
  if skopeo inspect --raw --authfile "$authfile" "docker://$tag_reference" \
    >"$existing_raw" 2>"$existing_error"; then
    existing_digest="sha256:$(checksum_file "$existing_raw")"
    test "$existing_digest" = "$image_digest" \
      || fail "immutable GHCR tag conflict: $tag_reference points to $existing_digest, expected $image_digest"
  else
    if ! grep -Eqi '(manifest unknown|name unknown|HTTP[^0-9]*404|status[^0-9]*404)' "$existing_error"; then
      cat "$existing_error" >&2
      fail "cannot determine whether GHCR tag exists: $tag_reference"
    fi
    skopeo copy --all --preserve-digests \
      --authfile "$authfile" \
      --digestfile "$tmp/$product.digest" \
      "oci-archive:$release_dir/$archive" \
      "docker://$tag_reference"
    test "$(tr -d '\n' <"$tmp/$product.digest")" = "$image_digest" \
      || fail "GHCR reported the wrong digest for $tag_reference"
  fi

  test "$(manifest_digest "$tag_reference")" = "$image_digest" \
    || fail "published GHCR tag does not resolve to the verified image: $tag_reference"
  test "$(manifest_digest "$digest_reference")" = "$image_digest" \
    || fail "published GHCR digest does not match the verified image: $digest_reference"

  if ! cosign verify \
    --certificate-identity-regexp "$identity_regexp" \
    --certificate-oidc-issuer "$issuer" \
    "$digest_reference" >/dev/null 2>&1; then
    cosign sign --yes "$digest_reference"
  fi
  cosign verify \
    --certificate-identity-regexp "$identity_regexp" \
    --certificate-oidc-issuer "$issuer" \
    "$digest_reference" >/dev/null
done < <(
  jq -r '.images[] | [.product, .repository, .archive, .digest, .archive_sha256] | @tsv' \
    "$release_dir/container-release-manifest.json"
)

release_exists=false
release_lookup_error="$tmp/release-lookup.err"
if release_json="$(gh api "repos/$expected_repo/releases/tags/$release_tag" 2>"$release_lookup_error")"; then
  test "$(jq -r .tag_name <<<"$release_json")" = "$release_tag" \
    || fail "existing GitHub Release has the wrong tag"
  test "$(jq -r .draft <<<"$release_json")" = false \
    || fail "an existing draft GitHub Release requires manual review: $release_tag"

  mkdir "$tmp/existing-release"
  gh release download "$release_tag" --repo "$expected_repo" --dir "$tmp/existing-release"
  verify_downloaded_release "$tmp/existing-release" existing-release
  cmp "$release_dir/SHA256SUMS" "$tmp/existing-release/SHA256SUMS" >/dev/null \
    || fail "existing GitHub Release assets differ from the verified build"
  for product in "${products[@]}"; do
    cmp "$release_dir/${product}-SHA256SUMS" "$tmp/existing-release/${product}-SHA256SUMS" >/dev/null \
      || fail "existing GitHub Release ${product}-SHA256SUMS differs from the verified build"
    cp "$tmp/existing-release/${product}-SHA256SUMS.sigstore.json" "$release_dir/${product}-SHA256SUMS.sigstore.json"
  done
  cp "$tmp/existing-release/$bundle_name" "$bundle"
  release_exists=true
  printf 'release already published and verified: %s\n' "$release_tag"
elif ! grep -Eq 'HTTP[^0-9]*404' "$release_lookup_error"; then
  cat "$release_lookup_error" >&2
  fail "cannot determine whether GitHub Release exists: $tag"
fi

if ! "$release_exists"; then
  rm -f "$bundle"
  cosign sign-blob "$release_dir/SHA256SUMS" --bundle "$bundle" --yes
  cosign verify-blob "$release_dir/SHA256SUMS" \
    --bundle "$bundle" \
    --certificate-identity-regexp "$identity_regexp" \
    --certificate-oidc-issuer "$issuer" >/dev/null

  assets=("$release_dir/SHA256SUMS" "$bundle")
  for product in "${products[@]}"; do
    test -f "$release_dir/${product}-SHA256SUMS" || fail "${product}-SHA256SUMS is missing"
    rm -f "$release_dir/${product}-SHA256SUMS.sigstore.json"
    cosign sign-blob "$release_dir/${product}-SHA256SUMS" \
      --bundle "$release_dir/${product}-SHA256SUMS.sigstore.json" --yes
    cosign verify-blob "$release_dir/${product}-SHA256SUMS" \
      --bundle "$release_dir/${product}-SHA256SUMS.sigstore.json" \
      --certificate-identity-regexp "$identity_regexp" \
      --certificate-oidc-issuer "$issuer" >/dev/null
    assets+=("$release_dir/${product}-SHA256SUMS" "$release_dir/${product}-SHA256SUMS.sigstore.json")
  done
  while IFS=' ' read -r _ name; do
    test -n "$name"
    test -f "$release_dir/$name"
    assets+=("$release_dir/$name")
  done <"$release_dir/SHA256SUMS"

  notes="$tmp/release-notes.md"
  {
    printf '## Published artifacts\n\n'
    printf 'This release contains deterministic `acr-api` and `acr-mcp` binaries for Linux, macOS, and Windows, plus verified multi-platform OCI archives and SPDX SBOMs.\n\n'
    if [[ "$channel" == main ]]; then
      printf 'Immutable main-commit container images:\n\n'
    else
      printf 'Versioned container images:\n\n'
    fi
    jq -r --arg tag "$tag" '.images[] | "- `" + .repository + ":" + $tag + "` (`" + .repository + "@" + .digest + "`)"' \
      "$release_dir/container-release-manifest.json"
    if [[ "$channel" == main ]]; then
      printf '\nIf this commit is still the tip of `main` when publication completes, the same image digests and this GitHub Release are promoted to `latest`.\n'
    fi
    printf '\nVerify `%s` before extracting a binary archive. Each product also has its own signed manifest (`acr-api-SHA256SUMS`, `acr-mcp-SHA256SUMS`, each with a `.sigstore.json` bundle) listing only that product'"'"'s files. Deploy containers by digest when immutability is required.\n' "$bundle_name"
  } >"$notes"

  release_args=(
    release create "$release_tag"
    --repo "$expected_repo"
    --draft
    --notes-file "$notes"
  )
  if [[ "$channel" == main ]]; then
    release_args+=(--target "$commit" --title "ACR main $commit")
  else
    release_args+=(--verify-tag --title "ACR $tag")
    if [[ "$tag" == *-dev.* || "$tag" == *-beta.* ]]; then
      release_args+=(--prerelease)
    fi
  fi
  gh_release_retry "${release_args[@]}"
  draft_created=true
  draft_release_id="$(gh release view "$release_tag" --repo "$expected_repo" --json databaseId --jq .databaseId)"
  [[ "$draft_release_id" =~ ^[1-9][0-9]*$ ]] \
    || fail "created draft Release did not return a stable database ID"
  gh_release_retry release upload "$release_tag" --repo "$expected_repo" "${assets[@]}"

  mkdir "$tmp/draft-release"
  gh release download "$release_tag" --repo "$expected_repo" --dir "$tmp/draft-release"
  verify_downloaded_release "$tmp/draft-release" draft-release
  cmp "$release_dir/SHA256SUMS" "$tmp/draft-release/SHA256SUMS" >/dev/null \
    || fail "downloaded draft assets differ from the verified build"
  for product in "${products[@]}"; do
    cmp "$release_dir/${product}-SHA256SUMS" "$tmp/draft-release/${product}-SHA256SUMS" >/dev/null \
      || fail "downloaded draft ${product}-SHA256SUMS differs from the verified build"
  done
fi

publish_latest=false
if [[ "$channel" == main ]]; then
  main_lookup_error="$tmp/main-lookup.err"
  if current_main="$(gh api "repos/$expected_repo/git/ref/heads/main" --jq .object.sha 2>"$main_lookup_error")"; then
    [[ "$current_main" =~ ^[0-9a-f]{40}$ ]] \
      || fail "GitHub returned an invalid main ref SHA"
    if [[ "$current_main" == "$commit" ]]; then
      publish_latest=true
    else
      printf '::notice::main advanced to %s; preserving %s as an immutable SHA release without moving latest.\n' "$current_main" "$commit"
    fi
  else
    cat "$main_lookup_error" >&2
    fail "cannot determine the current main ref before latest promotion"
  fi
fi

if "$publish_latest"; then
  while IFS=$'\t' read -r product repository archive image_digest archive_sha256; do
    test -f "$release_dir/$archive" || fail "container archive is missing: $archive"
    test "$(checksum_file "$release_dir/$archive")" = "$archive_sha256" \
      || fail "container archive checksum mismatch: $archive"
    latest_reference="${repository}:latest"
    skopeo copy --all --preserve-digests \
      --authfile "$authfile" \
      --digestfile "$tmp/$product-latest.digest" \
      "oci-archive:$release_dir/$archive" \
      "docker://$latest_reference"
    test "$(tr -d '\n' <"$tmp/$product-latest.digest")" = "$image_digest" \
      || fail "GHCR reported the wrong digest for $latest_reference"
    test "$(manifest_digest "$latest_reference")" = "$image_digest" \
      || fail "latest GHCR tag does not resolve to the verified main image: $latest_reference"
  done < <(
    jq -r '.images[] | [.product, .repository, .archive, .digest, .archive_sha256] | @tsv' \
      "$release_dir/container-release-manifest.json"
  )
fi

if [[ "$channel" == main ]]; then
  if "$publish_latest"; then
    gh_release_retry release edit "$release_tag" --repo "$expected_repo" --draft=false --prerelease=false --latest
  else
    gh_release_retry release edit "$release_tag" --repo "$expected_repo" --draft=false --prerelease=false --latest=false
  fi
elif [[ "$tag" == *-dev.* || "$tag" == *-beta.* ]]; then
  gh_release_retry release edit "$release_tag" --repo "$expected_repo" --draft=false --prerelease --latest=false
else
  gh_release_retry release edit "$release_tag" --repo "$expected_repo" --draft=false --prerelease=false --latest=false
fi

test "$(gh release view "$release_tag" --repo "$expected_repo" --json isDraft --jq .isDraft)" = false \
  || fail "GitHub Release did not reach the published state"
draft_created=false

if "$publish_latest"; then
  printf 'published GitHub Release %s and promoted immutable image %s to latest\n' "$release_tag" "$tag"
else
  printf 'published GitHub Release %s and immutable GHCR image tag %s\n' "$release_tag" "$tag"
fi
