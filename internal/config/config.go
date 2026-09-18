// Package config loads servers.yaml, the seed list of MCP servers to snapshot.
package config

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Probe verdicts, the single reachability vocabulary across the repo (see
// internal/probe). servers.yaml records the last UNAUTHENTICATED verdict per
// entry; REPORT.md maps the daily run's own spelling onto the same three.
const (
	StatusReachable    = "reachable"
	StatusAuthRequired = "auth_required"
	StatusDead         = "dead"
)

// Reachability tiers — the vocabulary the daily run records per server in
// data/status/<date>.json. "4 of 19 worked" and "4 of 19 worked, 11 require
// credentials, 4 are dead" are very different findings, and only the second is
// publishable; the three-value status above cannot express the difference
// between a server that has no tools/list for us and one that has nothing at
// all.
//
// TierOK is the only tier that yields a snapshot, and therefore the only one
// that can ever contribute a drift comparison. The rest describe why a server
// could not be snapshotted, which is the reachability finding itself.
const (
	// TierOK: tools/list returned a catalog.
	TierOK = "ok"
	// TierDiscoverOnly: tools/list refused, but server/discover answered. The
	// server is alive and identifies itself; it publishes no tool surface to
	// an anonymous caller. Census material, never comparison material.
	TierDiscoverOnly = "discover_only"
	// TierAuthRequired: refused with 401/403, a WWW-Authenticate challenge, or
	// an MCP auth error.
	TierAuthRequired = "auth_required"
	// TierUnsupported: responded, but rejected the method (-32601) or the
	// protocol version. A live server too old (or too partial) to answer.
	TierUnsupported = "unsupported"
	// TierUnreachable: DNS/TLS/timeout/5xx — no answer at all.
	TierUnreachable = "unreachable"
)

// Kind says what a server is, so a reader can tell a documentation server from
// a product API without inferring it from the name. Documentation servers are
// over-represented in the watch because they are what answers anonymously;
// the page says so with these counts.
const (
	// KindDocs serves the operator's documentation: search and read tools.
	KindDocs = "docs"
	// KindAPI is the operator's own product surface: actions on their system.
	KindAPI = "api"
	// KindHub aggregates third-party tools, actors or spaces.
	KindHub = "hub"
	// KindData is read-only reference or lookup data: weather, geocoding,
	// registries, catalogs.
	KindData = "data"
)

// Tier records whether an entry's operator is a name a reader recognises. The
// watch collects both — sample size is scarce — but a drift claim made over
// long-tail servers is a claim about the ecosystem, not about vendors, so the
// report and the site have to be able to tell them apart.
const (
	TierVendor   = "vendor"
	TierLongTail = "long-tail"
)

type Server struct {
	Name      string `yaml:"name"`
	URL       string `yaml:"url"`
	Transport string `yaml:"transport"`
	// Auth is one of:
	//   none
	//   bearer:<secret-name>          Authorization: Bearer $SECRET
	//   sentry-bearer:<secret-name>   Authorization: Sentry-Bearer $SECRET (Sentry's custom scheme)
	//   basic:<secret-name>           Authorization: Basic base64($SECRET); secret is "user:token"
	//   paypal-client-credentials     Bearer minted from MCP_PAYPAL_CLIENT_ID/MCP_PAYPAL_CLIENT_SECRET
	//   plaid-client-credentials      Bearer minted from MCP_PLAID_CLIENT_ID/MCP_PLAID_SECRET
	// Secret names refer to Actions secrets passed as env vars; values never
	// appear in this repo. See docs/enabling-fetch.md.
	Auth        string `yaml:"auth"`
	SourceOfURL string `yaml:"source_of_url"`
	// Status is the entry's last UNAUTHENTICATED probe verdict — reachable |
	// auth_required | dead (cmd/probe's vocabulary). It records why the entry
	// is on the list and is what REPORT.md's footer counts. It is NOT the daily
	// run's reachability: a server with a credential configured can be
	// auth_required here and still snapshot every day. Live status is recorded
	// per run in data/status/<date>.json.
	Status string `yaml:"status"`
	// FirstSeen is the date (YYYY-MM-DD) this endpoint was first verified by a
	// probe run — provenance for when the entry entered the watched set.
	FirstSeen string `yaml:"first_seen,omitempty"`
	// Tier is vendor | long-tail — see TierVendor.
	Tier string `yaml:"tier"`
	// Operator is the name a reader recognises the server by ("Neon",
	// "Microsoft"); Kind is docs | api | hub | data — see KindDocs.
	Operator string `yaml:"operator"`
	Kind     string `yaml:"kind"`
	// CABundle optionally names a repo-relative PEM file of public CA certs to
	// trust for this server instead of the system pool (for endpoints whose
	// served chain roots outside standard Linux trust stores — see certs/).
	CABundle string `yaml:"ca_bundle,omitempty"`
	// Discovery marks a server whose tools/list returns discovery meta-tools
	// in place of its catalog, and says how the watch may reach the catalog
	// behind them. Heuristics may only NOMINATE a server for this block; a
	// server is meta-gated in the dataset only when a human wrote it here
	// (ruling R-E, Idan 2026-09-17). Nil for every ordinary server.
	Discovery *Discovery `yaml:"discovery,omitempty"`
}

// Discovery strategies, ordered by determinism (brief §2.2).
const (
	// StrategyFullEndpoint lists a sibling endpoint that serves the whole catalog.
	StrategyFullEndpoint = "full_endpoint"
	// StrategyConnectSelection passes the server's connection-time selector for "all".
	StrategyConnectSelection = "connect_selection"
	// StrategyToolsetEnable lists toolsets, enables each within ONE connection,
	// and re-lists. Public, unauthenticated servers only (R-E).
	StrategyToolsetEnable = "toolset_enable"
	// StrategySearchEnumerate calls the search meta-tool and unions the results.
	StrategySearchEnumerate = "search_enumerate"
	// StrategyNone records a meta-gated server the watch does not expand, with
	// the reason (e.g. sentry: credentialed, and the watch expands with no
	// credentials).
	StrategyNone = "none"
)

// DefaultDiscoveryBudget is R-E's politeness budget: at most this many
// requests per server per watch run, EVERY request counted (initialize,
// tools/list, search, enable, lookups).
const DefaultDiscoveryBudget = 50

// Discovery is a server's explicit meta-tool configuration.
type Discovery struct {
	Strategy string `yaml:"strategy"`
	// MetaTools are the discovery meta-tools (and any dispatcher) on the
	// surface. They are excluded from the domain catalog and never counted as
	// a removed or added domain tool.
	MetaTools []string `yaml:"meta_tools"`
	// Dispatcher names the generic call tool, if any. The watch NEVER calls
	// it; it is named so the guard can refuse it by name.
	Dispatcher string `yaml:"dispatcher,omitempty"`

	FullEndpoint      string     `yaml:"full_endpoint,omitempty"`
	Selection         *Selection `yaml:"selection,omitempty"`
	ToolsetListTool   string     `yaml:"toolset_list_tool,omitempty"`
	ToolsetEnableTool string     `yaml:"toolset_enable_tool,omitempty"`
	// ToolsetArg is the argument name the enable tool takes the toolset id
	// under (default "toolset").
	ToolsetArg    string   `yaml:"toolset_arg,omitempty"`
	SearchTool    string   `yaml:"search_tool,omitempty"`
	SearchQueries []string `yaml:"search_queries,omitempty"`
	// SearchQueryArg / SearchLimitArg / SearchLimit shape the search call
	// (defaults "query", "limit", 100). A page that returns SearchLimit
	// results is treated as truncated.
	SearchQueryArg string `yaml:"search_query_arg,omitempty"`
	SearchLimitArg string `yaml:"search_limit_arg,omitempty"`
	SearchLimit    int    `yaml:"search_limit,omitempty"`
	// LookupTool, when set, is an exact-name lookup meta-tool: a not-found
	// from it (JSON-RPC -32602 or an error result) CONFIRMS a tool's absence,
	// which is the only way a partial snapshot may report a removal. LookupArg
	// defaults to "name".
	LookupTool string `yaml:"lookup_tool,omitempty"`
	LookupArg  string `yaml:"lookup_arg,omitempty"`
	// Budget overrides DefaultDiscoveryBudget for this server.
	Budget int `yaml:"budget,omitempty"`
	// Reason is mandatory for StrategyNone: why the catalog is not expanded.
	Reason string `yaml:"reason,omitempty"`
}

// Selection is a connection-time selector, sent as an HTTP header.
type Selection struct {
	Header string `yaml:"header"`
	Value  string `yaml:"value"`
}

// EffectiveBudget is the request budget for this server's run.
func (d *Discovery) EffectiveBudget() int {
	if d == nil || d.Budget <= 0 {
		return DefaultDiscoveryBudget
	}
	return d.Budget
}

// DiscoveryTools is every tool the watch may ever CALL on this server: the
// configured discovery meta-tools, and nothing else. The dispatcher and every
// domain tool are outside it by construction (R-E).
func (d *Discovery) DiscoveryTools() map[string]bool {
	out := map[string]bool{}
	if d == nil {
		return out
	}
	for _, n := range []string{d.ToolsetListTool, d.ToolsetEnableTool, d.SearchTool, d.LookupTool} {
		if n != "" && n != d.Dispatcher {
			out[n] = true
		}
	}
	return out
}

func (d *Discovery) validate(server, auth string) error {
	if len(d.MetaTools) == 0 {
		return fmt.Errorf("server %q: discovery needs meta_tools", server)
	}
	for n := range d.DiscoveryTools() {
		if !contains(d.MetaTools, n) {
			return fmt.Errorf("server %q: discovery tool %q is not listed in meta_tools", server, n)
		}
	}
	switch d.Strategy {
	case StrategyFullEndpoint:
		if d.FullEndpoint == "" {
			return fmt.Errorf("server %q: full_endpoint strategy needs full_endpoint", server)
		}
	case StrategyConnectSelection:
		if d.Selection == nil || d.Selection.Header == "" {
			return fmt.Errorf("server %q: connect_selection needs selection.header", server)
		}
	case StrategyToolsetEnable:
		if d.ToolsetListTool == "" || d.ToolsetEnableTool == "" {
			return fmt.Errorf("server %q: toolset_enable needs toolset_list_tool and toolset_enable_tool", server)
		}
		// R-E: enabling a toolset mutates session state on someone else's
		// server; the watch does it only where no credential is involved.
		if auth != "none" {
			return fmt.Errorf("server %q: toolset_enable is allowed only on public, unauthenticated servers (auth %q)", server, auth)
		}
	case StrategySearchEnumerate:
		if d.SearchTool == "" {
			return fmt.Errorf("server %q: search_enumerate needs search_tool", server)
		}
	case StrategyNone:
		if strings.TrimSpace(d.Reason) == "" {
			return fmt.Errorf("server %q: strategy none needs a reason", server)
		}
	default:
		return fmt.Errorf("server %q: invalid discovery strategy %q", server, d.Strategy)
	}
	return nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

type Config struct {
	Servers []Server `yaml:"servers"`
}

// AuthParts splits Auth into its kind and secret name ("" when the kind
// carries no secret name).
func (s Server) AuthParts() (kind, secretName string) {
	if k, v, ok := strings.Cut(s.Auth, ":"); ok {
		return k, v
	}
	return s.Auth, ""
}

func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	seen := map[string]bool{}
	for _, s := range c.Servers {
		if s.Name == "" || s.URL == "" {
			return nil, fmt.Errorf("%s: entry missing name or url", path)
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("%s: duplicate server name %q", path, s.Name)
		}
		kind, secret := s.AuthParts()
		switch kind {
		case "none", "paypal-client-credentials", "paypal-sandbox-client-credentials", "plaid-client-credentials":
			if secret != "" {
				return nil, fmt.Errorf("%s: server %q: auth kind %q takes no secret name", path, s.Name, kind)
			}
		case "bearer", "sentry-bearer", "basic":
			if secret == "" {
				return nil, fmt.Errorf("%s: server %q: auth kind %q requires a secret name", path, s.Name, kind)
			}
		default:
			return nil, fmt.Errorf("%s: server %q has invalid auth %q", path, s.Name, s.Auth)
		}
		switch s.Tier {
		case TierVendor, TierLongTail:
		case "":
			return nil, fmt.Errorf("%s: server %q: missing tier (want %s or %s)",
				path, s.Name, TierVendor, TierLongTail)
		default:
			return nil, fmt.Errorf("%s: server %q has invalid tier %q (want %s or %s)",
				path, s.Name, s.Tier, TierVendor, TierLongTail)
		}
		if strings.TrimSpace(s.Operator) == "" {
			return nil, fmt.Errorf("%s: server %q: missing operator", path, s.Name)
		}
		switch s.Kind {
		case KindDocs, KindAPI, KindHub, KindData:
		case "":
			return nil, fmt.Errorf("%s: server %q: missing kind (want %s, %s, %s or %s)",
				path, s.Name, KindDocs, KindAPI, KindHub, KindData)
		default:
			return nil, fmt.Errorf("%s: server %q has invalid kind %q (want %s, %s, %s or %s)",
				path, s.Name, s.Kind, KindDocs, KindAPI, KindHub, KindData)
		}
		switch s.Status {
		case StatusReachable, StatusAuthRequired, StatusDead:
		case "":
			return nil, fmt.Errorf("%s: server %q: missing status (want %s, %s or %s)",
				path, s.Name, StatusReachable, StatusAuthRequired, StatusDead)
		default:
			return nil, fmt.Errorf("%s: server %q has invalid status %q (want %s, %s or %s)",
				path, s.Name, s.Status, StatusReachable, StatusAuthRequired, StatusDead)
		}
		if s.Discovery != nil {
			if err := s.Discovery.validate(s.Name, s.Auth); err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
		}
		seen[s.Name] = true
	}
	return &c, nil
}
