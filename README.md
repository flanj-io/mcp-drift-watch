# mcp-drift-watch

**Private until launch. Internal doc.** Publishing this dataset is a manual,
deliberate act at launch — nothing in this repo publishes, posts, or opens
anything publicly, ever. The repo flips public *with its full history*: the
dated commit trail is the provenance proof for the dataset, which is also why
nothing sensitive may ever land in a commit.

## What this measures

How often official vendor MCP servers change their tool contracts. An MCP tool
is a contract — `name`, `description`, `inputSchema`, optional `outputSchema` —
and agents consume it verbatim from `tools/list`. Every day this repo snapshots
that surface for ~20 official remote servers (Stripe, GitHub, PayPal, Visa,
Linear, Notion, Sentry, Cloudflare, Atlassian, Vercel, Hugging Face, Supabase,
Neon, Square, Shopify, Twilio, Plaid, Slack — see `servers.yaml` for the
verified list and the two candidates excluded for having no hosted endpoint).
The calendar time the dataset accrues is the point: by launch it shows, with
commit-history provenance, how live these contracts really are.

## Method

A daily GitHub Actions job (`.github/workflows/snapshot.yml`, also runnable via
`workflow_dispatch`) runs `driftwatch fetch`, which uses the **official MCP Go
SDK** to do a real `initialize` + paginated `tools/list` against every server in
`servers.yaml`, then commits the results here. Per server per day it writes:

- `snapshots/<server>/<date>.json` — the raw tool definitions as served, plus
  `serverInfo` (name/version), `protocolVersion`, whether `tools.listChanged`
  is declared, tool count, and `outputSchema` coverage %.
- `data/status/<date>.json` — the honest reachability of every server that run:
  `ok` / `auth-required` / `unreachable`, with a short detail.

Snapshots are deterministic (tools sorted by name, date-only, no timestamps),
so a re-run within the same day is a no-op unless the server itself changed.

Auth: each `servers.yaml` entry declares its mechanism — `bearer:<SECRET>`,
`sentry-bearer:<SECRET>` (Sentry's custom scheme), `basic:<SECRET>`
(Atlassian's email:token), or `paypal-client-credentials` /
`plaid-client-credentials` (a short-lived token minted per run from two
secrets, per those vendors' documented machine-to-machine flows). Credentials
live only in Actions secrets, attached as `Authorization` headers at request
time — never written to disk, never logged, never committed. Entries are inert
until their secret exists; until then the fetcher tries unauthenticated and
records the honest `auth-required` status, which itself accrues signal
(endpoints moving, opening up, or breaking is drift too). Interactive-OAuth-only
servers (Notion, Vercel, Square, Shopify's setup endpoint, Visa's VIC endpoint)
stay as daily status probes. **The per-provider setup guide — exactly which
credential to create where — is [docs/enabling-fetch.md](docs/enabling-fetch.md).**

## Snapshot format

```json
{
  "server": "huggingface",
  "url": "https://huggingface.co/mcp",
  "date": "2026-08-24",
  "protocolVersion": "2025-06-18",
  "serverInfo": { "name": "huggingface.co/mcp", "version": "0.4.12" },
  "listChangedDeclared": false,
  "toolCount": 4,
  "outputSchemaCoveragePct": 50,
  "tools": [ { "name": "...", "description": "...", "inputSchema": { }, "outputSchema": { } } ]
}
```

`tools` is the server's own JSON, as received (the Go SDK decodes schemas as
raw JSON, it does not re-infer them).

## What this repo deliberately does NOT do

**No classification.** `driftwatch classify` is a stub — the seam. The
definition-diff classifier (BREAKING / NON-BREAKING / DESCRIPTION) lives in the
collector repo as the transport-neutral `Contract` + diff packages
(v0.5 spec §4 Step A) and will be imported here to run *retroactively* over the
stored snapshots. One implementation, ever. Snapshot-only mode exists so the
dataset accrues calendar time while Steps A–E are built.
