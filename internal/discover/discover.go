// Package discover performs a one-shot, UNAUTHENTICATED SEP-2575
// `server/discover` probe against an MCP endpoint.
//
// Under protocol revision 2026-07-28 every server MUST implement
// `server/discover`, and the call is exempt from the stateful session
// requirement — so it is a single JSON-RPC POST, with no initialize handshake
// and no session id. That is the whole reason this package exists: a server
// that refuses an unauthenticated `tools/list` may still answer discover,
// because discover advertises identity, capabilities and supported protocol
// versions rather than the tool surface.
//
// What it yields is deliberately narrow. Discover carries NO tools, so a
// server reachable only this way can never contribute a drift comparison; it
// contributes to the reachability tiers and the protocol-version census and
// nothing else. Callers must not treat an `ok` outcome here as a snapshot.
//
// Like internal/probe, this package never reads a secret and never attaches an
// Authorization header: the question it answers is specifically about what an
// anonymous caller can learn.
package discover

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// ProtocolVersion is the revision this probe speaks. `server/discover` was
// introduced by SEP-2575 in this revision; asking an older server for it is
// how we learn it is older.
const ProtocolVersion = "2026-07-28"

// Header is the HTTP header carrying the protocol version. A 2026-07-28 server
// requires it to be present AND to match the _meta field in the body, so both
// are written from the same constant (see newRequest).
const Header = "Mcp-Protocol-Version"

// JSON-RPC error codes that carry meaning for this probe (mcp/shared.go).
const (
	codeMethodNotFound             = -32601
	codeHeaderMismatch             = -32020
	codeMissingClientCapabilities  = -32021
	codeUnsupportedProtocolVersion = -32022
)

// _meta keys defined by the protocol (mcp/protocol.go).
const (
	metaKeyProtocolVersion = "io.modelcontextprotocol/protocolVersion"
	metaKeyClientInfo      = "io.modelcontextprotocol/clientInfo"
	metaKeyServerInfo      = "io.modelcontextprotocol/serverInfo"
)

// maxBody caps how much of a response we read. A discover result is a few
// hundred bytes; anything vastly larger is a misrouted endpoint, not a server.
const maxBody = 1 << 20

// maxDetail bounds a stored error string (matches internal/probe).
const maxDetail = 200

// Outcome is the probe's answer. It is a SUBSET of the reachability tier
// vocabulary in internal/config, and maps onto it directly.
type Outcome string

const (
	// OK: the server answered server/discover with a result.
	OK Outcome = "ok"
	// Unsupported: the server answered, and rejected the method or the
	// protocol version. This is the expected outcome for a pre-2026-07-28
	// server, and it is a POSITIVE finding for the version census.
	Unsupported Outcome = "unsupported"
	// AuthRequired: the endpoint refused discover too (401/403/challenge).
	AuthRequired Outcome = "auth_required"
	// Unreachable: no usable answer (transport failure, non-JSON, bad status).
	Unreachable Outcome = "unreachable"
)

// Result is what one discover attempt learned. Every field beyond Outcome and
// Detail is populated only when the server actually answered.
type Result struct {
	Outcome Outcome `json:"outcome"`
	Detail  string  `json:"detail,omitempty"`
	// HTTPStatus is the status that decided the outcome (0 when none applies).
	HTTPStatus int `json:"httpStatus,omitempty"`
	// SupportedVersions is the server's advertised protocol-version list —
	// the strongest evidence the version census can carry, because it is
	// declared rather than negotiated.
	SupportedVersions []string `json:"supportedVersions,omitempty"`
	// HeaderVersion is the Mcp-Protocol-Version RESPONSE header, when sent.
	HeaderVersion string `json:"headerVersion,omitempty"`
	// ServerName/ServerVersion come from _meta serverInfo, when present.
	ServerName    string `json:"serverName,omitempty"`
	ServerVersion string `json:"serverVersion,omitempty"`
	// Capabilities is the sorted list of capability names the server declared
	// (e.g. "tools", "resources"). Only the names: the shapes are not census
	// material and would bloat the record.
	Capabilities []string `json:"capabilities,omitempty"`
	// JSONRPCCode is the error code when the server answered with one. It is
	// kept because "rejected the method" and "rejected the version" are
	// different facts that both land in the `unsupported` tier.
	JSONRPCCode int `json:"jsonrpcCode,omitempty"`
}

// rpcResponse is the JSON-RPC envelope we decode. DiscoverResult is decoded
// loosely (not into mcp.DiscoverResult) because a probe must survive a server
// that returns a nearly-right shape — a strict decode would turn a partial
// answer into "unreachable" and lose the census evidence in it.
type rpcResponse struct {
	Result *struct {
		SupportedVersions []string        `json:"supportedVersions"`
		Capabilities      map[string]any  `json:"capabilities"`
		Meta              map[string]any  `json:"_meta"`
		Instructions      json.RawMessage `json:"instructions"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// newRequest builds the discover POST. The protocol version is written into
// BOTH the Mcp-Protocol-Version header and the _meta field: a 2026-07-28
// server rejects the request with CodeHeaderMismatch when they disagree or
// when either is missing.
func newRequest(ctx context.Context, url string) (*http.Request, error) {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "server/discover",
		"params": map[string]any{
			"_meta": map[string]any{
				metaKeyProtocolVersion: ProtocolVersion,
				metaKeyClientInfo: map[string]any{
					"name":    "mcp-drift-watch-discover",
					"version": "0.1.0",
				},
			},
		},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	// Streamable HTTP servers may answer a POST with either a JSON body or an
	// SSE stream; accepting both is what makes one request enough.
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set(Header, ProtocolVersion)
	return req, nil
}

// Probe sends one server/discover request and classifies the answer. It never
// retries: the outcome of a single unauthenticated attempt is the measurement.
func Probe(ctx context.Context, url string, client *http.Client) Result {
	req, err := newRequest(ctx, url)
	if err != nil {
		return Result{Outcome: Unreachable, Detail: truncate(err.Error())}
	}
	resp, err := client.Do(req)
	if err != nil {
		return Result{Outcome: Unreachable, Detail: truncate(err.Error())}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		resp.Body.Close()
	}()

	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return Result{Outcome: Unreachable, HTTPStatus: resp.StatusCode, Detail: truncate(err.Error())}
	}
	return classify(resp.StatusCode, resp.Header, b)
}

// classify turns one HTTP answer into a Result. It is separated from the
// request so every branch is testable without a network.
func classify(status int, header http.Header, body []byte) Result {
	res := Result{HeaderVersion: header.Get(Header)}

	// An auth refusal outranks everything else, exactly as in internal/probe:
	// it proves the endpoint is live and speaking, which is a different fact
	// from silence.
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		res.Outcome, res.HTTPStatus = AuthRequired, status
		if c := header.Get("WWW-Authenticate"); c != "" {
			res.Detail = truncate(c)
		}
		return res
	}

	payload, err := payloadOf(header.Get("Content-Type"), body)
	if err != nil {
		res.Outcome, res.HTTPStatus, res.Detail = Unreachable, statusIfError(status), truncate(err.Error())
		return res
	}

	var rpc rpcResponse
	if err := json.Unmarshal(payload, &rpc); err != nil {
		// A non-2xx that did not carry a JSON-RPC body is just a bad status;
		// a 2xx that did not is an endpoint that does not speak MCP.
		res.Outcome, res.HTTPStatus = Unreachable, statusIfError(status)
		res.Detail = truncate("not a JSON-RPC response: " + err.Error())
		return res
	}

	if rpc.Error != nil {
		res.JSONRPCCode = rpc.Error.Code
		res.Detail = truncate(rpc.Error.Message)
		switch rpc.Error.Code {
		case codeMethodNotFound, codeUnsupportedProtocolVersion,
			codeHeaderMismatch, codeMissingClientCapabilities:
			// The server answered and declined: it does not serve discover at
			// this revision. That is the finding, not a failure.
			res.Outcome = Unsupported
		default:
			res.Outcome = Unreachable
		}
		if status != http.StatusOK {
			res.HTTPStatus = status
		}
		return res
	}

	if rpc.Result == nil {
		res.Outcome, res.HTTPStatus = Unreachable, statusIfError(status)
		res.Detail = "JSON-RPC response carried neither result nor error"
		return res
	}

	res.Outcome = OK
	res.SupportedVersions = rpc.Result.SupportedVersions
	for name := range rpc.Result.Capabilities {
		res.Capabilities = append(res.Capabilities, name)
	}
	sort.Strings(res.Capabilities)
	if info, ok := rpc.Result.Meta[metaKeyServerInfo].(map[string]any); ok {
		res.ServerName, _ = info["name"].(string)
		res.ServerVersion, _ = info["version"].(string)
	}
	return res
}

// payloadOf extracts the JSON-RPC message from either a plain JSON body or an
// SSE stream. Streamable HTTP lets a server answer a POST either way, and the
// choice is the server's, not ours.
func payloadOf(contentType string, body []byte) ([]byte, error) {
	if !strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		return body, nil
	}
	// Take the first `data:` payload — a discover answer is a single message,
	// and any later event belongs to a stream we are not consuming.
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), maxBody)
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if after, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(data, strings.TrimPrefix(after, " "))
			continue
		}
		// A blank line ends the event; stop at the end of the first one that
		// actually carried data.
		if strings.TrimSpace(line) == "" && len(data) > 0 {
			break
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("SSE response carried no data event")
	}
	return []byte(strings.Join(data, "\n")), nil
}

// statusIfError reports the status only when it was not a success, so a
// Result's HTTPStatus stays 0 on the happy path (matching internal/probe).
func statusIfError(status int) int {
	if status >= 200 && status < 300 {
		return 0
	}
	return status
}

func truncate(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) > maxDetail {
		return s[:maxDetail]
	}
	return s
}
