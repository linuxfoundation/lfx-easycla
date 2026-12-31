// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"encoding/json"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/diagnostic"
)

// VerificationInputs are optional, private inventories supplied by the operator.
type VerificationInputs struct {
	DocumentKeys   map[string]bool
	EnvelopeReview io.Reader
}

// EnvelopeSummary reports provider exceptions separately from import differences.
// The operator keeps the individual IDs in the private input file.
type EnvelopeSummary struct {
	CheckedAt time.Time                `json:"checked_at"`
	Expected  int                      `json:"expected"`
	Matched   int                      `json:"matched"`
	Groups    map[string]EnvelopeCount `json:"by_kind_and_status"`
}

// EnvelopeCount separates all affected agreements from the approved subset.
type EnvelopeCount struct {
	Rows     int `json:"rows"`
	Approved int `json:"approved"`
}

type envelopeReview struct {
	Stage     string    `json:"stage"`
	CheckedAt time.Time `json:"checked_at"`
	Records   []struct {
		Signature string `json:"signature_id"`
		Kind      string `json:"kind"`
		Envelope  string `json:"envelope_id"`
		Status    string `json:"status"`
		Approved  *bool  `json:"approved"`
	} `json:"records"`
}

func readEnvelopeReview(r io.Reader, stage string) (*envelopeReview, error) {
	if r == nil {
		return nil, nil
	}
	var review envelopeReview
	bad := diagnostic.Message("invalid envelope review, check stage, date and records")
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if dec.Decode(&review) != nil || dec.Decode(new(any)) != io.EOF ||
		review.Stage != stage || review.CheckedAt.IsZero() || review.CheckedAt.After(time.Now()) || len(review.Records) == 0 {
		return nil, bad
	}
	seen := map[string]bool{}
	status := map[string]string{}
	for _, entry := range review.Records {
		if seen[entry.Signature] || entry.Approved == nil || (entry.Kind != "ccla" && entry.Kind != "icla") {
			return nil, bad
		}
		for _, raw := range []string{entry.Signature, entry.Envelope} {
			id, err := uuid.Parse(raw)
			if err != nil || id == uuid.Nil || id.String() != raw {
				return nil, bad
			}
		}
		switch entry.Status {
		case "voided", "sent", "delivered", "declined":
		default:
			return nil, bad
		}
		if prior, ok := status[entry.Envelope]; ok && prior != entry.Status {
			return nil, bad
		}
		status[entry.Envelope] = entry.Status
		seen[entry.Signature] = true
	}
	return &review, nil
}

// Match by signature. Manual agreements can share an envelope ID.
func (v *Verification) checkEnvelopes(review *envelopeReview, companies, people *signatureSet) error {
	if review == nil {
		return nil
	}
	result := &EnvelopeSummary{CheckedAt: review.CheckedAt, Expected: len(review.Records), Groups: map[string]EnvelopeCount{}}
	for _, entry := range review.Records {
		dst := people
		if entry.Kind == "ccla" {
			dst = companies
		}
		raw, ok := dst.rows[entry.Signature]
		if !ok {
			v.difference("envelope review: missing agreement", 1)
			continue
		}
		var row struct {
			Kind     string `json:"kind"`
			Envelope string `json:"docusign_envelope_id"`
			Approved bool   `json:"approved"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			return err
		}
		if (entry.Kind == "icla" && row.Kind != "icla") || row.Envelope != entry.Envelope || row.Approved != *entry.Approved {
			v.difference("envelope review: changed agreement", 1)
			continue
		}
		key := entry.Kind + "/" + entry.Status
		count := result.Groups[key]
		count.Rows++
		if row.Approved {
			count.Approved++
		}
		result.Groups[key] = count
		result.Matched++
	}
	v.EnvelopeReview = result
	return nil
}
