// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
	"github.com/linuxfoundation/lfx-easycla/backend/internal/platform"
)

type directory interface {
	Account(context.Context, string) (*platform.Account, error)
	B2BOrg(context.Context, string) (string, error)
	Project(context.Context, string) (string, error)
}

// Scan order isn't stable, including across a checkpoint. Choose winners from a
// narrow projection before writing any page. Never retain the XML, PDFs or tokens.
type selection struct {
	directory     directory
	checks        UserChecks
	stage         string
	groups        map[string]bool
	projects      map[string]string
	foundations   map[string]string
	orgs          map[string]string
	accounts      map[string]*platform.Account
	referenced    map[string]bool
	signatures    map[string][sha256.Size]byte
	candidates    map[string]userChoice
	merged        map[string][]dynamo.Item
	cclaAlias     map[string]string
	ackAlias      map[string]string
	orgAlias      map[string]string
	gitlabAlias   map[string]string
	approvalAlias map[string]string
	listed        map[approvalKey]bool
	approvals     map[approvalKey]string
}

const (
	accountMissing  = "LF account not confirmed"
	accountMismatch = "LF account does not match email or GitHub"
	githubOnlyMatch = "LF username confirmed only by GitHub login"
)

type accountDecision struct {
	verdict    string
	githubOnly bool
}

type userChoice struct {
	id, username, reason string
	evidence             [sha256.Size]byte
	loginOnly            bool
}

type approvalKey struct{ ccla, criterion, value string }

func keyFor(ccla, criterion, value string) approvalKey {
	return approvalKey{ccla, criterion, strings.ToLower(value)}
}

type candidate struct {
	id        string
	preferred bool
	date      time.Time
}

// A real timestamp beats a missing one; the id breaks ties independently of scan order.
func (a candidate) better(b candidate, newest bool) bool {
	if b.id == "" {
		return true
	}
	if a.preferred != b.preferred {
		return a.preferred
	}
	if a.date.IsZero() != b.date.IsZero() {
		return !a.date.IsZero()
	}
	if !a.date.Equal(b.date) {
		return a.date.After(b.date) == newest
	}
	return a.id < b.id
}

func choose[K comparable](sets map[K][]candidate, aliases map[string]string, newest bool) map[K]string {
	winners := make(map[K]string, len(sets))
	for key, rows := range sets {
		var best candidate
		for _, r := range rows {
			if r.better(best, newest) {
				best = r
			}
		}
		winners[key] = best.id
		for _, r := range rows {
			if r.id != best.id {
				aliases[r.id] = best.id
			}
		}
	}
	return winners
}

func newSelection(d directory) *selection {
	return &selection{
		directory: d, projects: map[string]string{}, orgs: map[string]string{}, accounts: map[string]*platform.Account{},
		referenced: map[string]bool{}, candidates: map[string]userChoice{}, merged: map[string][]dynamo.Item{},
		cclaAlias: map[string]string{}, ackAlias: map[string]string{}, orgAlias: map[string]string{}, gitlabAlias: map[string]string{}, approvalAlias: map[string]string{},
		listed: map[approvalKey]bool{}, approvals: map[approvalKey]string{},
	}
}

func (s *selection) account(ctx context.Context, name string) (*platform.Account, error) {
	if a, ok := s.accounts[name]; ok {
		return a, nil
	}
	if name == "" || s.directory == nil {
		return nil, nil
	}
	a, err := s.directory.Account(ctx, name)
	if err != nil {
		return nil, err
	}
	s.accounts[name] = a
	return a, nil
}

// These links are optional. Keep the parent and report a dangling reference.
func (b *batch) optionalGroup(it dynamo.Item, attr, id string) any {
	if str(it, attr) == "" {
		return nil
	}
	group := uuidStr(it, attr)
	if group == "" || (b.plan.groups != nil && !b.plan.groups[group]) {
		b.warn(id, attr+" has no matching CLA Group", group)
		return nil
	}
	return group
}

func (b *batch) project(ctx context.Context, id, field, sfid string) (any, error) {
	s := b.plan
	if sfid == "" || s == nil {
		return nil, nil
	}
	uid, err := s.resolveProject(ctx, sfid)
	if err != nil {
		return nil, err
	}
	if uid == "" {
		b.warn(id, field+" unmapped", sfid)
	}
	return nullable(uid), nil
}

func (s *selection) resolveProject(ctx context.Context, sfid string) (string, error) {
	uid, ok := s.projects[sfid]
	if !ok && s.directory != nil {
		var err error
		uid, err = s.directory.Project(ctx, sfid)
		if err != nil {
			return "", err
		}
		s.projects[sfid] = uid
	}
	return uid, nil
}

func (s *selection) resolveOrg(ctx context.Context, sfid string) (string, error) {
	if uid, ok := s.orgs[sfid]; ok {
		return uid, nil
	}
	if s.directory == nil || !salesforceAccountID.MatchString(sfid) {
		return "", nil
	}
	uid, err := s.directory.B2BOrg(ctx, sfid)
	if err != nil {
		return "", err
	}
	s.orgs[sfid] = uid
	return uid, nil
}

func (im *Importer) projection(ctx context.Context, table, fields string, visit func(dynamo.Item) error) error {
	err := im.reader.Scan(ctx, table, nil, strings.Fields(fields), func(p dynamo.Page) error {
		if err := im.checkSession(ctx); err != nil {
			return err
		}
		for _, it := range p.Items {
			if err := visit(it); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("select %s: %w", table, err)
	}
	return nil
}

// These are the fields used to select users and to break ties. Exclude XML
// and normalize DynamoDB sets so that a reordered list isn't a change.
func signatureEvidence(it dynamo.Item) [sha256.Size]byte {
	fields := []any{str(it, "signature_type"), str(it, "signature_project_id"), str(it, "signature_reference_id"),
		str(it, "signature_user_ccla_company_id"), boolean(it, "signature_approved", false),
		str(it, "signed_on"), str(it, "user_docusign_date_signed"), str(it, "date_created")}
	if str(it, "signature_type") == "ccla" {
		for _, l := range criteriaLists {
			values := stringList(it, l.attr)
			slices.Sort(values)
			fields = append(fields, values)
		}
	}
	data, _ := json.Marshal(fields)
	return sha256.Sum256(data)
}

func (im *Importer) prepare(ctx context.Context, srcs []Source) error {
	s := im.plan
	s.stage = im.opts.Stage
	want := map[string]bool{}
	for _, src := range srcs {
		want[src.Name] = true
	}
	if want["projects"] {
		links, err := linkedFoundations(ctx, im.reader)
		if err != nil {
			return fmt.Errorf("select linked foundations: %w", err)
		}
		s.foundations = links
	}
	if want["github-orgs"] {
		orgs := map[string][]candidate{}
		err := im.projection(ctx, "github-orgs", "organization_name enabled organization_installation_id date_modified", func(it dynamo.Item) error {
			name := str(it, "organization_name")
			_, installed := num(it, "organization_installation_id")
			t, _ := timeAttr(it, "date_modified")
			k := strings.ToLower(name)
			orgs[k] = append(orgs[k], candidate{name, boolean(it, "enabled", true) && installed, t})
			return nil
		})
		if err != nil {
			return err
		}
		choose(orgs, s.orgAlias, true)
	}
	if want["gitlab-orgs"] {
		groups := map[int64][]candidate{}
		if err := im.projection(ctx, "gitlab-orgs", "organization_id organization_name external_gitlab_group_id enabled date_modified", func(it dynamo.Item) error {
			id := uuidStr(it, "organization_id")
			ext, ok := num(it, "external_gitlab_group_id")
			if id != "" && str(it, "organization_name") != "" && ok {
				t, _ := timeAttr(it, "date_modified")
				groups[ext] = append(groups[ext], candidate{id, boolean(it, "enabled", true), t})
			}
			return nil
		}); err != nil {
			return err
		}
		choose(groups, s.gitlabAlias, true)
	}
	needUsers := want["users"] || want["signatures:user"]
	if !needUsers && !want["signatures:ccla"] && !want["approvals"] {
		return nil
	}
	type pair struct{ group, entity string }
	type ack struct {
		pair
		user string
		row  candidate
	}
	var acks []ack
	if want["signatures:user"] || want["signatures:ccla"] {
		s.signatures = map[string][sha256.Size]byte{}
	}
	companies := map[pair][]candidate{}
	names := map[string]bool{}
	contacts := map[[2]string]bool{}
	fields := "signature_id signature_project_id signature_reference_id signature_user_ccla_company_id signature_type signature_signed signature_approved signature_acl signed_on user_docusign_date_signed date_created approx_date_created"
	for _, l := range criteriaLists {
		fields += " " + l.attr
	}
	if err := im.projection(ctx, "signatures", fields, func(it dynamo.Item) error {
		id, group, ref := uuidStr(it, "signature_id"), uuidStr(it, "signature_project_id"), uuidStr(it, "signature_reference_id")
		kind := str(it, "signature_type")
		if s.signatures != nil && id != "" && boolean(it, "signature_signed", false) {
			s.signatures[id] = signatureEvidence(it)
		}
		if kind == "cla" || kind == "ecla" {
			s.referenced[ref] = true
		}
		if id == "" || group == "" || ref == "" || !boolean(it, "signature_signed", false) {
			return nil
		}
		approved := boolean(it, "signature_approved", false)
		t, _ := readSignatureCommon(it).signedOn.(time.Time)
		if kind == "ccla" {
			managers, _, _ := aclEntries(it)
			for _, m := range managers {
				names[m] = true
			}
			hasList := false
			for _, l := range criteriaLists {
				for _, v := range stringList(it, l.attr) {
					hasList = true
					s.listed[keyFor(id, l.criteria, v)] = true
					contacts[[2]string{l.criteria, strings.ToLower(v)}] = true
				}
			}
			if approved {
				k := pair{group, ref}
				companies[k] = append(companies[k], candidate{id, hasList, t})
			}
		} else if company := uuidStr(it, "signature_user_ccla_company_id"); company != "" && approved && (kind == "cla" || kind == "ecla") {
			acks = append(acks, ack{pair{group, company}, ref, candidate{id, kind == "cla", t}})
		}
		return nil
	}); err != nil {
		return err
	}
	current := choose(companies, s.cclaAlias, true)
	entries := map[approvalKey][]candidate{}
	if err := im.projection(ctx, "approvals", "approval_id signature_id approval_name approval_criteria active date_added date_created", func(it dynamo.Item) error {
		id, ccla := uuidStr(it, "approval_id"), uuidStr(it, "signature_id")
		criterion := criteriaNames[strings.ToLower(str(it, "approval_criteria"))]
		value := str(it, "approval_name")
		if id == "" || ccla == "" || criterion == "" || value == "" {
			return nil
		}
		contacts[[2]string{criterion, strings.ToLower(value)}] = true
		if !boolean(it, "active", false) {
			return nil
		}
		ccla = cmp.Or(s.cclaAlias[ccla], ccla)
		k := keyFor(ccla, criterion, value)
		t, ok := timeAttr(it, "date_added")
		if !ok {
			t, _ = timeAttr(it, "date_created")
		}
		entries[k] = append(entries[k], candidate{id, false, t})
		return nil
	}); err != nil {
		return err
	}
	s.approvals = choose(entries, s.approvalAlias, false)
	if !needUsers {
		return nil
	}
	if err := im.projection(ctx, "cla-manager-requests", "user_id", func(it dynamo.Item) error {
		names[str(it, "user_id")] = true
		if id := uuidStr(it, "user_id"); id != "" {
			s.referenced[id] = true
		}
		return nil
	}); err != nil {
		return err
	}

	byName := map[string][]dynamo.Item{}
	record := func(it dynamo.Item, u userChoice, decision accountDecision) {
		switch decision.verdict {
		case "missing":
			s.checks.Missing++
			u.reason = accountMissing
		case "mismatch":
			s.checks.Mismatch++
			u.reason = accountMismatch
		case "matched":
			s.checks.Matched++
			if decision.githubOnly {
				s.checks.GitHubOnly++
				u.reason = githubOnlyMatch
			}
			u.username = str(it, "lf_username")
			byName[u.username] = append(byName[u.username], it)
		}
		s.candidates[u.id] = u
		if len(s.candidates)%500 == 0 {
			im.log.Info("user selection", "referenced", len(s.candidates), "accounts_checked", len(s.accounts), "checks_reused", s.checks.Reused)
		}
	}
	lookup := func(it dynamo.Item, u userChoice) error {
		decision, err := im.checkUser(ctx, it, u)
		if err != nil {
			return err
		}
		record(it, u, decision)
		return nil
	}

	// Check the cache before waiting for any rate-limited account reads.
	// Otherwise each expired entry can delay the next one until it expires too.
	type pendingUser struct {
		item   dynamo.Item
		choice userChoice
	}
	var pending []pendingUser
	if err := im.projection(ctx, "users", "user_id lf_username user_github_id user_github_username user_gitlab_id user_gitlab_username user_emails lf_email date_created date_modified", func(it dynamo.Item) error {
		id, name := uuidStr(it, "user_id"), str(it, "lf_username")
		if id == "" {
			return nil
		}
		emails := append(stringList(it, "user_emails"), str(it, "lf_email"))
		match := s.referenced[id] || name != "" && names[name] ||
			contacts[[2]string{"github_username", strings.ToLower(str(it, "user_github_username"))}] ||
			contacts[[2]string{"gitlab_username", strings.ToLower(str(it, "user_gitlab_username"))}]
		for _, email := range emails {
			if contacts[[2]string{"email", strings.ToLower(email)}] {
				match = true
			}
		}
		if !match {
			return nil
		}
		githubID, _ := num(it, "user_github_id")
		gitlabID, _ := num(it, "user_gitlab_id")
		u := userChoice{id: id, loginOnly: githubID <= 0 && gitlabID <= 0 && str(it, "user_github_username") != ""}
		if name == "" {
			record(it, u, accountDecision{})
			return nil
		}
		u.evidence = s.identityHash(it)
		if im.opts.UserCheckTTL == 0 {
			return lookup(it, u)
		}
		decision, err := im.cachedUser(ctx, it, u)
		if errors.Is(err, pgx.ErrNoRows) {
			pending = append(pending, pendingUser{it, u})
			return nil
		}
		if err != nil {
			return err
		}
		s.checks.Reused++
		record(it, u, decision)
		return nil
	}); err != nil {
		return err
	}
	for _, user := range pending {
		if err := lookup(user.item, user.choice); err != nil {
			return err
		}
	}
	im.log.Info("user selection done", "referenced", len(s.candidates), "accounts_checked", len(s.accounts), "checks_reused", s.checks.Reused)
	if im.opts.PrepareUsers {
		return checkCutover(ctx, im.conn)
	}
	if im.opts.Clean {
		if err := im.preflightClean(ctx, names); err != nil {
			return err
		}
	}
	for _, rows := range byName {
		if len(rows) < 2 {
			continue
		}
		slices.SortFunc(rows, compareUser)
		first := uuidStr(rows[0], "user_id")
		s.merged[first] = rows
		for _, r := range rows[1:] {
			id := uuidStr(r, "user_id")
			u := s.candidates[id]
			u.id = first
			s.candidates[id] = u
		}
	}
	repeats := map[[2]string][]candidate{}
	for _, a := range acks {
		u, c := s.candidates[a.user].id, current[a.pair]
		if u != "" && c != "" {
			k := [2]string{u, c}
			repeats[k] = append(repeats[k], a.row)
		}
	}
	choose(repeats, s.ackAlias, false)
	return nil
}

// A fresh pass can spend hours in the directory. Keep the advisory lock's
// session active and notice a cutover before making more account requests.
func (im *Importer) checkSession(ctx context.Context) error {
	if im.conn == nil || time.Since(im.lastCheck) < time.Minute {
		return nil
	}
	im.lastCheck = time.Now()
	return checkCutover(ctx, im.conn)
}

// Check company links, managers, requesters and project mappings before destroying the
// previous rehearsal. The normal passes reuse the answers.
func (im *Importer) preflightClean(ctx context.Context, names map[string]bool) error {
	s := im.plan
	im.log.Info("checking company links")
	if err := im.projection(ctx, "companies", "company_external_id", func(it dynamo.Item) error {
		_, err := s.resolveOrg(ctx, str(it, "company_external_id"))
		return err
	}); err != nil {
		return err
	}
	delete(names, "")
	done := 0
	im.log.Info("checking managers and requesters", "names", len(names))
	for name := range names {
		if err := im.checkSession(ctx); err != nil {
			return err
		}
		if _, err := s.account(ctx, name); err != nil {
			return err
		}
		done++
		if done%250 == 0 || done == len(names) {
			im.log.Info("manager and requester checks", "checked", done, "names", len(names))
		}
	}
	im.log.Info("checking project mappings")
	for _, projection := range []struct{ table, fields string }{
		{"projects", "project_id foundation_sfid project_external_id"},
		{"projects-cla-groups", "project_sfid"},
	} {
		if err := im.projection(ctx, projection.table, projection.fields, func(it dynamo.Item) error {
			id := str(it, "project_sfid")
			if projection.table == "projects" {
				id, _ = groupFoundation(it, s.foundations)
			}
			if id == "" {
				return nil
			}
			_, err := s.resolveProject(ctx, id)
			return err
		}); err != nil {
			return err
		}
	}

	return nil
}

func (s *selection) identityHash(it dynamo.Item) [sha256.Size]byte {
	addresses := append(stringList(it, "user_emails"), str(it, "lf_email"))
	slices.Sort(addresses)
	fields := append([]string{"v1", s.stage, uuidStr(it, "user_id"), str(it, "lf_username"), str(it, "user_github_id"), str(it, "user_github_username")}, addresses...)
	if id, ok := num(it, "user_github_id"); ok && id <= 0 {
		fields[0] = "v2" // A cached v1 match could rely on a handle with a placeholder ID.
	}
	data, _ := json.Marshal(fields)
	return sha256.Sum256(data)
}

// A restarted rehearsal can reuse the verdict only for the exact same
// evidence. Manager and requester checks always use the live directory.
func (im *Importer) cachedUser(ctx context.Context, it dynamo.Item, u userChoice) (accountDecision, error) {
	var d accountDecision
	if err := im.checkSession(ctx); err != nil {
		return d, err
	}
	// A positive decision made before migration 005 is ambiguous only for
	// a source row that could have matched by GitHub login.
	err := im.conn.QueryRow(ctx, `SELECT verdict,coalesce(github_only,false) FROM import_user_checks
            WHERE source_id=$1 AND input_hash=$2 AND checked_on>=NOW()-$3*INTERVAL '1 second'
              AND (github_only IS NOT NULL OR verdict<>'matched' OR NOT $4)`,
		u.id, u.evidence[:], im.opts.UserCheckTTL.Seconds(), githubLogin(it) != "").Scan(&d.verdict, &d.githubOnly)
	return d, err
}

func (im *Importer) checkUser(ctx context.Context, it dynamo.Item, u userChoice) (accountDecision, error) {
	var d accountDecision
	if err := im.checkSession(ctx); err != nil {
		return d, err
	}
	a, err := im.plan.account(ctx, str(it, "lf_username"))
	if err != nil {
		return d, err
	}
	d = decideAccount(a, it)
	if im.opts.UserCheckTTL > 0 {
		_, err = im.conn.Exec(ctx, `INSERT INTO import_user_checks(source_id,input_hash,verdict,github_only) VALUES($1,$2,$3,$4)
            ON CONFLICT(source_id) DO UPDATE SET input_hash=EXCLUDED.input_hash,verdict=EXCLUDED.verdict,
            github_only=EXCLUDED.github_only,checked_on=NOW()`, u.id, u.evidence[:], d.verdict, d.githubOnly)
	}
	return d, err
}

func compareUser(a, b dynamo.Item) int {
	x, _ := timeAttr(a, "date_created")
	y, _ := timeAttr(b, "date_created")
	if x.IsZero() != y.IsZero() {
		if x.IsZero() {
			return 1
		}
		return -1
	}
	if v := x.Compare(y); v != 0 {
		return v
	}
	return strings.Compare(uuidStr(a, "user_id"), uuidStr(b, "user_id"))
}

func githubLogin(it dynamo.Item) string {
	login := str(it, "user_github_username")
	if id, _ := num(it, "user_github_id"); id > 0 && validLogin(login) {
		return login
	}
	return ""
}

func decideAccount(a *platform.Account, it dynamo.Item) accountDecision {
	if a == nil {
		return accountDecision{verdict: "missing"}
	}
	emails := append(stringList(it, "user_emails"), str(it, "lf_email"))
	for _, e := range a.Emails {
		if !e.Verified || !strings.Contains(e.Email, "@") {
			continue
		}
		for _, v := range emails {
			if strings.EqualFold(v, e.Email) {
				return accountDecision{verdict: "matched"}
			}
		}
	}
	if gh := githubLogin(it); gh != "" {
		for _, l := range a.Logins {
			if l.Provider == "github" && strings.EqualFold(l.Handle, gh) {
				return accountDecision{verdict: "matched", githubOnly: true}
			}
		}
	}
	return accountDecision{verdict: "mismatch"}
}
