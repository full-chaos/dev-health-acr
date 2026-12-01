#!/usr/bin/env bash
# kiac-provisioned local Kubernetes interface for ACR (CHAOS-4055).
#
# Stands up a single-node (by default) k3s cluster where every node is its own
# lightweight VM on Apple's open-source `container` runtime -- entirely outside
# any Docker daemon/VM, so it never competes with Docker-hosted compose stacks
# or Testcontainers suites. Additive: the existing kind/k3d paths
# (scripts/e2e/kind-*.sh) are untouched and remain the portable fallback.
#
# Pinned tool matrix (fail-closed; see CHAOS-4051 evaluation):
#   kiac            v0.5.1
#   apple/container 1.2.2
#
# Kubeconfig isolation: the cluster's kubeconfig is written to an isolated
# path under .tmp/ (never the user's ~/.kube/config). Every kubectl/helm
# invocation against this cluster must set KUBECONFIG to `kiac.sh kubeconfig`.
#
# Image path (no registry, no Docker):
#   container build -t <tag> ...      (apple/container local image store)
#   kiac.sh load-image <tag>          (-> containerd on every node)
#   pod imagePullPolicy: Never
#
# Usage:
#   deploy/local/kiac.sh doctor
#   deploy/local/kiac.sh up
#   deploy/local/kiac.sh kubeconfig
#   deploy/local/kiac.sh refresh-kubeconfig
#   deploy/local/kiac.sh build-image <tag> <context> [dockerfile]
#   deploy/local/kiac.sh load-image <image> [image...]
#   deploy/local/kiac.sh down
#
# Environment:
#   ACR_KIAC_CLUSTER_NAME        cluster name (default: acr-local)
#   ACR_KIAC_WORKERS             worker node count (default: 0; control plane untainted)
#   ACR_KIAC_CPUS                vCPUs per node VM (default: kiac's own, currently 4)
#   ACR_KIAC_CP_MEMORY           control-plane VM memory, e.g. "16G" (default: kiac's
#                                own, currently 4G) -- on a single-node cluster
#                                (workers=0) this is EVERY workload's memory ceiling,
#                                not just etcd/apiserver's (CHAOS-4186 resize finding:
#                                there is no live-resize path -- this is create-time
#                                only, see that section of the runbook below for the
#                                recreate=data-loss recipe)
#   ACR_KIAC_KUBECONFIG          kubeconfig path override
#   ACR_KIAC_ALLOW_VERSION_DRIFT set to 1 to downgrade the version-pin failure to a warning
#   CONTAINER_VERSION            required by build-image: the version stamped into the
#                                image (--build-arg VERSION). There is no default: an
#                                image with none reports 0.0.0-dev, and hosted acr-mcp
#                                then refuses every MCP call (CHAOS-12198). Use at least
#                                the API's ACR_MINIMUM_SIDECAR_VERSION (0.1.0 by default).
#   CONTAINER_COMMIT             optional with build-image: --build-arg COMMIT
set -euo pipefail

PINNED_KIAC="v0.5.1"
PINNED_CONTAINER="1.2.2"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
CLUSTER_NAME="${ACR_KIAC_CLUSTER_NAME:-acr-local}"
STATE_DIR="$REPO_ROOT/.tmp/kiac/$CLUSTER_NAME"
KUBECONFIG_PATH="${ACR_KIAC_KUBECONFIG:-$STATE_DIR/kubeconfig}"
WORKERS="${ACR_KIAC_WORKERS:-0}"
# Left unset (not defaulted here) so an unset var means "let kiac use its
# own default" rather than this script silently re-asserting one -- kiac's
# actual current defaults (4 vCPU / 4G control-plane) are documented in the
# env comment above, not hardcoded twice.
CPUS="${ACR_KIAC_CPUS:-}"
CP_MEMORY="${ACR_KIAC_CP_MEMORY:-}"

log() { printf '[kiac.sh] %s\n' "$*" >&2; }
die() { printf '[kiac.sh] ERROR: %s\n' "$*" >&2; exit 1; }

usage() {
  sed -n '2,44p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
  exit 2
}

require_bin() {
  command -v "$1" >/dev/null 2>&1 || die "$1 is required on PATH$2"
}

check_versions() {
  local out kiac_v container_v drift=""
  out="$(kiac version 2>/dev/null)" || die "kiac version failed; is kiac installed correctly?"
  kiac_v="$(awk '/^kiac /{print $2}' <<<"$out")"
  container_v="$(awk '/^apple\/container /{print $2}' <<<"$out")"
  [[ "$kiac_v" == "$PINNED_KIAC" ]] || drift+="kiac $kiac_v (pinned $PINNED_KIAC); "
  [[ "$container_v" == "$PINNED_CONTAINER" ]] || drift+="apple/container $container_v (pinned $PINNED_CONTAINER); "
  if [[ -n "$drift" ]]; then
    if [[ "${ACR_KIAC_ALLOW_VERSION_DRIFT:-0}" == "1" ]]; then
      log "WARNING: version drift from tested pins: $drift(continuing: ACR_KIAC_ALLOW_VERSION_DRIFT=1)"
    else
      die "version drift from tested pins: $drift set ACR_KIAC_ALLOW_VERSION_DRIFT=1 to continue anyway"
    fi
  fi
}

cluster_exists() {
  # Exact string match on the name column (not a regex), and a failed
  # `kiac get clusters` is an error rather than silently reading as "absent".
  local out
  out="$(kiac get clusters 2>&1)" || die "kiac get clusters failed: $out"
  awk -v n="$CLUSTER_NAME" 'NR>1 && $1==n {found=1} END {exit !found}' <<<"$out"
}

cmd_doctor() {
  require_bin kiac " (pinned $PINNED_KIAC)"
  require_bin container " (apple/container, pinned $PINNED_CONTAINER)"
  require_bin kubectl ""
  check_versions
  # kiac issue #35: on a fresh apple/container install, `kiac doctor --fix`
  # can report success while the runtime still needs its one-time interactive
  # kernel initialization. Require the container service to already be
  # running so cluster creation never enters a partial, prompt-blocked state.
  if ! container system status >/dev/null 2>&1; then
    die "apple/container service is not running. Run 'container system start' once (interactively, it may install a kernel) and re-run doctor."
  fi
  kiac doctor || die "kiac doctor reported problems"
  log "doctor OK: kiac $PINNED_KIAC on apple/container $PINNED_CONTAINER, service running"
}

cmd_up() {
  cmd_doctor
  if cluster_exists; then
    die "cluster '$CLUSTER_NAME' already exists; refusing to reuse or mutate it (delete it with 'kiac.sh down' first)"
  fi
  mkdir -p "$STATE_DIR"
  # Extra args built as an array, not string-interpolated into one -- an
  # empty CPUS/CP_MEMORY means "omit the flag entirely" (kiac's own
  # default applies), never "pass an empty value" (which `kiac create
  # cluster --cpus ""` would reject outright rather than silently ignore).
  local -a size_args=()
  [[ -n "$CPUS" ]] && size_args+=(--cpus "$CPUS")
  [[ -n "$CP_MEMORY" ]] && size_args+=(--cp-memory "$CP_MEMORY")
  log "creating k3s cluster '$CLUSTER_NAME' (workers=$WORKERS, cpus=${CPUS:-kiac default}, cp-memory=${CP_MEMORY:-kiac default}, kubeconfig=$KUBECONFIG_PATH)"
  KUBECONFIG="$KUBECONFIG_PATH" kiac create cluster \
    --name "$CLUSTER_NAME" \
    --distro k3s \
    --workers "$WORKERS" \
    "${size_args[@]}" \
    --wait 5m
  [[ -s "$KUBECONFIG_PATH" ]] || die "kiac did not write the isolated kubeconfig at $KUBECONFIG_PATH"
  KUBECONFIG="$KUBECONFIG_PATH" kubectl wait --for=condition=Ready nodes --all --timeout=180s
  log "cluster '$CLUSTER_NAME' is up; export KUBECONFIG=$KUBECONFIG_PATH"
}

cmd_down() {
  if ! cluster_exists; then
    log "cluster '$CLUSTER_NAME' does not exist; nothing to delete"
  else
    kiac delete cluster --name "$CLUSTER_NAME"
  fi
  rm -f "$KUBECONFIG_PATH"
  log "cluster '$CLUSTER_NAME' deleted and isolated kubeconfig removed"
}

cmd_kubeconfig() {
  printf '%s\n' "$KUBECONFIG_PATH"
}

# A `kiac resume` moves the node VM's IP and heals ~/.kube/config (context
# kiac-<cluster>) but not the isolated kubeconfig; this rewrites it from that
# context (CHAOS-4514).
cmd_refresh_kubeconfig() {
  cluster_exists || die "cluster '$CLUSTER_NAME' does not exist; run 'kiac.sh up' first"
  local ctx="kiac-$CLUSTER_NAME" tmpfile
  mkdir -p "$(dirname "$KUBECONFIG_PATH")"
  tmpfile="$(mktemp "$KUBECONFIG_PATH.XXXXXX")"
  if ! kubectl config view --minify --flatten --context "$ctx" >"$tmpfile" || [[ ! -s "$tmpfile" ]]; then
    rm -f "$tmpfile"
    die "could not read context '$ctx' from the default kubeconfig; was the cluster created on this host?"
  fi
  chmod 600 "$tmpfile"
  mv "$tmpfile" "$KUBECONFIG_PATH"
  log "wrote $KUBECONFIG_PATH from context '$ctx'"
}

cmd_build_image() {
  [[ $# -ge 2 ]] || die "usage: kiac.sh build-image <tag> <context> [dockerfile]"
  local tag="$1" context="$2" dockerfile="${3:-}"
  [[ -n "${CONTAINER_VERSION:-}" ]] \
    || die "CONTAINER_VERSION is required: the version stamped into the image (for example CONTAINER_VERSION=0.1.0); an image with no version reports 0.0.0-dev, and hosted acr-mcp then refuses every MCP call"
  require_bin container ""
  local build_args=(--build-arg "VERSION=${CONTAINER_VERSION}")
  [[ -z "${CONTAINER_COMMIT:-}" ]] || build_args+=(--build-arg "COMMIT=${CONTAINER_COMMIT}")
  if [[ -n "$dockerfile" ]]; then
    container build -t "$tag" "${build_args[@]}" -f "$dockerfile" "$context"
  else
    container build -t "$tag" "${build_args[@]}" "$context"
  fi
  log "built $tag (version ${CONTAINER_VERSION}) into the apple/container image store"
}

cmd_load_image() {
  [[ $# -ge 1 ]] || die "usage: kiac.sh load-image <image> [image...]"
  cluster_exists || die "cluster '$CLUSTER_NAME' does not exist; run 'kiac.sh up' first"
  kiac load image --name "$CLUSTER_NAME" "$@"
  log "loaded into every '$CLUSTER_NAME' node: $*"
}

case "${1:-}" in
  doctor) shift; cmd_doctor "$@" ;;
  up) shift; cmd_up "$@" ;;
  down) shift; cmd_down "$@" ;;
  kubeconfig) shift; cmd_kubeconfig "$@" ;;
  refresh-kubeconfig) shift; cmd_refresh_kubeconfig "$@" ;;
  build-image) shift; cmd_build_image "$@" ;;
  load-image) shift; cmd_load_image "$@" ;;
  -h|--help|help|"") usage ;;
  *) die "unknown command: $1 (try --help)" ;;
esac
