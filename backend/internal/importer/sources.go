// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

// sources are the passes in import order: parents before children, CCLAs before the rows that refer to them.
var sources = []Source{
	{Name: "projects", Targets: []string{"cla_groups", "cla_group_documents"}, Convert: convertProject},
	{Name: "projects-cla-groups", Targets: []string{"cla_group_projects"}, Convert: convertClaGroupProject},
	{Name: "users", Targets: []string{"users", "user_identities", "user_emails"}, Convert: convertUser},
	{Name: "companies", Targets: []string{"signing_entities"}, Convert: convertCompany},
	{Name: "signatures:ccla", Table: "signatures", Targets: []string{"cclas", "ccla_managers", "approval_list_entries"}, Convert: convertCCLA},
	{Name: "approvals", Targets: []string{"approval_list_entries"}, Convert: convertApproval},
	{Name: "signatures:user", Table: "signatures", Targets: []string{"signatures"}, Convert: convertUserSignature},
	{Name: "cla-manager-requests", Targets: []string{"ccla_manager_requests"}, Convert: convertManagerRequest},
	{Name: "repositories", Targets: []string{"repositories"}, Convert: convertRepository},
	{Name: "github-orgs", Targets: []string{"github_organizations"}, Convert: convertGitHubOrg},
	{Name: "gitlab-orgs", Targets: []string{"gitlab_groups"}, Convert: convertGitLabGroup},
	{Name: "gerrit-instances", Targets: []string{"gerrit_instances"}, Convert: convertGerrit},
	{Name: "events", Targets: []string{"activity_events"}, Convert: convertEvent},
}
