# Enabling authenticated fetch, provider by provider

Everything code-side is already wired: each entry in `servers.yaml` names its
auth mechanism and Actions-secret name(s), and the fetcher activates them the
moment the secrets exist. **The only remaining work is creating credentials in
each vendor console and adding them as repo Actions secrets** — nothing here
requires a code change. All auth mechanics below were verified against official
vendor docs plus live endpoint probes on 2026-08-24 (agents' findings; sources
in the per-provider notes).

Add a secret either in the repo UI (Settings → Secrets and variables → Actions)
or with `gh secret set <NAME> --repo vinifera-io/mcp-drift-watch` (prompts for
the value; never paste tokens into shell history via `-b`).

Principles: least-privilege everything — we only call `initialize` +
`tools/list`, never a tool, so zero-permission credentials are the right choice
everywhere they're possible. Prefer non-expiring credentials where the vendor
allows; where expiry is forced, calendar the renewal.

## Tier 0 — `COLLECTOR_READ_TOKEN` (not a vendor credential) — ✅ IN PLACE

**Confirmed 2026-08-27.** The secret exists (`gh secret list --repo
vinifera-io/mcp-drift-watch` → `COLLECTOR_READ_TOKEN`, set 2026-08-24T16:00:59Z)
and is demonstrably working: the scheduled runs on 2026-08-25 and 2026-08-26
both completed with their classify step green and pushed `classify: <date>`
commits. Had the secret been missing, the workflow would have stopped at the
explicit `::error::COLLECTOR_READ_TOKEN secret is not set` guard.

⚠️ **Not verifiable from here: the PAT's expiry.** Fine-grained PATs expire (366
days maximum) and GitHub exposes no API to read the expiry of another token, so
this cannot be checked programmatically. When it lapses, every cron run will
snapshot and commit normally and then fail classification — the snapshots keep
accruing, the classifications silently stop. Calendar the renewal.

The classify step (v0.5 Step F) imports the private `vinifera-io/collector`
module (the one classifier implementation) and needs a token to `go get` it in
Actions. **If this secret is ever removed, the daily job's snapshot + commit
steps still succeed — the classification steps fail with a clear error.**

How it was created, for reference when renewing it:

1. GitHub → Settings → Developer settings → Personal access tokens →
   **Fine-grained tokens** → Generate new token.
2. Resource owner: `vinifera-io`; Repository access: **Only select
   repositories** → `vinifera-io/collector`; Permissions: **Contents:
   Read-only** — nothing else. Calendar the expiry renewal.
3. `gh secret set COLLECTOR_READ_TOKEN --repo vinifera-io/mcp-drift-watch`.

The workflow attaches it only via `git config url.insteadOf` on the ephemeral
runner; it is never written to the repo or logs. Locally the module resolves
with your normal git credentials plus `GOPRIVATE=github.com/vinifera-io`
(set once: `go env -w GOPRIVATE=github.com/vinifera-io`).

## Tier 1 — works today, no action (5 servers)

| Server | Why |
|---|---|
| cloudflare-docs | unauthenticated by design |
| twilio (docs) | unauthenticated by design |
| huggingface | anonymous IS the canonical surface — deliberately no token: an authenticated request returns the *account's configured* tool set, which is the wrong thing to measure |
| visa-doc | Visa's documentation MCP server, unauthenticated (found 2026-08-24) |
| visa (VIC `/mcp`) | stays a daily status probe — see Tier 4 |

## Tier 2 — create a static credential, add one secret (7 servers)

### stripe → secret `MCP_STRIPE_TOKEN`
1. Dashboard → Developers → API keys (`dashboard.stripe.com/apikeys`; use the `/test/` sandbox variant to keep risk at zero).
2. **Create restricted key** → "start from zero permissions" → leave every permission at **None** → create (2FA prompt) → copy the `rk_test_...` / `rk_live_...` key.
3. Restricted keys are the documented bearer path for non-OAuth MCP clients. No expiry. Check `dashboard.stripe.com/settings/mcp` isn't restricting MCP access. Zero-permission acceptance of `tools/list` is likely but unverified — if the first run still says auth-required, add a single read permission and re-run.

### github → secret `MCP_GITHUB_TOKEN`
1. GitHub → Settings → Developer settings → Personal access tokens → **Fine-grained tokens** → Generate new token.
2. Repository access: **Public repositories**; Permissions: none. Expiry: up to 366 days (calendar the renewal) — or classic PAT with no scopes if you prefer non-expiring.
3. PAT bearer is officially documented; no Copilot seat needed for listing. Readonly endpoint variants exist (`.../mcp/readonly`) but we deliberately watch the default `/mcp/` surface.

### linear → secret `MCP_LINEAR_API_KEY`
1. Linear → Settings → Account → Security & Access → Personal API keys → New API key.
2. Permissions: **Read** only. No expiry unless you set one.
3. `Bearer lin_api_...` is officially documented for `mcp.linear.app/mcp`. Key acts as your user. If workspace admins disabled member API keys, an admin must create it.

### sentry → secret `MCP_SENTRY_TOKEN`
1. sentry.io → account menu → User auth tokens → create token with scopes `org:read` + `project:read`.
2. Long-lived until revoked.
3. The hosted server requires the custom scheme `Authorization: Sentry-Bearer <token>` (plain `Bearer` is reserved for its OAuth tokens) — the fetcher's `sentry-bearer` auth kind handles this; just add the raw token as the secret.

### supabase → secret `MCP_SUPABASE_PAT`
1. Dashboard → Account → Access tokens (`supabase.com/dashboard/account/tokens`) → generate (`sbp_...`), minimal scopes, expiry up to "never".
2. PAT-as-bearer for CI is verbatim in Supabase's MCP docs. Note a broad PAT can reach every project the account can — scope it, or use a dedicated account.

### neon → secret `MCP_NEON_API_KEY`
1. Console → Org Settings → API keys → create a **project-scoped** key (Editor-level, one project), or a personal key under Account settings.
2. No expiry (revoke to kill). API-key bearer is officially documented; works only on `/mcp` (which we use), not the deprecated `/sse`.

### atlassian → secret `MCP_ATLASSIAN_BASIC` (value: `you@example.com:API_TOKEN`)
1. **Org admin first**: enable API-token auth for the Rovo MCP Server (off by default) — admin.atlassian.com, per support.atlassian.com/atlassian-rovo-mcp-server "Configuring authentication via API token" (feature is preview, announced 2026-02).
2. Create a **scoped** API token at id.atlassian.com/manage-profile/security/api-tokens (classic unscoped tokens are rejected). Minimal read scopes (e.g. `read:jira-work`). Forced expiry 1–365 days — calendar the renewal.
3. Secret value is `email:token` — the fetcher base64s it into `Authorization: Basic ...`. Alternative: an org-admin-created **service account API key** works as plain `Bearer` (switch the entry to `bearer:MCP_ATLASSIAN_SA_KEY` if you go that way).

### apify → secret `MCP_APIFY_TOKEN` *(added 2026-08-24)*
1. Apify Console → Settings → API & Integrations (`console.apify.com/settings/integrations`) → personal API token (or a scoped token with minimal read permissions).
2. No expiry unless you set one. Bearer against `https://mcp.apify.com/` unlocks the DEFAULT tool surface (actors + docs categories plus two default actor tools) — the canonical thing to watch. An anonymous mode exists but only for a filtered 4-tool subset via `?tools=`, so we don't use it.

## Tier 3 — two secrets, token minted per run (2 servers)

### paypal → secrets `MCP_PAYPAL_CLIENT_ID` + `MCP_PAYPAL_CLIENT_SECRET`
1. developer.paypal.com/dashboard → Apps & Credentials → **Live** → Create App → copy client ID + secret.
2. The fetcher mints an ~8h access token per run via `api-m.paypal.com/v1/oauth2/token` (client_credentials) and sends it as bearer — exactly the flow PayPal's MCP docs prescribe for non-OAuth clients. No interactive step, ever.
3. Caveat: PayPal's docs mention a `/http` path that currently 404s; we use the live `/mcp`. If the first authenticated run still 401s, try the documented `/sse` path before assuming credential trouble.

### plaid → secrets `MCP_PLAID_CLIENT_ID` + `MCP_PLAID_SECRET`
1. dashboard.plaid.com → Developers → Keys → client ID + **Production** secret. (Hard gate: your team must be approved for Production with ≥1 product — there is no sandbox MCP.)
2. The fetcher mints a 15-minute token per run via `production.plaid.com/oauth/token` with scope `mcp:dashboard` and sends it as bearer — verbatim from Plaid's MCP docs. Tools are read-only dashboard diagnostics.

## Tier 3½ — one interactive mint, then static (1 server)

### slack → secret `MCP_SLACK_USER_TOKEN`
Slack's MCP server only accepts its four partner clients for end-user OAuth, but
the documented custom-app path yields a static token:
1. Create a Slack app (api.slack.com/apps) in the workspace; in the app config, **Agents** section → toggle ON "Slack Model Context Protocol (MCP) Server"; keep `token_rotation_enabled: false` (the docs' sample manifest does).
2. Add minimal user scopes (e.g. `search:read.public`), install the app (subject to workspace app-approval policy), and complete the user-OAuth flow **once** in a browser to obtain the `xoxp-...` user token.
3. That token doesn't expire (rotation off) — store it as the secret. It's workspace- and user-bound; use a low-privilege account. Bot (`xoxb`) tokens are not documented to work.

## Tier 4 — no non-interactive path exists today (5 entries, kept as daily status probes)

- **notion** — vendor FAQ is explicit: non-interactive authorization "Not yet". Revisit when that changes; the daily probe will show if the endpoint's auth posture moves.
- **vercel** — interactive OAuth with an *approved-client allowlist*; probes confirm API tokens are ignored outright.
- **square** — no client_credentials grant, MCP-client allowlist for registration; static-token acceptance undocumented.
- **shopify (setup.shopify.com)** — merchant browser-OAuth only (auth-code+PKCE, no registration endpoint). **Open decision:** Shopify's per-storefront MCP (`<store>.myshopify.com/api/mcp`) is unauthenticated and verified working against real merchants — but it watches a *merchant's* surface, is mid-migration (cart tools sunset 2026-08-31; catalog tools moving to `/api/ucp/mcp` behind agent profiles), so adding one is a scope call, not a credential.
- **visa (VIC `/mcp`)** — fully non-interactive in principle (self-minted JWE bearer: JWT signed with your RSA key, encrypted to Visa's JWKS) but gated on Visa Intelligent Commerce + VTS onboarding (sandbox self-service, production "contact Visa"). If Vinifera enrolls, wiring the `@visa/token-manager` flow is a small adapter.
- **zoominfo** *(added 2026-08-24)* — official hosted server at `mcp.zoominfo.com/mcp`, but auth is interactive Okta OAuth (auth-code + PKCE, no client_credentials); ZoomInfo explicitly points headless use at their REST API instead. Also note their MCP consumes bulk data credits per call — another reason listing-only status probes are the right posture.

Also evaluated and NOT added: **snowflake** — its "managed MCP server" is a per-account object whose tool spec the customer authors, so there is no vendor-controlled contract surface to watch (documented in servers.yaml's excluded block).

## Expected end state

As of 2026-08-27 the seed list is 61 entries, and credentials are no longer the
main lever on sample size — anonymous reachability is. 43 entries are
`reachable` without any credential (4 original + 39 promoted from the first
probe run) and 18 are `auth_required`, of which 9 already snapshot daily with
the secrets above attached. Every secret is env-only; a leaked repo never leaks
a credential.

To widen further, run `cmd/probe` over a fresh candidate list rather than
chasing more vendor credentials — see the README's "Widening the seed list".
The tiers below still describe the 18 `auth_required` entries.
