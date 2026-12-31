// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"encoding/json"
	"time"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// eventDayLayout is the DD-MM-YYYY form of date_created on most event rows.
const eventDayLayout = "02-01-2006"

// convertEvent imports an events row into activity_events. Legacy ids go to the legacy JSON.
func convertEvent(ctx context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "event_id")
	if id == "" {
		b.skip(str(it, "event_id"), "no id", "event_id is not a UUID")
		return nil
	}
	eventType := str(it, "event_type")
	if eventType == "" {
		b.skip(id, "no event type", "")
		return nil
	}
	occurred, ok := timeAttr(it, "event_time")
	if !ok {
		if n, isNum := num(it, "event_time_epoch"); isNum && n > 0 {
			occurred, ok = time.Unix(n, 0).UTC(), true
		}
	}
	if !ok {
		b.skip(id, "no time", "")
		return nil
	}
	legacy := map[string]string{}
	keep := func(key, attr string) {
		if v := str(it, attr); v != "" {
			legacy[key] = v
		}
	}
	var actorID any
	if u := uuidStr(it, "event_user_id"); u != "" {
		actorID = u
	} else {
		keep("event_user_id", "event_user_id")
	}
	groupID := uuidStr(it, "event_cla_group_id")
	if u := uuidStr(it, "event_project_id"); u == "" {
		keep("event_project_id", "event_project_id")
	} else if groupID == "" {
		groupID = u
	}
	keep("event_project_sfid", "event_project_sfid")
	keep("event_company_sfid", "event_company_sfid")
	keep("event_parent_project_sfid", "event_parent_project_sfid")
	keep("event_parent_project_name", "event_parent_project_name")
	keep("foundation_sfid", "foundation_sfid")
	projectName := str(it, "event_project_name")
	if projectName == "" {
		projectName = str(it, "event_sf_project_name")
	}
	var legacyJSON any
	if len(legacy) > 0 {
		raw, _ := json.Marshal(legacy)
		legacyJSON = string(raw)
	}
	dayTime := func(attr string) any {
		s := str(it, attr)
		if t, ok := parseTime(s, nil); ok {
			return t
		}
		if _, err := time.ParseInLocation(eventDayLayout, s, time.UTC); err == nil { // a day only: the event time is the better value
			return occurred
		}
		return nil
	}
	uid, err := b.project(ctx, id, "project", str(it, "event_project_sfid"))
	if err != nil {
		return err
	}
	b.exec(`INSERT INTO activity_events (id, event_type, occurred_on, actor_user_id, actor_username, actor_name, cla_group_id, cla_group_name,
	          project_name, signing_entity_id, company_name, summary, data, contains_pii, legacy, created_on, updated_on, project_uid)
	        VALUES ($1, $2, $3::timestamptz, $4::uuid, $5, $6, $7::uuid, $8, $9, $10::uuid, $11, $12, $13, $14, $15::jsonb, COALESCE($16::timestamptz, $3::timestamptz), COALESCE($17::timestamptz, $16::timestamptz, $3::timestamptz), $18)
	        ON CONFLICT (id) DO UPDATE SET event_type = EXCLUDED.event_type, occurred_on = EXCLUDED.occurred_on, actor_user_id = EXCLUDED.actor_user_id,
	          actor_username = EXCLUDED.actor_username, actor_name = EXCLUDED.actor_name, cla_group_id = EXCLUDED.cla_group_id,
	          cla_group_name = EXCLUDED.cla_group_name, project_name = EXCLUDED.project_name, signing_entity_id = EXCLUDED.signing_entity_id,
	          company_name = EXCLUDED.company_name, summary = EXCLUDED.summary, data = EXCLUDED.data, contains_pii = EXCLUDED.contains_pii,
	          legacy = EXCLUDED.legacy, project_uid=EXCLUDED.project_uid, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, eventType, occurred, actorID, nullable(str(it, "event_lf_username")), nullable(str(it, "event_user_name")),
		nullable(groupID), nullable(str(it, "event_cla_group_name")), nullable(projectName), nullable(uuidStr(it, "event_company_id")),
		nullable(str(it, "event_company_name")), nullable(str(it, "event_summary")), nullable(str(it, "event_data")),
		boolean(it, "contains_pii", false), legacyJSON, dayTime("date_created"), dayTime("date_modified"), uid)
	return nil
}
