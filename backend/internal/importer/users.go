// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"errors"
	gomaps "maps"
	"slices"
	"strconv"
	"strings"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

const mergedUser = "merged into oldest verified user"

func convertUser(_ context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "user_id")
	if id == "" {
		b.skip(str(it, "user_id"), "no id", "user_id is not a UUID")
		return nil
	}
	choice, ok := b.plan.candidates[id]
	if !ok {
		b.skip(id, "unreferenced user", "")
		return nil
	}
	if choice.username != "" && b.plan.directory != nil && choice.evidence != b.plan.identityHash(it) {
		return errors.New("verified signer evidence changed during the scan, rerun the import")
	}
	if choice.reason != "" {
		b.warn(id, choice.reason, "")
	}
	if choice.id != id {
		b.skip(id, mergedUser, choice.id)
		return nil
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	b.exec(`INSERT INTO users (id, username, name, note, created_on, updated_on)
    VALUES ($1, $2, $3, $4, COALESCE($5, NOW()), COALESCE($6, $5, NOW()))
    ON CONFLICT (id) DO UPDATE SET username=EXCLUDED.username, name=EXCLUDED.name, note=EXCLUDED.note,
      created_on=EXCLUDED.created_on, updated_on=EXCLUDED.updated_on`,
		id, nullable(choice.username), nullable(str(it, "user_name")), nullable(str(it, "note")), nullableTime(created, createdOK), nullableTime(updated, updatedOK))
	rows := b.plan.merged[id]
	if len(rows) == 0 {
		rows = []dynamo.Item{it}
	}
	accounts := map[string]bool{}
	emails := map[string]bool{}
	for _, row := range rows {
		for _, provider := range []string{"github", "gitlab"} {
			prefix := "user_" + provider + "_"
			login := str(row, prefix+"username")
			external, ok := num(row, prefix+"id")
			if !ok {
				if login != "" {
					b.warn(uuidStr(row, "user_id"), provider+" login without account id", "")
				}
				continue
			}
			if external <= 0 {
				b.warn(uuidStr(row, "user_id"), provider+" account id is not positive", "")
				continue
			}
			if login != "" && !validLogin(login) {
				b.warn(uuidStr(row, "user_id"), provider+" login is no account name", "")
				login = ""
			}
			key := provider + ":" + strconv.FormatInt(external, 10)
			if accounts[key] {
				continue
			}
			accounts[key] = true
			b.exec(`INSERT INTO user_identities (id, user_id, provider, external_id, login, created_on, updated_on)
      VALUES ($1, $2, $3, $4, $5, COALESCE($6, NOW()), COALESCE($7, $6, NOW()))
      ON CONFLICT (user_id, provider, external_id) DO UPDATE SET login=EXCLUDED.login, updated_on=EXCLUDED.updated_on`,
				derivedID("user_identities", id, provider, strconv.FormatInt(external, 10)).String(), id, provider, external, nullable(login),
				nullableTime(created, createdOK), nullableTime(updated, updatedOK))
		}
		lf := strings.ToLower(str(row, "lf_email"))
		for _, v := range append(stringList(row, "user_emails"), lf) {
			email := strings.ToLower(v)
			if strings.Contains(email, "@") {
				emails[email] = emails[email] || email == lf
			}
		}
	}
	b.exec(`DELETE FROM user_identities WHERE user_id=$1 AND proven_on IS NULL
          AND provider || ':' || external_id::text <> ALL(COALESCE($2::text[],ARRAY[]::text[]))`, id, slices.Sorted(gomaps.Keys(accounts)))
	addresses := slices.Sorted(gomaps.Keys(emails))
	b.exec(`DELETE FROM user_emails WHERE user_id=$1 AND email <> ALL(COALESCE($2::text[],ARRAY[]::text[]))`, id, addresses)
	for _, email := range addresses {
		lf := emails[email]
		b.exec(`INSERT INTO user_emails (user_id, email, is_lf_email, created_on, updated_on)
     VALUES ($1, $2, $3, COALESCE($4, NOW()), COALESCE($5, $4, NOW()))
     ON CONFLICT (user_id, email) DO UPDATE SET is_lf_email=EXCLUDED.is_lf_email, updated_on=EXCLUDED.updated_on`,
			id, email, lf, nullableTime(created, createdOK), nullableTime(updated, updatedOK))
	}
	return nil
}
