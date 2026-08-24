// Package config loads servers.yaml, the seed list of MCP servers to snapshot.
package config

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

type Server struct {
	Name        string `yaml:"name"`
	URL         string `yaml:"url"`
	Transport   string `yaml:"transport"`
	Auth        string `yaml:"auth"` // "none" | "bearer:<actions-secret-name>"
	SourceOfURL string `yaml:"source_of_url"`
	Status      string `yaml:"status"` // last manually verified status; live status is recorded per run
}

type Config struct {
	Servers []Server `yaml:"servers"`
}

// BearerSecretName returns the Actions-secret / env-var name for a
// "bearer:<name>" auth entry, or "" for auth: none.
func (s Server) BearerSecretName() string {
	if rest, ok := strings.CutPrefix(s.Auth, "bearer:"); ok {
		return rest
	}
	return ""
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
		switch {
		case s.Name == "" || s.URL == "":
			return nil, fmt.Errorf("%s: entry missing name or url", path)
		case seen[s.Name]:
			return nil, fmt.Errorf("%s: duplicate server name %q", path, s.Name)
		case s.Auth != "none" && s.BearerSecretName() == "":
			return nil, fmt.Errorf("%s: server %q has invalid auth %q (want none or bearer:<secret-name>)", path, s.Name, s.Auth)
		}
		seen[s.Name] = true
	}
	return &c, nil
}
