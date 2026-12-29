// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/google/uuid"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// importNamespace makes every derived id the same on every run.
var importNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://github.com/linuxfoundation/lfx-easycla/import"))

// derivedID is the uuid5 of a natural key: the same input gives the same id on a second run.
func derivedID(parts ...string) uuid.UUID {
	return uuid.NewSHA1(importNamespace, []byte(strings.Join(parts, "|")))
}

// str returns a trimmed string attribute; "", "None" and "null" are no value.
func str(it dynamo.Item, name string) string {
	switch v := it[name].(type) {
	case *types.AttributeValueMemberS:
		return cleanString(v.Value)
	case *types.AttributeValueMemberN:
		return strings.TrimSpace(v.Value)
	}
	return ""
}

func cleanString(s string) string {
	s = strings.TrimSpace(s)
	switch strings.ToLower(s) {
	case "", "none", "null":
		return ""
	}
	return s
}

// num returns a numeric attribute (N, or a string of digits) as int64, ok=false when absent or not a number.
func num(it dynamo.Item, name string) (int64, bool) {
	var raw string
	switch v := it[name].(type) {
	case *types.AttributeValueMemberN:
		raw = v.Value
	case *types.AttributeValueMemberS:
		raw = cleanString(v.Value)
	default:
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// boolean returns a BOOL attribute or the strings true/false; missing means the given default.
func boolean(it dynamo.Item, name string, def bool) bool {
	switch v := it[name].(type) {
	case *types.AttributeValueMemberBOOL:
		return v.Value
	case *types.AttributeValueMemberS:
		switch strings.ToLower(strings.TrimSpace(v.Value)) {
		case "true":
			return true
		case "false":
			return false
		}
	}
	return def
}

// strings returns a string set or a list of strings, trimmed, without empty values.
func stringList(it dynamo.Item, name string) []string {
	var out []string
	add := func(s string) {
		if s = cleanString(s); s != "" {
			out = append(out, s)
		}
	}
	switch v := it[name].(type) {
	case *types.AttributeValueMemberSS:
		for _, s := range v.Value {
			add(s)
		}
	case *types.AttributeValueMemberL:
		for _, e := range v.Value {
			if s, ok := e.(*types.AttributeValueMemberS); ok {
				add(s.Value)
			}
		}
	case *types.AttributeValueMemberS:
		add(v.Value)
	}
	return out
}

// maps returns a list of maps (the document lists of a CLA Group).
func maps(it dynamo.Item, name string) []dynamo.Item {
	l, ok := it[name].(*types.AttributeValueMemberL)
	if !ok {
		return nil
	}
	var out []dynamo.Item
	for _, e := range l.Value {
		if m, ok := e.(*types.AttributeValueMemberM); ok {
			out = append(out, m.Value)
		}
	}
	return out
}

// uuidStr returns the attribute when it is a UUID, "" otherwise.
func uuidStr(it dynamo.Item, name string) string {
	s := str(it, name)
	if _, err := uuid.Parse(s); err != nil {
		return ""
	}
	return strings.ToLower(s)
}

// timeLayouts are the six date forms found in the inventory plus Go's default time form.
var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05.999999999-0700",
	"2006-01-02 15:04:05.999999999 -0700 MST",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02",
}

// parseTime reads a stored time. A value without a zone is UTC unless loc says otherwise.
func parseTime(s string, loc *time.Location) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if loc == nil {
		loc = time.UTC
	}
	for _, layout := range timeLayouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.UTC(), true
		}
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil && n > 1e9 { // epoch seconds or milliseconds
		if n > 1e12 {
			n /= 1000
		}
		return time.Unix(int64(n), 0).UTC(), true
	}
	return time.Time{}, false
}

// timeAttr reads a time attribute; ok=false when missing or unreadable.
func timeAttr(it dynamo.Item, name string) (time.Time, bool) {
	return parseTime(str(it, name), nil)
}

// firstTime returns the first readable time of the named attributes.
func firstTime(it dynamo.Item, names ...string) (time.Time, bool) {
	for _, n := range names {
		if t, ok := timeAttr(it, n); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

// validLogin rejects the values that are no account name: UUIDs and URLs.
func validLogin(s string) bool {
	if s == "" {
		return false
	}
	if _, err := uuid.Parse(s); err == nil {
		return false
	}
	if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Host != "" {
		return false
	}
	return !strings.ContainsAny(s, " /")
}

// nullable turns "" into a SQL NULL.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// nullableTime turns a missing time into a SQL NULL.
func nullableTime(t time.Time, ok bool) any {
	if !ok {
		return nil
	}
	return t
}
