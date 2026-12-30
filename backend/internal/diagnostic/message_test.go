// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package diagnostic

import (
	"errors"
	"fmt"
	"testing"
)

func TestSafe(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{
		{errors.New("private driver text"), "unavailable"},
		{fmt.Errorf("private driver text: %w", Message("checkpoints incomplete")), "checkpoints incomplete"},
	} {
		if got := Safe(test.err, "unavailable").Error(); got != test.want {
			t.Error("wrong operator diagnostic")
		}
	}
}
