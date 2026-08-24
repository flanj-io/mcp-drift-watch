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
`servers.yaml`, commits the results here, and then runs `driftwatch classify`
(strictly after the snapshot commit, so a classify failure can never lose the
day's snapshots) and commits the classification. Per server per day the fetch
writes:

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

## Classification (v0.5 Step F)

`driftwatch classify` classifies each server's snapshots against the previous
day's — **using the collector repo's transport-neutral `Contract` + diff
packages** (`contract.ParseToolsList` → `contract.FromToolsList` →
`diff.Classify`), the SINGLE implementation of the definition-diff classifier
(BREAKING / NON_BREAKING / DESCRIPTION, v0.5 spec §4 Step A, §5). Nothing in
this repo re-implements any classification rule; the pinned collector
pseudo-version is recorded in every report.

Each run walks the **full stored history** (classification is retroactive by
design), and per classified change appends one line to `data/changes.jsonl` —
stable schema: `date`, `prev_date`, `server`, `class`, `rule`, `tool`,
`field_path`, `before`/`after` schema *fragments* (never whole schemas). The
file is append-only with exact-line dedup, and everything downstream is derived
deterministically from disk, so a re-run within a day changes nothing. It then
regenerates:

- `REPORT.md` — per server: latest honest status, days observed, changes by
  class, `outputSchema` coverage, `listChanged` declared.
- `data/summary.json` — the same rollup, machine-readable, plus totals and the
  classifier version.

The classification code lives in `classify/` — a **nested Go module** on
purpose: it is the only module requiring the private collector module, so the
snapshot path (`cmd/driftwatch fetch`, root module) builds and runs even if
collector-module auth is ever missing or expired. `driftwatch classify` is a
thin launcher for `classify/cmd/driftclassify`. In Actions the collector module
resolves via the `COLLECTOR_READ_TOKEN` secret (see
[docs/enabling-fetch.md](docs/enabling-fetch.md) Tier 0 — **required before the
next cron run**); locally, via your git credentials +
`GOPRIVATE=github.com/vinifera-io`.

Tests (`cd classify && go test ./...`): a synthetic previous-snapshot fixture
battery (every class, including a rename with co-occurring changes), an
idempotent-re-run test, and a parse test over every stored real vendor snapshot
(wrapped and bare `tools` shapes).
