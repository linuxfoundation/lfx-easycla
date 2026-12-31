// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package diagnostic

import (
	"errors"
)

// Message is an operator-facing error containing no credentials or source data.
type Message string

func (m Message) Error() string { return string(m) }

// Safe returns only the marked reason, excluding driver errors and context.
func Safe(err error, fallback string) error {
	var m Message
	if errors.As(err, &m) {
		return m
	}
	return errors.New(fallback)
}
