package probe

// The hardened path is what lets the probe accept STRANGER-SUPPLIED URLs —
// the -url flag and the probe-on-issue-open workflow. Without it, a probe
// triggered from a GitHub issue is an SSRF gadget pointed at our own Actions
// runners: "probe https://169.254.169.254/latest/meta-data" or a hostname
// that resolves to a private range.
//
// Policy, enforced in this order:
//   - https only, and no credentials embedded in the URL (static, no I/O);
//   - a literal-IP host must be a public unicast address (static, no I/O);
//   - a hostname's resolved addresses must ALL be public unicast — one private
//     address among public ones is enough to reject, because an attacker
//     controls resolution order — and the connection is pinned to an address
//     that passed the check, so a second resolution (DNS rebinding) cannot
//     swap it;
//   - redirects are capped at maxRedirects and every hop is re-validated
//     against the same rules.
//
// The curated candidates.yaml run gets the same treatment via cmd/probe; only
// tests use the unhardened seam.

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

const maxRedirects = 5

// Rejected is the fourth verdict: the probe REFUSED the URL by policy. It is
// distinct from Dead on purpose — "we would not talk to this" is a different
// fact from "it did not answer", and the front-door comment has to say which.
const Rejected Verdict = "rejected"

const (
	// rejected reasons — the URL failed validation, no verdict on the endpoint.
	ReasonURLScheme       Reason = "url-scheme"       // not https
	ReasonURLCredentials  Reason = "url-credentials"  // userinfo embedded in the URL
	ReasonURLInvalid      Reason = "url-invalid"      // unparseable, or no host
	ReasonPrivateAddress  Reason = "private-address"  // literal or resolved address is not public unicast
	ReasonRedirectCeiling Reason = "redirect-ceiling" // more than maxRedirects hops
)

// PolicyError is a rejection by the hardened path's policy, carrying the
// stable reason the verdict is built from.
type PolicyError struct {
	Reason Reason
	Detail string
}

func (e *PolicyError) Error() string {
	return fmt.Sprintf("probe policy %s: %s", e.Reason, e.Detail)
}

// ipCheck and lookupIP are seams for tests only (httptest servers listen on
// loopback, which the real policy rejects). Production always runs the
// defaults.
var (
	ipCheck  = defaultIPCheck
	lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		ips := make([]net.IP, len(addrs))
		for i, a := range addrs {
			ips[i] = a.IP
		}
		return ips, nil
	}
)

// defaultIPCheck accepts public unicast only. IsGlobalUnicast alone is not
// enough: it reports true for RFC1918 and IPv6 unique-local ranges, which is
// exactly what IsPrivate then excludes. Everything else — loopback,
// link-local (169.254/16, fe80::/10), multicast, unspecified, broadcast —
// already fails IsGlobalUnicast.
func defaultIPCheck(ip net.IP) *PolicyError {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return &PolicyError{Reason: ReasonPrivateAddress,
			Detail: ip.String() + " is not a public unicast address"}
	}
	return nil
}

// ValidateURL runs the static (no-I/O) policy checks. It returns nil for a
// hostname it cannot judge without DNS — the resolved addresses are checked at
// dial time by safeDialContext.
func ValidateURL(raw string) *PolicyError {
	u, err := url.Parse(raw)
	if err != nil {
		return &PolicyError{Reason: ReasonURLInvalid, Detail: truncate(err.Error())}
	}
	if u.Scheme != "https" {
		return &PolicyError{Reason: ReasonURLScheme,
			Detail: fmt.Sprintf("scheme %q; only https endpoints are probed", u.Scheme)}
	}
	if u.User != nil {
		return &PolicyError{Reason: ReasonURLCredentials, Detail: "credentials embedded in the URL"}
	}
	host := u.Hostname()
	if host == "" {
		return &PolicyError{Reason: ReasonURLInvalid, Detail: "no host"}
	}
	if ip := net.ParseIP(host); ip != nil {
		if perr := ipCheck(ip); perr != nil {
			return perr
		}
	}
	return nil
}

// safeDialContext resolves the host itself, rejects if ANY resolved address
// fails the policy, and dials only an address that passed — so the address
// checked is the address connected to, whatever DNS says next time. record
// stores the policy error where verdict classification can find it, because
// the error text itself may be rewrapped beyond recognition by the HTTP and
// MCP layers.
func safeDialContext(record func(*PolicyError)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 15 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := lookupIP(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
		}
		for _, ip := range ips {
			if perr := ipCheck(ip); perr != nil {
				perr = &PolicyError{Reason: perr.Reason, Detail: host + ": " + perr.Detail}
				record(perr)
				return nil, perr
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, derr := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}
}

// hardenedCheckRedirect caps the hop count and re-validates each hop's URL
// against the same static policy as the original. The IP layer of each hop is
// covered by safeDialContext regardless.
func hardenedCheckRedirect(record func(*PolicyError)) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			perr := &PolicyError{Reason: ReasonRedirectCeiling,
				Detail: fmt.Sprintf("more than %d redirects", maxRedirects)}
			record(perr)
			return perr
		}
		if perr := ValidateURL(req.URL.String()); perr != nil {
			record(perr)
			return perr
		}
		return nil
	}
}

// PublicTransport is an http.Transport that connects only to public unicast
// addresses, checked on every resolved address at dial time, so a hostname
// that later resolves to a private, loopback or link-local address (a cloud
// metadata service, say) is refused. Redirect hops dial through the same
// check. tlsCfg, when non-nil, replaces the default TLS configuration (for a
// server's ca_bundle).
func PublicTransport(tlsCfg *tls.Config) http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	harden(t, func(*PolicyError) {})
	if tlsCfg != nil {
		t.TLSClientConfig = tlsCfg
	}
	return t
}

// harden makes t dial only addresses that pass the policy. It also drops any
// proxy: with a proxy the transport dials the proxy, and the proxy resolves
// and connects to the target, so the dial-time check would never see it.
func harden(t *http.Transport, record func(*PolicyError)) {
	t.Proxy = nil
	t.DialContext = safeDialContext(record)
}
