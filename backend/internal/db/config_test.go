// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"strings"
	"testing"
)

func TestDiscreteConnection(t *testing.T) {
	t.Setenv("PGHOST", "/unused-local-socket")
	t.Setenv("DB_HOST", "test.example.org")
	t.Setenv("DB_USER", "testuser")
	t.Setenv("DB_PASSWORD", "placeholder only '+=@/%")
	t.Setenv("DB_NAME", "easycla_test")
	t.Setenv("DB_PORT", "6543")
	t.Setenv("DATABASE_DSN", "unused")
	t.Setenv("DB_SSLMODE", "verify-full")
	cfg, err := ConnConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "test.example.org" || cfg.Port != 6543 || cfg.TLSConfig == nil || cfg.TLSConfig.ServerName != cfg.Host || cfg.User != "testuser" || cfg.Password != "placeholder only '+=@/%" || cfg.Database != "easycla_test" || cfg.RuntimeParams["search_path"] != SearchPath {
		t.Fatal("DB_* must select the configured host, credentials, TLS and schema")
	}
	t.Setenv("DB_SSLMODE", "")
	t.Setenv("DB_PORT", "")
	if cfg, err := ConnConfigFromEnv(); err != nil || cfg.TLSConfig == nil || len(cfg.Fallbacks) != 0 || cfg.Port != 5432 {
		t.Fatal("expected required TLS and the default port")
	}
	t.Setenv("DB_SSLMODE", "prefer")
	if cfg, err := ConnConfigFromEnv(); err != nil || len(cfg.Fallbacks) != 1 || cfg.Fallbacks[0].Host != cfg.Host {
		t.Fatal("wrong fallback host")
	}
	t.Setenv("DB_PORT", "0")
	if _, err := ConnConfigFromEnv(); err == nil {
		t.Fatal("accepted invalid port")
	}
	t.Setenv("DB_USER", "")
	if _, err := ConnConfigFromEnv(); err == nil || !strings.Contains(err.Error(), "DB_USER") {
		t.Fatal("expected missing DB_USER")
	}
}

func TestDatabaseDSN(t *testing.T) {
	for _, name := range discreteEnvVars {
		t.Setenv(name, "")
	}
	t.Setenv("DATABASE_DSN", "host=/tmp/socket dbname=easycla_test user=testuser sslmode=disable")
	if cfg, err := ConnConfigFromEnv(); err != nil || cfg.Host != "/tmp/socket" || cfg.Database != "easycla_test" || cfg.RuntimeParams["search_path"] != SearchPath {
		t.Fatal("invalid local socket configuration")
	}
	t.Setenv("DATABASE_DSN", "postgres://user:dummy@host:invalid-port/db")
	if _, err := ConnConfigFromEnv(); err == nil || strings.Contains(err.Error(), "dummy") {
		t.Fatal("parse error must not echo the connection string")
	}
}
