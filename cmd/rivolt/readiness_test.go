package main

import (
	"strings"
	"testing"
)

func readyEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestReadyConfigFromTheEnvironment(t *testing.T) {
	cfg, site, err := readyConfig(readyEnv(map[string]string{
		"RIVOLT_SITE":       "lab",
		"KRATOS_PUBLIC_URL": "http://ory-kratos-public.ory.svc:80/",
		"HYDRA_ADMIN_URL":   "http://ory-hydra-admin.ory.svc:4445",
	}), "postgres://u:p@rivolt-pg-rw:5432/rivolt")
	if err != nil {
		t.Fatal(err)
	}
	defer cfg.DB.Close()
	if site != "lab" {
		t.Errorf("site %q", site)
	}
	if cfg.DB == nil {
		t.Error("no readiness pool with a DSN")
	} else if got := cfg.DB.Stats().MaxOpenConnections; got != 1 {
		t.Errorf("readiness pool max %d connections, want 1", got)
	}
	if cfg.KratosURL != "http://ory-kratos-public.ory.svc:80/health/ready" {
		t.Errorf("kratos %q", cfg.KratosURL)
	}
	if cfg.HydraURL != "http://ory-hydra-admin.ory.svc:4445/health/ready" {
		t.Errorf("hydra %q", cfg.HydraURL)
	}
}

func TestReadyConfigExplicitURLsWin(t *testing.T) {
	cfg, _, err := readyConfig(readyEnv(map[string]string{
		"KRATOS_PUBLIC_URL":       "http://k",
		"HYDRA_ADMIN_URL":         "http://h:4445",
		"RIVOLT_READY_KRATOS_URL": "http://k2/health/ready",
		"RIVOLT_READY_HYDRA_URL":  "http://ory-hydra-public.ory.svc:4444/health/ready",
	}), "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.KratosURL != "http://k2/health/ready" || cfg.HydraURL != "http://ory-hydra-public.ory.svc:4444/health/ready" {
		t.Errorf("kratos %q hydra %q", cfg.KratosURL, cfg.HydraURL)
	}
	if cfg.DB != nil {
		t.Error("a readiness pool without a DSN")
	}
}

func TestReadyConfigWithoutOry(t *testing.T) {
	cfg, site, err := readyConfig(readyEnv(nil), "")
	if err != nil || site != "" || cfg.KratosURL != "" || cfg.HydraURL != "" || cfg.DB != nil {
		t.Errorf("cfg %+v site %q err %v, want everything off", cfg, site, err)
	}
}

func TestReadyConfigRefusesAnUnknownSite(t *testing.T) {
	_, _, err := readyConfig(readyEnv(map[string]string{"RIVOLT_SITE": "Lab"}), "")
	if err == nil || !strings.Contains(err.Error(), "RIVOLT_SITE") {
		t.Errorf("err %v, want a refusal naming RIVOLT_SITE", err)
	}
}
