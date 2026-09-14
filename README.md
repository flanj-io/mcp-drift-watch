# mcp-drift-watch

**Private until launch. Internal doc.** Publishing this dataset is a manual,
deliberate act at launch — nothing in this repo publishes, posts, or opens
anything publicly, ever. The repo flips public *with its full history*: the
dated commit trail is the provenance proof for the dataset, which is also why
nothing sensitive may ever land in a commit.

## What this measures

How often remote MCP servers change their tool contracts. An MCP tool is a
contract — `name`, `description`, `inputSchema`, optional `outputSchema` — and
agents consume it verbatim from `tools/list`. Every day this repo snapshots that
surface for the servers in `servers.yaml` (61 as of 2026-08-27: the original
vendor set — Stripe, GitHub, PayPal, Visa, Linear, Notion, Sentry, Cloudflare,
Atlassian, Vercel, Hugging Face, Supabase, Neon, Square, Shopify, Twilio, Plaid,
Slack, Apify, ZoomInfo — plus 39 anonymously-reachable servers promoted from the
first discovery probe). The calendar time the dataset accrues is the point: by
launch it shows, with commit-history provenance, how live these contracts really
are.

Sample size is the binding constraint, and auth is why: most remote MCP servers
refuse `tools/list` without credentials. Widening the watched set therefore
means finding servers that answer anonymously — see **Widening the seed list**
below.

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
- `data/status/<date>.json` — the honest reachability of every server that run,
  as a **tier**: `ok` / `discover_only` / `auth_required` / `unsupported` /
  `unreachable`, with a short detail. (The older three-value `status` field is
  still written alongside it so stored history stays readable; `tier` is the
  field to read.) When `tools/list` returns no catalog, the run additionally
  makes one **unauthenticated `server/discover` call** and records its outcome
  under `discover` — see "Reachability tiers" below.

Snapshots are deterministic (tools sorted by name, date-only, no timestamps),
so a re-run within the same day is a no-op unless the server itself changed.

`servers.yaml`'s `status` field is each entry's last **unauthenticated** probe
verdict (`reachable` / `auth_required` / `dead`), not the daily run's
reachability — an entry with a credential wired is routinely `auth_required`
there and still snapshots every day.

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

## What the report publishes

Three numbers, each with its denominator. `REPORT.md` and `data/summary.json`
carry all three; the rendered page describes them in its `Dataset` JSON-LD.

**1. `outputSchema` coverage.** What share of published MCP tools declare an
output schema at all — the blind spot behind response-side drift, quantified.
Counted over each server's latest snapshot, from the schema **as published**.
An `outputSchema` of `{}` is not counted: it is a valid schema that constrains
nothing, and counting it would be the most flattering possible reading. The
report also breaks out non-trivial `inputSchema`, schemas that **compose**
(`oneOf`/`allOf`/conditionals/`$ref` — legal since revision 2026-07-28 and
harder to validate against than a flat object), and **non-object roots**, also
newly legal. A non-object root is counted only where a root `type` is actually
declared; an absent type is ambiguous, not evidence.

The number is recomputed from the stored tools on every run rather than read
back from the percentage each snapshot stores. The two are computed by
different code in different modules — the shape that silently diverges — so the
report compares them and states any disagreement instead of quietly picking
one. It compares through the writer's own truncating formula, because a
rounding difference is not a divergence and a false alarm on the headline is
worse than none.

**2. Reachability tiers.** "38 of 76 worked" and "38 worked, 18 require
credentials, 0 are dead" are very different findings, and only the second is
publishable. See the table below.

**3. Protocol-version census.** Which revision servers actually report. A
version taken from a negotiated session is a **floor, not a ceiling** — the
server may support a newer revision than this client settled on — so the report
says how many were *declared* (via `server/discover`) rather than negotiated.
This also tells the collector-side work how much pre-2026-07-28 shape the SDK
still has to read.

Where a percentage rests on fewer than 10 servers the report says so in the
rendered text, rather than presenting it as a population estimate.

### Reachability tiers

| Tier | Meaning |
|---|---|
| `ok` | `tools/list` returned a catalog — the only tier that yields a snapshot |
| `discover_only` | `tools/list` refused, `server/discover` answered — identity and versions, no tool surface |
| `auth_required` | refused with 401/403 or an auth challenge |
| `unsupported` | answered, but rejected the method (`-32601`) or the protocol version |
| `unreachable` | DNS/TLS/timeout/5xx — no answer at all |

A `discover_only` server is **never** a drift-comparison candidate: discover
carries no tools. It counts toward reachability and the version census only.

### `server/discover` yield: zero, measured 2026-09-02

Protocol revision 2026-07-28 makes `server/discover` mandatory **for servers**,
and it is exempt from the stateful session requirement — one JSON-RPC POST, no
initialize, no session id. That made it the cheapest candidate fix for the
reachability ceiling, so the daily run now attempts it, unauthenticated, on
every server that did not answer `tools/list`.

**It yields nothing.** Across all 18 gated servers, zero answered: every one
refuses at the HTTP layer with 401/403 before the method is ever dispatched.
Verified independently with `curl` against Stripe, Linear and Notion.
"Mandatory for servers" is not "reachable without credentials".

This is a finding, not a gap, and it is reported explicitly every run —
including the zero. It settles the cheap option, and leaves the corpus-widening
choice between credentialed fetch (expensive, per-vendor, and arguably changes
what the dataset measures) and publishing over a candidly stated denominator.
That is a positioning call, not an engineering one.

## Widening the seed list

`cmd/probe` is the one-shot discovery command. It takes a candidate list and
reports, per candidate, whether `tools/list` answers with **no credentials at
all**:

```
go run ./cmd/probe -candidates candidates.yaml -timeout 25s -concurrency 12
go run ./cmd/probe -url https://mcp.example.com/mcp        # single endpoint, ad hoc
```

It prints a review table and writes `data/probe/<date>.json` (`-url` mode
writes no file unless `-out` is given, so ad-hoc checks never clobber the
committed probe artifacts). It deliberately **does not write `servers.yaml`** —
promotion is a reviewed step, so a bad discovery run can never quietly enlarge
the watched set — and it never reads a secret, because the question it answers
is specifically about anonymous access.

Every probe runs through the **hardened URL policy** (`internal/probe/harden.go`),
because `-url` and the submission workflow accept stranger-supplied URLs and an
unvalidated probe is an SSRF gadget pointed at our own Actions runners:
https-only, no credentials embedded in the URL, and public unicast addresses
only — every resolved address is checked, not just the first, and the
connection is pinned to an address that passed, so DNS rebinding cannot swap
it — with redirects capped at 5 and each hop re-validated against the same
rules.

Four verdicts, and the split is load-bearing:

| verdict | meaning | reasons |
|---|---|---|
| `reachable` | `initialize` + `tools/list` answered anonymously | `ok` |
| `auth_required` | the endpoint answered and **refused** — it is alive | `oauth-challenge` (a `WWW-Authenticate` naming OAuth protected-resource metadata), `www-authenticate`, `http-401`, `http-403` |
| `dead` | no MCP answer at all | `timeout`, `dns`, `tls`, `connection-refused`, `http-status`, `transport`, `protocol` |
| `rejected` | the probe **refused the URL** by policy — no verdict on the endpoint | `url-scheme`, `url-credentials`, `url-invalid`, `private-address`, `redirect-ceiling` |

"Answered and refused" is a different fact from "never answered", which is why
REPORT.md's footer counts them separately — and "we refused to ask" is a third
fact, distinct from both. A candidate with no declared transport is tried as
streamable-HTTP and then as legacy SSE before it is called dead.

`candidates.yaml` records how the list was built — the live sources, the
selection lanes, and what the registry sweep did and did not cover.

**First run, 2026-08-27:** 117 candidates (including all 22 then-current seed
entries, so the existing list got a verdict on the same footing) → **45
reachable, 70 auth_required, 2 dead**. Of the 70 refusals, 59 were full OAuth
challenges.

**Second run, 2026-09-02:** a registry sweep rather than a re-probe. Paging the
official registry turned up **2,874 remote server URLs not already known here**;
the 400 most recently updated were probed → **219 reachable, 168 auth_required,
13 dead, 0 rejected by policy**. Of the 168 refusals, 143 were full OAuth
challenges. Result: `data/probe/2026-09-02.json`.

The reachable pool is far larger than the seed needs, which makes *selection*
the interesting problem rather than *discovery*. Twenty were promoted (see
"Current seed" above); the rest stay in the artifact. The pool's own
`outputSchema` rate — 33% of reachable servers publish at least one — is
recorded here so any future promotion can be checked against it for bias.

### Promotion is curated, not automatic

Reachability gets a candidate reviewed; it does not get it watched. 39 were
promoted, then 5 were removed on review against these rules:

- **no tools** — a contract with zero tools cannot drift
- **no identifiable operator** behind the domain
- **content-farm publisher** — one of dozens of near-identical registry entries
  from a single account
- **anonymous operator with a large tool surface** — it would dominate the
  findings the way a hub does, without a name anyone can check

Every entry also carries a `tier`:

| tier | meaning |
|---|---|
| `vendor` | an operator a reader recognises, or a long-established niche vendor |
| `long-tail` | a real server, but not a name that carries a claim |

Both are collected — sample size is scarce — but the distinction is load-bearing:
a drift rate measured over long-tail servers is a claim about **the ecosystem**,
not about **vendors**. The site shows the tier and sorts vendors first. Names are
readable vendor-first names (`vonage-docs`, `microsoft-learn`), not registry
slugs; the `-docs` suffix is not decoration, it says *which* of that vendor's
servers is being watched, and docs servers are over-represented because they are
what answers anonymously.

Current seed: **76 entries — 31 vendor, 45 long-tail.** With credentials
attached, the Actions run surveys **67** of them and records 9 as
`auth_required`; anonymously it is 58 and 18. The outputSchema coverage figure
is **not** repeated here: this prose does not move with the daily commits and
went stale within days of being written. The current number, with its
denominator, is in `REPORT.md`'s "outputSchema coverage" section and in
`data/summary.json` (`totals.schema_census`), both regenerated every run.
The last 20 came from a 2026-09-02 sweep of the official MCP registry — 2,874
unknown remote URLs found, 400 probed (`data/probe/2026-09-02.json`), 219
anonymously reachable. They were chosen by registry recency, one per
registrable domain so no single operator dominates, and **without looking at
`outputSchema`**, which would bias the headline coverage number: the picked set
declares it at 35% against the 33% pool rate.

**Reachability is IP-dependent, and a laptop probe overstates it.** Two of the
first twenty (`dubai-wealth-index`, `latzerus-lernbereich`) answered an
anonymous `tools/list` from a residential IP and returned **403 to the GitHub
Actions runner** on the very next run. That is IP gating, not credential
gating: no secret would fix it, and a server that can never be snapshotted from
CI contributes only a permanent `auth_required` row. Both were dropped the same
day and replaced by the same neutral rule. Promotion should therefore be
confirmed by a real Actions run, not by a local probe alone.

### The front door: submissions by issue

Outsiders propose servers through the **"Submit a server to the watch"** issue
template (`.github/ISSUE_TEMPLATE/server-submission.yml`): endpoint URL, who
operates it, why it is worth watching, and whether the submitter operates it
themselves. Opening one triggers `.github/workflows/probe-submission.yml`,
which probes the endpoint unauthenticated through the hardened path and
comments the verdict back — tool count and `outputSchema` coverage when
reachable, the challenge type when auth is required, the policy reason when
rejected.

Two rules the front door never breaks:

- **It never enlarges the watched set on its own.** The workflow touches
  nothing but the issue comment; promotion into `servers.yaml` stays a
  reviewed human step against the curation rules above.
- **It never echoes response bodies or error bodies** — not into comments, not
  into artifacts, not into committed files. The comment is built from the
  classified fields only; `detail` and `auth_challenge` stay in the runner's
  temp dir and die with it. This repo flips public with its full history, so a
  stray error body in a comment would be a permanent leak.

An authenticated server can't join the public watch (the dataset only claims
what it can observe anonymously). The probe's comment and the site's capture
section both point operators of such servers at **watch@flanj.io** instead;
that inbox is a demand signal, nothing more.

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

## Rendering the findings (`cmd/site`)

`REPORT.md` rolls findings up to counts per class, which cannot show that a
vendor flipped a field from `object` to `string`. `cmd/site` renders the
findings themselves — tool, field path, before/after fragments — as one
self-contained HTML page:

```
go run ./cmd/site -out site/index.html -standalone
```

It reads **only** `data/summary.json` + `data/changes.jsonl` (what classify
already committed), so like the fetch path it needs neither the network nor the
private collector module. Without `-standalone` the output is a fragment rather
than a full document. **It writes a file and publishes nothing** — deploying
this dataset is a deliberate, separate act.

The daily workflow renders the page and attaches it to the run as the
`drift-page` artifact, so it is downloadable from any run page by anyone who can
already read this repo. That is not publishing: a workflow artifact is behind
the same access as the repo. GitHub Pages is deliberately NOT used — on a free
org a Pages site from a private repo would be public, which is the launch
decision, not a viewing convenience. `site/` stays gitignored: the page is
derived output, fully reproducible from the two JSON files, and committing a
regenerated 60KB file every day would add churn and no provenance.

The page has two tabs — **servers reporting data** (the default) and
**findings** (paginated, 25 per page, since the feed only grows) — and, above
the footer, the **add-a-server capture**: public endpoints link to the issue
template, authenticated servers get a `mailto:watch@flanj.io` with a prefilled
subject. The copy is deliberately a capture, not an announcement — it promises
no hosted tier and describes no features; the inbox volume is the demand
signal, and a test pins that ceiling.

**The page reports BREAKING and DESCRIPTION only.** `NON_BREAKING` — a hub
adding tools or optional fields — is expected behaviour and swamps everything
else (225 of 245 findings on 2026-08-27), so it is classified and stored but not
reported. The count of what was excluded is shown, never silently dropped.

Severity mirrors the collector's own mapping for a definition change
(`internal/drift.definitionChangeFinding`), so the page and the product agree on
what is serious:

| classifier class | severity | colour |
|---|---|---|
| `BREAKING` | `breaking` | red |
| `DESCRIPTION` | `warning` | yellow |
| `NON_BREAKING` | `info` | not reported |

Note the store's red tier is `breaking`, not `error` — `model.SeverityBreaking`.

A `DESCRIPTION` finding renders as a **word-level diff of the wording**, with
long unchanged stretches collapsed, because a reworded description is invisible
otherwise. This is the class that surfaces things like Sentry renaming
`search_ai_conversations` to `search_agent_conversations` inside prose an agent
steers on.

**Calendar age and server-day sums are reported as separate numbers.** The
dataset's age is `calendar_days` — distinct dates with data, 5 on 2026-08-28.
Everything else counted here is a sum across servers: `snapshot_days`
(server-days stored) and `comparison_pairs` (server-days compared, one server
observed on two consecutive days). Labelling a sum as though it were a span of
time makes a five-day-old dataset read as long-running, so the page leads with
"days watched" and states the rate per *server-day*.

The headline is the share of server-days that carried a breaking or wording
change, not a mean per server-day, and the page states which server dominates
the findings. On a young, lopsided dataset a mean describes the noisiest server
rather than the ecosystem; that property should survive into any public version.
The full design notes, the `changes.jsonl` field contract, and the questions to
settle before publishing are in the docs vault: `mcp-drift-dataset.md`.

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

- `REPORT.md` — its main table lists **only servers that are reachable in the
  latest run and have at least one observation day**, with observation days and
  comparison pairs per row; a server with no observations cannot contribute to a
  drift-frequency number, so listing it would only dilute the table. When the
  reported set has zero comparison pairs the report says "no drift rate
  computable yet" rather than implying a zero rate. Its footer states, computed,
  how many candidates refuse unauthenticated `tools/list` and how many are
  unreachable. Everything filtered out is retained in `servers.yaml` and
  `data/summary.json` — retained as data, just not reported on.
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
`GOPRIVATE=github.com/flanj-io`.

Tests:

- `go test ./...` (root module) — the probe's verdict classification (every
  reason, including "a refusal outranks a timeout"), an end-to-end probe run
  against a real MCP server plus 401/403/404/timeout/refused handlers, a check
  that the probe never sends an `Authorization` header, seed-file validation
  (status vocabulary, `first_seen`, and that every `reachable` entry carries
  `auth: none`), snapshot serialization (a zero-tool server must write
  `"tools": []`, never `null` — a null there is not a valid `tools/list`
  payload and fails the whole classify pass), and the site rollup + render
  (evidence survives into the page, `auth_required` servers never appear,
  `NON_BREAKING` never appears, severity maps to the collector's vocabulary, the
  concentration caveat is stated, tiers order the table, a malformed seed list
  fails loudly, the tabs and pager are wired, and an empty dataset still
  renders), plus the
  description word-diff (isolates a one-word edit, collapses untouched text,
  and degrades to a block replacement on a full rewrite).
- `cd classify && go test ./...` — a synthetic previous-snapshot fixture battery
  (every class, including a rename with co-occurring changes), an
  idempotent-re-run test, a parse test over every stored real vendor snapshot
  (wrapped and bare `tools` shapes), and report-generation tests over three
  rosters — zero reachable servers, reachable with zero comparison pairs, and
  mixed — asserting that `auth_required` servers never reach the main table and
  that the footer counts are right.
