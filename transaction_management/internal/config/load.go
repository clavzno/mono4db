package config

import (
	"cmp"
	"fmt"
	"os"
)

// urlEnvs names the environment variable holding each node's base URL.
var urlEnvs = map[NodeID]string{
	Central: "CENTRAL_SITE_URL",
	LeafA:   "LEAF1_SITE_URL",
	LeafB:   "LEAF2_SITE_URL",
}

// Load reads the configuration from the environment.
//
// It requires SITE_ID, CENTRAL_SITE_URL, LEAF1_SITE_URL, LEAF2_SITE_URL,
// DB_HOST, DB_NAME, DB_USER and DB_PASSWORD, and reads PORT (default 8000)
// and DB_PORT (default 5432). The returned error names every missing
// variable.
func Load() (*Config, error) {
	var missing []string
	get := func(name string) string {
		v := os.Getenv(name)
		if v == "" {
			missing = append(missing, name)
		}
		return v
	}

	cfg := &Config{
		Self: NodeID(get("SITE_ID")),
		URLs: make(map[NodeID]string, len(AllNodes)),
		Port: cmp.Or(os.Getenv("PORT"), "8000"),
		DB: DBConfig{
			Host:     get("DB_HOST"),
			Port:     cmp.Or(os.Getenv("DB_PORT"), "5432"),
			Name:     get("DB_NAME"),
			User:     get("DB_USER"),
			Password: get("DB_PASSWORD"),
		},
	}
	for _, id := range AllNodes {
		cfg.URLs[id] = get(urlEnvs[id])
	}

	if len(missing) > 0 {
		return nil, fmt.Errorf("missing environment variables: %v", missing)
	}
	if !cfg.Self.Valid() {
		return nil, fmt.Errorf("invalid SITE_ID: %q", cfg.Self)
	}
	return cfg, nil
}
