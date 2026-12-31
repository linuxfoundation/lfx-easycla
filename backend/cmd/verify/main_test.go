// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/importer"
)

func TestInventory(t *testing.T) {
	keys, err := readKeys(strings.NewReader("a.pdf\r\nb.pdf\na.pdf\n\n"))
	if err != nil || len(keys) != 2 || !keys["a.pdf"] || !keys["b.pdf"] {
		t.Errorf("%v %v", keys, err)
	}
	if _, err := readKeys(strings.NewReader(strings.Repeat("x", 70000))); err == nil {
		t.Error("accepted a truncated inventory")
	}
}

func TestReport(t *testing.T) {
	for _, test := range []struct {
		mode               string
		strict, difference bool
		changes            int64
		fail               bool
	}{
		{"clean", false, false, 10, false},
		{"incremental", false, true, 0, true},
		{"incremental", true, false, 0, false},
		{"incremental", true, false, 1, true},
		{"clean", true, false, 0, true},
	} {
		r := &importer.Verification{Mode: test.mode, Differences: map[string]int64{}, Passes: map[string]*importer.PassCheck{"events": {Changes: importer.Changes{Updated: test.changes}}}}
		if test.difference {
			r.Differences["signature mismatch"] = 1
		}
		var data bytes.Buffer
		err := writeReport(&data, r, test.strict)
		if (err != nil) != test.fail || !json.Valid(data.Bytes()) || (len(r.Differences) > 0) != test.fail {
			t.Errorf("%+v: %s %v", test, data.String(), err)
		}
	}
}

func TestVerificationDiagnostics(t *testing.T) {
	if err := run(t.Context(), "dev", "", "private@example.org/no-such-file", false, io.Discard); err == nil || err.Error() != "cannot open envelope review" {
		t.Errorf("envelope review location should stay private: %v", err)
	}
	t.Setenv("AWS_CONFIG_FILE", os.DevNull)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", os.DevNull)
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("EASYCLA_IMPORT_ROLE_ARN", "")
	t.Setenv("EASYCLA_IMPORT_ON_DEMAND_RCU", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "private.example")
	for _, key := range []string{"DB_HOST", "DB_PORT", "DB_USER", "DB_NAME", "DB_PASSWORD", "DB_SSLMODE", "DATABASE_DSN"} {
		t.Setenv(key, "")
	}
	check := func(want string) {
		t.Helper()
		err := run(t.Context(), "dev", "", "", false, io.Discard)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private.example") {
			t.Errorf("expected a safe reason naming %s", want)
		}
	}
	check("EASYCLA_IMPORT_ROLE_ARN is required")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("DATABASE_DSN", "postgres://user:private.example@localhost:bad-port/db")
	check("invalid DATABASE_DSN")
	t.Setenv("DB_HOST", "private.example")
	check("DB_USER")
	t.Setenv("DB_USER", "name")
	t.Setenv("DB_PASSWORD", "private.example")
	t.Setenv("DB_NAME", "easycla_test")
	t.Setenv("DB_PORT", "private.example")
	check("DB_PORT")
	t.Setenv("DB_PORT", "5432")
	t.Setenv("DB_SSLMODE", "private.example")
	check("DB_SSLMODE")
}
