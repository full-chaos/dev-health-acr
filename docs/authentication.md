# ACR client credentials and repository authorization

ACR product entitlement and ACR API authentication are separate controls.

- `agent_context_runtime` answers whether an organization purchased or was granted the product.
- `acr_service_model` (AI features on) and `platform_model_fallback` (a platform admin grant) together let an organization with no model configuration of its own run an investigation on the service's own model. An organization with a saved configuration runs on its own model while `acr_service_model` is ON (ops serves ON for a saved configuration unless the organization's own override says OFF; OFF refuses with `ai_features_turned_off`); a saved configuration an organization admin turned off counts as no usable own model (the service's model only with both flags, else `own_model_turned_off`); a caller that supplies its own interpretation and synthesis is decided on the same rule before any model is bound (the same refusals apply: the gate decides them before the caller's model is read, and a refused turn makes no model call), and with no model configuration and no grant it is served with the deployment model withheld. There is no deployment-wide switch that grants every organization the platform model: `ACR_MCP_SERVICE_MODEL_DEFAULT` was removed and is ignored with one start-up WARN.
- An `fcacr_` credential identifies a machine client and grants explicit repository and operation scopes.
- A Dev Health self-hosted license key is never accepted as an ACR bearer credential.

See [acr-api workload token](acr-api-workload-token.md) for the server's ops credentials, migration, and rollback.

See [ACR device approval](device-approval.md) for the device approval flow, its signed tokens and what ACR checks.

## Token form

```text
fcacr_<256-bit URL-safe random secret>
```

Only the SHA-256 digest is stored. The plaintext token is returned once during creation or rotation. Logs, audit metadata, list operations, and diagnostics expose only a short human-recognizable prefix.

## Permissions

```text
context:read
evidence:read
episode:write
data:read
```

Permissions are independent. `episode:write` does not imply either read permission. Credentials default to the two read scopes only.

`data:read` (decision K4 of the data:read design design) gates the direct data routes that serve product analytics (`POST /api/v1/context-fabric/data/operations`, the `run_operation` tool; `POST /api/v1/context-fabric/data/graphql`, the `graphql_query` tool). It is never implied: `context:read` does not include it, an OAuth request that names no scope does not get it, no workload role carries it, and a credential issued before it existed never gains it. An OAuth client gets it only by asking for it in the `scope` parameter: in the authorization-code flow (the consent page lists it) or in the RFC 8628 device grant (`POST /device_authorization` with `scope=... data:read`). A device approval authorizes the whole requestable set as a ceiling, and the credential carries only the scopes the grant asked for, so a device grant without `data:read` never gets it. The legacy `acr-mcp login` device flow has no scope parameter and always issues the default pair. The catalogue, subject lookup, fact read and relationship read routes under `/api/v1/context-fabric/data/` need `context:read`.

Every direct data route also passes the direct-read subject gate (`internal/contextfabric/directread`) on every request: each subject id is checked live against the caller's own organization graph and repository grant, and a subject the caller may not read answers `denied_or_not_found`, the same answer as an id that does not exist.

The one exception is a team the caller may read whose team row is inactive (the superseded copy of a carried team). Every direct data tool (`read_facts`, `read_relationships`, `run_operation`, `graphql_query`) answers it `team_inactive`, not `denied_or_not_found`, and nothing of the team is served. When exactly one active team replaces it and the caller may read that team, the answer also carries `active_canonical_id`. The answer is never given for a subject the caller may not read, so it does not reveal whether an id exists.

## Repository scopes

Supported selectors:

```text
full-chaos/dev-health-acr  # exact repository
full-chaos/*               # all repositories under one owner
*                          # all repositories authorized to the organization
```

The service rechecks repository authorization on every packet, evidence, snapshot, and episode operation. An opaque packet or evidence ID never bypasses this check.

Interactive device login defaults to the singleton `*` selector. This means
"all repositories belonging to the authenticated organization," not a
cross-organization grant: the credential remains bound to its server-derived
`OrgID`, and every store query remains independently organization-scoped. A
current interactive web approval always issues `repository_scopes: ["*"]`.
Exact repository lists remain supported by the protocol and service for
explicit clients and a future limited-grant UX; the current web UI does not
offer that selection. Device authorization repository hints, the MCP process
working directory, local Git discovery, and the current analytics repository
catalog are display or request context only; none narrows or expands
authorization.

An approval (`POST /api/v1/oauth/device_approval` and the consent `approve`)
names at most 256 repositories, the ops decision point's allowlist bound
(`contractsv1.MaxRepositoryScopes`); the device hints and an issued
credential carry the same bound. 257 or more is refused by name: the device
approval answers `400 invalid_request` with `details.reason`
`too_many_repositories` and `details.max_repository_scopes` 256, the consent
`400 {"error":"too_many_repositories"}`. The consent JSON body may hold 256
keys of 255 bytes (`oauthConsentBodyMaxBytes`); a larger body is `400
invalid_request` with `error_description` `body_too_large`. The approval takes
its repositories from the request body, which the web assertion binds by
`body_sha256`. The assertion's `repository_scopes` claim may be left out on
these two approvals only; when it is sent it must name the same list as the
body, or the approval is refused (`400`) and the request stays pending. The
device preview (`device_approval_preview_request.v1`) follows the same rule
when its body names `repository_scopes`: it filters the hints by that list, the
claim is optional, a present claim must equal it, and 257 is
`too_many_repositories`. A preview body without the list is the
**compatibility form**: the claim carries the grant, and the preview answers
exactly as before the 256-repository device-approval change (pinned by
`TestCHAOS13562_PreviewClaimFormAnswersAsBefore`, run on the old and the new
code with the same output). It exists only for the web that is live today,
which sends no list on the preview. acr drops the compatibility form only after
the web build of the web repository-list change (which sends the list) is LIVE, in its own PR. A
null list, or neither list nor claim, is `400`. Every other route refuses an
assertion without the claim.

## Lifecycle

Operator runbooks: [revoke an ACR credential](runbooks/credential-revoke.md) and [rotate the acr-api workload credential](runbooks/workload-rotation.md).

Credential services support create, list, rotate, and revoke operations. Rotation defaults to immediate cutover and may request a bounded overlap of no more than 15 minutes. Expired or revoked credentials return the generic `invalid_token` contract response so callers cannot enumerate credential state.

Authorization is evaluated when middleware looks up the credential. A request authenticated before a revocation transaction commits may finish with its established principal; revocation does not cancel in-flight handlers. Every credential lookup that starts after the commit rejects the revoked token. This is the standard request-boundary model rather than continuous authorization during handler execution.

Successful use updates last-used metadata outside downstream business transactions and emits an audit event. Rejected token lookups cannot safely disclose or attribute credential state, so they are recorded in structured security logs instead of the organization audit table.

### Issuance provenance

Every credential row records how, and for whom, it was issued (migration `0058`):

| Column | Meaning |
| --- | --- |
| `client_class` | Derived by the credential lifecycle from the issuance path, never chosen by a caller: `org_bearer` (the `acr-api credentials` command, D6530; migration `0063` relabelled the rows the CLI had written as `operator`, and `operator` stays in the vocabulary with no writer), `workload` (RFC 8693 workload exchange), `native_device` (legacy device flow), `oauth_user` (OAuth authorization code or RFC 8628 device grant; it always names its client), `browser` (the first-party web browser client's code exchange, the browser-class credential change: the OAuth service names the class for a configured browser client, and the lifecycle accepts it only on an OAuth exchange that carries the session, the family and both expiries). |
| `approving_user_id` | The web-session subject that approved the device or OAuth authorization. The device-authorization store copies it from the locked authorization row inside the redemption transaction. Empty for `org_bearer`, `operator` and `workload`. |
| `client_id` | The OAuth client the credential was issued to. |
| `session_id`, `family_id`, `family_expires_at` | Browser class only: the web session (`sid`) the approval was made in -- the store copies it from the locked device-authorization row (`approving_session_id`, migration `0061`), never from the caller -- the token family the credential starts, and the family's absolute end (issuance + 12 h). |

The values are written once at issuance. Every rotation (operator rotate and self-rotate) copies them from the source row; no rotation or lifecycle request can set them, and a database trigger refuses an `UPDATE` that changes a set value. `created_by` stays an audit actor only: a self-rotation writes the rotating credential's id there, which is why it cannot identify the approving user. Authentication copies `client_class` and `approving_user_id` onto the `Principal`; policy that depends on how a credential was issued reads them, never a request header or `Origin`.

The migration classifies existing rows only where the issuance records prove it: a row with a workload binding is `workload`; a row a device authorization redeemed takes that authorization's approver (and `oauth_user` when it is bound to a resource); a rotation successor inherits through the `credential_rotated` audit edge. Every other legacy row keeps a NULL class.

## Credential listing for reconciliation

`GET /internal/v1/credentials/lifecycle[?limit=1..500&after=<credential id>]` is the read-only listing the Auth Control Plane reconciliation reads. It answers one page of `{credential_id, revision, status}` (schema `credential_lifecycle_list.v1`) for the caller's own organization, ordered by credential id in byte order; `next_after` is the id to pass as `after`, or `null` on the last page. Nothing else about a credential is on the wire: no token, prefix, hash, scope or name. No other query parameter is accepted (400 `invalid_request`).

Who may call it. Only a workload-class credential (RFC 8693 token exchange) whose workload binding has the role `reconcile`. The role carries the single scope `credential_lifecycle:read` and no other, so a `read` or `ops` binding cannot call the route. The checks run in this order and every one of them before the listing is read: an absent or malformed bearer and any web assertion are refused before the credential lookup (401 `invalid_token`); a credential whose row class is not `workload` is refused after that lookup (403 `credential_class_refused`); a workload without the scope is refused 403 `insufficient_scope`. A binding has one organization, so the listing is per organization: reconciling N organizations takes N `reconcile` bindings, provisioned out of band like every binding. The route has no caller until such a binding exists, and the chart's HTTPRoute matches only `/api/v1/agent-context` by default, so a caller reaches `/internal/v1/` through the in-cluster service.

What it lists. The source is `acr.credential_lifecycle_outbox`: the newest row of each credential. `revision` is its highest revision; `status` is `revoked` or `expired` when the newest event is that terminal event, and `active` otherwise. An unrevoked credential past its expiry reads `active` until the lifecycle tick writes its `expired` event, so the reconciliation must not call that drift inside one tick. A live credential with no outbox row (it predates the outbox) is absent until the first-touch tick writes its revision 1: run the reconciliation only after that drain. A credential row that is gone (retention or the organization purge) stays listed until the outbox reaper removes its rows, and then is absent: for a credential the Auth Control Plane holds, "absent in acr" is expected, not drift.

A page is a keyset read: a credential added during a walk that sorts after the cursor appears, one that sorts before it does not, and a revision may advance between pages. The walk is served by `ix_acr_credential_lifecycle_outbox_org_aggregate` (migration `0069`, which also admits the role `reconcile`).

## Revoke an MCP-bound credential on behalf of a user or admin

`POST /internal/v1/credentials/{credential_id}/revoke` revokes an MCP-bound credential for a person who no longer holds its token (a lost laptop, a forgotten client). The Auth Control Plane decides who the person is and names them in the body, schema `credential_revoke_on_behalf_request.v1`: `actor_type` `admin` (an admin of the organization) or `user` (the credential's approving user), and `actor_id`. The organization is the caller's binding's organization; the body never names one. A success is `204` with no body.

Who may call it. Only a workload-class credential whose workload binding has the role `revoke`. The role carries the scopes `credential_lifecycle:revoke` and `credential_lifecycle:revoke_organization` and no other, so a `read`, `ops` or `reconcile` binding cannot call the route, and a `revoke` binding cannot list. The refusals before the credential service run in the listing's order (401 `invalid_token`, 403 `credential_class_refused`, 403 `insufficient_scope`); a malformed body is 400 `invalid_request`.

What it revokes. Only an MCP-bound credential, class `oauth_user` (an OAuth or RFC 8628 credential bound at issuance to a resource other than the issuer, that is acr-mcp), in the caller's organization, and for `actor_type` `user` only when `actor_id` equals the row's `approving_user_id`. An unknown id, a credential of any other class (the `browser` class, bound to the issuer, included), another organization's credential and a user who did not approve the credential all answer the same `404 not_found`; only an actor the credential admits can learn that it is already revoked (`409 credential_lifecycle_conflict`). The revoke takes the storage path of the operator command (`acr-api credentials revoke`): one `credential_revoked` audit row with the body's actor type and id, and one lifecycle `revoked` event (actor `user`, ref the actor id) in the same transaction. The decision line `acr-api credential revoke on behalf` records the actor type, the decision and the refusal reason; it never names the credential or the actor id.

A binding has one organization, so revoking in N organizations takes N `revoke` bindings, provisioned out of band like every binding. The route has no caller until such a binding exists, and the chart's HTTPRoute matches only `/api/v1/agent-context` by default, so a caller reaches `/internal/v1/` through the in-cluster service.

## Revoke every credential of an organization

`POST /internal/v1/organization/credentials/revoke` revokes every live credential of the caller's binding's organization. The Auth Control Plane calls it after it disables or deletes the organization. The body, schema `credential_revoke_organization_request.v1`, names the admin it authorized (`actor_id`) and the `reason`: `organization_disabled` or `organization_deleted`; it never names an organization. The answer, schema `credential_revoke_organization_response.v1`, is `200` with three counts: `revoked`, `caller_revoked` and `more`.

Who may call it. Only a workload-class credential whose binding has the role `revoke`, which carries `credential_lifecycle:revoke_organization`. The refusals run in the listing's order (401 `invalid_token`, 403 `credential_class_refused`, 403 `insufficient_scope`); a malformed body is 400 `invalid_request`. The organization check admits a disabled organization (the revoke has to reach it); a deleted organization is 401 at authentication once the cached organization state holds the deletion; before that the fresh state read decides, and a deleted organization is then served only with `organization_deleted`; the `live_orgs` revoke binding binds a disabled organization for the same reason.

Only a disabled or deleted organization. Before any revoke the route reads the organization's state from Dev Health, never from the cache. A live organization is `409 organization_live`; an unreadable state (an outage, or no organization check in local entitlement mode) is `503 upstream_unavailable`; in both cases nothing is revoked. The reason must fit the state: `organization_disabled` needs a disabled organization, `organization_deleted` a disabled or deleted one (a delete disables the organization first); a mismatch is `400 invalid_request`. The line `credential organization revoke refused` records the decision.

What it revokes. Every credential of the organization that is not revoked and not expired, of every class: `browser`, `oauth_user`, `native_device`, `org_bearer`, `operator`, `workload` and unclassified rows. An expired credential is never a revoke target; an expired browser credential that is a sibling in a revoked family is revoked with its family (the existing cascade). Each revoke operation takes the storage path of the operator command, in its own transaction: the credential it names gets one `credential_revoked` audit row (actor type `admin`, the actor id, metadata `reason`; a `browser` credential's row also carries `family_id` and `family_revoke_reason` `org_deprovisioned`) and one lifecycle `revoked` event. A `browser` credential's revoke also revokes its whole family with the family reason `org_deprovisioned`: the siblings' audit rows carry actor type `user` and `family_revoke_reason` (the family cascade's fixed form), not the organization reason. A credential another path revoked or purged meanwhile is skipped.

Batches. One call makes at most 500 revoke operations on credentials that the caller's own binding did not mint, oldest id first; `revoked` counts those operations, so browser siblings revoked with their family are not counted. It answers `more: true` while any such credential remains; the caller's own credentials stay live so it can call again. The call that finds none left also revokes every live credential the caller's binding minted, the calling one included (`caller_revoked`), and answers `more: false`. go-api exchanges a new credential for each call, so each call adds one credential and removes at least one other: the loop ends. Nothing new is issued meanwhile: issuance is refused for an organization that is not live, and the route refuses a live one. A repeat call on an organization with nothing left answers `revoked: 0, caller_revoked: 1` (its own credential). The line `credential organization revoke answered` records the reason and the three counts.

## Sidecar loading

The local sidecar resolves a credential with a fixed precedence:

1. `ACR_API_TOKEN`
2. The explicit or default OS keyring entry (macOS/Linux)
3. `ACR_API_TOKEN_FILE`, defaulting to `~/.acr/token` (macOS/Linux)

Ordinary macOS/Linux setup sets `ACR_API_URL` (and an optional CA bundle), then
runs `acr-mcp login`. Login persists to the default keyring or restricted
fallback file, and later MCP processes discover that source automatically.
MCP registration should contain neither a credential nor a credential-file
path; `ACR_API_TOKEN_FILE` is an advanced location override. Windows is the
documented exception because secure login persistence is unavailable there:
the client must inherit `ACR_API_TOKEN` from its launching shell.

Token files must be owner-only on POSIX systems, and their parent directory must
deny group and world write access for removal as well as for writing. The
`doctor` command reports source and shape validity without revealing the token.

Precedence answers "which credential wins", which is the wrong question for
`logout`. Logout enumerates **every** configured location and revokes each
distinct value before removing anything, because an exported `ACR_API_TOKEN` over
a keyring entry over a token file is three separate credentials: revoking only
the winner leaves the others live on the server while their local copies are
deleted. Enumeration fails closed -- an unreadable keyring or token file stops the
whole operation rather than deleting around a location that may hold a live
credential. `invalid_token` on an established credential means it is already
inactive and does not block cleanup; on a credential this client just had issued
it stays a failure, because a token the server minted seconds ago and now refuses
is evidence the client cannot tell.

`acr-mcp logout --local` is the explicit offline exception. It skips hosted URL,
TLS, and remote revocation entirely, then applies the same fail-closed enumeration
and snapshot-bound local purge. It reports that the remotely issued credentials
may remain active. Use it when the hosted service is unavailable and local
credential erasure is more important than proving server-side revocation; revoke
the credentials through an authenticated administrative surface after service is
restored. An exported `ACR_API_TOKEN` still requires `unset ACR_API_TOKEN` in the
parent shell.

`login` preflights `CredentialPersistenceSupported` before starting a device
authorization, so a platform without secure persistence never causes the server
to mint a one-time credential that has nowhere to live.

The device-code poll that `login` uses issues a credential the client must
acknowledge. After `login` has stored the credential and verified it can be read
back, it calls `POST /api/v1/auth/credentials/self/ack` with that credential as
the bearer and the credential id in the body (never the secret). The server
keeps the state in `acr.device_authorizations` (`ack_required`,
`credential_acked_at`), so every acr-api pod gives the same answer. Three
rules follow:

- A poll response can be lost on the wire after the server minted the
  credential. While the credential is unacknowledged and less than 120 seconds
  old, a poll retry for the same device code revokes that credential and mints
  a replacement in one transaction, so exactly one credential is live at any
  instant. `login` retries the poll after a lost response or a request timeout.
- After 120 seconds without an acknowledgement the retry is refused (the poll
  answers `invalid_grant`, which makes `login` start a new device
  authorization), and acr-api revokes the credential: every pod runs a sweep
  every 30 seconds, with no new process and no setting, and revocation
  is written to the audit log as `credential_revoked` by actor
  `device-credential-ack`.
- An acknowledged credential is never revoked or replaced by this path.
  Acknowledging twice is not an error. A credential that is not awaiting
  acknowledgement, or an id that is not the bearer's own, answers `404`.

The request body may omit `credential_id`; when it is sent it must be the
bearer's own. An acknowledgement is accepted only while the credential is live
and less than 120 seconds old (a repeat of an accepted one returns the first
time). A credential that is not owed an acknowledgement answers `404`; one whose
window closed, or that was revoked, answers `409` even before the sweep has run.

If `login` cannot confirm the acknowledgement (three attempts), it keeps the
stored credential and exits with a failure: the response may have been lost
after the server recorded it, so the only local copy is never deleted on that
evidence. Every `login` that finds a stored credential, and verifies it against
the server, acknowledges it first (without an id): `200` or `404` reports
"already logged in" (a crash between storing and acknowledging heals here);
`409` means the server is revoking it, so `login` revokes it, removes the local
copy only after the revocation succeeds (or the server says it is already
inactive), and starts a fresh device flow; any other answer keeps the credential
and fails without starting a new flow. The RFC 8628
device grant (`POST /device_authorization`) and the authorization-code flow
issue credentials to third-party OAuth clients that have no acknowledgement
call; those credentials are not subject to this window, so a lost response
there still strands the credential (the client starts a new grant). The acknowledgement route and the
client roll out together: a client that never acknowledges loses its credential
after 120 seconds.

Plain `login` is idempotent. If a shape-valid credential already exists, the
sidecar verifies that exact captured credential against the hosted capabilities
endpoint while holding the lifecycle lock. A valid credential returns success
without starting another device authorization. A typed `invalid_token` response
proves that credential is inactive, so the sidecar removes its captured local
material and automatically starts a fresh device flow. If local cleanup fails,
the sidecar retains the unresolved location, reports the required operator
action, and does not start a replacement flow.

Every ambiguous verification result retains the existing credential and stops:
network or TLS failure, an untyped authorization response, a server 426 or
feature error, or any other API/validation error besides typed `invalid_token`
is not proof that the server invalidated the credential. A syntactically valid
capabilities response proves authentication acceptance even if later MCP
compatibility gates would reject tools. This prevents a transient outage or
protocol problem from destroying the only local copy or issuing an unnecessary
replacement.

`login --refresh` preserves the current credential's repository scopes. It does
not silently widen an older exact-snapshot credential to the new interactive
default. To replace an exact credential with an organization-wide credential,
run `acr-mcp logout` (which revokes remotely before removing local material),
then run `acr-mcp login` and approve the new request in the web UI.

## OAuth login for hosted MCP clients

acr-api is an OAuth 2.1 authorization server for the hosted MCP endpoint when
`ACR_OAUTH_ISSUER` (the acr-api public origin) and `ACR_OAUTH_RESOURCES` (the
hosted MCP URLs, comma separated) are set. It needs `ACR_OAUTH_CONSENT_URL`
(the web consent page, e.g. `https://www.example.com/acr/authorize`), the web
approval surface (`ACR_WEB_ASSERTION_*`) and the hosted runtime; startup fails
without them.
`ACR_OAUTH_CLIENT_METADATA_DOCUMENTS` (default `true`) accepts HTTPS client ID
metadata documents; they are fetched only from public addresses, with no
redirects, a 5-second timeout and a 5 KiB limit. The document's `client_id`
must equal the URL it was fetched from, and every redirect URI it lists must be
acceptable. Every client uses the token endpoint as a public client (method
`none`; PKCE is the proof). A document that carries
`token_endpoint_auth_methods_supported`, even an empty list, is accepted only
when `none` is on that list, whatever `token_endpoint_auth_method` it names (the server metadata
advertises only `none`, so such a client uses it); a document with no list must
name `none` or no method. A document that cannot use `none` is refused, never
downgraded. A document with two top-level members whose names are equal
ignoring case, or a member named like a known member in another case, is
refused as ambiguous. A client assertion sent to
`/token` (`client_assertion`, `client_assertion_type`) is not verified and not
refused: it writes one Info line `oauth client assertion ignored` with
`step=token`, `client_kind` and `assertion_type` (`jwt_bearer` or `other`),
never the assertion.

Routes: `GET /.well-known/oauth-authorization-server`, `GET /authorize`,
`POST /authorize/first-party`, `POST /authorize/consent`, `POST /token`,
`POST /register`, `POST /device_authorization`.

- The authorization-code grant with PKCE `S256`, and RFC 8628's device-code
  grant for headless/remote clients (`POST /device_authorization` starts it;
  `POST /token` with `grant_type=urn:ietf:params:oauth:grant-type:device_code`
  polls it -- `authorization_pending`, `slow_down` with `Retry-After`,
  `access_denied`, `expired_token`, or a token once approved at the same
  typed-user-code page `acr-mcp login`'s device flow uses). No implicit grant,
  no refresh token, no client secrets. See `docs/mcp-sidecar.md`'s
  Authentication section for the client-facing device-login sequence.
- Consent happens on the web consent page, with nothing to type. `/authorize`
  verifies the client, the exact registered redirect URI, PKCE, the resource
  and the scope, starts a device authorization whose raw device and user codes
  are discarded (neither the device grant nor the typed-code approval page can
  use it), and answers `302` to `ACR_OAUTH_CONSENT_URL?handle=<handle>`. The
  handle is 256-bit, stored as SHA-256, and lives as long as the device
  authorization (10 minutes). A request that fails verification never reaches
  the consent page: an unverified client or redirect URI gets an error page,
  anything else the OAuth error redirect. The error page names why the client
  was refused in plain words (the `client_refusal` classes below) and never
  repeats a value from the request or the client's document.
- `POST /authorize/first-party` is the same authorize for the
  first-party browser client only, sent by web's server for its signed-in
  user. The parameters are an `application/x-www-form-urlencoded` body of
  authorization parameters only; a web assertion over that exact body
  (`credential:issue`, `repository_scopes` `["*"]`, exactly one
  `X-ACR-Web-Assertion`, no `Authorization`, no query string) names the user.
  It is limited per user (`deviceCreationLimit` a minute, keyed by the user on
  one surface in one organization, never the raw user id) under the browser
  client's ceiling, which it shares with `GET /authorize`. `GET /authorize`
  is limited per source address, and every request of web's server comes from
  web's address, so through `GET` every user would share one budget. Any
  other client gets `400`, an impersonating session `403`, and a missing or
  invalid assertion `401`; each writes its one `step=authorize` line. It
  answers exactly as `GET /authorize` does.
- The web signs the user in (and returns to the same consent URL), then calls
  `POST /authorize/consent` for the signed-in user with a web assertion
  (`credential:issue`, exactly one `X-ACR-Web-Assertion`, no `Authorization`;
  the browser that holds the handle cannot call it). The JSON body is
  `{"action":"preview"|"approve"|"deny","handle":...}`, plus
  `repository_scopes` on approve. `preview` returns the client name (and
  whether the client named itself), the redirect origin, the resource, the
  scopes and the expiry. `approve` approves the device authorization with the
  assertion's org and the chosen repositories (the same rules as the typed-code
  approval), issues the one authorization code and returns
  `{"redirect_url": "<redirect_uri>?code=...&state=...&iss=..."}`; `deny`
  returns the same with `error=access_denied`. The web sends the browser to
  `redirect_url`. A request is decided once: a later read or decision is `409
  already_completed`, with one exception: if the approval was recorded but
  the code could not be attached (a `503`), the same user may approve again
  with the same repositories to finish; an expired request is `410 expired`; an unknown handle
  or a decision the approver may not make is `400 invalid_request` and leaves
  the request undecided.
- The authorization code is 256-bit, stored as SHA-256, valid 2 minutes and
  single use. The token endpoint consumes it before any other check, so a
  refused exchange (wrong verifier, redirect URI, client or resource) spends it.
- The issued credential is an ordinary `fcacr_` credential (30 days, live
  revocation). It carries a resource binding (`client_credentials.resource`,
  migration 0040), never on the wire. The authenticator accepts a bound
  credential only when the request carries `X-ACR-Resource` with exactly that
  value; the hosted MCP endpoint sets that header from its own configuration.
  A credential without a binding (org_bearer, operator, device, workload) is unaffected.
- The header is caller-set, so a holder of an MCP-bound credential could call
  acr-api directly with the MCP resource value. With `ACR_MCP_HOP_REQUIRED=true`
  (default off) acr-api admits a credential bound to an MCP
  resource (any bound resource other than `ACR_OAUTH_ISSUER`) only on a call
  that also carries acr-mcp's hop proof in `X-ACR-MCP-Hop`: a projected
  ServiceAccount token of acr-mcp, which acr-api checks with Kubernetes
  TokenReview for the audience `ACR_MCP_HOP_AUDIENCE` (default
  `dev-health-acr-api-mcp-hop`) and the ServiceAccount
  `ACR_MCP_HOP_SERVICE_ACCOUNT_NAMESPACE`/`ACR_MCP_HOP_SERVICE_ACCOUNT_NAME`.
  A missing, unknown, expired or other-account hop is the same 401 as an
  unknown credential (audit reason `mcp_hop_missing` or `mcp_hop_refused`); a
  TokenReview outage is `503 upstream_unavailable` with an Error line
  `mcp hop check failed`. A verified token is cached for its own life only.
  The browser class (bound to the issuer) and unbound credentials need no
  hop. acr-mcp sends the hop when `ACR_MCP_HOP_TOKEN_FILE` names its token
  file (read fresh on every call; a file it cannot read stops the call). Its
  `acr-mcp http serving` line carries `mcp_hop`, and acr-api's startup
  configuration line carries `mcp_hop_required`. Helm: roll `acrMcp.hop.enabled`
  first (acr-mcp sends the hop; an older acr-api ignores it) and wait until
  that rollout is complete (every acr-mcp pod ready with the hop; an old pod
  still serving would be refused), then `config.mcpHop.required` (needs `config.oauth.enabled`, `acrMcp.enabled`,
  `acrMcp.hop.enabled`; it grants acr-api TokenReview access). Compose has no
  Kubernetes, so the hop is off there.
- With remote entitlements, the authenticator asks Dev Health whether the
  credential's organization still exists. Only the coded 404
  (`acr_organization_unknown`) means gone: a 401 like a revoked credential
  (audit reason `organization_unknown`). Bearer calls use the entitlement
  read and its cache, so a deleted organization can still be accepted for up
  to 30 s after a known answer; an outage (5xx, timeout, a 404 without the
  code) admits the call (each route keeps its own 503). Self rotate, self ack
  and the browser refresh grant read Dev Health fresh on every call and answer
  `503 upstream_unavailable` (refresh: `temporarily_unavailable`) until the
  organization answers. Self revoke is not checked. Local entitlement mode
  skips the check.
- A disabled organization (Dev Health's 404 coded `acr_organization_disabled`:
  the organization exists and is disabled) is refused the same way, with audit
  reason `organization_disabled`, and is never read as gone: the organization
  purge refuses it. Bearer calls are refused within the cache bound (30 s by
  default after a known answer, as for a deleted organization), and at once
  when the credential is revoked (`revoked_at` is checked before the
  organization). The on-behalf revoke
  (`POST /internal/v1/credentials/{credential_id}/revoke`) admits it and the
  `live_orgs` revoke binding still binds it, so its credentials can be
  revoked; the credential listing refuses it like any other route. A disabled
  answer is never cached; a reactivated organization is admitted on its next
  read.
- Issuance reads the organization fresh: the device approval and the OAuth
  consent (both approve through one path) refuse a gone or disabled
  organization before anything is approved (`400 invalid_request`; consent
  outcome `organization_unknown` / `organization_disabled`), and every
  redemption (device token, authorization code, RFC 8628 device code) refuses
  it before a credential is written (device token `access_denied`; token
  outcome `organization_unknown` / `organization_disabled`). An outage fails
  both closed (503). The approval and token refusals log
  `device approval refused` / `device token refused` with the reason.
- Each OAuth request writes one `acr-api oauth step` line (step, outcome,
  client kind, status). Steps: `register`, `authorize` (ok = sent to the
  consent page), `consent_preview`, `consent` (ok = approved, `access_denied`
  = denied, `unauthenticated` = no valid web assertion; every consent request
  writes its line, including those refused before the handler),
  `device_authorization` (ok = a device_code/user_code pair was issued),
  `token` (covers both the authorization_code and device_code grants; the
  device_code branch's `outcome` also carries `authorization_pending` and
  `slow_down`), and the self-credential routes `credential_ack`,
  `credential_rotate` and `credential_revoke` (outcomes: `ok` = done;
  `invalid_request` = malformed body; `unauthenticated` = no valid credential;
  `invalid_grant` = nothing to act on or a state conflict; `expired` = the
  acknowledgement window closed; `rate_limited`; `unavailable` = the credential
  service or runtime could not answer. Every POST that reaches the route writes
  its line, including those the authenticator or limiter refuses before the
  handler; a method the router rejects with 405 never reaches it and writes none.
  The unacknowledged-credential sweep writes its count-only line
  `device credential ack sweep` carrying `oauth_step=credential_revoke` and
  `source=sweep`). Codes, handles, verifiers, client IDs, device codes, user
  codes, redirect URIs, state and tokens are never logged. Every line carries
  `client_refusal`: `none`, or why the client was refused (register,
  authorize, consent_preview, consent and device_authorization lines):
  `unknown_client`, `not_https`, `unsupported_client_id` (not a metadata
  document URL this server accepts, or metadata documents are off),
  `fetch_failed`, `private_address`, `too_large`, `invalid_document`,
  `bad_client_id` (the document names another client ID),
  `invalid_redirect_uris`, `auth_method_unsupported` (the document cannot use
  `none`) or `redirect_uri_mismatch`.

The runtime database role needs `SELECT, INSERT, UPDATE, DELETE` on
`acr.oauth_clients`, `acr.oauth_authorization_requests` and
`acr.device_authorizations`, and `SELECT, INSERT` on `acr.oauth_device_grants`
(`deploy/compose/acr-db-init.sh runtime-acl`; on Kubernetes the
`acr-migrate grant-runtime-acl` pre-install/pre-upgrade hook adds `DELETE` and
the device-grant privileges). `DELETE` is for the purge loop below: when the
OAuth login is configured, acr-api runs one purge at startup (a missing
`DELETE` fails startup) and then one every 5 minutes, at most 500 rows per
statement:

- An authorization request is deleted `ACR_OAUTH_REQUEST_PURGE_GRACE` (default
  `720h`) after its own expiry, unless the device authorization behind it
  redeemed a credential that is still unrevoked and unexpired; such a request
  is kept until that credential ends.
- A dynamically registered client that completed a token exchange is never
  deleted: the redeem records `last_granted_at` on it, and its MCP client reuses
  the stored client ID at the next sign-in, after its 30-day credential ends
  (there is no refresh for these clients). A row needs a signed-in user's
  consent, so these rows stay bounded. The rule below applies only to a client
  that never completed one.
- A dynamically registered client is deleted when it was registered more than
  `ACR_OAUTH_CLIENT_IDLE_TTL` (default `720h`) ago and has no request row left,
  no device grant created inside that window, and no live credential obtained
  through a device grant of its own. Request rows are the only record of when a
  client last asked to authorize, so they are kept at least as long as the idle
  window (the defaults are equal): a client used inside the last 30 days is never
  purged, and one whose last request is older than that, with no live
  credential, is. Both values must be positive and `ACR_OAUTH_REQUEST_PURGE_GRACE`
  must not be shorter than `ACR_OAUTH_CLIENT_IDLE_TTL` (startup refuses the
  other order): with a shorter grace, a client used inside the idle window
  would lose its request rows, and then the client.
- A device authorization is deleted when it is past its own expiry plus
  `ACR_OAUTH_REQUEST_PURGE_GRACE` (default `720h`), in any state: the state
  column is written lazily (only when a poll, approval or redemption touches the
  row), so an abandoned `/authorize` row stays `pending` forever and a state
  filter would keep almost every row. It is kept while a credential it redeemed
  is still unrevoked and unexpired (for that credential's life), and while any
  request behind it is inside the request grace or any device grant behind it
  was created inside that window. Deleting it deletes those request and device
  grant rows with it (`ON DELETE CASCADE`), so this is what bounds
  `acr.oauth_device_grants`, which had no purge. The runtime role needs `DELETE`
  on `acr.device_authorizations` only; the cascade runs as the tables' owner. It
  waits at most 5 seconds for a row lock it cannot skip (a cascade into a row
  another transaction holds) and then fails the tick instead of hanging it. This
  purge runs with the OAuth login: a deployment that has not configured it keeps
  the device authorizations of the plain CLI device flow.
- The purge and the routes that store a request or a device grant for a
  dynamic client are safe against each other. The route stores the row only
  while the client's row exists (it locks that row in the same statement), and
  the purge skips a locked client and re-checks its candidates under a fresh
  snapshot before deleting. If the purge removed the client between the route
  resolving it and storing the row, the route answers `invalid_client`, exactly
  as for a client that was never registered, and the client registers again;
  no row is ever stored for a purged client.
- Client ID metadata document clients are never stored, so they are never
  purged. Credentials are not touched: a live credential never depends on its
  client row.
- The expired `device_authorizations` rows of the plain CLI device flow are
  purged on their own tick (every five minutes), whether or not the OAuth login
  is configured. It needs only the runtime role's DELETE on
  `acr.device_authorizations`, which the runtime ACL grants in every
  deployment. Each tick logs one `device authorization purge` line at Info:
  `device_authorizations` (deleted) and `device_authorizations_remaining`
  (still eligible, counted up to one batch plus one). A missing DELETE grant
  fails startup.
- Every tick logs one `oauth purge` line at Info, zeros included (the loop's
  heartbeat: a missing line means the loop stopped): `requests`, `clients` and
  `device_authorizations` are the rows the tick deleted, and
  `requests_remaining`, `clients_remaining` and `device_authorizations_remaining`
  are the rows that are still eligible after it, each counted up to one batch
  plus one (`501` means more than one batch). A tick that found nothing reads
  `0` in all six. A tick that deleted nothing while
  `*_remaining` is above zero skipped rows it should have taken (they are held
  by a concurrent flow, or the delete stopped matching what the purge selects):
  one such line is a busy flow, the same line every tick is a defect. Above
  zero after a full batch is an ordinary backlog and drains over the next ticks.
  A tick whose purge failed logs the deleted counts without `*_remaining` (the
  database just failed, so it is not asked again); the failure itself is a
  fixed warning without the error text. The remaining count shares the purge's
  own eligibility rules, so it shows a delete that misses rows the rules
  select, not a rule that is wrong.

## First-party browser client

The Dev Health web app's browser calls acr-api directly with an ACR OAuth
credential of class `browser`. The class is set by configuration only:

- `ACR_OAUTH_BROWSER_CLIENTS` (comma separated, empty by default -- the class is
  off) names the first-party client ids, each an https client ID metadata
  document URL; it needs `ACR_OAUTH_CLIENT_METADATA_DOCUMENTS`. Any other client
  keeps `oauth_user`.
- `ACR_OAUTH_DEV_BROWSER_REDIRECT_URIS` (comma separated) turns on a static
  development browser client, id `https://localhost/acr/dev-browser-client`,
  whose metadata is these exact http loopback redirect URIs (each with a port
  and a path) instead of a fetched document. Startup refuses it unless
  `ACR_ENVIRONMENT` is `development`.
- The browser class binds the acr-api resource, `ACR_OAUTH_ISSUER`, which must
  then be one of `ACR_OAUTH_RESOURCES`; no other configured resource may be a
  same-host alias of it. A browser call sends `X-ACR-Resource` equal to the
  issuer; acr-mcp forwards its own MCP resource, so a browser credential is
  refused there.

What the class changes:

| Step | Browser client | Every other client |
| --- | --- | --- |
| `/authorize` redirect | exact string match (no loopback port variance) | loopback port variance as before |
| `/authorize` request limit | 10 a minute per source address, under a ceiling of 600 a minute for the client (below) | 10 a minute per `client_id` |
| Resource | the issuer only (none named = the issuer) | never the issuer; none named = the only other resource |
| Consent | the web assertion must carry `sid`; refused while impersonating | refused while impersonating |
| `/token` (code) | 10-minute credential, new token family, family ends 12 h after this issuance, session from the approval | 30-day credential |
| RFC 8628 device grant | refused (`unauthorized_client`) | as before |
| Rotation (self or operator) | refused: it renews only by its refresh grant (below) | as before |

**`/authorize` request limit.** Every user of the web app
shares the browser client's public `client_id`, so a per-client bucket would
put every login of every organization, and anyone who knows the id, in one
bucket of 10 a minute. A browser client's `/authorize` presents no secret, so
it is limited per source: 10 requests a minute per client address, the address
acr-api resolves (see [Which address is counted](#which-address-is-counted)).
A ceiling of 600 a minute bounds the client across every source. A request is
counted only when both allow it, so a throttled source does not use the
ceiling. Both are constants in code (`deviceCreationLimit`,
`browserAuthorizeClientLimit`), held in memory per acr-api process: with N
replicas the ceiling is up to N × 600. A refusal is `429` with `Retry-After`
and the `authorize` step line's outcome `rate_limited`. The browser reaches
acr-api's `/authorize` through the ingress, not through acr-mcp, so
`ACR_TRUSTED_PROXY_CIDRS` on acr-api must then also hold the proxies between
the browser and acr-api (the ingress controller and, where it is not the
caller, the node or tunnel address). Without them every login is keyed on the
ingress address: one bucket of 10 a minute again. Every other client keeps its
per-`client_id` bucket.

A code started under one configuration is not exchanged under another: a
browser client's code must carry the issuer resource, and no other client's
code may (`invalid_target`, outcome `resource_mismatch`).

The web consent assertion (`credential:issue`) carries two optional claims the
web server derives from its own session, never from the browser: `sid` (the
web session id, 1-256 characters) and `impersonating` (true while the session
impersonates another user). Every approval -- OAuth consent and the typed-code
device approval -- is refused while `impersonating` is true; the approval stores
`sid` on the device authorization.

Telemetry: the class decision is on the `credential_created` audit row
(`client_class`, `approving_user_id`, `client_id`). Each refusal names its
reason in the OAuth step line's closed outcome vocabulary: `session_required`
(browser consent without `sid`, or a browser redemption of an approval without
one), `impersonating`, `unauthorized_client` (browser client on the device
grant), `rotation_not_allowed` (step `credential_rotate`). A refused typed-code
approval writes one Info line `device approval refused` with
`reason=impersonating`.

### Browser refresh grant and family revocation

A browser-class code exchange also returns `refresh_token`: an opaque,
single-use token (`acrrt_` + 43 base64url characters, never a bearer) bound to
the credential's token family. Only its SHA-256 hash is stored
(`acr.browser_refresh_tokens`, migration `0062`); the family row
(`acr.browser_token_families`) holds the client, the absolute end and the
revocation.

- `POST /token` `grant_type=refresh_token`, `refresh_token`, `client_id`
  (browser clients only; any other client is `unauthorized_client`, and with no
  browser client configured the grant is `unsupported_grant_type`). Under the
  family row lock (every replica) the presented token is consumed and a
  successor pair is issued: a new 10-minute access credential (provenance
  copied: class, approving user, client, session, family, family end) and a new
  refresh token. The successor's life never passes the family end, and no
  refresh extends it.
- **Grace.** The same consumed token presented again within 30 seconds, while
  its successor is still unused and live, is answered with the **same**
  successor pair (a lost response retried, two tabs). No token is kept: the
  successor tokens are an HMAC of the presented token over a random rotation
  seed stored on the consumed row, and the answer is refused unless they hash
  to the stored successor. Two replicas refreshing one token at once produce
  one rotation; both answers carry the same pair.
- **Reuse.** Any other presentation of a consumed token revokes the whole
  family: the family row (`revoked_reason=reuse`) and every member credential.
- **Organization gone.** A refresh whose family's organization Dev Health
  reports as deleted mints nothing and revokes the family: the family row
  (`revoked_reason=org_deprovisioned`) and every member credential
  (migration 0073 adds the reason to the column's closed set: `reuse`,
  `sign_out`, `member_revoked`, `org_deprovisioned`).
- `POST /revoke` (RFC 7009): `token` (a refresh token), optional
  `token_type_hint`, `client_id`. It revokes the token's family
  (`revoked_reason=sign_out`) and answers `200 {}` for any refresh token, known
  or not; it works after every access token of the family has expired. An
  access token of the browser client is not a refresh token and revokes
  nothing there. Served only with a browser client for refresh tokens.
- `POST /revoke` also takes an access token (`fcacr_...`) of any OAuth client
. The credential must have been issued to the `client_id`
  presented. It revokes that one credential through the same path as
  `self/revoke` (audit `credential_revoked`, actor the credential) and answers
  `200 {}` for any token, known or not, of another client or not. Holding the
  token is the authority: an MCP-bound credential is usable only through
  acr-mcp (the hop), which forwards no lifecycle route, so this is its
  holder-side revoke. The endpoint is always served when OAuth is on.
- Credential class: `acr_browser_refresh_token` in the ops credential-class
  contract (`contracts/auth/v1/credential-classes.json`, ops the ops side of credential-class contract change). The
  endpoint profiles (`contracts/auth/v1/endpoint-profiles.acr.json`) list it as
  issued on `POST /token` and accepted on `POST /token` and `POST /revoke`
. `POST /token` picks the class by the `grant_type`
  form field: its row names the selector `class_disambiguator: grant_type /
  refresh_token`, owned by this class alone; the other grants
  (`authorization_code`, the device-code grant) are `acr_device_flow_code`.
- Revoking a browser credential (self-revoke or the operator command) revokes
  its family (`revoked_reason=member_revoked`). Rotation stays refused.
- Request limits: `/token` and `/revoke` allow 60 requests a minute per key.
  Every user of a first-party browser client shares its public `client_id`, so
  its requests are keyed by the secret they present (the code, the refresh
  token or the revoked token, hashed), not by the client: a flood under the
  browser client id does not stop other sessions from refreshing or signing
  out. Every other client stays keyed by its `client_id`.
- The authorization server metadata lists `refresh_token` in
  `grant_types_supported` and names `revocation_endpoint` always when OAuth is on; `/register` still downgrades a dynamic client that asks
  for the refresh grant.
- Telemetry, on the OAuth step line (closed vocabulary): `step=token` with
  `ok` (rotated), `grace_replay`, `reuse_revoked`, `family_expired`,
  `family_revoked`, `client_mismatch`, `invalid_grant` (unknown token),
  `organization_unknown` (the family's organization is gone; the family is
  revoked; an outage of that check is `unavailable` and consumes nothing),
  `organization_disabled` (the family's organization is disabled; the family is
  revoked with reason `org_deprovisioned`);
  `step=revoke` with `ok`, `family_revoked`, `client_mismatch`,
  `invalid_grant`, `unsupported_token_type`. Every successor and every
  revocation writes a `credential_created` / `credential_revoked` audit row. A
  family revocation (`reuse`, `sign_out`, `org_deprovisioned`, or a rotation
  that finds a revoked member) writes `family_id` and `family_revoke_reason` on
  every member row. A direct revoke of one credential (`member_revoked`) writes
  them on its siblings, if any; the credential revoked directly carries the
  operator's reason text instead.

### Browser family purge

Each refresh adds one refresh row and one browser credential row, so an active
session adds about 73 of each over its 12 hours. With a browser client
configured, acr-api purges ended families: one bounded purge at startup (a
missing `DELETE` grant fails startup) and then one every 5 minutes, at most 500
rows per statement.

- A family has ended when its absolute end or its revocation is older than
  `ACR_OAUTH_BROWSER_FAMILY_PURGE_GRACE` (default `24h`, must be positive when a
  browser client is configured).
- First the member credentials of ended families go (each is expired or
  revoked by then; a credential still live is never deleted). A member of a
  family that has not ended stays even when it is dead: the next refresh reads
  it. Then the families go, once no member is left; their refresh rows go with
  them (`ON DELETE CASCADE`, run as the table owner, so the runtime role needs
  no `DELETE` on `acr.browser_refresh_tokens`).
- A family's first credential comes from the code exchange, and the device
  authorization that exchange redeemed names it (a foreign key with no delete
  action). It stays until the OAuth purge deletes that device authorization
  (`ACR_OAUTH_REQUEST_PURGE_GRACE` after its expiry); the next browser family
  purge then deletes it by the family end the credential carries.
- The runtime role needs `DELETE` on `acr.client_credentials` and
  `acr.browser_token_families` (the `browser_client` rows of
  `internal/dbacl`; `deploy/compose/acr-db-init.sh runtime-acl` and
  `acr-migrate grant-runtime-acl` grant them when either browser client
  setting is not blank). On Kubernetes set the clients as
  `config.oauth.browserClients` (and `config.oauth.devBrowserRedirectUris` in
  development): the chart renders them for acr-api and for the grant Job.
- Every tick logs one `browser family purge` line at Info, zeros included
  (the loop's heartbeat): `member_rows` (member credentials), `families`
  (deleted) and, after a purge that did not fail, `member_rows_remaining`,
  `families_remaining` (still
  eligible, capped at the batch limit + 1), read the same way as the
  `oauth purge` line. A failed tick logs the fixed warning
  `browser family purge tick failed; retrying on next tick` with the error class
  and table only.

## Approver decision at approval

`ACR_DEVICE_APPROVAL_PDP` (`off` by default, `shadow`, `enforce`) makes a device
approval (`POST /api/v1/oauth/device_approval`) and a consent approve
(`POST /authorize/consent`) ask the policy decision point in auth-service
whether the approver may issue the credential. The architecture page, with the
sequence and component diagrams and the table of every signed token, is
[`docs/device-approval.md`](device-approval.md) (its source is
`internal/auth/device-approval-architecture.md`; the web repository holds the same diagrams and rows).

- web sends a second token with the web assertion: `X-ACR-Approver-Reference`,
  an EdDSA JWT signed with the web assertion key, `typ` `web-approver+jwt`,
  `aud` `auth-service`, 30 seconds, claims `sub`, `org_id`, `sid`,
  `impersonating`, `action` (`acr.credential.issue`) and `req`, the SHA-256 of
  the exact `X-ACR-Web-Assertion` of the same request. It has no repository
  scopes.
- acr checks the pair (`internal/auth/approver_reference.go`): the same key
  rules as the web assertion, `req` over the assertion it verified, the same
  `sub`, `org_id` and `impersonating`, the assertion's `sid` when web signed
  one, and the reference never outlives its assertion. The pair and the
  assertion's own jti record bind the reference to one approval.
- After the local checks (impersonation, the organization's state, the
  repositories within the grant) and before the approval is stored, acr asks
  `POST /v1/authorize` with its workload token, the reference as
  `principal_reference` and `acr.credential.issue` on the organization
  (`internal/auth/approval_decision.go`). Poll and redeem never ask.
- `enforce`: a deny, a missing reference or a reference that failed the pair
  check is `403 access_denied` (consent: `access_denied`); no decision (outage,
  timeout, rate limit, no client) is `503`. The authorization stays pending.
  `shadow` asks, logs `device approval decision` with the outcome and counts
  `acr_device_approval_decisions_total{mode,outcome}`, and never refuses.
- `ACR_DEVICE_APPROVAL_PDP_URL` is auth-service's origin; the call needs the
  workload client (`ACR_AUTH_WORKLOAD_*`). `shadow` or `enforce` without them
  still starts: one ERROR line, and `enforce` refuses every approval.
- At the decision point the reference is not approval-specific: for its 30
  seconds it proves only that the user's session is live and may issue in the
  organization, and only acr-api may present it.

## Per-call access re-check

A user-class credential (class `browser`, `oauth_user` or `native_device`) is
re-checked live on **every** protected call: every route behind the runtime
wrapper (capabilities, context packets, evidence, episodes, the investigation
create, replay and status, the conversation routes and the data routes),
including each call acr-mcp forwards with the user's bearer. acr-api reads the
Dev Health principal access read once per request, after authentication, the
scope check, the rate limit and the client-version check, and before the
handler:

`GET /api/v1/internal/acr/orgs/{org_id}/principals/{approving_user_id}/access[?sid=<session id>]`

with acr-api's workload token (audience `dev-health-api`; a refused token gets
401 or 403 from Dev Health, which acr-api answers 503). `sid` is sent for the browser class only: its credential's bound session
(`session_id`). OAuth user and native device credentials are row-only (no
session), and still get the membership, impersonation, flag and scope checks.
There is no cache across calls; inside one request the read is reused. The
30-second entitlement cache is not used for a user-class call:
`agent_context_runtime` and `ask_dev` come from this read.

`agent_context_runtime` (hosted MCP / ACR) and `ask_dev` (the in-app Ask Dev
chat) are two separate flags, and neither grants the other (CHAOS-14924). The
browser class is the Ask Dev web chat: on the Ask Dev chat routes (evidence,
investigation create, result, submission status, events and cancel, feedback,
threads; marked `x-required-entitlement-browser: ask_dev` in
`contracts/openapi/acr-v1.json`) it needs `ask_dev` only, and on every other
route it needs `ask_dev` and `agent_context_runtime`. Every other user class
(OAuth user, native device) needs `agent_context_runtime` on every route, so
`ask_dev` alone serves no MCP data route. Neither flag is a spend approval: an
investigation runs on the platform model only under the service-model gate
(`acr_service_model` and `platform_model_fallback`), or on the
organization's own model. acr issues credentials with no flag check: web
decides issuance.

| Live answer | acr-api answer |
| --- | --- |
| not a member; impersonating (`impersonating` or `session.impersonating`); browser session not live; Dev Health 404 `acr_organization_unknown` (a user Dev Health does not know is `member: false`) or 400 `acr_access_invalid_sid`; a user-class row without an approving user, or a browser row without a session | 403 `access_denied`. One code for every reason, so the answer says nothing about which exists; the reason is on the Info line `principal access read refused` and on the `access_denied` audit row |
| a required flag off: `agent_context_runtime` (not on an Ask Dev chat route for the browser class), or `ask_dev` for the browser class | 403 `feature_not_enabled` (audit `entitlement_denied`, `source=principal_access`), on every route but capabilities: `GET /api/v1/agent-context/capabilities` is how a client learns what is enabled, so it answers 200 with `entitlements.agent_context_runtime` from this read (false, no tool enabled) and still refuses the rows above |
| effective scope empty | 409 `no_repository` |
| an inventory above its limit: a 503 with `acr_access_project_scope_over_limit` or `acr_access_repository_scope_over_limit`; a read listing above its cap: a 503 with `acr_access_repository_allowlist_too_large` | 503 `upstream_unavailable`, `retryable: false`, audit `access_denied` and an Info `principal access read refused` line with reason `project_scope_over_limit`, `repository_scope_over_limit` or `repository_allowlist_too_large`. Nothing is admitted, and a retry cannot clear it |
| read failed: transport, timeout, a 404 without `acr_organization_unknown` (a route this Dev Health does not serve), any other status, a body that is not exactly `acr_principal_access.v1` for this org, user and session | 503 `upstream_unavailable` (Error line `principal access read failed` with the rejection reason); never 401, never a stale answer |

A granted read writes one Debug line, `principal access read granted`, with
`client_class`, `decision`, `scope_repositories` (the effective scope's size),
`inventory_repositories`, `flags_enforced` (false on capabilities) and
`elapsed_ms`, and no id but the request id. A project-only principal's
granted read writes the same line at Info instead, with three more fields:
`grant_class` (`project_only`), `project_scope_count` and `grant_digest_class`
(`project`), never a project id or the digest value (the project-only decision-visibility change; see
[the project-only design](design/context-fabric-project-only-scope.md#observability)).

**Effective scope.** The credential's repository grant within the
organization's live inventory: every inventory repository the grant allows
(`*` allows all of them, `owner/*` that owner's), normalized and sorted. The
handler runs with the principal narrowed to that list. An empty list is a typed
deny-all, refused 409 `no_repository` before any handler: the principal's
scopes are never set to `[]`, which reads as unrestricted downstream. The one
exception is an organization with no repository inventory whose read carries
`project_scope`: a `*` grant becomes `project_only` on those projects, and every
other grant stays 409 `no_repository` (the project-only principal decode change; see
[the project-only design](design/context-fabric-project-only-scope.md#admission)).

**Kind `organization`**. A read whose `repository_scope` is
`{"kind":"organization"}` (no `repos` key) says the user may read every
repository of an organization that has repositories. A `*` grant stays `*`, as
with a non-empty inventory. A grant that names repositories or owners is kept
as issued: it is the limit of what the caller reads. Any other grant is 409
`no_repository`. A `repos` key beside this kind is a read failure (503).

The OpenAPI lists this 409 on every route behind the access check (every
route in `protectedRoutes()`); `TestEveryProtectedRouteListsNoRepositoryInTheOpenAPI`
fails when one omits it. The credential lifecycle routes and
`oauth/device_approval` do not pass this check; their 409 is a different code.

**Budget.** On the investigation create the read runs inside the request's
budget (min of `X-ACR-Wait-Budget-Seconds` and `ACR_REQUEST_TIMEOUT`, counted
from arrival). When what is left after the read is below the 10-second minimum
the create is 503 `budget_exhausted` (retryable), refused before the repeat
answer, the gates and admission: no submission row and no model attempt. A
user-class create that sends exactly the minimum budget is therefore refused.

**Composition.** Hosted remote entitlement mode wires the Dev Health
entitlement client as the reader, and refuses to start when the entitlement
provider serves no principal access read (fail closed). Local entitlement mode
(development and test only) has no reader: the re-check is off and acr-api logs
a Warn at startup.
Org-bearer, operator, workload and legacy credentials and web assertions carry
no user and are not re-checked.

## Rate limiting

There are two per-address gates against credential guessing, one at each hop, and both count **failed** authentications only. A request that presents **no credential** (no `Authorization` header, and at acr-api no web assertion) is not a failed authentication: it is the first step of an MCP client's authorization discovery. It gets its `401` (at acr-mcp with the `WWW-Authenticate` discovery challenge), the same answer under or over the budget, and it is never counted and never gated; no credential-store or acr-api work is done for it.

- **acr-api** gates every authenticated route it serves. It counts an unknown, revoked, expired or resource-mismatched credential, a malformed bearer, and an invalid or replayed web assertion.
- **acr-mcp** (the hosted `/mcp` endpoint) gates `/mcp` itself, in front of any acr-api call. It counts a malformed bearer (not shaped like an ACR token) and a bearer acr-api answers `401`. A malformed bearer never leaves acr-mcp, so only this gate counts it. It does not count `403` (scope or entitlement), upstream errors or an acr-api `429`.

A request with a valid, unexpired credential does not consume either budget (it never adds to the failure count), and a success does not reset the count. What an address over its failure budget gets depends on what it presents:

- a malformed bearer (and, at acr-api, a web assertion) is refused before any verification: `429` (`rate_limited`, with `Retry-After`) until the window ends;
- a well-formed bearer is verified in the address's **one over-budget verification slot** per process (a constant in code, `auth.OverBudgetVerificationSlots`, no setting). A bearer that verifies is served whatever the budget. A rejected one is counted (in the window where it is decided) and answered with the same `429` and `Retry-After` as a refusal before verification, so a guess learns nothing from the slot it used; that holds even if the window rolls over while it is being verified. The slot is free only when the address has no undecided attempt at all, including attempts it started while still under the budget: while any is undecided, every further well-formed bearer from that address gets that `429` without verification (no queueing), whatever `ACR_AUTH_MAX_IN_FLIGHT` is. So the credential-store work (acr-api) and the acr-api calls (acr-mcp) of an over-budget address are bounded to one at a time per process, and a valid caller that shares an address with a running flood of rejected credentials can get a `429` and must retry. Callers at other addresses are never affected.

Concurrent undecided attempts are bounded separately, per address, by `ACR_AUTH_MAX_IN_FLIGHT` (default `64`): a request that would exceed it gets `429`. Below the budget that bound is what limits a burst of concurrent guesses, which can reach the credential store at most `ACR_AUTH_MAX_IN_FLIGHT` times before failures accumulate and put the address over its budget; below the budget, a valid request is refused only for more than that many simultaneous undecided requests. Guessing is not what the budget makes infeasible: a token carries 256 random bits and is looked up by its hash, so no realistic number of attempts finds one, and a token carries no credential id that an attacker could probe or lock out. The in-flight table obeys `ACR_AUTH_MAX_TRACKED_KEYS` and an attempt's reservation is released the moment its credential is decided (in acr-mcp, before the MCP response is served, so a long-lived stream never holds it).

### Which address is counted

Both gates key on the client address, resolved the same way: the TCP peer address, unless the peer is inside the gate's trusted-proxy list, in which case the rightmost `X-Forwarded-For` hop that is not itself trusted. A peer that is not trusted cannot choose its bucket by sending the header.

| Hop | Setting | Must contain |
| --- | --- | --- |
| acr-mcp | `ACR_MCP_TRUSTED_PROXY_CIDRS` (comma-separated CIDRs and `!<address>` exclusions; chart `acrMcp.trustedProxyCidrs`) | every proxy between the caller and acr-mcp (ingress controller and, where the tunnel or node-network source address is not the caller, that address) |
| acr-api | `ACR_TRUSTED_PROXY_CIDRS` (comma-separated CIDRs and `!<address>` exclusions; chart `config.trustedProxyCidrs`; the render refuses the same variable in `deployment.extraEnv` while it is set) | the acr-mcp pod address range; with a first-party browser client, also the proxies between the browser and acr-api (its `/authorize` limit keys on this address) |

Both lists take the exclusion form go-api and auth-service read: `!<address>` is one IP address, never a network, inside a listed network, and is never a trusted proxy. A node pod range holds the node's own addresses (on single-node k3s `10.42.0.0` and the bridge `10.42.0.1`), from which a host process or a hostNetwork pod reaches acr, so a pod-range list excludes them: `10.42.0.0/24,!10.42.0.0,!10.42.0.1`. A malformed exclusion, or one outside every listed network, refuses start. acr-api logs `trusted proxies` (Info) with `networks` and `exclusions` at startup, and acr-mcp's serving line carries `trusted_proxy_networks` and `trusted_proxy_exclusions`.

acr-mcp states the address it resolved to acr-api as a single `X-Forwarded-For` value on every call it makes with a caller's bearer; it never relays the caller's own header. Without the acr-api setting, acr-api ignores that header and keys every MCP-forwarded failure on the acr-mcp pod address: one bucket for all MCP callers, so 20 bad tokens from anyone would answer `429` to every MCP caller. Without the acr-mcp setting, acr-mcp keys on the peer (the ingress), the same defect at the edge; it logs a `Warn` at startup ("edge gate keys on the peer address") so this is visible. The ingress must also pass `X-Forwarded-For` through (ingress-nginx drops it unless `use-forwarded-headers` is enabled).

Reference deployment (single-node k3s behind a Cloudflare tunnel; values are parameters of that cluster, not defaults): the tunnel reaches ingress-nginx through the NodePort, so nginx sees the node bridge address `10.42.0.1` for every request and, by default, overwrites `X-Forwarded-For` with it. The deployed ingress-nginx ConfigMap sets `use-forwarded-headers: "true"`, `compute-full-forwarded-for: "false"` and `proxy-real-ip-cidr: 10.42.0.1/32` (safe only while the tunnel is the sole path to the origin), so acr-mcp receives `X-Forwarded-For: <real client>` from the ingress pod. The alternative is `forwarded-for-header: CF-Connecting-IP` with the same `proxy-real-ip-cidr`. With `compute-full-forwarded-for: "true"` the header is instead `<client-supplied>, <real client>, 10.42.0.1`. The walk from the right handles both shapes: with `ACR_MCP_TRUSTED_PROXY_CIDRS=10.42.0.6/32,10.42.0.1/32` (ingress controller pod and node bridge) on acr-mcp it lands on the real client, and a client-supplied left entry never wins. `ACR_TRUSTED_PROXY_CIDRS` on acr-api is set to the acr-mcp pod address (`10.42.0.220/32`, or the pod range `10.42.0.0/24`: pod addresses change on restart, the range trades precision for stability). Neither gate reads `CF-Connecting-IP` or `X-Original-Forwarded-For`: only the trusted-proxy walk of `X-Forwarded-For`.

Every acr-mcp request line (`mcp http request`, Info) carries `client_ip`, `gate_decision` (`admitted`, `failure_budget`, `in_flight`, `tracked_keys`, or `unspecified` for a limiter that cannot say) and `gate_reason` (`no_credential_not_counted`, `rejected_counted`, `refused_unverified`, `verification_slot_busy` (logged with `gate_decision` `in_flight`), `verified`, `verified_over_budget`, or `not_counted` for a credential acr-api decided without a failed authentication), so each acr-mcp refusal is logged with its reason and address. acr-api writes one line, `ACR authentication attempt refused`, with the reason (`failure_budget`, `verification_slot`, `in_flight`, `tracked_keys`, `unspecified`), the in-flight count, the address and the request id, for each per-address gate refusal, including a rejected bearer answered `429` from the over-budget slot: at Info for the first `failure_budget` or `verification_slot` refusal of an address in a window and for every `in_flight`, `tracked_keys` or `unspecified` refusal, and at Debug for the further refusals of an over-budget address (so the retry rate does not set the Info volume). A request with no credential writes only a Debug line at acr-api. The `in_flight`, `tracked_keys` and `unspecified` refusals are logged at Info for every refusal (they are bounded by the in-flight cap and the tracked-address table, not by the retry rate of a locked-out address). The 429s of the web-assertion and per-subject limits are separate and do not write this line. The acr-mcp gate is in memory per process, and attempts admitted before the limit was reached can still fail: with N acr-mcp replicas an address can reach the over-budget state after up to about N × (`ACR_AUTH_FAILURES_PER_WINDOW` + `ACR_AUTH_MAX_IN_FLIGHT`) failures in a window. After that, every rejection from its over-budget slot is still counted, so the recorded count keeps rising one rejection at a time; the bound is on concurrency (N verification slots at once, N concurrent acr-api calls), not on the count. The same holds for N acr-api replicas: N concurrent credential-store lookups for an over-budget address.

| Setting | Default | Meaning |
| --- | --- | --- |
| `ACR_AUTH_FAILURES_PER_WINDOW` | `min(20, ACR_REQUESTS_PER_MINUTE)` (`ACR_REQUESTS_PER_MINUTE` defaults to `60`, so `20`) | failed authentications per address per window; acr-api and acr-mcp resolve it with the same loader (`internal/config`), including this fallback |
| `ACR_AUTH_LIMIT_WINDOW` (falls back to `ACR_LIMIT_WINDOW`) | `1m` | fixed window; the count resets when the window ends |
| `ACR_AUTH_MAX_TRACKED_KEYS` | `4096` | tracked addresses; at capacity new addresses are refused until windows expire |
| `ACR_AUTH_MAX_IN_FLIGHT` | `64` | concurrent undecided attempts per address |

`ACR_AUTH_REQUESTS_PER_WINDOW` no longer limits per-address traffic; it bounds only the per-subject budget of web-assertion sessions and the request class (`RequestClassAuth`) of the self-credential lifecycle routes. `GET /api/v1/agent-context/capabilities` is not counted there: it is authenticated on every call and has its own request class (`ACR_CAPABILITIES_REQUESTS_PER_WINDOW`, default `240`, per organization and per credential), because every MCP request resolves its caller through it. acr-mcp keeps no caller cache; authorization is re-checked live each turn.

The auth package includes a deterministic in-memory implementation. Production shared rate-limit storage is owned by the platform observability/rate-limit work and must preserve the same failure-only per-address ceiling.

Proof runs and other scripted clients should reuse one MCP session (one `initialize`, then many `tools/call`) where they can, and should present a valid token: a run that retries with a bad token spends the failure budget for its whole address (a shared proxy or NAT address is shared by every client behind it).
