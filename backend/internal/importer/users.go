// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"strings"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// convertUser maps a users row to users, user_identities and user_emails.
//
// The stored lf_username is imported as it is. The design keeps it only when the auth service
// confirms the account (03, open point 6); that check is not wired yet and a later run applies it.
func convertUser(_ context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "user_id")
	if id == "" {
		b.skip(str(it, "user_id"), "no id", "user_id is not a UUID")
		return nil
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	b.exec(`INSERT INTO users (id, username, name, note, created_on, updated_on)
	        VALUES ($1, $2, $3, $4, COALESCE($5, NOW()), COALESCE($6, $5, NOW()))
	        ON CONFLICT (id) DO UPDATE SET username = EXCLUDED.username, name = EXCLUDED.name, note = EXCLUDED.note,
	          created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, nullable(str(it, "lf_username")), nullable(str(it, "user_name")), nullable(str(it, "note")),
		nullableTime(created, createdOK), nullableTime(updated, updatedOK))

	for provider, attrs := range map[string][2]string{"github": {"user_github_id", "user_github_username"}, "gitlab": {"user_gitlab_id", "user_gitlab_username"}} {
		extID, ok := num(it, attrs[0])
		if !ok {
			continue
		}
		login := str(it, attrs[1])
		if login != "" && !validLogin(login) {
			b.skip(id, provider+" login is no account name", login)
			login = ""
		}
		b.exec(`INSERT INTO user_identities (id, user_id, provider, external_id, login, created_on, updated_on)
		        VALUES ($1, $2, $3, $4, $5, COALESCE($6, NOW()), COALESCE($7, $6, NOW()))
		        ON CONFLICT (user_id, provider, external_id) DO UPDATE SET login = EXCLUDED.login, updated_on = EXCLUDED.updated_on`,
			derivedID("user_identities", id, provider, strings.TrimSpace(str(it, attrs[0]))).String(), id, provider, extID,
			nullable(login), nullableTime(created, createdOK), nullableTime(updated, updatedOK))
	}

	lfEmail := strings.ToLower(str(it, "lf_email"))
	seen := map[string]bool{}
	addEmail := func(email string, isLF bool) {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" || !strings.Contains(email, "@") || seen[email] {
			return
		}
		seen[email] = true
		b.exec(`INSERT INTO user_emails (user_id, email, is_lf_email, created_on, updated_on)
		        VALUES ($1, $2, $3, COALESCE($4, NOW()), COALESCE($5, $4, NOW()))
		        ON CONFLICT (user_id, email) DO UPDATE SET is_lf_email = EXCLUDED.is_lf_email, updated_on = EXCLUDED.updated_on`,
			id, email, isLF, nullableTime(created, createdOK), nullableTime(updated, updatedOK))
	}
	addEmail(lfEmail, true)
	for _, e := range stringList(it, "user_emails") {
		addEmail(e, strings.ToLower(e) == lfEmail)
	}
	return nil
}
