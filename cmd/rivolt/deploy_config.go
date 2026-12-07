package main

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"time"

	"github.com/apohor/rivolt/internal/deployconfig"
)

// deployConfigReport is what this process records about its own settings for
// the admin site's Deploy config page: its pod name (RIVOLT_POD_ID, else the
// hostname), site, role, version and RIVOLT_* settings (deployconfig.Collect
// keeps values only for the names on deployconfig.Shown).
func deployConfigReport(getenv func(string) string, environ []string, hostname func() (string, error), r rolePlan, ver string) deployconfig.Report {
	pod := strings.TrimSpace(getenv("RIVOLT_POD_ID"))
	if pod == "" {
		if h, err := hostname(); err == nil {
			pod = h
		}
	}
	return deployconfig.Report{
		Pod:       pod,
		Site:      strings.TrimSpace(getenv("RIVOLT_SITE")),
		Role:      string(r.Role),
		Version:   ver,
		AdminOnly: r.AdminOnly,
		Demo:      r.Demo || r.DemoOnly,
		Vars:      deployconfig.Collect(environ),
	}
}

// writeDeployConfig records rep once, in the background: best effort, so a
// pod that starts before the migration that adds the table only logs it.
func writeDeployConfig(ctx context.Context, plan rolePlan, d *sql.DB, rep deployconfig.Report, logger *slog.Logger) {
	if d == nil || rep.Pod == "" {
		return
	}
	plan.start("deploy_config_report", func() {
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := deployconfig.Write(wctx, d, rep); err != nil {
			logger.Warn("deploy config report not written", "err", err.Error())
		}
	})
}
