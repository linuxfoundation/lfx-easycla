// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package platform

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"golang.org/x/time/rate"
)

func TestAccount(t *testing.T) {
	for _, tc := range []struct {
		reply         string
		found, failed bool
	}{
		{`{"success":true,"data":{"username":"alice","emails":[{"email":"user@example.com","verified":true}],"logins":[{"provider":"github","handle":"login"}]}}`, true, false},
		{`{"success":true,"data":{"username":"someoneelse"}}`, false, false},
		{`{"success":false,"error":"user not found"}`, false, false},
		{`{"success":false,"error":"unexpected failure"}`, false, true},
		{"", false, true},
	} {
		c := Client{authLimit: rate.NewLimiter(rate.Inf, 1), request: func(_ context.Context, subject string, body []byte) (*nats.Msg, error) {
			if subject != "lfx.auth-service.user_account.read" || string(body) != `{"username":"alice"}` {
				t.Fatalf("unexpected request %s %s", subject, body)
			}
			return &nats.Msg{Data: []byte(tc.reply)}, nil
		}}
		a, err := c.Account(t.Context(), "alice")
		if (err != nil) != tc.failed || (a != nil) != tc.found {
			t.Fatalf("reply %s: account=%v err=%v", tc.reply, a, err)
		}
		if a != nil && (len(a.Emails) != 1 || !a.Emails[0].Verified || len(a.Logins) != 1 || a.Logins[0].Handle != "login") {
			t.Fatalf("missing account evidence: %+v", a)
		}
	}
}

func TestAccountCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c := Client{authLimit: rate.NewLimiter(rate.Inf, 1), request: func(_ context.Context, _ string, _ []byte) (*nats.Msg, error) {
		cancel()
		return &nats.Msg{Data: []byte(`{"success":false,"error":"user account read is unavailable"}`)}, nil
	}}
	if a, err := c.Account(ctx, "alice"); !errors.Is(err, context.Canceled) || a != nil {
		t.Fatalf("got %+v %v", a, err)
	}
}

func TestProjectRequiresVerifiedMapping(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	for _, tc := range []struct {
		input, mapping, slug, want string
		failed                     bool
	}{
		{"sfid", id, "example", id, false},
		{id, "", "example", id, false},
		{"sfid", "", "", "", false},
		{"sfid", "invalid", "", "", true},
		{"sfid", id, `{"error":"not_found"}`, "", false},
		{"sfid", id, `{"error":"internal"}`, "", true},
		{"sfid", id, "", "", true},
	} {
		c := Client{request: func(_ context.Context, subject string, body []byte) (*nats.Msg, error) {
			switch {
			case subject == "lfx.lookup_v1_mapping" && string(body) == "project.sfid.sfid":
				return &nats.Msg{Data: []byte(tc.mapping)}, nil
			case subject == "lfx.projects-api.get_slug" && string(body) == id:
				return &nats.Msg{Data: []byte(tc.slug)}, nil
			}
			t.Fatalf("unexpected request %s %s", subject, body)
			return nil, nil
		}}
		got, err := c.Project(t.Context(), tc.input)
		if (err != nil) != tc.failed || got != tc.want {
			t.Fatalf("%+v: got %q %v", tc, got, err)
		}
	}
}

func TestB2BOrgRequiresExactMemberServiceMatch(t *testing.T) {
	const id = "0014100000Te02DAAR"
	for _, tc := range []struct {
		input, reply, want string
		failed             bool
	}{
		{id, `{"id":"0014100000Te02DAAR","primary_domain":"example.org"}`, id, false},
		{id[:15], `{"id":"0014100000Te02DAAR"}`, id, false},
		{id, `{"error":"b2b org not found"}`, "", false},
		{id, `{"error":"b2b org lookup failed"}`, "", true},
		{id, `{"error":"b2b org not found","id":"0014100000Te02DAAR"}`, "", true},
		{id, `{"id":"0014100000Te02EAAR"}`, "", true},
		{id, `{"id":"0014100000Te02DAAS"}`, "", true},
		{id[:15], `{"id":"0014100000Te02D"}`, "", true},
		{id[:15], `{"id":"0014100000Te02D!!!"}`, "", true},
		{id, `{}`, "", true},
		{id, "", "", true},
	} {
		c := Client{orgLimit: rate.NewLimiter(rate.Inf, 1), request: func(_ context.Context, subject string, body []byte) (*nats.Msg, error) {
			if subject != "lfx.member.b2b_org_lookup" || string(body) != `{"id":"`+tc.input+`"}` {
				t.Fatalf("unexpected request %s %s", subject, body)
			}
			return &nats.Msg{Data: []byte(tc.reply)}, nil
		}}
		got, err := c.B2BOrg(t.Context(), tc.input)
		if (err != nil) != tc.failed || got != tc.want {
			t.Errorf("%+v: got %q %v", tc, got, err)
		}
	}
}

func TestB2BOrgUnavailable(t *testing.T) {
	c := Client{orgLimit: rate.NewLimiter(rate.Inf, 1), request: func(context.Context, string, []byte) (*nats.Msg, error) {
		return nil, nats.ErrNoResponders
	}}
	if id, err := c.B2BOrg(t.Context(), "0014100000Te02DAAR"); id != "" || !errors.Is(err, nats.ErrNoResponders) {
		t.Fatalf("org=%q err=%v", id, err)
	}
}
