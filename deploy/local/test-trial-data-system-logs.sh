#!/usr/bin/env bash
# `status` prints the system-log bytes; `drop-archived-system-logs` drops only <name>_log_<n> tables. Uses a fake kubectl.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
: >"$work/kubeconfig"
mkdir "$work/bin"
cat >"$work/bin/kubectl" <<'F'
#!/usr/bin/env bash
args="$*"
case "$args" in
  *"get pod"*) printf 'trial-clickhouse-0' ;;
  *"FROM system.tables"*) printf '%b' "${FAKE_TABLES:-}" ;;
  *"FROM system.parts"*) printf '%s\n' "${FAKE_BYTES:-}" ;;
  *"DROP TABLE"*) printf '%s\n' "$args" >>"$FAKE_LOG" ;;
  *) exit 1 ;;
esac
F
chmod +x "$work/bin/kubectl"
export PATH="$work/bin:$PATH" KUBECONFIG="$work/kubeconfig" FAKE_LOG="$work/drops"
: >"$FAKE_LOG"

failures=0
expect() {
  if [[ "$2" == "$3" ]]; then echo "ok: $1"; else echo "FAIL: $1 (want: $3, got: $2)" >&2; failures=$((failures + 1)); fi
}

out="$(FAKE_BYTES=2048 bash "$script_dir/trial-data.sh" status)"
expect "status prints the bytes" "$out" "clickhouse system-log bytes: 2048"

if FAKE_BYTES='' bash "$script_dir/trial-data.sh" status >/dev/null 2>&1; then
  expect "status fails on an empty answer" "ran" "failed"
else
  expect "status fails on an empty answer" "failed" "failed"
fi

FAKE_TABLES='query_log_0\ntext_log_1\n' bash "$script_dir/trial-data.sh" drop-archived-system-logs 2>/dev/null
expect "both archived tables are dropped" "$(grep -c 'DROP TABLE IF EXISTS system\.[a-z_]*_log_[0-9]* SYNC' "$FAKE_LOG")" "2"
: >"$FAKE_LOG"

FAKE_TABLES='' bash "$script_dir/trial-data.sh" drop-archived-system-logs 2>/dev/null
expect "nothing archived, nothing dropped" "$(wc -l <"$FAKE_LOG" | tr -d ' ')" "0"

if FAKE_TABLES='query_log; DROP DATABASE x\n' bash "$script_dir/trial-data.sh" drop-archived-system-logs >/dev/null 2>&1; then
  expect "an unexpected name is refused" "ran" "refused"
else
  expect "an unexpected name is refused" "refused" "refused"
fi
expect "the refused name drops nothing" "$(wc -l <"$FAKE_LOG" | tr -d ' ')" "0"

[[ $failures -eq 0 ]] || exit 1
