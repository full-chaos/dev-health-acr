# Runbook: rotate the web assertion key

Web signs a short assertion for every approval, consent and read call it sends to `acr-api`.
`acr-api` verifies it with the public keys in a JWKS file. This runbook replaces the signing key
with a bounded overlap, then retires the old key. The tokens and keys are described in
[device approval](../device-approval.md#3-components-tokens-and-keys); the settings are in
[operations](../operations.md#tls-origins-and-web-assertions).

## Before you start

- The settings of `acr-api`: `ACR_WEB_ASSERTION_ISSUER`, `ACR_WEB_ASSERTION_AUDIENCE` and
  `ACR_WEB_ASSERTION_JWKS_FILE`. All three are set or none.
- The settings of web: `ACR_WEB_ASSERTION_KEY_FILE` (the Ed25519 private key file) and
  `ACR_WEB_ASSERTION_KID`.
- A new Ed25519 key pair with a new `kid`. Keep the private key in a file readable by web only.
  Never put a key value in a ticket, a log, a command line or a repository.
- `acr-api` reads the JWKS file again on every assertion, so no restart is needed. When the auth
  service reads the same Secret for the approver reference (`AUTH_AUTHORIZE_WEB_APPROVER_JWKS_FILE`),
  it needs the same change.
- The key rows kept by the identity service are the operator's. Where a step names the operator, the
  operator of your deployment does it.

## Steps

1. Add the new public key to the JWKS, with its `kid` and no `retire_after`. Keep the old key. Both
   verify now.
2. The operator records the new key row in the key registry of the identity service.
3. Change web's `ACR_WEB_ASSERTION_KID` and the key file it names together, in one deploy. Web
   reads the key file on every request. Do not change only one of them: an assertion with a `kid`
   that does not match its key is refused.
4. Check: an approval signed by web is accepted (`acr-api` answers 2xx), and the log of `acr-api`
   holds no line of class `web_assertion_key_retired`.
5. Set `retire_after` on the old key: an RFC 3339 UTC string with a zero offset, for example
   `"2026-01-02T03:04:05Z"`, at most 24 hours after now. The operator records the same value on
   the old key's registry row.
6. After `retire_after`, remove the old key from the JWKS (and from the registry).

## What to expect

- A key with `retire_after` verifies only while now is before it. There is no clock skew on this
  bound.
- An assertion signed with a retired or unknown key is refused with a bare 401. A retired key also
  writes one Warn line of class `web_assertion_key_retired` with the `kid` and `retire_after`
  (never key material).
- A `retire_after` more than 24 hours after now is refused the same way: that key stops
  verifying at once, it does not get a longer overlap. Use at most 24 hours.
- A malformed `retire_after` refuses the whole JWKS document, not only that key.
- An assertion lives 30 seconds, with 5 seconds of clock skew. Each assertion id is used once;
  the used ids are in PostgreSQL, so every `acr-api` pod refuses a replay.

## Roll back

Before step 6 the old key still verifies unless its `retire_after` has passed. Point web's
`ACR_WEB_ASSERTION_KID` and key file back at the old key, and remove the `retire_after` from it if
needed. After `retire_after` the old key is gone for good: add it again without `retire_after`, or
sign with the new key.

## Related

- [Operations: trusted web assertions](../operations.md#tls-origins-and-web-assertions)
- [Device approval](../device-approval.md)
- [Credential revoke runbook](credential-revoke.md)
