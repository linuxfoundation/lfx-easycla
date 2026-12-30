// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Package platform implements the read-only lookups used during migration.
package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"golang.org/x/time/rate"
)

type Account struct {
	Username string `json:"username"`
	Emails   []struct {
		Email    string `json:"email"`
		Verified bool   `json:"verified"`
	} `json:"emails"`
	Logins []struct {
		Provider string `json:"provider"`
		Handle   string `json:"handle"`
	} `json:"logins"`
}

type Client struct {
	conn      *nats.Conn
	request   func(context.Context, string, []byte) (*nats.Msg, error)
	authLimit *rate.Limiter
	orgLimit  *rate.Limiter
}

func Connect(url string) (*Client, error) {
	if url == "" {
		return nil, errors.New("NATS_URL required for v2 lookups")
	}
	nc, err := nats.Connect(url, nats.Name("easycla-import"), nats.Timeout(5*time.Second))
	if err != nil {
		return nil, errors.New("cannot connect to platform NATS")
	}
	return &Client{conn: nc, request: nc.RequestWithContext, authLimit: rate.NewLimiter(1, 1), orgLimit: rate.NewLimiter(4, 1)}, nil
}
func (c *Client) Close() { c.conn.Close() }

func (c *Client) ask(ctx context.Context, subject string, body []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	msg, err := c.request(ctx, subject, body)
	if err != nil {
		return "", fmt.Errorf("%s: %w", subject, err)
	}
	return strings.TrimSpace(string(msg.Data)), nil
}

// Project follows Mentorship: resolve a v1 SFID, then check the project still exists.
func (c *Client) Project(ctx context.Context, legacy string) (string, error) {
	uid, err := uuid.Parse(legacy)
	if err != nil {
		reply, err := c.ask(ctx, "lfx.lookup_v1_mapping", []byte("project.sfid."+legacy))
		if err != nil || reply == "" {
			return "", err
		}
		uid, err = uuid.Parse(reply)
		if err != nil {
			return "", errors.New("invalid project mapping reply")
		}
	}
	slug, err := c.ask(ctx, "lfx.projects-api.get_slug", []byte(uid.String()))
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(slug, "{") || slug == "" {
		var result struct {
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(slug), &result) == nil && result.Error == "not_found" {
			return "", nil
		}
		return "", errors.New("invalid project-service reply")
	}
	return uid.String(), nil
}

var b2bOrgID = regexp.MustCompile(`^001[0-9A-Za-z]{12}[A-Z0-5]{3}$`)

// B2BOrg returns the canonical Account id only for an existing member-service organization.
func (c *Client) B2BOrg(ctx context.Context, sfid string) (string, error) {
	body, err := json.Marshal(map[string]string{"id": sfid})
	if err != nil {
		return "", err
	}
	if err := c.orgLimit.Wait(ctx); err != nil {
		return "", err
	}
	reply, err := c.ask(ctx, "lfx.member.b2b_org_lookup", body)
	if err != nil {
		return "", err
	}
	var res struct {
		ID    string `json:"id"`
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(reply), &res) != nil {
		return "", errors.New("invalid member-service reply")
	}
	if res.Error == "b2b org not found" && res.ID == "" {
		return "", nil
	}
	if res.Error != "" || !b2bOrgID.MatchString(res.ID) || !strings.HasPrefix(res.ID, sfid) {
		return "", errors.New("unexpected member-service reply")
	}
	return res.ID, nil
}

// Account looks up an exact LF username. An unavailable service is never a negative match.
func (c *Client) Account(ctx context.Context, name string) (*Account, error) {
	if name == "" || utf8.RuneCountInString(name) > 128 || strings.ContainsFunc(name, unicode.IsControl) {
		return nil, nil
	}
	body, err := json.Marshal(map[string]string{"username": name})
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 4; attempt++ {
		if err := c.authLimit.Wait(ctx); err != nil {
			return nil, err
		}
		reply, err := c.ask(ctx, "lfx.auth-service.user_account.read", body)
		var res struct {
			Success bool     `json:"success"`
			Error   string   `json:"error"`
			Data    *Account `json:"data"`
		}
		if err == nil {
			if json.Unmarshal([]byte(reply), &res) != nil {
				return nil, errors.New("invalid auth-service reply")
			}
			switch {
			case res.Success && res.Data != nil:
				if res.Data.Username != name {
					return nil, nil
				}
				return res.Data, nil
			case !res.Success && res.Error == "user not found":
				return nil, nil
			case res.Error != "user account read is unavailable":
				return nil, errors.New("unexpected auth-service reply")
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt == 3 {
			if err != nil {
				return nil, err
			}
			return nil, errors.New("auth-service unavailable after retries")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second << attempt):
		}
	}
	return nil, errors.New("auth-service unavailable")
}
