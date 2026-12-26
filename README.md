<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/flanj-io/collector/main/docs/brand/flanj-lockup-dark.svg">
  <img alt="Flanj" src="https://raw.githubusercontent.com/flanj-io/collector/main/docs/brand/flanj-lockup.svg" width="166" height="48">
</picture>

# MCP drift watch

**How often do MCP tool contracts change underneath the agents calling them?**

A daily, dated record of every remote MCP server's `tools/list`, with each change classified.

[![Code: Apache-2.0](https://img.shields.io/badge/code-Apache--2.0-blue.svg)](LICENSE)
[![Data: CC BY 4.0](https://img.shields.io/badge/data-CC%20BY%204.0-lightgrey.svg)](LICENSE-DATA)
[![daily-snapshot](https://github.com/flanj-io/mcp-drift-watch/actions/workflows/snapshot.yml/badge.svg)](https://github.com/flanj-io/mcp-drift-watch/actions/workflows/snapshot.yml)
[![Site: drift.flanj.io](https://img.shields.io/badge/site-drift.flanj.io-1f2933)](https://drift.flanj.io)

[drift.flanj.io](https://drift.flanj.io) · [flanj.io](https://flanj.io)

An MCP tool is a contract (`name`, `description`, `inputSchema`, optional `outputSchema`), and agents
consume it verbatim. When a server renames a field, tightens an enum or rewords a description, nothing
fails: the agent just starts behaving differently. This repository snapshots those contracts for dozens
of public MCP servers every day, classifies each change as breaking, wording or additive, and publishes
the result. The snapshots, the classification and the history are all here, so every number on the site
can be traced to a commit.

## Browse the data

- **[drift.flanj.io](https://drift.flanj.io)** is the rendered report: headline drift rates, every change
  event, and per-server history.
- **[`REPORT.md`](REPORT.md)** is the same findings as Markdown, regenerated every run.
- **[`data/changes.jsonl`](data/changes.jsonl)** has one classified change per line (date, server, kind,
  severity, rule, tool, field path). [`data/summary.json`](data/summary.json) carries the headline numbers
  with their denominators.
- **[`snapshots/<server>/<date>.json`](snapshots/)** is each server's catalog exactly as served that day.
- The page's `Dataset` JSON-LD block describes the published files for programmatic use.

## Submit a server

Run a public, remote MCP server that answers `tools/list` without credentials?
[Open a submission](https://github.com/flanj-io/mcp-drift-watch/issues/new?template=server-submission.yml).
An automated probe checks the endpoint from GitHub Actions and comments its verdict on the issue, and a
maintainer reviews reachable servers against the [curation rules](#promotion-is-curated-not-automatic)
before they join the watch. Details in [The front door](#the-front-door-submissions-by-issue).

## Run it locally

Requires Go (see `go.mod`).

```bash
go run ./cmd/driftwatch fetch        # snapshot every server in servers.yaml (credentials optional)
go run ./cmd/driftwatch classify     # classify against the previous day, regenerate REPORT.md
go run ./cmd/site -standalone        # render the site into site/ from the committed record
go run ./cmd/probe -url https://mcp.example.com/mcp   # probe one endpoint, unauthenticated
go test ./...
```

`fetch` and `classify` write today's files into the working tree, so run them on a scratch branch. A
fetch without credentials records credentialed servers as `auth_required`, which is the honest result, and
a laptop can reach servers that refuse the GitHub Actions runner, so a local run is not the record.
[docs/enabling-fetch.md](docs/enabling-fetch.md) explains each provider's credential.

## How it works

### What this measures

How often remote MCP servers change their tool contracts. An MCP tool is a
contract — `name`, `description`, `inputSchema`, optional `outputSchema` — and
agents consume it verbatim from `tools/list`. Every day this repo snapshots that
surface for the servers in `servers.yaml`: a vendor set (Stripe, GitHub,
PayPal, Visa, Linear, Notion, Sentry, Cloudflare, Atlassian, Vercel, Hugging
Face, Supabase, Neon, Square, Shopify, Twilio, Plaid, Slack, Apify, ZoomInfo and
others) plus anonymously reachable servers promoted from discovery sweeps and
submissions. The current count is in `REPORT.md`. The calendar time the dataset accrues is the point: over time it
shows, with commit-history provenance, how live these contracts really
are.

Sample size is the binding constraint, and auth is why: most remote MCP servers
refuse `tools/list` without credentials. Widening the watched set therefore
means finding servers that answer anonymously — see **Widening the seed list**
below.

### Method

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

### What the report publishes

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
It also shows how much of the ecosystem still speaks a pre-2026-07-28 shape.

Where a percentage rests on fewer than 10 servers the report says so in the
rendered text, rather than presenting it as a population estimate.

#### Reachability tiers

| Tier | Meaning |
|---|---|
| `ok` | `tools/list` returned a catalog — the only tier that yields a snapshot |
| `discover_only` | `tools/list` refused, `server/discover` answered — identity and versions, no tool surface |
| `auth_required` | refused with 401/403 or an auth challenge |
| `unsupported` | answered, but rejected the method (`-32601`) or the protocol version |
| `unreachable` | DNS/TLS/timeout/5xx — no answer at all |

A `discover_only` server is **never** a drift-comparison candidate: discover
carries no tools. It counts toward reachability and the version census only.

#### `server/discover` yield: zero, measured 2026-09-02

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

### Widening the seed list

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

#### Promotion is curated, not automatic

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
not about **vendors**. The site does not show the tier or rank by it; it computes
the headline rate per tier once and states the pair in its method section. What
the site shows beside every server is its `operator` (the name a reader
recognises it by) and its `kind` — `docs` / `api` / `hub` / `data` — both required
fields of every entry, validated on load. Names are readable vendor-first names
(`vonage-docs`, `microsoft-learn`), not registry slugs; the `-docs` suffix is not
decoration, it says *which* of that vendor's servers is being watched, and docs
servers are over-represented because they are what answers anonymously.

<!-- seed-counts -->
Current seed: **80 entries — 31 vendor, 49 long-tail.** 62 answer
`tools/list` anonymously and 18 need credentials; the Actions run attaches
credentials to 10 of those.
<!-- /seed-counts -->

These counts come from `servers.yaml` and are rewritten by `cmd/seedcounts`
whenever a submission adds an entry. How many servers a given run actually
reached, and the outputSchema coverage figure, change daily and are **not**
repeated here: they are in `REPORT.md` and `data/summary.json`, both
regenerated every run.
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

#### The front door: submissions by issue

Outsiders propose servers through the **"Submit a server to the watch"** issue
template (`.github/ISSUE_TEMPLATE/server-submission.yml`): endpoint URL, who
operates it, why it is worth watching, and whether the submitter operates it
themselves. Opening one triggers `.github/workflows/probe-submission.yml`,
which probes the endpoint unauthenticated through the hardened path and
comments the verdict back — tool count and `outputSchema` coverage when
reachable, the challenge type when auth is required, the policy reason when
rejected. GitHub applies the form's label only for people who can triage the
repository, so the workflow recognises an outsider's submission by its
`[server]` title and labels it itself; applying the `server-submission` label
to any issue queues (or re-queues) a probe of what the issue says now.

A reachable submission then goes through `cmd/submission`, which applies the
curation rules that are mechanical and comments the result: reachable from the
Actions runner, at least one tool, a named operator, URL not already watched,
and fewer than three earlier submissions from the same account. A second
server on an already-watched domain, or one whose name is already in use, is
flagged for review, not blocked. When every blocking rule passes, it appends a
`long-tail` entry to `servers.yaml` on a `submission/issue-<n>` branch, rewrites
the README's seed counts to match, and opens a pull request that closes the
issue, requesting review from the `SUBMISSION_REVIEWER` repository variable.
The judgment calls (whether the operator is checkable, `tier`, `kind`, naming)
are a checklist in the pull request body. After merge, the next daily run
takes the server's first snapshot and redeploys the site.

Two rules the front door never breaks:

- **It never enlarges the watched set on its own.** It never commits to
  `main`; a submission joins `servers.yaml` only when a maintainer merges its
  pull request after reviewing it against the curation rules above.
- **It never echoes response bodies or error bodies** — not into comments, not
  into artifacts, not into committed files. The comment is built from the
  classified fields only; `detail` and `auth_challenge` stay in the runner's
  temp dir and die with it. This repo is public with its full history, so a
  stray error body in a comment would be a permanent leak.

An authenticated server can't join the public watch (the dataset only claims
what it can observe anonymously). The probe's comment and the site's capture
section both point operators of such servers at **watch@flanj.io** instead;
that inbox is a demand signal, nothing more.

### Snapshot format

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

### Rendering the findings (`cmd/site`)

`REPORT.md` rolls findings up to counts per class, which cannot show that a
vendor flipped a field from `object` to `string`. `cmd/site` renders the
findings themselves as one self-contained HTML page, and publishes the record
beside it:

```
go run ./cmd/site -out site/index.html -standalone
```

It reads `data/summary.json` + `data/changes.jsonl` (what classify already
committed) plus `servers.yaml` for operator, kind and tier, and the run records
under `data/status/` for the calendar coverage; for the lead event only, it
reads the two snapshot headers (tool count, `serverInfo.version`, protocol
revision). Like the fetch path it needs neither the network nor the
collector module. Without `-standalone` the output is a fragment. **It writes
files and publishes nothing** — deploying is the `site` job in the daily
workflow, which hands the `site/` directory to GitHub Pages at `drift.flanj.io`,
gated by the `SITE_PUBLIC` repository variable (noindex and no cross-link until
it is exactly `true`). `site/` is gitignored: derived output, reproducible from
the committed record.

**The page** (Blueprint design idiom, plain CSS, no build step, JS optional):

1. the **largest change event** in the window, chosen by the data — today Neon
   on 2026-08-29: 35 → 101 tools, 93 input properties removed, 53 required
   added, parameters renamed camelCase → snake_case, `serverInfo.version`
   unchanged at 1.0.0 — with the rename pairs rendered side by side;
2. **the number**: the share of comparison days that carried a breaking or
   wording change, with its real denominator, three tiles (rate, breaking rows,
   wording rows) and the honesty block beside them (one server on one day, the
   additive count, the age of the watch, how many rows needed credentials);
3. **change events** — one collapsible row per server per day (native
   `<details>`), opening into per-finding rows: rule id and its one-sentence
   consequence, tool, wrapped field path, the fragment as served before ≠ after
   (depth-limited, full fragment on disclosure), the word diff for wording
   changes, a cross-day flap marker ("returned to the … shape"), the two
   snapshot keys as links, a stable anchor and "copy JSON". Filters (text,
   severity, rule, anonymous-only) and pagination over events;
4. the **servers** table: operator · kind · anonymous/credentialed · tools ·
   days · comparison days · events · breaking · wording · outputSchema as
   `n / N` · negotiated MCP revision; sortable, events-descending by default,
   the endpoint and an anonymous `curl … tools/list | jq` probe on every
   anonymous row;
5. the three published numbers as visible sections — **outputSchema coverage**
   with its denominator and the composing / non-object breakouts,
   **reachability** tiers with "refused ≠ dead" and the zero-yield
   `server/discover` result, the **protocol-revision** census including the
   servers with no evidence;
6. the **method**: the anonymous-`tools/list` filter, the curation rules, why
   docs servers are over-represented, and the ecosystem-vs-vendor sentence with
   the split rate computed per tier;
7. the **add-a-server capture**: public endpoints link to the issue template,
   authenticated servers get a `mailto:watch@flanj.io`. The copy is a capture,
   not an announcement — no hosted tier, no features; a test pins that ceiling.

**`robots.txt` and `sitemap.xml`** are always written beside the index, gated
the same way: not public is `Disallow: /` with no `Sitemap:` line, public is
`Allow: /` plus a `sitemap.xml` listing the index, the rules glossary and
every reported server's page — the same set `-pages` actually wrote, read off
the summary rather than the directory so the two can never disagree.

**Beside the index, as a directory** (default; `-pages=false` to skip): one page
per reported server at `s/<server>/` — operator, kind, endpoint, auth posture
and probe, tools, days, revision, coverage `n / N`, the server's event timeline
with every event expanded, and its tool inventory from the latest snapshot —
and the rules glossary at `rules/`: every rule id the classifier can emit, its
class, trigger, consequence and one worked example from the record. Both are
full documents, gated and themed like the index; `-standalone` still governs
the index's own shell.

**Published beside `index.html`** (default; `-exports=false` to skip):
`changes.jsonl` and `summary.json` verbatim, `findings.json` (the rendered row
set with anchors, snapshot keys and raw fragments), `servers.json`,
`rules.json` (every classifier rule id with kind, severity, trigger and consequence),
`status/<date>.json` for every run, and the two snapshots behind every rendered
finding under `snapshots/<server>/<key>.json` — nothing else from `snapshots/`.

**Every finding carries two separate fields** (since 2026-09-17): a
**kind** — what moved: `catalog`, `input`, `output` or `wording` — and a
**severity** — how much it matters: `BREAKING`, `WARNING` or `INFO`. A kind never
implies a severity. They replace the single `class` (BREAKING / NON_BREAKING /
DESCRIPTION), which mixed the two. Severity comes from ONE table in the
collector (`contract/diff/severity.go`); the page lower-cases it to
the collector store's vocabulary and renders kind and severity as two labels:

| severity | rendered as | examples |
|---|---|---|
| `BREAKING` | red, bolted chip | a tool removed; a declared output field removed, renamed or retyped |
| `WARNING` | copper, bolted chip | a new required param; a reworded description; a new output enum value; an optional output field no longer declared |
| `INFO` | info chip | an input param renamed, narrowed or removed |

**Additive changes are not reported at all** — a new tool, a new optional
param, a widened input, a newly declared output schema. They never reach
`data/changes.jsonl`. A description counts **once per tool per day**, and an edit
that changes only whitespace, case or punctuation does not count.

**The unit is the change event:** one server on one day with at
least one finding, taking the severity of its most serious one. The headline is
the share of comparison days carrying a WARNING-or-BREAKING event; the BREAKING
event count is its own tile. Rows are detail. There is no per-server
concentration figure on the page: once the excluded subtree is out, there is
no concentration to report.

**Declared exclusions.** A server may list schema subtrees in `servers.yaml`
(`exclude_field_paths`, each with a mandatory `reason`) whose changes are not
classified. Config only, never a heuristic; every exclusion is published in the
page's method section and in `summary.json`. Today: apify's
`output.storages.datasets.default.itemsSchema`, which the provider itself
describes as inferred from past crawls and not returned in the response.

**The page refuses to publish two numbers.** `cmd/site` recomputes the event
and row counts from `changes.jsonl` and fails the build if they disagree with
`summary.json`, and it refuses any `summary.json` older or newer than the shape
it reads (`schema_version` 3).

A `wording` finding renders as a **word-level diff of the wording**, with
long unchanged stretches collapsed, because a reworded description is invisible
otherwise. This is the class that surfaces things like Sentry renaming
`search_ai_conversations` to `search_agent_conversations` inside prose an agent
steers on.

**Every count on the page comes from one row set** — the reported findings
of the reported servers, folded so that several observations of one field
on one day are one row — so the tiles, the events, the rule bar and the servers
table cannot disagree. **The rate is a share of comparison days**, not a mean
per server-day: one release that touches a hundred fields counts once, and a
day observed twice cannot count twice. Calendar age is stated as "N of M days
observed" with the missed days named. The `changes.jsonl` field contract is documented above and in
`classify/classify.go`.

### Meta-gated servers (discovery meta-tools)

Some servers answer `tools/list` with a few discovery **meta-tools** — a search
tool, a toolset switch, a generic dispatcher — instead of their catalog.
Baselining that surface baselines the wrapper, not the product. A server is
treated as meta-gated **only** when `servers.yaml` gives it a `discovery:` block
(heuristics nominate candidates internally; they never reclassify anything):

```yaml
discovery:
  strategy: full_endpoint | connect_selection | toolset_enable | search_enumerate | none
  meta_tools: [search_tools, call_tool]   # excluded from the domain catalog
  dispatcher: call_tool                   # named so the guard refuses it
  # full_endpoint / selection: {header, value} / toolset_list_tool + toolset_enable_tool
  # search_tool, search_queries (wildcard "" first), search_limit / lookup_tool
  budget: 50                              # every request counted; default 50
  reason: "…"                             # mandatory for strategy none
```

`internal/expand` resolves the catalog and the snapshot gains an `expanded` block
(`strategy`, `completeness: complete | partial | none`, `reason`, `meta_tools`,
`tools`, per-tool `via`, `confirmed_absent`) beside the untouched surface
`tools`. Guarantees, each asserted in tests against a real MCP mock server:
only discovery meta-tools are ever called (the dispatcher and domain tools are
refused by name, and never appear on the wire); every request — surface
included — counts against the budget, and exhausting it makes the result
`partial`; `toolset_enable` runs only on public, unauthenticated servers, within
one connection, and is recorded unavailable when the enable does not persist; a
connection carrying a credential is never expanded.

The classifier diffs the **effective** catalog (surface ∪ expanded). A catalog
that moves behind meta-tools is **one** `catalog-moved-behind-meta-tools` event
(catalog/INFO), never a removal per hidden tool, and a tool removal is reported
only between two **complete** catalogs or when an exact-name lookup confirmed
the absence. The census counts the expanded catalog where there is one
(`catalog_source`). Which servers are meta-gated is **tracked, never
published**: it lives in `data/internal/meta-gated.json`, which the site never
exports, and the fetcher's per-server meta fields are stripped from the
published `status/` files. Today: `sentry` is `meta_gated_unexpanded` (the only
strategy is search, and it is credentialed).

### Classification

`driftwatch classify` classifies each server's snapshots against the previous
day's — **using the collector repo's transport-neutral `Contract` + diff
packages** (`contract.ParseToolsList` → `contract.FromToolsList` →
`diff.Classify`), the SINGLE implementation of the definition-diff classifier
(kind + severity) — including the
rename pairing: a removed and an added input property on the same tool, in the
same comparison, with the same declared type and names equal after folding case
and `_`/`-`, are ONE `input-property-renamed` row. Nothing in
this repo re-implements any classification rule; the pinned collector
pseudo-version is recorded in every report.

Each run walks the **full stored history** (classification is retroactive by
design), and per classified change appends one line to `data/changes.jsonl` —
stable schema: `date`, `prev_date`, `server`, `kind`, `severity`, `rule`, `tool`,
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
purpose: it is the only module requiring the collector module, so the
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
  every row carries a kind and a severity, INFO-only days are events but never
  move the rate, declared exclusions are published, the build refuses a page
  that disagrees with `summary.json`, tiers order the table, a malformed seed list
  fails loudly, the tabs and pager are wired, and an empty dataset still
  renders), plus the
  description word-diff (isolates a one-word edit, collapses untouched text,
  and degrades to a block replacement on a full rewrite).
- `cd classify && go test ./...` — a synthetic previous-snapshot fixture battery
  (kind and severity on every line, additive changes absent, a rename with
  co-occurring changes), the Neon 2026-08-29 pair (86 renames, 7 removals),
  the apify exclusion on the real snapshots, the wording cap and the
  punctuation-only filter, an
  idempotent-re-run test, a parse test over every stored real vendor snapshot
  (wrapped and bare `tools` shapes), and report-generation tests over three
  rosters — zero reachable servers, reachable with zero comparison pairs, and
  mixed — asserting that `auth_required` servers never reach the main table and
  that the footer counts are right.

## Status

Running daily since 2026-08-24. The record is append-only: snapshots and classifications are committed
by the daily job, and the dated commit history is the dataset's provenance, which is also why nothing
sensitive may ever land in a commit. The fetch and classify path writes to this repository only.

## Contributing

Server submissions go through the [issue form](https://github.com/flanj-io/mcp-drift-watch/issues/new?template=server-submission.yml).
For code, method or classification changes, see [CONTRIBUTING.md](CONTRIBUTING.md). This project follows
a [code of conduct](CODE_OF_CONDUCT.md).

## Security

Please report vulnerabilities privately, not in a public issue. See [SECURITY.md](SECURITY.md).

## License

Code: [Apache License 2.0](LICENSE). Derived data (`data/`, `REPORT.md`, the
published page and its exports): [CC BY 4.0](LICENSE-DATA). Files under
`snapshots/` are each MCP server's tool catalog as its operator served it; that
text is the operator's and is reproduced unmodified as evidence — see
[LICENSE-DATA](LICENSE-DATA).
