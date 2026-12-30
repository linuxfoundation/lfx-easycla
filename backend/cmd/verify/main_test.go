// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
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
