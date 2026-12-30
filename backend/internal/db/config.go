// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Package db holds the Postgres connection settings of the service and its tools.
package db

import (
	"fmt"
	"net/url"
	"os"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/diagnostic"
)

// SearchPath puts the service schema first, as the two sibling services do.
const SearchPath = "easycla,public"

var discreteEnvVars = []string{"DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD", "DB_NAME"}

// ConnConfigFromEnv reads the discrete DB_* variables (the cluster) or DATABASE_DSN (local runs).
// Credentials are assigned to config fields, never logged.
func ConnConfigFromEnv() (*pgx.ConnConfig, error) {
	for _, key := range discreteEnvVars {
		if os.Getenv(key) != "" {
			return connConfigFromDiscreteEnv()
		}
	}
	dsn := os.Getenv("DATABASE_DSN")
	if dsn == "" {
		return nil, diagnostic.Message(fmt.Sprintf("database configuration missing: set the DB_* variables %v or DATABASE_DSN", discreteEnvVars))
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, diagnostic.Message("invalid DATABASE_DSN")
	}
	cfg.RuntimeParams["search_path"] = SearchPath
	return cfg, nil
}

func connConfigFromDiscreteEnv() (*pgx.ConnConfig, error) {
	var missing []string
	for _, key := range discreteEnvVars {
		if key != "DB_PORT" && os.Getenv(key) == "" {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return nil, diagnostic.Message(fmt.Sprintf("the DB_* variables are in use, but %v are empty", missing))
	}
	port := uint16(5432)
	if raw := os.Getenv("DB_PORT"); raw != "" {
		parsed, err := strconv.ParseUint(raw, 10, 16)
		if err != nil || parsed == 0 {
			return nil, diagnostic.Message("DB_PORT must be a port number between 1 and 65535")
		}
		port = uint16(parsed)
	}
	sslMode := os.Getenv("DB_SSLMODE")
	if sslMode == "" {
		sslMode = "require"
	}
	// pgx builds TLS and fallback connections from the host at parse time.
	params := url.Values{"host": {os.Getenv("DB_HOST")}, "port": {strconv.Itoa(int(port))}, "sslmode": {sslMode}}
	cfg, err := pgx.ParseConfig("postgres://?" + params.Encode())
	if err != nil {
		return nil, diagnostic.Message("invalid Postgres connection settings, check DB_HOST and DB_SSLMODE")
	}
	cfg.User = os.Getenv("DB_USER")
	cfg.Password = os.Getenv("DB_PASSWORD")
	cfg.Database = os.Getenv("DB_NAME")
	cfg.RuntimeParams["search_path"] = SearchPath
	return cfg, nil
}
