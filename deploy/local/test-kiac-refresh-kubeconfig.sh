#!/usr/bin/env bash
# CHAOS-4514: `kiac.sh refresh-kubeconfig` rewrites the isolated kubeconfig from
# the kiac-<cluster> context. Real kiac.sh; kiac/kubectl are PATH fakes.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
kiac_sh="$script_dir/kiac.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"

failures=0
check() {
  if [[ "$3" != "$2" ]]; then
    echo "FAIL: $1 (want: $2 got: $3)" >&2; failures=$((failures + 1))
  else echo "ok: $1"; fi
}

printf '#!/usr/bin/env bash\n' >"$tmp/bin/kiac"
printf 'printf "NAME STATUS\\nfaketest running\\n"\n' >>"$tmp/bin/kiac"
printf '#!/usr/bin/env bash\n' >"$tmp/bin/kubectl"
printf 'echo "$*" >>"$FAKE_ARGV"\n' >>"$tmp/bin/kubectl"
printf '[[ -n "${FAKE_KC_OUT:-}" ]] && echo "$FAKE_KC_OUT"\nexit 0\n' >>"$tmp/bin/kubectl"
chmod +x "$tmp/bin/kiac" "$tmp/bin/kubectl"

run() {
  PATH="$tmp/bin:$PATH" FAKE_ARGV="$tmp/argv" ACR_KIAC_CLUSTER_NAME=faketest \
    ACR_KIAC_KUBECONFIG="$tmp/out/kubeconfig" "$kiac_sh" refresh-kubeconfig 2>"$tmp/err"
}

echo "server: https://192.0.2.2:6443" >"$tmp/stale-marker"
FAKE_KC_OUT="server: https://192.0.2.2:6443" run
check "writes the file from the context" "server: https://192.0.2.2:6443" "$(cat "$tmp/out/kubeconfig")"
check "uses the kiac-<cluster> context" "1" "$(/usr/bin/grep -c -- '--context kiac-faketest' "$tmp/argv")"

mkdir -p "$tmp/out"; echo "server: https://192.0.2.5:6443" >"$tmp/out/kubeconfig"
FAKE_KC_OUT="server: https://192.0.2.9:6443" run
check "overwrites a stale file" "server: https://192.0.2.9:6443" "$(cat "$tmp/out/kubeconfig")"

echo "keep" >"$tmp/out/kubeconfig"
FAKE_KC_OUT="" run || true
check "an empty context read leaves the old file" "keep" "$(cat "$tmp/out/kubeconfig")"

if [[ "$failures" -gt 0 ]]; then echo "FAILED ($failures)" >&2; exit 1; fi
echo "kiac-refresh-kubeconfig checks passed"
