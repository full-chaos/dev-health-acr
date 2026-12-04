# ACR user guide: sign in, check and sign out with `acr-mcp`

This guide is for a person who uses `acr-mcp` with an MCP client. It is a path through the
detail pages; each section names the page that holds the full rules.

## 1. Sign in

1. Install `acr-mcp` from a signed release (see the
   [client setup examples](../examples/mcp-clients/README.md)).
2. Set the address of the hosted service, then log in:

   ```bash
   export ACR_API_URL="https://api.dev-health.example.com"
   acr-mcp login
   ```

   `login` prints a verification address and a user code, and opens the address in your browser.
   On a host with no desktop browser, use `acr-mcp login --no-browser`: the address and the code
   are still printed. Open the address on any device, sign in to the web app and type the code.
   The code lives 10 minutes.
3. On macOS and Linux the credential is kept in the OS keyring or in `~/.acr/token` (mode `0600`).
   On Windows nothing is persisted: start the client from a shell that sets `ACR_API_TOKEN`.

The approval grants all current and future repositories of your organization; the web app has no
limited-grant choice today. How the approval works, and what ACR checks, is in
[device approval](../device-approval.md).

## 2. Check that it works

```bash
acr-mcp doctor
```

`doctor` prints JSON. With a valid address and credential it also checks the hosted service. Add
`--offline` to check the local configuration only. Running `login` again when you are already
signed in changes nothing: it verifies the saved credential and says you are logged in.

## 3. Keep the credential safe

- The credential starts with `fcacr_`. Treat it as a password: do not paste it in a chat, a ticket,
  a repository or a client config file. The client configs in the examples do not hold it.
- Source order: `ACR_API_TOKEN`, then the OS keyring, then the token file. See
  [Credential Management](../mcp-sidecar.md#credential-management).
- `acr-mcp login --refresh` replaces the credential in use with a new one and keeps its repository
  scopes.

## 4. Sign out

```bash
acr-mcp logout
unset ACR_API_TOKEN
```

`logout` revokes every configured credential on the server, then removes the local copies. It
cannot unset a variable in your shell, so it reports `ACR_API_TOKEN` and you unset it yourself. If
the hosted service is down, `acr-mcp logout --local` removes the local copies only; the
credentials stay valid on the server until an administrator revokes them.

## 5. When something fails

- `login` ends with a `login: device authorization ...` line:
  [`acr-mcp login` ends without a credential](../mcp-sidecar.md#acr-mcp-login-ends-without-a-credential).
- "credential is not configured", "malformed", a permission error or a timeout:
  [Troubleshooting](../mcp-sidecar.md#troubleshooting).
- A tool call answers `403 access_denied` after it worked before: your access is re-checked on
  every call, so a removed membership or an ended session stops it at once. Ask your organization
  administrator. See [Per-call access re-check](../authentication.md#per-call-access-re-check).
