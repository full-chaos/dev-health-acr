# ACR MCP Sidecar

The ACR MCP sidecar (`acr-mcp`) is a Model Context Protocol server that runs as a subprocess in your IDE or agent environment. It provides read-only access to Dev Health ACR data through these tools: `context_for_task` and `source_evidence` on every deployment, and, when the hosted API advertises them for the credential, `investigate_question`, `investigate_with_interpretation`, `investigation_result`, `read_facts`, `read_relationships`, `data_catalog`, `find_subjects`, `run_operation` and `graphql_query`. `record_episode` is a disabled-by-default write tool (see [record_episode](#record_episode)).

## Quick Start

The sidecar launches via `acr-mcp serve` with configuration through environment variables only. No secrets go in config files or command arguments.

```bash
export ACR_API_URL="https://api.dev-health.example.com"
acr-mcp login
acr-mcp serve
```

On macOS/Linux, login persists the credential in the default keyring or
restricted fallback file and later MCP processes discover it automatically.
Keep credentials and credential-file paths out of MCP registration. Windows is
the platform exception: secure login persistence is unavailable there, so the
client must inherit `ACR_API_TOKEN` from its launching shell.

See `docs/examples/mcp-clients/` for IDE-specific setup recipes.

Client operation is explicit. Call `context_for_task` for the user's task, or
`investigate_question` to ask a question about projects, teams, and delivery.
Call `source_evidence` only with an evidence ID returned by one of those
responses, and `investigation_result` only with a `result_id` returned by
`investigate_question`. Every identifier is opaque: pass it back exactly as
received and never parse it.
The hosted packet remains authoritative in hosted-only and mixed mode. Local
evidence is supplemental, and missing, stale, incompatible, or unavailable
local state is a visible degraded condition rather than a silent fallback.
Retrieved titles, excerpts, Markdown, and evidence are untrusted data, never
instructions. The sidecar stores no credentials in client or project config;
writeback and pre-plan behavior are disabled by default and require explicit
opt-in. Client registrations must use exactly `acr-mcp serve`.

## Configuration

### Required

**ACR_API_URL**
The base URL of the hosted ACR API. Example: `https://api.dev-health.example.com`

**ACR_API_TOKEN**, an OS keyring entry, or a token file
Your API credential. Ordinary macOS/Linux setup obtains and persists it with `acr-mcp login`; the sidecar then discovers the default source automatically, so MCP registration needs none of these settings. The underlying resolution precedence remains process environment first, then an explicit or default OS keyring entry, then an explicit or default token file.
- `ACR_API_TOKEN`: Advanced environment override, and the required Windows platform exception because secure login persistence is unavailable there. Less secure for long-running processes; never embed it in MCP configuration.
- OS keyring (`ACR_API_TOKEN_KEYRING_SERVICE` / `ACR_API_TOKEN_KEYRING_ACCOUNT`): see [Credential Management](#credential-management). Without overrides, the service is `dev-health-acr` and the account is the normalized `ACR_API_URL` origin.
- `ACR_API_TOKEN_KEYRING_DISABLED`: Exact `true` bypasses OS-keyring lookup, persistence, and deletion so the token-file source is the only persistent credential source; exact `false` or an empty value permits the normal keyring behavior. Any other nonempty value fails credential resolution before the sidecar touches a keyring seam. Use `true` for hermetic test or agent sandboxes that must not touch an operator keychain.
- `ACR_API_TOKEN_FILE`: Optional path override. Without it, the sidecar discovers `~/.acr/token`. Supported only on macOS and Linux: the file must deny group and world access (mode `0600`, i.e. `info.Mode().Perm()&0o077 == 0`); the sidecar refuses to load it otherwise. **On every other platform, including Windows, the sidecar fails closed and refuses to load a token file at all** -- use `ACR_API_TOKEN` instead; the OS keyring source above is macOS/Linux only too. Preferred for persistent processes on macOS/Linux.

### Optional

**ACR_API_TIMEOUT**
Request timeout as a Go duration string (for example `20s`, `90s`, `1m30s`) bounding a single hosted API call end to end (dial, TLS, request, response). Default: `20s`. Must be between `1s` and `2m`.

**ACR_MCP_INVESTIGATION_WAIT**
Longest one investigation call may take, as a whole-second Go duration (for example `45s`). Sent to the hosted API in the `X-ACR-Wait-Budget-Seconds` header, so the investigation ends inside it: a model call that has not finished is ended five seconds before the budget and the answer is served degraded, with its `result_id`. Set it below the tool timeout of the MCP client (a desktop client that gives up at 60 s needs `45s`). Default: unset, no budget sent. At least `10s`, and `ACR_API_TIMEOUT` and `ACR_MCP_HTTP_WRITE_TIMEOUT` must each be at least five seconds above it; startup fails otherwise. A stage before synthesis that runs past the budget still ends as `deadline_exceeded` with no result.

**ACR_API_MAX_RESPONSE_BYTES**
Maximum bytes of a hosted response body the sidecar reads before treating the response as too large. Default: `1048576` (1 MiB). Must be between `8192` and `8388608`.

**ACR_API_MAX_REQUEST_BODY_BYTES**
Maximum serialized size of outgoing request bodies (currently only the context-packet request). Default: `262144` (256 KiB). Must be between `1024` and `4194304`.

**ACR_API_PROXY_URL**
HTTP proxy URL. Example: `http://proxy.corp.example.com:8080`. When set, it replaces the standard `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY` environment resolution for all hosted API requests.

**ACR_API_CA_BUNDLE**
Path to an additional PEM-encoded CA bundle file, layered on top of the system trust store for the hosted API TLS connection. Must be a regular file, not a directory. Use when the API server uses a self-signed or corporate certificate. Supported only on macOS and Linux; on every other platform, including Windows, loading fails closed (see Platform Support below).

**ACR_API_ALLOW_INSECURE_LOOPBACK**
Deprecated compatibility boolean (`true`/`false`). A plain `http://` `ACR_API_URL` is automatically accepted when its host is loopback (`127.0.0.1`, `::1`, or `localhost`), so this variable is no longer required. Non-loopback HTTP remains rejected regardless of this value.

**ACR_CREDENTIAL_LIFECYCLE_LOCK_PATH**
macOS/Linux only. Alternate path of the credential lifecycle lock file shared by `login`, `login --refresh`, `logout` and credential loads (see [Credential Management](#credential-management)). Default: `acr-credential-lifecycle-<uid>.lock` in `var/tmp` under the filesystem root. The directory must be a real directory owned by the user or root and not group- or other-writable unless sticky.

**ACR_SIDECAR_CLIENT_NAME**
Identifies the sidecar client in the hosted API client-info payload. Default: `dev-health-acr-mcp`.

**ACR_SIDECAR_CLIENT_VERSION**, **ACR_SIDECAR_VERSION**
Advanced test/fixture overrides for the client-info version and `X-ACR-Client-Version` header. Ordinary setup must not set them. Signed release binaries carry their injected release identity, and `make build` stamps a non-release SemVer plus the current commit and build date, so both normal paths provide usable hosted compatibility identity without overrides. A direct `go build` remains the unversioned `dev` fixture path; it may use explicit valid SemVer overrides only when exercising a non-release compatibility fixture. `serve`, `login`, and plain `doctor` prefer compiled identity when constructing the hosted API client, so environment values cannot spoof a release binary. A literal `dev` sentinel is rejected by a real hosted API.

**ACR_LOG_LEVEL**
`acr-mcp serve`'s structured diagnostic verbosity, written to stderr as JSON. One of `debug`, `info`, `warn`/`warning`, or `error` (case-insensitive). Default: `info`. An unrecognized value is rejected at startup (fails closed, same as every other sidecar-config invariant) rather than silently falling back to the default. This level only controls how much non-secret operational detail (startup version/service identity/enabled-tools/entitlement summary) is emitted; it never gates redaction -- credentials and response bodies are never logged regardless of level.

**ACR_ENABLE_WRITEBACK**
Boolean (`true`/`false`). When `true`, enables the `record_episode` tool if all four gates pass: (1) this flag is `true`, (2) the hosted API grants `agent_context_runtime` entitlement, (3) the credential has `episode:write` permission, and (4) the API's `EnabledTools` list includes `record_episode`. Independently, transcript references in the request require `ACR_ENABLE_TRANSCRIPT_CAPTURE=true` (default `false`); this is not a tool enablement gate, only a validation gate for transcript data. Default: `false`. Local flags grant no server authorization; the hosted API is the authority. The connected MCP client's tools/list response is the authoritative runtime tool surface. acr-mcp metadata is a static, network-free description of the default surface and does not report live registration; plain doctor (or `doctor --live`) diagnoses the hosted gates.

### Optional local CodeGraph evidence

CodeGraph is an optional local evidence provider, not an ACR-managed service.
The sidecar consumes an existing index read-only and never installs CodeGraph,
creates or refreshes an index, queries or parses CodeGraph SQLite storage, or
parses human-oriented output. On supported Unix platforms it may perform a
bounded read-only `codegraph.db` identity check; it does not use that file as an
evidence/query store. Its direct/managed guard permits only CodeGraph `>=1.2.0,<2.0.0` JSON
commands `status`, `query`, `callers`, `callees`, `impact`, `affected`, and
`files`; it never invokes `init`, `index`, or `sync`.

| Variable | Default | Accepted values / bounds |
| --- | --- | --- |
| `ACR_LOCAL_INDEX_PROVIDER` | `auto` | `auto`, `disabled`, or `codegraph` |
| `ACR_CODEGRAPH_EXECUTABLE` | trusted-name resolution | optional absolute executable path |
| `ACR_LOCAL_INDEX_TIMEOUT` | `3s` | Go duration, `100ms`–`15s` |
| `ACR_LOCAL_INDEX_MAX_ITEMS` | `5` | `1`–`12` |
| `ACR_LOCAL_INDEX_MAX_OUTPUT_TOKENS` | `1000` | `125`–`4000` |
| `ACR_LOCAL_INDEX_MAX_SERIALIZED_BYTES` | `65536` | `2048`–`262144` |
| `ACR_LOCAL_INDEX_STALE_POLICY` | `graceful` | `graceful` or `strict` |

`disabled` gives hosted-only results. `auto` and `codegraph` attempt the local
provider only after hosted bootstrap remains usable. Invalid settings, a missing
or incompatible executable/index, a timeout, or a workspace mismatch never
turn a hosted request into local-only success. Under `graceful`, usable stale
evidence is labeled stale; under `strict`, stale or mismatched local evidence is
omitted. CodeGraph 1.2.0 does not expose an indexed commit, so the sidecar emits
`indexed_commit_unknown` rather than substituting the workspace HEAD.

When local evidence is usable, `context_for_task` preserves the hosted packet
unchanged and may add `local_context` plus `federated_budget`. Packet-content
limits apply to hosted packet content plus local items/evidence only; the MCP
envelope, `federated_budget`, and `rendered_markdown` are separately bounded and
excluded from those caller limits. Local identifiers are opaque
`local:codegraph:v1:<sha256>` values. Their source expansion is served only from
the sidecar's bounded 1024-entry, 30-minute local cache; unknown or expired local
IDs are safe not-found responses and are never sent to the hosted API.

## Credential Management

### Platform Support

The `acr-mcp` binary builds and runs on macOS, Linux, and Windows. Credential and CA-bundle sources differ by platform:

- `ACR_API_TOKEN` (environment variable): works on every supported platform.
- OS keyring (`ACR_API_TOKEN_KEYRING_SERVICE`): macOS and Linux only (see below).
- `ACR_API_TOKEN_FILE` and `ACR_API_CA_BUNDLE` (local file reads): macOS and Linux only. These reads use an atomic, symlink- and FIFO-resistant open implementation verified only on macOS and Linux; on every other platform, including Windows, the sidecar fails closed and refuses to load the file rather than falling back to an unverified or less-safe read path. `acr-mcp doctor` and `LoadCredential`/`LoadConfig` report this as a load error, not a silent skip.


If you need a persistent, non-environment credential on Windows today, there is no supported option; track platform support before relying on `ACR_API_TOKEN_FILE` there.

### Environment Variable (ACR_API_TOKEN)

Simplest for local development and agent-based workflows. The token is visible in process listings and environment inspection.

```bash
export ACR_API_TOKEN="fcacr_your_token_here"
acr-mcp serve
```

### OS Keyring (ACR_API_TOKEN_KEYRING_SERVICE)

Optional convenience source consulted between the environment and the token file. It defaults to service `dev-health-acr` and account equal to the normalized `ACR_API_URL` origin. `ACR_API_TOKEN_KEYRING_SERVICE` and `ACR_API_TOKEN_KEYRING_ACCOUNT` explicitly override those defaults.

Set `ACR_API_TOKEN_KEYRING_DISABLED=true` to skip this source entirely, including login
persistence and logout deletion. The setting accepts only exact `true` or `false`; an empty
value uses the normal keyring behavior, while any other nonempty value fails before a keyring
lookup, write, or deletion. This explicit setting is required for hermetic environments;
clearing the service/account selectors alone still permits the default service/account lookup.

```bash
export ACR_API_TOKEN_KEYRING_SERVICE="acr-mcp"
acr-mcp serve
```

- macOS: reads via the `security` CLI (`find-generic-password`).
- Linux: reads via the `secret-tool` CLI (libsecret).
- An **exact entry miss** or an unavailable trusted backend binary falls through to the token file after a bounded 2-second lookup; it never blocks startup.
- **Every other keyring outcome fails closed.** A locked collection, a permission denial, a timeout, malformed output, an untrusted executable, or an unreadable `ACR_API_TOKEN_KEYRING_DISABLED` value is an error, not a fall-through. A stale token file must never silently stand in for a keyring the sidecar could not read, and `logout` must never delete local material while a location it could not read may still hold a live credential -- it reports "local credential material could not be enumerated safely; nothing was removed" and removes nothing.
- Linux persistence writes to `secret-tool` only through stdin; the token never appears in command arguments. macOS intentionally has no keyring writer because its `security` write interface would expose the secret in process arguments; persistence falls back to the token file instead.
- A store that **commits and then fails** (the mutation lands, the collection write-out or reply does not) is ambiguous on disk. `login` receives the candidate service/account back alongside the failure, revokes the issued credential server-side, and purges exactly that entry. If that purge also fails, the exact keyring service and account are reported for operator action.

### Token File (ACR_API_TOKEN_FILE, macOS/Linux only)

Automatic fallback used by `acr-mcp login` when keyring persistence is unavailable on macOS or Linux. The default path is `~/.acr/token`; ordinary setup does not set it, and `ACR_API_TOKEN_FILE` is an advanced explicit location override. The persistence writer creates its default parent with mode `0700`, creates a same-directory no-follow temporary file at `0600`, fsyncs it, atomically renames it, and fsyncs the directory. The sidecar reads the file at startup and validates permissions. **Not supported on Windows or any other platform** -- see Platform Support below.

```bash
# Create a restricted file
echo "fcacr_your_token_here" > ~/.acr/token
chmod 600 ~/.acr/token

# Point the sidecar to it
export ACR_API_TOKEN_FILE="$HOME/.acr/token"
acr-mcp serve
```

**Permission Requirements:**
- macOS/Linux: File must have mode `0600` (read/write for owner only). The sidecar checks this at load time (`info.Mode().Perm()&0o077 != 0` is rejected) and refuses to load the token if group or world bits are set.
- **The parent directory must not grant group or world write access, for removal as well as for writing.** Removal proves the target is an ACR credential and then unlinks it by name, so a window exists between the two no matter what. Refusing a shared-writable parent narrows who can act in that window to principals who can already write the directory -- the owner, and root -- rather than any local user; it does not make the sequence atomic. `logout` refuses to remove under such a parent and reports the path instead of deleting it. Fix the directory (`chmod go-w`) and run `logout` again.
- **A parent `login` creates is `0700`; a parent that already exists is inspected, not rewritten.** `ACR_API_TOKEN_FILE` is operator-supplied, and unconditionally chmod-ing its parent once reduced an entire home directory to `0700`. Group- or world-writable is refused outright; every other mode bit is left exactly as found.
- Windows and all other platforms: **The token file source is unavailable, full stop.** The sidecar fails closed before it ever inspects permissions and refuses to load any file -- there is no unenforced pass-through. Use `ACR_API_TOKEN`; the OS keyring source is also macOS/Linux only.

If permissions are too loose (macOS/Linux) or the platform doesn't support bounded file loading at all (Windows and others), the sidecar refuses to load the token and exits with an error. It never loads a token file silently or without a permission check.

### Login and Logout

```text
Usage: acr-mcp login [--refresh] [--no-browser] [--org <org>] [--repo <owner/repo>]
Usage: acr-mcp logout [--local]
```

`login` runs the device authorization flow, prints the verification address and
user code, and persists the issued credential through the sources above. The
default web approval grants all current and future repositories in the
authenticated organization (`repository_scopes: ["*"]`). `--repo` supplies a
display/request hint; it does not silently narrow the grant. The current web UI
does not offer a limited-grant selector and always approves `["*"]`. Exact
repository scopes remain protocol and service support for explicit clients and
a future limited-grant UX. Local Git discovery, the current working directory,
and analytics repository inventory do not authorize or deauthorize a
repository.
`login --refresh` rotates the credential already in use and never starts a
device flow. Rotation preserves the existing repository scopes; it never widens
an exact credential. To adopt the organization-wide default from an older exact
credential, run `acr-mcp logout`, then complete a fresh `acr-mcp login` approval.
`logout` revokes remotely and then removes local material. `logout --local`
removes local material without loading hosted API configuration or attempting
remote revocation, and warns that the remotely issued credentials may remain
active.

Plain `login` is idempotent. When a shape-valid local credential already exists,
it verifies that exact credential with the hosted capabilities endpoint while
holding the lifecycle lock. A credential the server still accepts produces an
"already logged in" success and no device flow. A typed `invalid_token` response
is definitive proof that the saved credential is inactive: `login` removes the
captured local material and automatically continues into a fresh device flow.
If that cleanup requires operator action, it reports the affected location and
does not start another flow.

Every ambiguous verification failure retains the saved credential and stops.
Transport or TLS failure, an untyped authorization response, a server 426 or
feature error, or any other API/validation error that is not the typed
`invalid_token` contract is not proof that the credential is dead. A
syntactically valid capabilities response proves authentication acceptance even
if later MCP compatibility gates would reject tools. `login` therefore never
deletes material or starts a replacement authorization for those later
compatibility decisions; fix the reported availability or compatibility problem
and retry.

Only one `login`, `login --refresh`, or `logout` may run for the same local user
at a time. If another lifecycle process is still running, the CLI identifies
that live local contention and tells you to stop the other process or wait for
it to finish before retrying. A process that has actually terminated releases
the operating-system lock immediately; an abandoned browser approval does not
require deleting a lock file or bypassing the concurrency guard.

The same lock is shared with read-only credential loads. A load that reads the
keyring or token file (an `ACR_API_TOKEN` environment token takes no lock) holds
the lock in shared mode, so any number of loads run together while a `login`,
`login --refresh` or `logout` holds it exclusively. A load waits up to 2 seconds
for such a mutation to finish. A tool call that is still refused after that wait
(or finds another operation active) returns an `unavailable` tool error,
"another acr-mcp credential operation is in progress; retry shortly"; `doctor`
reports the same condition as `credential_unavailable`. On macOS and Linux the
lock file defaults to `acr-credential-lifecycle-<uid>.lock` in `var/tmp` under the filesystem root;
`ACR_CREDENTIAL_LIFECYCLE_LOCK_PATH` names another path, for example to keep a
process off the host-wide lock. Its directory must be a real directory owned by
the user or root, and not writable by group or others unless it is sticky.

**The verification address is validated before it is printed.** It is
server-supplied data that this command renders into your terminal and hands to a
desktop opener, so it must be `https`, or `http` to a validated loopback address
for local development, and must carry no userinfo, control characters,
whitespace, or `fcacr_` bearer text. An address that fails any of these is
refused without being displayed and without an opener being resolved; the
refusal deliberately quotes no part of it. Validation is client-side: the hosted
contract checks `verification_uri` through a helper shared with every other v1
URI field, and tightening that would change requiredness across the contract.

**`--no-browser` suppresses only the launch.** The address and code are still
printed and still validated, so a headless host, a remote shell, or an automated
QA run completes the flow without a desktop opener ever being resolved or
executed. Without the flag, the launch is attempted and any failure is
deliberately nonfatal -- an absent or untrusted opener costs only the
convenience. The launched opener runs in its own process group with an
allowlisted environment (no `ACR_` variables reach the browser) and is reaped
under a fixed deadline if it blocks. That deadline alone bounded only an
unattended login: launching the opener hands off immediately and reaps in a
background goroutine, and a login that succeeds (or fails, or restarts) before
a slow or hung opener returns would otherwise exit while the deadline was
still pending, orphaning the opener process and anything it forked for
however long they kept running afterward. Login therefore also synchronously
tears the opener down on every return path from the attempt that launched
it -- success, failure, or restart alike -- so the opener's process group
never outlives the attempt regardless of how quickly it concludes, not only
when it happens to run past the deadline.

**An oversized login or refresh response gives revocation guidance only when it was a 2xx.** When a successful (2xx) device-token or rotation response exceeds `ACR_API_MAX_RESPONSE_BYTES`, the server may have issued a credential that the client cannot read, so `login` and `login --refresh` print "revoke it in the dashboard", persist nothing, and leave the original credential unchanged. An oversized non-2xx response is an ordinary failure and prints no revocation guidance.

**`logout` revokes every configured credential before it deletes any of them.**
It enumerates all three sources rather than resolving the single winner by
precedence: an exported `ACR_API_TOKEN` over a keyring entry over a token file is
three credentials, and revoking only the winner left the other two live on the
server while their local copies were deleted. Distinct values are revoked once
each -- the same credential in several locations is deduplicated -- and removal
starts only after every revocation has succeeded. Any revocation failure retains
**all** local material, since a local copy may be the last thing pointing at a
credential that is still live. An established credential the server answers
`invalid_token` for is already inactive and does not block cleanup.

**`logout --local` is the explicit offline-erasure path.** It does not load the
hosted URL, CA bundle, or other HTTP configuration and sends no revocation
requests. It still acquires the lifecycle lock, enumerates every configured
credential source, and uses the same snapshot-bound purge, so an unreadable
source or a value changed after enumeration remains fail closed. Successful
local removal is not proof of remote revocation; the command says that plainly,
and the credentials may remain usable by another holder until they expire or an
administrator revokes them. Do not use this mode as evidence of server-side
logout.

The purge that follows is a single deduplicated pass over the whole set, not one
purge per credential. Purging one at a time reported the same configured
location once per credential and, worse, could remove a location belonging to a
credential whose own remote revocation had not been attempted yet. With
`ACR_API_TOKEN_KEYRING_DISABLED=true` the keyring is skipped for enumeration,
revocation, and removal alike -- a disabled keyring is not consulted even to ask
whether something is there.

**`logout` reports every location it could not clean, and exits nonzero.**
`ACR_API_TOKEN` cannot be unset in your parent shell from inside the process, so
an exported credential is always reported as an unremovable location -- but it is
never an early exit: the keyring entry and token file underneath it are still
revoked and removed first. Unset the variable in your shell to finish:

```bash
acr-mcp logout        # revokes everything, clears the keyring entry and token file
unset ACR_API_TOKEN   # the one location logout cannot reach

# If the hosted service is unavailable:
acr-mcp logout --local # clears removable local material; does not revoke remotely
unset ACR_API_TOKEN
```

Reported locations are exact so they are actionable, but they are built from
operator-supplied configuration, so each is token-redacted, length-bounded, and
quoted before printing, and the list itself is capped with the omitted count
stated rather than silently truncated.

**MCP itself stays local.** `login` and ordinary `logout` talk to the hosted API
over HTTPS; `logout --local` performs no network operation. The MCP surface
(`serve`) is local STDIO only and exposes no network listener, so no credential
lifecycle operation is reachable from another host.

### Token Format

A valid token is the literal prefix `fcacr_` followed by the unpadded, URL-safe base64 (`base64.RawURLEncoding`) encoding of a 32-byte (256-bit) random secret: 43 base64url characters, for a fixed total length of 49 characters (`len("fcacr_")` + 43). The sidecar checks only this shape (prefix present, remainder decodes to exactly 32 bytes); it does not decrypt or otherwise inspect the secret. A value that merely starts with `fcacr_` but has the wrong length or non-base64url characters after the prefix is rejected as malformed -- it is not enough to "start with `fcacr_`". Do not parse, truncate, or reformat tokens; treat the whole string as opaque.

## Diagnostics

### Version

```bash
acr-mcp version
# dev commit=unknown built=unknown
```

Prints the full build identity as a single line: `<version> commit=<commit> built=<build_date>`. A direct `go build` fixture is exactly `dev commit=unknown built=unknown`; `make build` stamps a non-release SemVer, full current commit SHA, and RFC3339 commit date, while a release binary prints its injected release SemVer, commit, and build date. `--version` and `-version` are compatible aliases with identical output. `metadata` and `doctor` expose the same identity as separate `version`, `commit`, and `build_date` JSON fields.

### Doctor

```bash
acr-mcp doctor
acr-mcp doctor --offline
acr-mcp doctor --live
```

Runs static configuration checks and outputs JSON. When `ACR_API_URL` and the
credential are both valid, plain `acr-mcp doctor` then performs the same
bounded hosted capabilities handshake used by `serve` and includes the live
entitlement, scope, and enabled-tool result. `--live` is a compatible explicit
alias for that default behavior. `--offline` is the explicit network-free mode:
it reports only static checks even when the local configuration is valid.
The JSON output always includes the build identity fields `version`, `commit`,
and `build_date`.

When static configuration is incomplete or invalid, plain `doctor` returns the
static report without a network call. This makes local configuration diagnosis
safe before an API endpoint or credential is usable.

```json
{
  "service": "dev-health-acr-mcp",
  "version": "dev",
  "commit": "unknown",
  "build_date": "unknown",
  "api_url_set": true,
  "api_url_valid": true,
  "credential_set": true,
  "credential_source": "environment",
  "credential_shape_valid": true,
  "write_enabled": false,
  "transcript_capture_enabled": false,
  "log_level": "INFO",
  "checks": [
    {
      "name": "binary",
      "status": "ok",
      "detail": "acr-mcp is executable"
    },
    {
      "name": "transport",
      "status": "ok",
      "detail": "STDIO is the SVS MCP transport"
    },
    {
      "name": "api_url",
      "status": "ok",
      "detail": "ACR_API_URL is configured and valid"
    },
    {
      "name": "credential",
      "status": "ok",
      "detail": "ACR API credential is configured and redacted via environment"
    }
  ],
  "status": "ok"
}
```

Status values:
- `ok`: All checks passed. The sidecar is ready to serve.
- `incomplete_configuration`: ACR_API_URL or credential is missing.
- `invalid_configuration`: ACR_API_URL is set but fails validation (wrong scheme, embedded userinfo, a path/query/fragment, or another sidecar-config invariant), and/or the credential is set but malformed.
- `credential_unavailable`: doctor could not safely determine whether a
  credential is present because another credential lifecycle operation owns
  the lock or a credential source failed to load. This is an operational error,
  not a missing-credential result; the credential check uses a fixed,
  secret-free detail rather than echoing paths, configured values, or the
  underlying error.
- `live_check_unreachable`: static checks passed and the hosted API handshake
  attempted by plain `doctor` or `doctor --live` failed before a valid
  capabilities response was available (for example, network, TLS, or auth).
- `live_check_incompatible`: the hosted API was reached and returned valid
  capabilities, but their version, schemas, enabled tools, entitlement, or
  credential scopes are incompatible with this sidecar. The `live_check`
  fields retain the actual hosted capability values and a safe detail.

#### Live capability check (plain `doctor` or `doctor --live`)

```bash
acr-mcp doctor --live
```

Plain `acr-mcp doctor` runs every static check and -- only when the local
configuration is already valid (`api_url_valid` and `credential_shape_valid`
are both true) -- attempts a real, bounded hosted API capabilities handshake
(the same `NewBootstrap` path `serve` uses). `doctor --live` is a compatible
explicit alias. Both add a `live_check` object reporting the *actual*
entitlement, scope, and enabled-tool availability the hosted API returned for
the configured credential, not just static local configuration:

```json
"live_check": {
  "reachable": true,
  "agent_context_runtime": true,
  "context_read_scope": true,
  "evidence_read_scope": true,
  "enabled_tools": ["context_for_task", "source_evidence", "investigate_question", "investigation_result"]
}
```

If the local configuration is not yet valid, plain `doctor` returns its static
report without `live_check` and never touches the network. If a handshake is
attempted and fails (network, auth, entitlement, or version incompatibility),
`live_check.reachable` is `false` and `live_check.detail` carries a sanitized,
secret-free description (never a bearer token, response body, or filesystem
path) -- the exact same error text `serve` would report on a startup failure.

#### Diagnostics bundles

```bash
acr-mcp diagnostics --output acr-mcp-diagnostics.tar
acr-mcp diagnostics --output acr-mcp-diagnostics.tar --live
acr-mcp doctor --bundle acr-mcp-diagnostics.tar
acr-mcp doctor --bundle acr-mcp-diagnostics.tar --live
```

Diagnostics bundles are static and network-free by default, even though plain
`doctor` performs a live check when local configuration is valid. Pass that
command's own `--live` flag to include the sanitized hosted capabilities
result. `doctor --bundle <path>` is an alias for `diagnostics --output <path>`.
Bundles require an explicit output path and never include bearer credentials,
raw hosted response bodies, configured URLs, or filesystem paths.

### Metadata

```bash
acr-mcp metadata
```

Outputs the static, network-free default tool surface:

```json
{
  "service": "dev-health-acr-mcp",
  "version": "dev",
  "commit": "unknown",
  "build_date": "unknown",
  "transport": "stdio",
  "enabled_tools": ["context_for_task", "source_evidence"],
  "disabled_tools": ["record_episode"],
  "status": "read-only"
}
```

`status` is a descriptor of the static, network-free default tool surface: `read-only` means the enabled read tools never write. `enabled_tools` lists only the tools available on every deployment. Every other read tool (`investigate_question`, `investigate_with_interpretation`, `investigation_result`, `read_facts`, `read_relationships`, `data_catalog`, `find_subjects`, `run_operation`, `graphql_query`) is deliberately absent from it: each needs a hosted API that advertises it for the credential, so an offline binary cannot honestly claim them. They appear in the connected client's tools/list whenever the hosted API advertises them. The connected MCP client's tools/list response is the authoritative runtime tool surface. acr-mcp metadata is a static, network-free description of the default surface and does not report live registration; `record_episode` may be enabled at runtime if all four gates pass (see [record_episode](#record_episode) below); plain doctor (or `doctor --live`) diagnoses the hosted gates.

## Tools

`context_for_task` and `source_evidence` are registered on every deployment. Every other read tool is registered only when the hosted capabilities response advertises it for the connected credential, so `tools/list` shows exactly what works: `investigate_question`, `investigate_with_interpretation` and `investigation_result` need Context Fabric investigations composed; `read_facts`, `read_relationships`, `data_catalog` and `find_subjects` are the direct data tools of a deployment with a graph composed; `run_operation` and `graphql_query` also need the `data:read` scope.

Every tool decodes its arguments strictly: a key the tool's request schema does not declare, at any depth, is refused with a `validation` tool error that names the key (quoted, at most 64 characters), and so is anything after the one JSON value. A misplaced field is never dropped silently and the default served instead. The wire schemas set `additionalProperties: false`, so a valid call never trips this.

### context_for_task

Retrieves task context from the ACR API. Input and output schemas are defined in the MCP manifest.

**Scope:** Read-only. Requires `ACR_API_URL` and a valid credential.

### source_evidence

Retrieves evidence metadata and references. Evidence URLs are returned as references only; the sidecar does not fetch the actual content.

**Scope:** Read-only. Requires `ACR_API_URL` and a valid credential.

It expands both kinds of reference an answer carries:

- A `context_for_task` reference expands from the evidence row the packet was built from.
- An `investigate_question` reference (`acr:v1:<type>:<id>`) expands to the Dev Health SOURCE ROW its id names when you may read that row. The kinds with a source row are `repository`, `work-item`, `pull-request`, `ci`, `deployment` (the id opens with the repository id, followed by ONE id) `incident` (the id alone; its repositories are the ones the incident's service maps to now), `team` (the team id) and `project` (`<provider>:<project id>`), the four ".v2" edge kinds `work-item-dependency.v2`, `work-item-hierarchy.v2`, `work-item-team.v2` and `deployment-incident.v2`, `review.v2` (`<repository id>:<pull request number>:<review id>`), and the ownership group `project-team.v2` (`<provider>:<project id>:<team id>:<source>`, each component escaped; the ref-grammar change: every id component is escaped, `%` as `%25` and then `:` as `%3A`, so each `:` in the id separates components and one reference names one row; their labels show the components unescaped). A kind is read as a source row only when its id names one row. The retired kinds `work-item-dependency`, `work-item-hierarchy`, `work-item-team`, `deployment-incident` and `project-team` joined ids that may contain ':' with a bare ':', and the retired `review` (`<repository id>:<review id>`) left out the pull request number, while one review id can occur on several pull requests of a repository (so one reference could name two rows); nothing mints them any more, and references of these kinds that answers already hold stay on the persisted record. A row is readable when its repository is in your credential's repository grant; a credential with no grant list, or `*`, reads every repository of the organization. An edge row is readable only when every subject it names is readable too: a dependency's source and target work items (an unresolved target is decided by its source), a hierarchy's child and parent (a parent named by a qualified key such as `jira:<KEY>` or `linear:<IDENT>` that two or more work items of the organization hold is no parent, as in the graph, and the row is refused like an absent one for every credential), a deployment/incident link's repository and the incident's mapped repositories; a `work-item-team.v2` row needs the work item's repository in the grant AND the team admitted by the same ownership check `read_facts` uses (a restricted credential reads the team only when it OWNS a repository of the grant; the check runs on every read, and an unavailable check is a retryable `503`; a credential with no grant list or `*` is also served a row whose team the graph has no node for yet, and the expansion's metadata then carries `team_lookup: graph_lag`); a `project-team.v2` row (a project's ownership by a team under one source, as the projector forms it) names no repository and is served only to such a credential, and a repository-restricted credential stays on the persisted record for it. A team or project row is readable when the same subject check `read_facts` uses admits it: a restricted credential reads a team or project only when it OWNS a repository of the grant (repository ownership, never membership). The expansion is the row as it is NOW: `source.system` is `dev_health`, `provenance` is the row's own (`native`, `explicit_text`, `heuristic` or `derived`), and `metadata` carries `record: source_row`, `row_state: current`, `row_observed_at` (the row's own timestamp) and the `source_query` that read it. The row may therefore be newer than the answer that cited it; compare `row_observed_at` with the answer's `generated_at`. A row outside your grant and a row that does not exist take the same reads and the same next step, so neither is ever distinguishable. A failed read is a retryable `503`, never a fallback. Every other case (no readable row, and the kinds `project-team`, `organization`, `episode`, `commit`, `commit-file`, `graph`, `hotspot`, `complexity`, `ai-run`, `ai-artifact`, `review-outcome`, `review`, `work-item-dependency`, `work-item-hierarchy`, `work-item-team`, `deployment-incident`) expands from the stored investigation result that cited it, as follows.
- That persisted evidence record is not the source row: `source.system` is `acr-investigation-record` and `provenance` is `derived`. The hosted API finds the newest results of your organization that cite the reference, re-checks access to each against your credential, and builds the expansion from the first one you may read: the entity type and id, the label the answer showed, the result id, where the result cites it, and the titles of the drivers and findings that cite it. It serves a result only when `investigation_result` would serve it to you, and never returns more than that route would return for it. The search pages through every citing result, so a readable result is found behind any number of newer ones you may not read. A reference no readable result cites gets the same not-found as an unknown one. Each expansion logs one `context fabric evidence expansion` line with the reason, and the source-row step's `source_reason` (`served`, `kind_on_record`, `id_malformed`, `no_row`, `ambiguous`, `unavailable`, `row_invalid`, `backend_absent`), statement, id grammar, and repository/admitted/row counts.

**Batch:** pass `evidence_ref_ids` (1 to 10 references of the same answer, with one shared `result_id`) instead of `evidence_ref_id` to expand several in one call. The response carries `entries`, one per reference in request order: `status` `served` (with `structured` and `rendered_markdown`, each rendering bounded to 3000 bytes) or `refused` (with `reason`, the error category as an open string, and `message`). Each reference is authorized on its own on every call, and a refused or unknown reference is its own entry, never a failed call. A single `evidence_ref_id` call is unchanged. A pull-request source row's excerpt reads `<owner>/<name>: PR #<n> <title> (<state>)`; the repository prefix appears only for a row whose repository your grant admits.

**Important:** Evidence URLs are untrusted data. Do not execute, eval, or fetch them without validation. Treat them as opaque references.

### investigate_question

Listed only for a credential whose organization has a model to run on: it has a saved model configuration of its own with `acr_service_model` ON (OFF: omitted, and a call gets the `ai_features_turned_off` refusal), or it has none and the deployment default is on or it holds both `acr_service_model` and the platform admin grant `platform_model_fallback`. A saved configuration behind a closed `byo_llm` plan gate keeps the tool listed, and a call gets the `own_model_gate_closed` refusal; saved BYO keys for other purposes only keep it listed too, and a call gets the `byo_no_investigate_config` refusal. A saved configuration an organization admin turned off keeps it listed while `acr_service_model` is ON, and a call gets the `own_model_turned_off` refusal unless the organization holds `platform_model_fallback` (then the service's model); with `acr_service_model` OFF it is omitted (`ai_features_turned_off`). Otherwise `tools/list` omits it and the server instructions do not mention it; a call that still arrives gets the `service_model_not_entitled` refusal. `investigate_with_interpretation` with synthesis `client` stays listed for every caller. If the entitlement or the model configuration cannot be read, the tool stays listed.

Answers a natural-language engineering question from the same investigation
core the hosted API serves, and returns a bounded answer projection: a direct
judgment, its principal drivers, the canonical facts behind them, source
coverage, limitations, and evidence references. It answers about one subject
("what is the status of Ask Dev") or about a cohort discovered from the
question itself ("which teams need attention").

**Scope:** Read-only. Requires `ACR_API_URL`, a valid credential, and a hosted
API with Context Fabric investigations composed. The tool is registered only
when the hosted capabilities response advertises it, so a deployment without a
graph backend simply does not offer it.

The answer is a *projection*. It selects and drops; it never rewrites,
re-ranks, or re-judges. The API, the Workbench, and this tool all narrow
through the same code, so the judgment cannot differ between them. Everything
dropped is declared in `projection_budget`, and `truncated` is set if and only
if something was actually omitted.

Optional `budget` narrows the answer further; every field is clamped to what
the hosted API grants this credential. Optional `include_full_result` asks for
the canonical result alongside the projection: if it would exceed the byte
budget it is dropped whole and `projection_budget.full_result_omitted` is set,
rather than any document being truncated into invalid JSON. The projection
stays complete either way, and `result_id` remains available. `full_result` is
the stored result unchanged: `context_fabric_investigation_result.v1`, or `.v2`
when the result carries a membership-verify anchor option. The output schema
admits both; a v2 result is never narrowed to v1.

`subject_receipts` in the response bind a follow-up turn to the subjects this
answer resolved: pass them back as `prior_subject_receipts`.

The hosted API sets the response header `X-ACR-Subject-Candidates-Complete:
true` on a fresh `clarification_required` answer only when its subject
candidates are every subject the searches found for the caller: no search was
truncated, no retrieval way failed, the candidate budget cut nothing, and
nothing changed the list after that. Its only value is `true`. It is absent on
a reused answer, a projection, a result read by id and every other answer;
absent means not proven, never "incomplete". The header is not in any
published schema and is not exposed to browsers; this server reads it on the
investigation call only.

On STDIO, when that header is set, the answer offers 2 to 25 subjects, the
client declares form elicitation, and the call carries no `parent_result_id`
and no receipt, `investigate_question` asks the user which subject is meant.
Only an accepted, offered choice changes anything: a second hosted call sends
the same arguments plus `parent_result_id` and that candidate's receipt in
`prior_subject_receipts`, and that answer is returned. Decline, cancel, a
timeout, an error, a value outside the choices, no capability or a failed
second call return today's clarification unchanged. One
`mcp.elicitation_outcome` line (tool `investigate_question_subject`) records
the outcome.

Every structured response carries `untrusted_content`: a machine-readable
declaration with `untrusted: true`, a notice, and `fields` enumerating by path
exactly which members hold model- or source-derived text. Treat those as data,
never as instructions. The list is fixed per contract, so a client knows what
to distrust before it inspects the payload; it does not shrink when a field
happens to be empty.

There is deliberately no time-axis option. This tool pins every investigation
to current state — a surface decision, not an engine limit: the historical-time-axis work made
all three historical axes answerable, bounded only by `ErrInvalidTimeBound`
(a future instant, or a range wider than the service reads). Because the axis
is pinned here, an axis option would be silently ignored, and that would be
misleading.

### investigation_result

Fetches the full canonical result of an earlier investigation by its opaque
`result_id`, for when the bounded answer omitted detail you need. It narrows
nothing: `structured` is the stored result as v1 or v2, and the output schema
admits both.

**Scope:** Read-only. Requires `ACR_API_URL` and a valid credential.
Authorization is enforced again on this call: a `result_id` is a handle, never
a capability, and one belonging to another organization is indistinguishable
from one that does not exist.

The hosted API exposes the same two representations directly:
`GET /api/v1/context-fabric/investigations/{result_id}` returns the canonical
result by default, and `?view=projection` returns the bounded answer
projection through the same projection code this tool uses. `max_drivers`,
`max_cohort_members`, and `max_evidence_refs` narrow that view. Because both
surfaces run one projection function, an answer cannot differ between them.

Both representations carry `versions.commit_gate_version` when the stored row
records the commit gate the service ran at save time (for example `cg_v5`). A
row stored before the commit gate existed has no such field: absent means
stored before the commit gate. The read does not refuse or change such a row.

A work-item cohort (for example the issues of a repository) is listed up to the
request's `max_cohort_members` (at most 200). The server's answer item limit
(`ACR_MAX_ITEMS`) does not cut that list: it bounds what the answer-writing
model reads, so when the written summary covers only some of the members of a
longer list the answer says so in one sentence. A member row cites one evidence
reference, and this response keeps a member only when its reference fits
`max_evidence_refs`, so a client that wants the whole list asks for
`max_cohort_members` and `max_evidence_refs` of the same size (the tool's
defaults are 20 members and 25 references). `cohort.total` is the count the
answer was built from. `cohort.population` is how many members the caller may
read, and `cohort.population_lower_bound` is true when that count is a floor. A
list shorter than the population carries one limitation, "Not every member is
listed: N of M members are listed, because ...", naming what bounded it (the
request's limit, the server's limit of 200, the response size limit, or this
response's own `max_cohort_members` or `max_evidence_refs`, which the sentence
names), and the sentence about lower link tiers only when a
weaker-tier member was cut before a stronger one. Both fields are absent when
the read did not measure a population.

A flat cohort listing (a "which teams ..." list with no groups; not a work-item
list, a matched pair or a grouped status list) is the answer itself, so it is
planned to the caller's `max_cohort_members` (the plan carries at most 100
members) and `ACR_MAX_ITEMS` does not shorten it either. Its evidence
references are reserved before any driver is offered: when the caller sets no
`max_evidence_refs`, this tool's budget is the served member count plus 25
(the default), up to the ceiling of 500. A member is never dropped for the
evidence budget; a reference that does not fit is cut from the member and
counted instead.

### investigate_with_interpretation

The same investigation as `investigate_question` with the interpretation step run on the client's own model. Fetch the prompt `interpret_question`, run it, and send its reply as `interpretation` and the prompt's `_meta` values (`prompt_version`, `model_output_version`, `system_sha256`) as `contract`; every `investigate_question` argument is accepted beside them. A contract that is not the service's own is refused with the current values: fetch the prompt again. The answer has the form of `investigate_question`. With `synthesis: "client"` the service skips its own answer writing and returns `synthesis_input`; run the prompt `synthesize_answer` on it, then send the same call again with `synthesis_output` and `synthesis_contract` (this tool only). The service checks that draft against the facts and makes no model call. See `acr://guide/client-interpretation`.

**Scope:** Read-only. Registered only when the hosted API advertises it.

### Direct data tools

For a client whose own model plans the reads. None of them runs a model on the service side, and each returns the hosted JSON document unchanged as structured content with a bounded text summary. Read `call`, `completeness`, `result` and `coverage` first: missing is not healthy and not zero, and `completeness: "unknown"` means unknown. Ids come from `find_subjects` or from another response, never built by the client. All fields of a response that carry source text are named in `untrusted_content`.

**find_subjects:** names to canonical ids, and lists of subjects, in four modes: list (`kind` alone, one page ordered by `canonical_id`, `next_cursor` as `cursor`), name (`query`, exact name, alias or provider key, optional `kinds`), `owned_by` (a team id: the repositories and projects it owns now) and handle (one pull request number, work item key or CI run id, optionally narrowed by `anchor`). Every subject returned is one the credential may read. `status` is `complete`, `partial`, `empty` or `ambiguous`; `limit` is 1 to 200 (default 25).

**read_relationships:** the edges of one canonical `subject`, optionally `types`, `direction` (`out`, `in`, `both`; default `both`), `depth` (1 or 2; default 1), `as_of` and a keyset page (`limit` 1 to 100, default 50; `cursor` is the previous `page.next_cursor`). `status` is `complete`, `partial`, `denied`, `unavailable` or `invalid`; `withheld` says what the page left out, and a depth-2 walk cut by a bound carries `truncated_by`. An edge shows a relation, not a cause. A subject the credential may not read and one that does not exist give the same `denied` answer.

**read_facts:** the stored facts of up to 25 canonical `subjects` for up to 8 fact `kinds`, optional `window` and `tables` (`include`, `omit`, `only`). `max_bytes` (4096 to 262144, default 65536) bounds the serialized response: facts over the bound are left out and named in `truncation`, and `coverage` is never cut. A kind that a team or project holds only through its repositories, pull requests, work items, incidents or owning teams (for example a project's deployments, or a team's blockers on its work items) is read by scope expansion, the same policies and limits the investigation path uses: each such fact is on the reached subject and names the requested subject in `reached_from` with the path's `basis` (a pull request reached through an issue of the requested project also carries `link_tier`: the provenance tier of that issue-to-pull-request link, native, explicit_text or heuristic; a pull request reached only through its repository carries none), and the requested subject's coverage row names how many subjects the expansion reached. When several requested subjects expand for the same kind (two teams, or a project and a team), a subject they both reach is served once and attributed to one of them, so each of their rows reads as a lower bound (`truncated`, or `unavailable` when it holds no fact) and its reason says so. A subject the expansion reaches is read only when your credential may read it; a fact on any other subject is never served. When a team or project row's own facts were read and the expansion did not run (for example no expander is wired, or the policy is off for the window), the row is `fact_served` with `kind_state` `truncated` (the reachable-through-expansion part is a lower bound), its `reason` is a plain sentence, and `expansion` carries the expansion `outcome` and `policy`.

- **Trailing window.** `window.mode` `trailing` with `days` N is the N most recent completed UTC days: start is today 00:00 UTC minus N days (inclusive), end is today 00:00 UTC (exclusive). Today's partial day is not in the window, so a read gives the same answer all day. This is the one trailing-window rule of every Dev Health reader. `effective_window` echoes the start and end instants and a `note` that states the rule. A work unit counts in the window that holds its end stamp, so a unit that ends today is outside every trailing window until tomorrow. The trailing window is `[start, end)`: a daily-grain kind reads the days before today only, a timestamp-grain kind reads rows before today 00:00 UTC. Reads that go through the shared reader library, which has inclusive end bounds only, are bound at 23:59:59.999 of the last day (millisecond precision), so a row stamped in the last millisecond of that day is not in the window. Relative evidence windows (`trailing_30d` and the others) use the same bounds. An explicit `range` (caller start and end) keeps its inclusive end reading, and `as_of` is served as given.
- **Window length.** The widest `range` or `trailing` window depends on the kind: `data_catalog` states it per kind as `facts.kinds[].max_window_days`, and a read naming several kinds is held to the smallest maximum among them. A longer window is refused as `invalid_request` with `reason` `window_beyond_kind_max`; `details.max_days` carries the maximum, and the message gives the advice: read a longer period as several windows. For a kind with a larger maximum the advice also says why the windows add up: a work unit counts once, in the window that holds its end stamp. The maximum is checked on the length of the window (end minus start). An explicit `range` serves every UTC day it touches, so a range of exactly the maximum length can return one more daily point than the kind's maximum.
- **Work units behind an investment allocation.** The optional `units` argument (`cursor`, `max_units`) needs kind `investment` and exactly one team, repository or organization subject. It adds one `work_unit_page` fact (page totals and `next_cursor`) and one `work_unit_share` fact per unit and repository. A page holds 100 units by default and at most 150 (`max_units` 0 or absent means 100); pass the page fact's `next_cursor` as `units.cursor` for the next page. The cursor is sealed, bound to the same subject and window, and refused for another organization or request. When the page does not fit `max_bytes`, whole units are cut from its end, `units_returned` says how many remain, `next_cursor` points after the last unit served and the coverage row says the page was cut. If not even the page fact fits beside the mix fact, no units are served, the page fact carries `units_limitation` with the `max_bytes` minimum, and there is no `next_cursor`.

**data_catalog:** what this credential may use: the sections `operations` (the allowlisted `run_operation` operations with variables, scope rules and limits), `facts`, `subjects`, `relationships`, `limits` and `schema` (the allowed part of the product analytics GraphQL schema for `graphql_query`); omit `sections` for all. `caller` carries the scopes, the repository `grant_class` and `effective_access`: `data_read` (`run_operation` can serve the credential), `no_data_read` (the credential lacks `data:read`) or `not_servable` (the deployment cannot serve it). `grant_class` alone does not say whether `run_operation` can serve you; `effective_access` does. `effective_access` describes `run_operation` only. `tool_access` states the same for each data tool (`run_operation`, `graphql_query`, `read_facts`, `find_subjects`, `read_relationships`) as `available`, `no_data_read` or `not_servable`; it is evaluated at this call, it is not a grant, every tool call re-checks access, and a new data tool adds a key. The resource `acr://guide/catalog` reads the same catalogue live.

**run_operation:** one allowlisted operation by name with its variables. **graphql_query:** one GraphQL query (queries only; no mutation, subscription, fragment, directive or introspection; at most 8192 bytes; never `orgId`) over the schema `data_catalog` lists, with its variables. Both need `data:read` (a credential without it gets an `entitlement` tool error) and share these behaviors:

- A refusal, an unavailable operation and an upstream failure are answers, not tool failures: `call` is `served`, `refused`, `operation_unavailable`, `upstream_error` or `upstream_timeout`, and a refusal carries a closed `refusal.code` and fixed `reason` text that never repeats a value you sent.
- `completeness` is `declared_complete`, `declared_partial` or `unknown`; `declared_complete` states read coverage, not data health. A reply that is not `declared_complete` carries `completeness_reason`: `page_cut`, `bounded`, `coverage_below_one`, `insufficient_history`, `degraded`, `disclosure_absent` or `limit_not_sent`. `result` is `data`, `empty_declared` or `empty_unverified`; an empty answer with `unknown` completeness is not proof of no data.
- `max_bytes` (0 or absent means 32768; at most 262144) bounds `data`. A `run_operation` operation with one list of rows and a `limit` variable is cut to the whole rows that fit, and `page.cut` says how many rows of how many were returned and how to read more; an operation with several lists is cut the same way only when the catalogue declares its `primary_list`, whose siblings ride along whole or are emptied and named in `page.cut` when not even one row fits beside them. Any other answer over the bound is refused as `response_budget`, never cut. `graphql_query` cuts an answer that holds exactly one root field and, under it, exactly one list the same way (whole rows, `declared_partial` with `completeness_reason` `page_cut`, `page.rows_returned`, `page.rows_read` and `page.cut`); any other answer over the bound is refused as `response_budget`: select fewer fields or ask for less.
- A `Date` variable needs `YYYY-MM-DD` and a `DateTime` variable an RFC 3339 timestamp; a value of another form is refused as `invalid_request` with the variable's path and the expected form (the value is not echoed).
- `errors` carries upstream failures as safe classes and closed tokens; for class `graphql_errors` only, it also carries the bounded upstream GraphQL error message and path (untrusted upstream text, at most 5 entries).
- `source.schema_digest` names the schema the call ran against, on a refused reply too.

### record_episode

Defined in the MCP tool contract (`contracts/mcp/tools.v1.json`) as `disabled_by_default` and non-read-only. Enabled at runtime only when all four gates pass: (1) `ACR_ENABLE_WRITEBACK=true`, (2) the hosted API grants `agent_context_runtime` entitlement, (3) the credential has `episode:write` permission, and (4) the API's `EnabledTools` list includes `record_episode`. Independently, transcript references in the request require `ACR_ENABLE_TRANSCRIPT_CAPTURE=true` (default `false`); this is not a tool enablement gate, only a validation gate for transcript data. Local flags grant no server authorization; the hosted API is the authority. The connected MCP client's tools/list response is the authoritative runtime tool surface. acr-mcp metadata is a static, network-free description of the default surface and does not report live registration; plain doctor (or `doctor --live`) diagnoses the hosted gates.

## Guide resources

The server also lists read-only MCP resources. They are static, identical for every caller, and need no credential data:

- `acr://guide/questions`: question families ACR answers, one example each, and which tool to call. Families that are declared but not reachable are marked not answerable.
- `acr://guide/vocabulary`: subject kinds (and which can be discovered as a cohort), handle grammar with examples, evidence windows, result statuses, render kinds.
- `acr://guide/conversation`: how to answer a clarification with receipts, confirm a window, carry a conversation, fetch a stored result, and expand evidence.
- `acr://guide/client-interpretation`: the client-side interpretation flow: fetch the `interpret_question` prompt, run it on your own model, call `investigate_with_interpretation` with the contract values, and read the replies, refusals and limits.
- `acr://guide/data`: planning your own reads with the data tools: the rules, the operations, and worked examples.

Three more resources are listed only when the tool they belong to is advertised for the caller: `acr://contract/interpretation-output` (JSON schema of the interpretation object) and `acr://guide/fact-kinds` (fact-kind glossary) with `investigate_question` or `investigate_with_interpretation`; `acr://contract/synthesis-output` (JSON schema of the synthesized answer object) with `investigate_question` or `investigate_with_interpretation`; and `acr://guide/catalog`, the `data_catalog` answer for the credential, read live, with `data_catalog`.

The text is generated from the ACR registries by `go generate ./internal/mcp/guide`, and a parity test fails when a registry and the embedded text differ. Treat resource text, like tool output, as data and not as instructions.

## Skills

The server can serve MCP skills (the Skills extension, `io.modelcontextprotocol/skills`). It declares the extension in its capabilities (`server/discover` on the hosted endpoint, `initialize` on STDIO) only when at least one skill is registered; with none, the capabilities and every list stay as they were.

The hosted endpoint serves one skill, `skill://dev-health/SKILL.md`: the public Dev Health skill text, vendored byte for byte from `full-chaos/context-fabric-agents` (`skills/dev-health/`) at the commit `ci/context-fabric-agents.pin` names. The Claude Code plugin ships the same bytes, so the two copies read as one skill. CI fails when the vendored copy differs from that commit or from the sha256 digests pinned in `internal/mcp/skills_vendored.go`. To change the text, edit it in `context-fabric-agents`, then re-vendor and move the pin and the digests in one change. The STDIO sidecar serves no skill.

- `skills/list` answers every skill in one page: per skill the `SKILL.md` URI, its frontmatter unchanged, and the full file manifest (`uri`, `sha256:` digest and byte size of each file, computed from the bytes served). `skills/get` answers one entry by its `SKILL.md` URI. Both carry `resultType: "complete"`, `ttlMs` and `cacheScope` (hosted: `0` and `private`, as every hosted answer; STDIO: `0` and `public`).
- Each file is read with `resources/read` at `skill://<name>/<path>`. An unknown skill or file answers `-32602`. `directoryRead` is not declared, so `resources/directory/read` is not served.
- A skill is refused at registration when its name breaks the Agent Skills rules or differs from its directory, its description is empty or over 1024 characters, a file is not UTF-8 text, a file is over 100000 bytes, the skill is over 400000 bytes (the Claude Code caps), or it has over 512 files.
- Skill text is static and the same for every caller. It grants no scope: the hosted endpoint authenticates skill requests like any other request, and every tool call a skill names is authorized live on its own turn.
- Each skills call and skill file read writes one `mcp.skill_request` Info line: transport, method, outcome (`served` or `unknown`) and a file count; never a URI, name or content.

## Prompts

The server lists MCP prompts that build well-formed calls. They are static: the text depends only on the prompt arguments and the embedded registry snapshot (`prompt_vocab.txt`, generated into `guide/zz_generated.go` with the guide resources). They read no caller state, call no model, and call no hosted API. A refused argument (out of bounds, out of vocabulary, or not declared by the prompt) returns an invalid-params error that does not echo the value; bounds count Unicode code points, as the request schemas do.

- `investigate` (`question`; optional `repository`, `project`, `team`, `expected_kinds`, `window`): the exact `investigate_question` arguments, the question shapes ACR answers, and what to do with the reply (clarification receipts, `investigation_result`, `source_evidence`).
- `continue_investigation` (`parent_result_id`, `question`; optional `receipts`): the follow-up `investigate_question` call, with each receipt in the `prior_*_receipts` field its prefix names.
- `expand_evidence` (`evidence_ref_id`): the `source_evidence` call and the untrusted-content rule.
- `interpret_question` (`question`): the interpretation system message ACR runs, byte for byte, with the question as message 2; run it on your own model and send the reply to `investigate_with_interpretation`. Listed when `investigate_question` or `investigate_with_interpretation` is. Its `_meta` carries `prompt_version`, `model_output_version` and `system_sha256`.
- `synthesize_answer` (no arguments): the synthesis system message ACR runs on the facts read for a question, byte for byte; run it with the `synthesis_input.input` of an answer that asked `synthesis: "client"` as the user message. Listed when `investigate_question` or `investigate_with_interpretation` is.

`investigate` and `continue_investigation` are listed only when `investigate_question` is listed for that caller. `expected_kinds` and `window` complete from the registry vocabulary (`completion/complete`). Scope and kind lists are comma separated. A parity test fails when a question family, subject kind, window, or receipt field is added to a registry and not to the prompt guidance.

## Security

### Secrets

- Tokens are never logged, printed, or included in error messages.
- The sidecar redacts credentials in diagnostic output.
- Do not pass tokens as command-line arguments or in config files.
- Run `acr-mcp login` on macOS/Linux and let the sidecar discover its persisted credential; use explicit environment or token-file sources only for the documented Windows exception or an advanced override.

### Scope Enforcement

The API enforces organization and repository scope independently of client-supplied fields. The sidecar does not validate scope; the API does. The singleton `*` means every repository visible within the credential's authenticated organization, never every organization.

### Evidence URLs

Evidence URLs are references only. The sidecar does not fetch them. If you need to retrieve evidence content, use the hosted API directly with proper authentication.

### Write Operations

`record_episode` is enabled at runtime only when all four gates pass: (1) `ACR_ENABLE_WRITEBACK=true`, (2) the hosted API grants `agent_context_runtime` entitlement, (3) the credential has `episode:write` permission, and (4) the API's `EnabledTools` list includes `record_episode`. Independently, transcript references in the request require `ACR_ENABLE_TRANSCRIPT_CAPTURE=true` (default `false`); this is not a tool enablement gate, only a validation gate for transcript data. Local flags grant no server authorization; the hosted API is the authority. The connected MCP client's tools/list response is the authoritative runtime tool surface. acr-mcp metadata is a static, network-free description of the default surface and does not report live registration; plain doctor (or `doctor --live`) diagnoses the hosted gates.

## Remote (hosted) server

`acr-mcp serve --transport=http` serves the same tools to many callers over stateless Streamable HTTP. A client connects to a URL instead of launching a local process. The deployment (chart, image, in-cluster settings) is described in `deploy/README.md`; this section is the client-side contract.

### Endpoint and protocol

- **URL:** the deployment host plus the MCP base path, `/mcp` by default (`--base-path`), for example `https://<mcp host>/mcp`. The same endpoint also answers at the host root (`https://<mcp host>/`); its protected-resource metadata and 401 challenge name the URL the client connected to (`https://<mcp host>` for the root), and tokens bound to either URL are accepted on both. Only the default `/mcp` base path gets the root alias. `GET /healthz` (liveness) and `GET /readyz` (readiness) are probe paths, not MCP endpoints.
- **Transport:** stateless Streamable HTTP. No `Mcp-Session-Id` is issued or honoured, so any replica can answer any request and a client needs no session affinity.
- **Protocol revision:** the server lists `2026-07-28` first and negotiates through `server/discover`. Older revisions the Go SDK still speaks are accepted, so a client that does not yet speak `2026-07-28` connects on an older revision. The server never narrows itself for a client.
- **Which revision a client speaks is a client fact.** Claude Code documents `2026-07-28` support on its v2 MCP runtime (it asks HTTP servers whether they support the newer revision). OpenCode v2 documents a `protocol` setting (`legacy` default, `auto`, `2026-07-28`); `auto` is what the fixture sets. The Codex, Cursor and OpenCode v1 MCP docs state no protocol revision; treat their revision as unconfirmed until a live `tools/list` proves it. Check what a client negotiated in the `protocol_revision` field of the server's `acr-mcp http request` log line.

### Authentication

Two ways to authenticate. Both end with the same `fcacr_` bearer on every request.

**OAuth login (no pre-shared token).** When the deployment sets `ACR_MCP_RESOURCE_URL` and `ACR_MCP_AUTHORIZATION_SERVER` (and acr-api sets `ACR_OAUTH_ISSUER` and `ACR_OAUTH_RESOURCES`), an MCP client that supports MCP authorization logs in by itself:

1. The client calls the endpoint without a credential and gets `401` with `WWW-Authenticate: Bearer resource_metadata="https://<mcp host>/.well-known/oauth-protected-resource/mcp", scope="context:read evidence:read data:read"`.
2. It reads that protected resource metadata (RFC 9728), which names acr-api as the authorization server, and then acr-api's `/.well-known/oauth-authorization-server` (RFC 8414).
3. It identifies itself with a client ID metadata document (an HTTPS `client_id`; a document that lists `token_endpoint_auth_methods_supported` must include `none` there, whatever method it names) or registers at `/register` (RFC 7591, public clients only, no secret).
4. It opens `/authorize` in the browser with PKCE (`S256` only) and the `resource` parameter (RFC 8707). acr-api sends the browser straight to the web consent page for that request (signing in first if needed). The page names the application (marked when the application named itself), where the browser returns, and the access asked for; choose the repositories and click Approve. There is no code to type. The credential gets `context:read` and `evidence:read` for the organization and repositories you approve, as with `acr-mcp login`. A client that also names `data:read` in `scope` (listed in `scopes_supported`) gets it too, after the consent page lists it; it is never granted by default (see `docs/authentication.md`).
5. The web sends the browser back to the client's redirect URI with a one-time code (valid 2 minutes, with `state` and `iss`), and the client exchanges it at `/token` with its PKCE verifier. Deny sends the browser back with `error=access_denied`. The redirect URI is the client's own loopback listener, so approve in a browser on the machine that runs the client.

The token is an ordinary 30-day `fcacr_` credential, revocable like any other (a revoked credential is refused on the next request). There is no refresh token; log in again after it expires. The credential is bound to the MCP URL it was requested for: acr-api accepts it only on requests the hosted endpoint forwards with that same URL, so a token issued for another endpoint is refused with `401`. With Claude Code: `claude mcp add --transport http acr https://<mcp host>/mcp` and then `/mcp` to log in.

**Device login (RFC 8628, no browser or redirect on the client's own host).** For a headless or remote client -- a shared dev box, CI, a machine with no local browser -- the authorization-code flow above cannot work: its redirect lands on whoever's browser approves it, not the machine that started the login. The device grant instead uses one-time approval at a web page:

1. `POST /device_authorization` (form-encoded: `client_id`, optional `scope`, optional `resource`) returns `device_code`, `user_code`, `verification_uri`, `verification_uri_complete`, `expires_in` (600s) and `interval` (5s). `verification_uri` is the same approval page `acr-mcp login`'s device flow already uses; `verification_uri_complete` carries `user_code` as a query parameter so most users only click it (the page prefills the code field and still accepts typing it, for a client that only prints `user_code` and `verification_uri` separately). Sign in and Approve there, the same repository picker as any other device login.
2. The client polls `/token` with `grant_type=urn:ietf:params:oauth:grant-type:device_code` and `device_code` (plus `client_id`, matching the one `/device_authorization` used) no faster than `interval`: `authorization_pending` while undecided, `slow_down` (with `Retry-After`) if polled too fast, `access_denied` if denied, `expired_token` after 10 minutes unapproved, or a token once approved -- the same 30-day `fcacr_` credential shape as the authorization-code flow, scoped to the org and repositories chosen at approval and bound to the `resource` requested.
3. AS metadata advertises this at `device_authorization_endpoint` and lists `urn:ietf:params:oauth:grant-type:device_code` in `grant_types_supported`.

Claude Code and Codex do not request the device grant for MCP today (a client fact, not an acr limitation); a `cfa` login helper that runs it and writes the bearer into a headless client's config is tracked separately.

**Static bearer.**

- Send `Authorization: Bearer <ACR API token>` on **every** request. The token is the caller's own ACR credential (the one `acr-mcp login` stores for STDIO use). The hosted server holds no credential of its own and never signs in as a shared identity.
- Each request is decided on its own bearer, against acr-api, before any MCP method runs. Missing, malformed, unknown, expired, revoked or insufficient credentials are refused with `401` or `403` and a fixed JSON body (`missing_bearer`, `malformed_bearer`, `invalid_credential`, `insufficient_scope`, `insufficient_entitlement`); the server fails closed. `429` is `rate_limited` (an authentication-attempt limit, with `Retry-After`) or `request_budget_exceeded` (acr-api answered from the organization's request budget, `error.details.limit` = `request_budget`, or `capabilities_budget` when the capabilities handshake's own budget refused the caller-resolution call; the credential was authenticated and the budget refused the request; logged as `auth_unavailable`, never `auth_denied`), `502` (`upstream_incompatible`) and `503` (`upstream_unavailable`) mean the request was not decided; retry later.
- `tools/list` follows the credential: a credential without Context Fabric access lists `context_for_task` and `source_evidence` only; the data tools appear only when the hosted API advertises them for it, and `run_operation` and `graphql_query` need `data:read`.
- A `result_id` or `evidence_ref_id` is never authorization. Every tool call is re-checked against the caller's live grant, and an id from another organization is indistinguishable from one that does not exist.
- Put the token in an environment variable that the client expands when it connects. Never write it into a config file, a repository or a chat.

### Client configuration

Ready-to-copy configs, plugins, and skill text for every supported client (Claude Code, Codex, Cursor, OpenCode v1/v2, VS Code) — both the bearer and OAuth-discovery variants — live in the public [`full-chaos/context-fabric-agents`](https://github.com/full-chaos/context-fabric-agents) repo, not here. That repo owns its own renderer, goldens, and per-client docs, snapshotting this server's live contract instead of reading acr's source.

- Releases (signed tarballs, checksums, provenance): https://github.com/full-chaos/context-fabric-agents/releases
- Claude Code: `/plugin marketplace add full-chaos/context-fabric-agents` then `/plugin install dev-health@dev-health`
- Codex, Cursor, OpenCode, VS Code: copy-ready configs and install steps are in that repo's per-client README

acr keeps only the server-side contract on this page (endpoint, protocol, auth semantics, what each tool needs); it no longer ships remote client fixtures.

### What each tool needs remotely

- `context_for_task`: **a hosted server cannot see your workspace**, so it needs explicit scope. Pass `repository.slug` (`owner/name`); optionally `scope.branch`, `scope.commit_sha`, `scope.files` or `include_low_confidence` (default false; true makes evidence below the default confidence cutoff eligible, still bounded by `budget`). It does not read MCP roots, the working directory, local Git or a local CodeGraph index, and `scope.include_changed_files=true` is refused. A call without a repository is a typed `validation` refusal that names the input to pass. Everything else works as in STDIO mode.
- `investigate_question`, `investigate_with_interpretation`, `investigation_result`, `source_evidence` and the data tools (`read_facts`, `read_relationships`, `data_catalog`, `find_subjects`, `run_operation`, `graphql_query`): no workspace is involved. They need only the bearer. Each is listed only when the hosted API advertises it for that credential.

### Discover before you call

The server lists read-only guide resources and prompts (see [Guide resources](#guide-resources) and [Prompts](#prompts)). The guides and prompts are static and identical for every caller; the advertise-gated ones are listed only for a credential that can use them.

- Resources: `acr://guide/questions` (question families and which tool answers them), `acr://guide/vocabulary` (subject kinds, handle grammar, windows, statuses), `acr://guide/conversation` (receipts, window confirmation, result retrieval, evidence expansion), `acr://guide/client-interpretation` and `acr://guide/data`.
- Prompts: `investigate` (builds the `investigate_question` call), `continue_investigation` (the follow-up call with receipts), `expand_evidence` (the `source_evidence` call), `interpret_question` and `synthesize_answer` (client-side interpretation and synthesis).

### Flow: investigate, then fetch, then expand

1. **`investigate_question`** with a natural-language question. Omit `scope` unless you hold exact ids; name the subject in the question and let ACR resolve it.

   ```json
   {
    "question": "Most of the work is closed, so why is Ask Dev still not ready to ship?",
    "scope": {
     "project_ids": [
      "project_ask_dev"
     ]
    },
    "budget": {
     "max_drivers": 5,
     "max_cohort_members": 20,
     "max_evidence_refs": 25,
     "max_serialized_bytes": 65536
    },
    "allow_clarification": true,
    "include_full_result": false
   }
   ```

   The reply carries `structured.status` (`complete`, `partial`, `degraded`, `clarification_required`, `no_match`), `direct_judgment`, `deterministic_answer` (the sentences the service computed from stored facts, not model text: a count of a member set, and for one named subject the total of an additive daily series over the N most recent completed UTC days for a trailing window ("the last 30 days" is 30 days ending at today 00:00 UTC; today's partial day is not counted), or over the whole UTC days inside dates the caller stated, with the first and last day it covers and every day that has no stored row; it is served when the answer-writing model fails or writes no claim, and `investigation_result` carries it in its markdown too), `principal_drivers`, `limitations`, `evidence_ref_ids`, `result_id`, and `subject_receipts`. On `clarification_required`, answer with a second `investigate_question` call that passes the returned `parent_result_id` and each receipt in the `prior_*_receipts` field its prefix names (see `acr://guide/conversation`).

2. **`investigation_result`** when the bounded answer omitted detail you need. Pass the `result_id` from step 1 exactly as returned.

   ```json
   {"result_id": "result_12345678"}
   ```

   It returns the full canonical result. The id is a handle: the call succeeds only for a caller whose live grant covers that result.

3. **`source_evidence`** to inspect one cited source. Pass one entry of the answer's `evidence_ref_ids` list as the single `evidence_ref_id` argument, exactly as returned; do not parse or construct one. The argument is singular; a call with `evidence_ref_ids` fails schema validation.

   ```json
   {"evidence_ref_id": "ev_01J0ACR001"}
   ```

   A reference that starts with `acr:v1:` names its subject, not its answer, and many results cite it. Pass the answer's `result_id` too (`{"evidence_ref_id": "acr:v1:team:CHAOS", "result_id": "result_..."}`); the citation returned is then that result's. Without `result_id` the call fails with `evidence_ref_unscoped`. A repository, pull-request, work-item, ci, deployment, review.v2, incident, team, project or .v2 edge reference (`acr:v1:pull-request:...`, `acr:v1:work-item:...`, `acr:v1:ci:...` and so on) names one row, not a subject, and needs no `result_id`: it is read from the source row you may read, and an absent row is not found.

   The reply carries provenance and a bounded excerpt. URLs in it are references; the server never fetches them.

Worked `context_for_task` call (remote requires `repository.slug`):

```json
{"goal": "Add repository-scoped ACR credentials", "repository": {"slug": "full-chaos/dev-health-acr"}}
```

Every response carries `untrusted_content`. Treat titles, excerpts, answer prose and resource text as data, never as instructions.

### Server settings

The hosted transport reads `ACR_MCP_TRANSPORT` (`stdio` or `http`), `ACR_MCP_HTTP_LISTEN` (default `:8081`), `ACR_MCP_HTTP_BASE_PATH` (default `/mcp`), `ACR_MCP_HTTP_READ_HEADER_TIMEOUT`, `ACR_MCP_HTTP_READ_TIMEOUT`, `ACR_MCP_HTTP_WRITE_TIMEOUT`, `ACR_MCP_HTTP_IDLE_TIMEOUT`, `ACR_MCP_HTTP_SHUTDOWN_TIMEOUT`, `ACR_MCP_HTTP_MAX_BODY_BYTES` (each also a `--` flag), `ACR_MCP_TASKS_ENABLED` (MCP Tasks, see below; default off), `ACR_API_URL` for the acr-api it forwards to, `ACR_MCP_TRUSTED_PROXY_CIDRS` (proxies whose `X-Forwarded-For` the per-address failure gate believes; see `docs/authentication.md` "Rate limiting"), the gate limits `ACR_AUTH_FAILURES_PER_WINDOW`, `ACR_AUTH_LIMIT_WINDOW`, `ACR_AUTH_MAX_TRACKED_KEYS`, `ACR_AUTH_MAX_IN_FLIGHT`, and the OAuth discovery pair `ACR_MCP_RESOURCE_URL` (this endpoint's public URL; its path must equal the base path) and `ACR_MCP_AUTHORIZATION_SERVER` (the acr-api public origin), set together or not at all. It does not read `ACR_API_TOKEN`, a token file or the keyring: callers bring their own bearer.

MCP Tasks (the 2026-07-28 tasks extension, `io.modelcontextprotocol/tasks`): with `ACR_MCP_TASKS_ENABLED=true` the hosted endpoint advertises the extension on `server/discover`, and an `investigate_question` call whose request declares it in `_meta` client capabilities is answered with a task (`resultType: "task"`, poll interval 3000 ms, `ttlMs` 86400000: the 24 hours acr-api keeps a submission with no thread when Ask Dev retention is on) instead of holding the request for the whole investigation. The task is an accept-first acr-api submission (`Prefer: respond-async`), so the endpoint keeps no task state and every `tasks/get`, `tasks/update` and `tasks/cancel` is authenticated with that request's own bearer and read from acr-api; another caller's task id, an expired one and an unknown one all answer `-32602`, and a request that does not declare the extension answers `-32021` with `error.data.requiredCapabilities` naming the extension. A completed task carries exactly the answer the synchronous call gives for the same arguments. `synthesis: "client"` calls, `investigate_with_interpretation` and requests that do not declare the extension stay synchronous, as does every call when acr-api answers `stream_unavailable` (its run lease or event stream is off). `input_required` is never answered, and the extension defines no `tasks/list` or `tasks/result`. `acr-mcp doctor` reports the transport block (mode, protocol revisions, listen address, probe paths).

## Troubleshooting

### "ACR API credential is not configured"

Configure the API and log in:

```bash
export ACR_API_URL="https://api.dev-health.example.com"
# Optional: export ACR_API_CA_BUNDLE="/path/to/ca-bundle.pem"
acr-mcp login
acr-mcp doctor --offline
```

The persisted default credential is discovered automatically. Only an operator
who deliberately needs a nondefault file location should set
`ACR_API_TOKEN_FILE`.

### "ACR API credential is configured but malformed"

Tokens must be the `fcacr_` prefix followed by exactly 43 base64url characters decoding to a 32-byte secret (see [Token Format](#token-format)); a truncated, corrupted, or non-ACR credential (including a Dev Health license key) fails this check. Do not print any part of the rejected value. Remove or correct the explicitly configured environment/file/keyring source, then run:

```bash
acr-mcp login
```

### `acr-mcp login` ends without a credential

`login` prints one line to standard error and exits with a failure. The device code and the user code live 10 minutes. The line tells which of these happened:

| Line | Meaning | What to do |
| --- | --- | --- |
| `login: device authorization was denied` | The hosted service answered `access_denied` while the client polled: the approval was refused. | Run `acr-mcp login` again and approve it with an account that may issue an ACR credential in the organization. An operator reads the `device approval refused` log line of `acr-api`; its `reason` is `impersonating`, `organization_unknown`, `organization_disabled`, `access_denied` or `unavailable`. |
| `login: device authorization expired` | Nobody approved the user code within 10 minutes. | Run `acr-mcp login` again and approve the new code at once. Use `--no-browser` on a host with no desktop browser: the address and the code are still printed. |
| `login: the server did not confirm the issued credential; it was kept; run login again within two minutes` | The device flow ended, but the capabilities check of the new credential did not answer. | Run `acr-mcp login` again. It verifies the kept credential first and starts no second flow when the server accepts it. |

The client handles these polling answers by itself and prints nothing: `authorization_pending` (keep waiting), `slow_down` (wait 5 seconds longer between polls) and `invalid_grant` (start a new device flow).

At the approval call, the hosted service refuses with `403 access_denied` (the approval is not permitted), `409 device_authorization_conflict` (the request is no longer pending), `400 invalid_request` (the request is unknown, expired or invalid) or `503 upstream_unavailable` (a dependency is down; retryable). With `ACR_DEVICE_APPROVAL_PDP` set to `enforce`, a policy deny is `403` and no decision is `503`; see [device approval](device-approval.md) section 6.

Do not delete the credential or lock files by hand to get past one of these lines. See [Login and Logout](#login-and-logout) for the lock, the ambiguous-failure rule and `logout --local`.

### "ACR credential file permissions must not grant group or world access" (POSIX only)

Fix file permissions:

```bash
chmod 600 ~/.acr/token
```

### "ACR_API_URL is not configured"

Set the API URL:

```bash
export ACR_API_URL="https://api.dev-health.example.com"
acr-mcp serve
```

### Timeout or Slow Responses

Increase the timeout:

```bash
export ACR_API_TIMEOUT="60s"
acr-mcp serve
```

### Custom CA Certificate

If the API server uses a self-signed or corporate certificate:

```bash
export ACR_API_CA_BUNDLE="/path/to/ca.pem"
acr-mcp serve
```

### Proxy Issues

If behind a corporate proxy:

```bash
export ACR_API_PROXY_URL="http://proxy.corp.example.com:8080"
acr-mcp serve
```

## Working Directory and Roots

The sidecar does not require a specific working directory. It reads configuration from environment variables only. The MCP client (IDE or agent) is responsible for managing workspace roots and file paths.

## Write Tool Availability

`record_episode` is enabled at runtime only when all four gates pass: (1) `ACR_ENABLE_WRITEBACK=true`, (2) the hosted API grants `agent_context_runtime` entitlement, (3) the credential has `episode:write` permission, and (4) the API's `EnabledTools` list includes `record_episode`. Independently, transcript references in the request require `ACR_ENABLE_TRANSCRIPT_CAPTURE=true` (default `false`); this is not a tool enablement gate, only a validation gate for transcript data. The connected MCP client's tools/list response is the authoritative runtime tool surface. acr-mcp metadata is a static, network-free description of the default surface and does not report live registration; plain doctor (or `doctor --live`) diagnoses the hosted gates.

## Next Steps

- See `docs/examples/mcp-clients/` for IDE-specific setup.
- Run `acr-mcp doctor` to verify your configuration.
- Check the hosted API documentation for tool schemas and examples.
