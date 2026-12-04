# ACR administrator guide: credentials, keys and approval

This guide is for the operator of an `acr-api` deployment. It lists what to set, what to rotate and
what to revoke, and points to the page that holds each procedure. It adds no new rule.

## 1. What to set

| Area | Settings | Page |
| --- | --- | --- |
| Trusted web assertions (all three or none) | `ACR_WEB_ASSERTION_ISSUER`, `ACR_WEB_ASSERTION_AUDIENCE`, `ACR_WEB_ASSERTION_JWKS_FILE` | [Operations](../operations.md#tls-origins-and-web-assertions) |
| Approver decision at device approval | `ACR_DEVICE_APPROVAL_PDP` (`off`, `shadow`, `enforce`; default `off`), `ACR_DEVICE_APPROVAL_PDP_URL` | [Device approval](../device-approval.md#6-the-approver-decision-in-acr) |
| OAuth login for hosted MCP clients | `ACR_OAUTH_ISSUER`, `ACR_OAUTH_RESOURCES`, `ACR_OAUTH_CONSENT_URL` | [Authentication](../authentication.md#oauth-login-for-hosted-mcp-clients) |

## 2. Keys and credentials: who holds what

- The web assertion signing key (private) is held by web only. `acr-api` and the auth service hold
  the public keys. See [device approval, section 3](../device-approval.md#3-components-tokens-and-keys).
- A device credential (`fcacr_`) is stored as a SHA-256 digest; its value is shown once at
  issuance. Logs and lists show a short prefix only.
- The `acr-api` workload credential is separate from user credentials. On Kubernetes it uses the
  projected service-account token.
- Never write a key or token value in a ticket, a log, a command line or a repository.

## 3. Routine procedures

| Task | Runbook |
| --- | --- |
| Rotate the web assertion key | [Assertion key rotation](../runbooks/assertion-key-rotation.md) |
| Revoke a lost or leaked credential | [Credential revoke](../runbooks/credential-revoke.md) |
| Rotate the `acr-api` workload credential (Compose) | [Workload rotation](../runbooks/workload-rotation.md) |

## 4. Access is checked on every call

A user credential is re-checked live on every protected call: membership, impersonation, feature
flags and the browser session. A revoked membership stops a credential at once, without a
revoke. The answers (`403 access_denied`, `403 feature_not_enabled`, `409 no_repository`,
`503 upstream_unavailable`) are in
[Per-call access re-check](../authentication.md#per-call-access-re-check).

## 5. A user cannot sign in

Ask for the line `login` printed, then use
[`acr-mcp login` ends without a credential](../mcp-sidecar.md#acr-mcp-login-ends-without-a-credential).
For a refused approval, read the `device approval refused` log line of `acr-api`: its `reason` names
the cause. With `ACR_DEVICE_APPROVAL_PDP` at `shadow`, the line `device approval decision` and the
counter `acr_device_approval_decisions_total` show what `enforce` would do.

## 6. Documentation checks

`bash scripts/docs/verify.sh` checks links, commands, paths and environment names in these pages.
