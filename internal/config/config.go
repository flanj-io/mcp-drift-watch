// Package config loads servers.yaml, the seed list of MCP servers to snapshot.
package config

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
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
	Status      string `yaml:"status"` // last manually verified status; live status is recorded per run
	// CABundle optionally names a repo-relative PEM file of public CA certs to
	// trust for this server instead of the system pool (for endpoints whose
	// served chain roots outside standard Linux trust stores — see certs/).
	CABundle string `yaml:"ca_bundle,omitempty"`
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
		seen[s.Name] = true
	}
	return &c, nil
}
