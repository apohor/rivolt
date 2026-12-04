package main

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/apohor/rivolt/internal/api"
	"github.com/apohor/rivolt/internal/db"
)

// readyConfig builds the strict /api/ready check's settings (internal/api/ready.go) from the environment:
//
//   - R1 opens the dedicated readiness pool on the system DSN (the chart's DB_HOST is the CNPG -rw Service); no DSN skips R1.
//   - R2 is RIVOLT_READY_KRATOS_URL, else KRATOS_PUBLIC_URL + /health/ready; neither skips R2 (an install without Ory).
//   - R3 is RIVOLT_READY_HYDRA_URL, else HYDRA_ADMIN_URL + /health/ready; neither skips R3. The admin port is the default because it
//     is the Hydra port every site's network policy already lets the api reach; Hydra serves /health/ready from the same process on
//     both ports. Set RIVOLT_READY_HYDRA_URL to probe the public port instead once the policy allows it.
//
// The site name for X-Rivolt-Site is RIVOLT_SITE (the chart's site value): empty, lab or cloud.
func readyConfig(getenv func(string) string, dsn string) (cfg api.ReadyConfig, site string, err error) {
	site = strings.TrimSpace(getenv("RIVOLT_SITE"))
	switch site {
	case "", "lab", "cloud":
	default:
		return cfg, "", fmt.Errorf("RIVOLT_SITE=%q: want lab, cloud or empty", site)
	}
	cfg.KratosURL = healthURL(getenv("RIVOLT_READY_KRATOS_URL"), getenv("KRATOS_PUBLIC_URL"))
	cfg.HydraURL = healthURL(getenv("RIVOLT_READY_HYDRA_URL"), getenv("HYDRA_ADMIN_URL"))
	if strings.TrimSpace(dsn) != "" {
		if cfg.DB, err = db.OpenReadinessPool(dsn); err != nil {
			return cfg, "", fmt.Errorf("readiness pool: %w", err)
		}
	}
	return cfg, site, nil
}

// healthURL is the explicit health URL when set, else base + /health/ready, else "".
func healthURL(explicit, base string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if b := strings.TrimRight(strings.TrimSpace(base), "/"); b != "" {
		return b + "/health/ready"
	}
	return ""
}

func logReadyConfig(logger *slog.Logger, cfg api.ReadyConfig, site string) {
	logger.Info("strict /api/ready",
		"site", site,
		"database", cfg.DB != nil,
		"kratos", cfg.KratosURL,
		"hydra", cfg.HydraURL)
}
