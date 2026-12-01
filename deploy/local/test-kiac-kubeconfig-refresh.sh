#!/usr/bin/env bash
# CHAOS-4514: `kiac.sh kubeconfig` must rewrite the isolated kubeconfig from
# the host kubectl context kiac-<cluster> (a resume moves the node IP and heals
# only the host config), and still print only the path. Runs the REAL kiac.sh
# with a fake kubectl first on PATH. No cluster, no VM, no container runtime.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
kiac_sh="$script_dir/kiac.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

failures=0
check() {
  if [[ "$3" != "$2" ]]; then
    echo "FAIL: $1" >&2
    echo "  want: $2" >&2
    echo "  got:  $3" >&2
    failures=$((failures + 1))
  else
    echo "ok: $1"
  fi
}

mkdir -p "$tmp/bin"
cat >"$tmp/bin/kubectl" <<'FAKE'
#!/usr/bin/env bash
# only: kubectl config view --minify --flatten --context kiac-<name>
[[ "$1 $2" == "config view" ]] || exit 1
ctx=""
while [[ $# -gt 0 ]]; do
  [[ "$1" == "--context" ]] && ctx="$2"
  shift
done
[[ "$ctx" == "kiac-$FAKE_CLUSTER" ]] || { echo "error: context \"$ctx\" does not exist" >&2; exit 1; }
printf 'apiVersion: v1\nclusters:\n- cluster:\n    server: https://192.0.2.2:6443\n'
FAKE
chmod +x "$tmp/bin/kubectl"

cluster="refresh-test-$$"
kc="$tmp/state/kubeconfig"
mkdir -p "$tmp/state"
printf 'apiVersion: v1\nclusters:\n- cluster:\n    server: https://192.0.2.5:6443\n' >"$kc"

run() {
  PATH="$tmp/bin:$PATH" FAKE_CLUSTER="$1" ACR_KIAC_CLUSTER_NAME="$cluster" \
    ACR_KIAC_KUBECONFIG="$kc" "$kiac_sh" kubeconfig 2>"$tmp/stderr.log"
}

# 1. Context exists: stale server is replaced, stdout is the path only.
out="$(run "$cluster")"
check "stdout is only the path" "$kc" "$out"
check "stale server replaced" "1" "$(grep -c 'server: https://192.0.2.2:6443' "$kc")"
check "no stale server left" "0" "$(grep -c '192.0.2.5' "$kc")"

# 2. Missing file is created.
rm -f "$kc"
out="$(run "$cluster")"
check "missing file created" "1" "$(grep -c '192.0.2.2' "$kc")"

# 3. No such context: file untouched, path still printed, exit 0.
printf 'keep\n' >"$kc"
out="$(run "other-$$")"
check "no context: path printed" "$kc" "$out"
check "no context: file untouched" "keep" "$(cat "$kc")"

if [[ "$failures" -gt 0 ]]; then
  echo "kiac-kubeconfig-refresh checks FAILED ($failures)" >&2
  exit 1
fi
echo "kiac-kubeconfig-refresh checks passed"
