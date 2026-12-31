// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

type storedUser struct {
	username, name, note *string
}

type storedIdentity struct {
	user, provider string
	external       int64
	login          *string
}

type userCheck struct {
	*Verification
	users      map[string]storedUser
	identities map[string]storedIdentity
	emails     map[[2]string]bool
	decisions  map[string]string
	matched    int64
}

// A merged source contributes its accounts and addresses even when the
// canonical user appears on a later page. Keep only those sets until the end.
func (v *Verification) users(ctx context.Context, tx pgx.Tx, source reader, report Report) error {
	rejected, err := v.exclusions(ctx, tx, report)
	if err != nil {
		return err
	}
	c := userCheck{
		Verification: v, users: map[string]storedUser{}, identities: map[string]storedIdentity{},
		emails: map[[2]string]bool{}, decisions: map[string]string{},
	}
	if err := c.load(ctx, tx); err != nil {
		return err
	}
	merged := map[string][]dynamo.Item{}
	for _, r := range rejected {
		if r.reason == mergedUser {
			merged[r.detail] = nil
		}
	}
	p := v.Passes["users"]
	fields := strings.Fields(`user_id user_name note lf_username date_created lf_email user_emails
        user_github_id user_github_username user_gitlab_id user_gitlab_username`)
	err = source.Scan(ctx, "users", nil, fields, func(page dynamo.Page) error {
		for _, it := range page.Items {
			p.Scanned++
			id := cmp.Or(uuidStr(it, "user_id"), str(it, "user_id"))
			_, stored := c.users[id]
			r, excluded := rejected[id]
			if stored == excluded {
				v.difference("users: expected exactly one target or exclusion", 1)
				continue
			}
			if excluded {
				delete(rejected, id)
				p.Excluded++
				if r.reason == mergedUser {
					merged[r.detail] = append(merged[r.detail], it)
				}
				continue
			}
			p.Matched++
			if _, ok := merged[id]; ok {
				merged[id] = append(merged[id], it)
			} else {
				c.compare(id, []dynamo.Item{it})
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for id, items := range merged {
		slices.SortFunc(items, compareUser)
		if len(items) < 2 || uuidStr(items[0], "user_id") != id {
			v.difference("users: wrong merge winner", 1)
			continue
		}
		c.compare(id, items)
	}
	if report.UserChecks == nil || report.UserChecks.Matched != c.matched || report.UserChecks.GitHubOnly != c.GitHubOnly {
		v.difference("users: confirmation counts", 1)
	}
	v.difference("users: unexpected account decision", int64(len(c.decisions)))
	v.difference("users: target missing from source", int64(len(c.users)))
	v.difference("users: exclusion missing from source", int64(len(rejected)))
	v.difference("user_identities: unexpected", int64(len(c.identities)))
	v.difference("user_emails: unexpected", int64(len(c.emails)))
	v.balance(report, p.Scanned)
	return nil
}

func (c *userCheck) load(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT id::text,username,name,note FROM easycla.users`)
	if err != nil {
		return err
	}
	var id string
	var u storedUser
	if _, err = pgx.ForEachRow(rows, []any{&id, &u.username, &u.name, &u.note}, func() error {
		c.users[id] = u
		return nil
	}); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT id::text,user_id::text,provider,external_id,login FROM easycla.user_identities`)
	if err != nil {
		return err
	}
	var a storedIdentity
	if _, err = pgx.ForEachRow(rows, []any{&id, &a.user, &a.provider, &a.external, &a.login}, func() error {
		c.identities[id] = a
		return nil
	}); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT user_id::text,email,is_lf_email FROM easycla.user_emails`)
	if err != nil {
		return err
	}
	var address string
	var lf bool
	if _, err = pgx.ForEachRow(rows, []any{&id, &address, &lf}, func() error {
		c.emails[[2]string{id, address}] = lf
		return nil
	}); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT source_id,reason FROM easycla.import_quarantine
 WHERE warning AND source_table=$1 AND reason IN ($2,$3,$4)`, c.Stage+"/users", accountMissing, accountMismatch, githubOnlyMatch)
	if err != nil {
		return err
	}
	var reason string
	_, err = pgx.ForEachRow(rows, []any{&id, &reason}, func() error {
		if c.decisions[id] != "" {
			c.difference("users: conflicting account decisions", 1)
		}
		c.decisions[id] = reason
		return nil
	})
	return err
}

func matchesText(value *string, expected string) bool {
	return value == nil && expected == "" || value != nil && expected != "" && *value == expected
}

func (c *userCheck) compare(id string, items []dynamo.Item) {
	u, ok := c.users[id]
	if !ok {
		c.difference("users: missing merge destination", 1)
		return
	}
	delete(c.users, id)
	if !matchesText(u.name, str(items[0], "user_name")) || !matchesText(u.note, str(items[0], "note")) {
		c.difference("users: profile", 1)
	}
	emails := map[string]bool{}
	seen := map[string]bool{}
	for i, it := range items {
		sourceID := uuidStr(it, "user_id")
		name := str(it, "lf_username")
		switch c.decisions[sourceID] {
		case accountMissing, accountMismatch:
			name = ""
		case githubOnlyMatch:
			c.GitHubOnly++
			if githubLogin(it) == "" || name == "" {
				c.difference("users: invalid GitHub confirmation", 1)
			}
		}
		delete(c.decisions, sourceID)
		if name != "" {
			c.matched++
		}
		if i > 0 && (name == "" || name != str(items[0], "lf_username")) {
			c.difference("users: unconfirmed merge", 1)
		}
		if i == 0 && !matchesText(u.username, name) {
			c.difference("users: username", 1)
		}
		lf := strings.ToLower(str(it, "lf_email"))
		for _, address := range append(stringList(it, "user_emails"), lf) {
			address = strings.ToLower(address)
			if strings.Contains(address, "@") {
				emails[address] = emails[address] || address == lf
			}
		}
		for _, provider := range []string{"github", "gitlab"} {
			prefix := "user_" + provider + "_"
			external, ok := num(it, prefix+"id")
			if !ok || external <= 0 {
				continue
			}
			key := derivedID("user_identities", id, provider, strconv.FormatInt(external, 10)).String()
			if seen[key] {
				continue
			}
			seen[key] = true
			login := str(it, prefix+"username")
			if !validLogin(login) {
				login = ""
			}
			account, found := c.identities[key]
			if !found || account.user != id || account.provider != provider || account.external != external || !matchesText(account.login, login) {
				c.difference("user_identities: missing or changed", 1)
			}
			delete(c.identities, key)
		}
	}
	for email, want := range emails {
		key := [2]string{id, email}
		if got, ok := c.emails[key]; !ok || got != want {
			c.difference("user_emails: missing or changed", 1)
		}
		delete(c.emails, key)
	}
}
