package sourcerow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/memoryinvestigation"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/sourcerow"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// A dependency ref the projection producer mints must expand to its own
// source row, for repository-bound work items and for repository-less ones
// (a Linear work item carries the zero repository UUID and has no repos row).
func TestMintedDependencyRefsExpandToTheirSourceRow(t *testing.T) {
	ctx := context.Background()
	query, direct := startClickHouse(t, ctx)
	for _, statement := range devhealthschema.DDL() {
		exec(t, ctx, direct, statement)
	}
	org := integrationOrg
	item := func(repo, id, provider string) string {
		return fmt.Sprintf("('%s', '%s', '%s', 'item %s', 'open', %s, %s, '', %s, '%s')", repo, id, provider, id, now7252, now7252, now7252, org)
	}
	for _, statement := range []string{
		fmt.Sprintf(`INSERT INTO repos (id, repo, created_at, last_synced, org_id, provider) VALUES ('%s', '%s', %s, %s, '%s', 'github')`, grantedID, grantedRep, now7252, now7252, org),
		`INSERT INTO work_items (repo_id, work_item_id, provider, title, status, created_at, updated_at, parent_id, last_synced, org_id) VALUES ` + strings.Join([]string{
			item(zeroRepoID, "linear:CHAOS-1", "linear"), item(zeroRepoID, "linear:CHAOS-2", "linear"),
			item(grantedID, "github:acme/api#1", "github"), item(grantedID, "github:acme/api#2", "github"),
		}, ", "),
		fmt.Sprintf(`INSERT INTO work_item_dependencies (source_work_item_id, target_work_item_id, relationship_type, relationship_type_raw, last_synced, org_id) VALUES
			('linear:CHAOS-1', 'linear:CHAOS-2', 'blocks', 'Linear pair', %[1]s, '%[2]s'),
			('github:acme/api#1', 'github:acme/api#2', 'blocks', 'GitHub pair', %[1]s, '%[2]s'),
			('linear:CHAOS-1', 'github:acme/api#1', 'blocks', 'Linear to GitHub', %[1]s, '%[2]s'),
			('github:acme/api#2', 'linear:CHAOS-2', 'blocks', 'GitHub to Linear', %[1]s, '%[2]s')`, now7252, org),
	} {
		exec(t, ctx, direct, statement)
	}

	projection, err := devhealthsource.NewClickHouseProjectionSource(query)
	if err != nil {
		t.Fatal(err)
	}
	minted := drain(t, ctx, projection, devhealthsource.SourceName)
	resolve, err := sourcerow.New(contextpacket.NewCatalogClickHouseRows(query), contextpacket.NewEvidenceResolver(contextpacket.EvidenceResolverOptions{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	resolve.WithRepoLessAdmitter(devhealthfacts.NewRepoLessWorkItemAdmitter(query))
	orgWide := storage.Principal{OrgID: org}
	for _, want := range []string{"Linear pair", "GitHub pair", "Linear to GitHub", "GitHub to Linear"} {
		served := false
		for ref := range minted {
			kind, id := splitRef(ref)
			if kind != contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2 {
				continue
			}
			expanded, decision := resolve.ResolveSourceRow(ctx, orgWide, string(kind), id)
			if decision.Reason == contextfabric.SourceRowServed && strings.Contains(expanded.Evidence.Citation, want) {
				served = true
			}
		}
		if !served {
			t.Errorf("no minted dependency ref expands to the %q row", want)
		}
	}
	// The repo-less work item's own ref (a Linear work item row).
	if _, decision := resolve.ResolveSourceRow(ctx, orgWide, string(contractsv1.ContextFabricEvidenceEntityWorkItem), zeroRepoID+":linear:CHAOS-1"); decision.Reason != contextfabric.SourceRowServed {
		t.Errorf("repo-less work item ref: %+v", decision)
	}
	// A repository-restricted caller with no ownership path is refused.
	restricted := storage.Principal{OrgID: org, RepositoryScopes: []string{grantedRep}}
	refused := 0
	for ref := range minted {
		kind, id := splitRef(ref)
		if kind != contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2 || !strings.HasPrefix(id, "linear%3ACHAOS-1:") {
			continue
		}
		refused++
		if _, decision := resolve.ResolveSourceRow(ctx, restricted, string(kind), id); decision.Reason != contextfabric.SourceRowNoRow {
			t.Errorf("restricted caller, repo-less source %q: %+v, want no_row", id, decision)
		}
	}
	if refused != 2 {
		t.Errorf("checked %d repo-less-source dependency refs, want 2", refused)
	}
	var deps int
	for ref := range minted {
		if kind, _ := splitRef(ref); kind == contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2 {
			deps++
		}
	}
	if deps != 4 {
		t.Errorf("minted %d dependency refs, want 4", deps)
	}
}

// noStoredResults is a stored-result gate that is never asked: a row-keyed
// ref without a result_id consults no stored result.
type noStoredResults struct{}

func (noStoredResults) Authorize(context.Context, storage.Principal, contextfabric.StoredInvestigationResult, contextfabric.StoredResultSurface) contextfabric.StoredResultAuthorization {
	return contextfabric.StoredResultAuthorization{}
}

// wireView is what the hosted evidence route writes from one expansion: the
// expanded body and the serving outcome class (the route answers every
// storage.ErrNotFound with one fixed not_found body).
type wireView struct {
	Body       string
	NotFound   bool
	Reason     contextfabric.EvidenceExpansionReason
	EntityType string
	Source     contextfabric.SourceRowReason
}

func expandForWire(t *testing.T, ctx context.Context, resolve *sourcerow.Resolver, principal storage.Principal, ref string) wireView {
	t.Helper()
	expanded, decision := contextfabric.ExpandEvidence(ctx, principal, ref, resolve, contextfabric.NoCitedEvidenceLookup{}, memoryinvestigation.NewStore(), noStoredResults{}, time.Unix(0, 0).UTC())
	body, err := json.Marshal(expanded)
	if err != nil {
		t.Fatal(err)
	}
	return wireView{Body: string(body), NotFound: errors.Is(decision.ServingError(), storage.ErrNotFound), Reason: decision.Reason, EntityType: decision.EntityType, Source: decision.Source.Reason}
}

// A dependency ref whose source and target are repo-less work items is read
// by a repository-restricted caller only through a derived path (project
// ownership, or a native pull-request link, to a repository its grant names)
// for BOTH ends. A restricted caller without that path, and a granted one for
// a ref with one end off its path, get the exact answer of a ref that names
// no row: a present row never shows through a refusal.
func TestRestrictedDerivedPathDependencyRefsRefuseLikeAnAbsentRef(t *testing.T) {
	ctx := context.Background()
	query, direct := startClickHouse(t, ctx)
	for _, statement := range devhealthschema.DDL() {
		exec(t, ctx, direct, statement)
	}
	exec(t, ctx, direct, devhealthschema.ProjectMembershipPresenceViewDDL)
	org := integrationOrg
	item := func(id, project string) string {
		return fmt.Sprintf("('%s', '%s', '%s', 'item %s', 'open', '', %s, '', 'linear', '%s', %s)", id, zeroRepoID, org, id, now7252, project, now7252)
	}
	for _, statement := range []string{
		fmt.Sprintf(`INSERT INTO repos (id, repo, created_at, last_synced, org_id, provider) VALUES ('%[1]s', '%[2]s', %[5]s, %[5]s, '%[6]s', 'github'), ('%[3]s', '%[4]s', %[5]s, %[5]s, '%[6]s', 'github')`, grantedID, grantedRep, secretID, secretRep, now7252, org),
		fmt.Sprintf(`INSERT INTO projects (id, org_id, provider, project_key, name, is_active, state, url, updated_at, last_synced) VALUES ('proj-derived', '%[1]s', 'linear', NULL, 'Derived', 1, 'started', '', %[2]s, %[2]s), ('proj-secret', '%[1]s', 'linear', NULL, 'Secret', 1, 'started', '', %[2]s, %[2]s)`, org, now7252),
		fmt.Sprintf(`INSERT INTO team_project_ownership (org_id, provider, team_id, project_id, project_key, source, valid_from, valid_to, updated_at, last_synced) VALUES ('%[1]s', 'linear', 'team-g', 'proj-derived', NULL, 'native', %[2]s, NULL, %[2]s, %[2]s), ('%[1]s', 'linear', 'team-s', 'proj-secret', NULL, 'native', %[2]s, NULL, %[2]s, %[2]s)`, org, now7252),
		fmt.Sprintf(`INSERT INTO team_repo_ownership (org_id, provider, team_id, repo_id, repo_full_name, match_type, source, is_primary, specificity, priority, valid_from, valid_to, updated_at) VALUES ('%[1]s', 'github', 'team-g', '%[2]s', '%[3]s', 'exact', 'inferred', 0, 0, 0, %[6]s, NULL, %[6]s), ('%[1]s', 'github', 'team-s', '%[4]s', '%[5]s', 'exact', 'inferred', 0, 0, 0, %[6]s, NULL, %[6]s)`, org, grantedID, grantedRep, secretID, secretRep, now7252),
		// derived-a and derived-b reach acme/api by project ownership,
		// linked-c by a native pull-request link; off-path-d reaches only
		// the secret repository.
		`INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, updated_at, parent_id, provider, project_id, completed_at) VALUES ` + strings.Join([]string{
			item("linear:derived-a", "proj-derived"), item("linear:derived-b", "proj-derived"),
			item("linear:linked-c", ""), item("linear:off-path-d", "proj-secret"),
		}, ", "),
		fmt.Sprintf(`INSERT INTO work_graph_issue_pr (repo_id, work_item_id, pr_number, confidence, provenance, evidence, last_synced, org_id) VALUES ('%s', 'linear:linked-c', 7, 1, 'native', 'fixture', %s, '%s')`, grantedID, now7252, org),
		fmt.Sprintf(`INSERT INTO work_item_dependencies (source_work_item_id, target_work_item_id, relationship_type, relationship_type_raw, last_synced, org_id) VALUES
			('linear:derived-a', 'linear:derived-b', 'blocks', 'Project path pair', %[1]s, '%[2]s'),
			('linear:linked-c', 'linear:derived-a', 'blocks', 'Link path pair', %[1]s, '%[2]s'),
			('linear:off-path-d', 'linear:derived-b', 'blocks', 'Off-path source', %[1]s, '%[2]s'),
			('linear:derived-a', 'linear:off-path-d', 'blocks', 'Off-path target', %[1]s, '%[2]s')`, now7252, org),
	} {
		exec(t, ctx, direct, statement)
	}

	resolve, err := sourcerow.New(contextpacket.NewCatalogClickHouseRows(query), contextpacket.NewEvidenceResolver(contextpacket.EvidenceResolverOptions{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	resolve.WithRepoLessAdmitter(devhealthfacts.NewRepoLessWorkItemAdmitter(query))
	kind := contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2
	dependency := func(source, target string) string {
		ref, _ := mustMint(t, kind, source, target, "blocks:fwd")
		return ref
	}
	projectPair := dependency("linear:derived-a", "linear:derived-b")
	linkPair := dependency("linear:linked-c", "linear:derived-a")
	offSource := dependency("linear:off-path-d", "linear:derived-b")
	offTarget := dependency("linear:derived-a", "linear:off-path-d")
	// Absent: the ends exist and are on the path but no relation joins them
	// (the read reaches the row statement), and ends that do not exist.
	absentOnPath := dependency("linear:derived-b", "linear:derived-a")
	absentEnds := dependency("linear:missing-x", "linear:missing-y")

	orgWide := storage.Principal{OrgID: org}
	granted := storage.Principal{OrgID: org, RepositoryScopes: []string{grantedRep}}
	restricted := storage.Principal{OrgID: org, RepositoryScopes: []string{"acme/unrelated"}}
	served := map[string]string{projectPair: "Project path pair", linkPair: "Link path pair", offSource: "Off-path source", offTarget: "Off-path target"}
	for ref, shows := range served {
		view := expandForWire(t, ctx, resolve, orgWide, ref)
		if view.Reason != contextfabric.EvidenceExpansionSourceRowServed || !strings.Contains(view.Body, shows) {
			t.Errorf("unrestricted caller, %q: %+v, want the row showing %q", ref, view, shows)
		}
	}
	for _, ref := range []string{projectPair, linkPair} {
		view := expandForWire(t, ctx, resolve, granted, ref)
		if view.Reason != contextfabric.EvidenceExpansionSourceRowServed || !strings.Contains(view.Body, served[ref]) {
			t.Errorf("granted caller on the derived path, %q: %+v", ref, view)
		}
	}

	for _, caller := range []struct {
		name      string
		principal storage.Principal
		refused   []string
	}{
		{"restricted, no derived path", restricted, []string{projectPair, linkPair, offSource, offTarget}},
		{"granted, one end off the path", granted, []string{offSource, offTarget}},
	} {
		for _, absentRef := range []string{absentOnPath, absentEnds} {
			absent := expandForWire(t, ctx, resolve, caller.principal, absentRef)
			if !absent.NotFound || absent.Source != contextfabric.SourceRowNoRow {
				t.Fatalf("%s, absent %q: %+v, want not found after no_row", caller.name, absentRef, absent)
			}
			for _, ref := range caller.refused {
				if got := expandForWire(t, ctx, resolve, caller.principal, ref); got != absent {
					t.Errorf("%s: present %q answers %+v, absent %q answers %+v", caller.name, ref, got, absentRef, absent)
				}
			}
		}
	}
}
