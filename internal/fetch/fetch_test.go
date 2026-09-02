package fetch

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
	"github.com/flanj-io/mcp-drift-watch/internal/discover"
)

func TestClassifyErrTiers(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"bare 401", fmt.Errorf(`calling "initialize": sending "initialize": Unauthorized`), config.TierAuthRequired},
		{"forbidden", fmt.Errorf("Forbidden"), config.TierAuthRequired},
		{"http 403", fmt.Errorf("unexpected status 403"), config.TierAuthRequired},
		{"method not found code", fmt.Errorf("jsonrpc error -32601: no such method"), config.TierUnsupported},
		{"method not found text", fmt.Errorf("Method not found"), config.TierUnsupported},
		{"unsupported protocol version", fmt.Errorf("jsonrpc error -32022"), config.TierUnsupported},
		{"timeout", context.DeadlineExceeded, config.TierUnreachable},
		{"dns", fmt.Errorf("dial tcp: lookup nope.invalid: no such host"), config.TierUnreachable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, detail := classifyErr(tt.err)
			if got != tt.want {
				t.Errorf("tier = %q, want %q", got, tt.want)
			}
			if detail == "" {
				t.Error("want a non-empty detail")
			}
		})
	}
}

// The detail must never carry more than the error text, and never a header.
func TestClassifyErrTruncatesDetail(t *testing.T) {
	_, detail := classifyErr(fmt.Errorf("%s", strings.Repeat("x", 500)))
	if len(detail) != 200 {
		t.Errorf("detail length = %d, want 200", len(detail))
	}
}

func TestTierAfterDiscover(t *testing.T) {
	tests := []struct {
		name    string
		tier    string
		outcome discover.Outcome
		want    string
	}{
		{
			// The yield this whole probe exists for: gated tool surface,
			// open identity.
			name: "gated tools/list but discover answers is discover_only",
			tier: config.TierAuthRequired, outcome: discover.OK, want: config.TierDiscoverOnly,
		},
		{
			name: "dead tools/list but discover answers is discover_only",
			tier: config.TierUnreachable, outcome: discover.OK, want: config.TierDiscoverOnly,
		},
		{
			name: "gated on both calls stays auth_required",
			tier: config.TierAuthRequired, outcome: discover.AuthRequired, want: config.TierAuthRequired,
		},
		{
			// A pre-2026-07-28 server behind a credential: discover 404s the
			// method, but the auth refusal is still the reason we saw no tools.
			name: "gated tools/list with unsupported discover stays auth_required",
			tier: config.TierAuthRequired, outcome: discover.Unsupported, want: config.TierAuthRequired,
		},
		{
			name: "discover refuses but tools/list only timed out is auth_required",
			tier: config.TierUnreachable, outcome: discover.AuthRequired, want: config.TierAuthRequired,
		},
		{
			name: "old server that rejects both methods is unsupported",
			tier: config.TierUnsupported, outcome: discover.Unsupported, want: config.TierUnsupported,
		},
		{
			name: "live but method-less tools/list with dead discover is unsupported",
			tier: config.TierUnsupported, outcome: discover.Unreachable, want: config.TierUnsupported,
		},
		{
			name: "nothing answered is unreachable",
			tier: config.TierUnreachable, outcome: discover.Unreachable, want: config.TierUnreachable,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tierAfterDiscover(tt.tier, tt.outcome); got != tt.want {
				t.Errorf("tierAfterDiscover(%q, %q) = %q, want %q", tt.tier, tt.outcome, got, tt.want)
			}
		})
	}
}

// Every tier must map onto the legacy spelling, or a stored status file stops
// being readable by the report's normalizer.
func TestLegacyStatusCoversEveryTier(t *testing.T) {
	want := map[string]string{
		config.TierOK:           "ok",
		config.TierAuthRequired: "auth-required",
		config.TierDiscoverOnly: "unreachable",
		config.TierUnsupported:  "unreachable",
		config.TierUnreachable:  "unreachable",
	}
	for tier, spelling := range want {
		if got := legacyStatus(tier); got != spelling {
			t.Errorf("legacyStatus(%q) = %q, want %q", tier, got, spelling)
		}
	}
}

// fail must set both vocabularies at once — the drift between them is exactly
// what the single mapping exists to prevent.
func TestFailSetsBothVocabularies(t *testing.T) {
	st := fail(Status{Server: "x"}, config.TierUnsupported, "boom")
	if st.Tier != config.TierUnsupported {
		t.Errorf("Tier = %q", st.Tier)
	}
	if st.Status != "unreachable" {
		t.Errorf("Status = %q, want the legacy spelling", st.Status)
	}
	if st.Detail != "boom" {
		t.Errorf("Detail = %q", st.Detail)
	}
}

// The discover yield has to be stated even when it is zero: a zero yield is
// the finding that justifies credentialed fetch later.
func TestSummarizeReportsDiscoverYield(t *testing.T) {
	statuses := []Status{
		{Server: "a", Tier: config.TierOK, Status: "ok", ToolCount: 3},
		{Server: "b", Tier: config.TierAuthRequired, Status: "auth-required",
			Discover: &DiscoverRecord{Outcome: string(discover.AuthRequired)}},
		{Server: "c", Tier: config.TierDiscoverOnly, Status: "unreachable",
			Discover: &DiscoverRecord{Outcome: string(discover.OK)}},
	}
	out := Summarize(statuses)
	if !strings.Contains(out, "1 ok, 1 discover_only, 1 auth_required, 0 unsupported, 0 unreachable") {
		t.Errorf("tier totals missing from:\n%s", out)
	}
	if !strings.Contains(out, "attempted on 2 non-ok servers, answered by 1") {
		t.Errorf("discover yield missing from:\n%s", out)
	}
}

func TestSummarizeStatesZeroDiscoverYield(t *testing.T) {
	out := Summarize([]Status{{Server: "a", Tier: config.TierOK, Status: "ok"}})
	if !strings.Contains(out, "attempted on 0 non-ok servers, answered by 0") {
		t.Errorf("want an explicit zero yield, got:\n%s", out)
	}
}

// The status file is the seam between this module and the report module, so
// its field names are part of the contract.
func TestStatusJSONKeepsBothStatusAndTier(t *testing.T) {
	b, err := json.Marshal(Status{
		Server: "s", URL: "https://x/mcp", Status: "unreachable", Tier: config.TierDiscoverOnly,
		ProtocolVersionHeader: "2026-07-28",
		Discover:              &DiscoverRecord{Outcome: "ok", SupportedVersions: []string{"2026-07-28"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"status", "tier", "protocolVersionHeader", "discover"} {
		if _, ok := got[key]; !ok {
			t.Errorf("status JSON missing %q: %s", key, b)
		}
	}
	d, _ := got["discover"].(map[string]any)
	if d["outcome"] != "ok" {
		t.Errorf("discover.outcome = %v", d["outcome"])
	}
}
