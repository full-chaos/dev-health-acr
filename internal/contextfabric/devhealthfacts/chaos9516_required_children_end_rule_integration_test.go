package devhealthfacts_test

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

const requiredChildrenEndRuleOrg = "7c1d9e42-5b3a-4f68-a0c7-2d8e6b1f9a35"

// A non-blocks link the provider no longer reports must leave required_children
// by the rule the graph projection uses (CHAOS-9829), and a link whose writer
// is not known stays.
func TestRequiredChildren_NonBlocksEndRule(t *testing.T) {
	ctx := context.Background()
	query, direct := newCHAOS3780IntegrationClient(t, ctx)
	for _, statement := range devhealthschema.DDL("repos", "work_items", "work_item_dependencies", "work_item_relations_read", "work_item_link_reads") {
		if err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("create table: %v\n%s", err, statement)
		}
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
	earlier, later := ts(2026, 3, 1, 0, 0, 0), ts(2026, 4, 1, 0, 0, 0)
	repo := repoUUID("repo-a")
	exec(`INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`, repo, requiredChildrenEndRuleOrg, "acme/repo-a", "github", earlier)
	// a and e are read again at `later`; every other item keeps its first read.
	for id, synced := range map[string]interface{}{"item-a": later, "item-b": earlier, "item-c": earlier, "item-d": earlier, "item-e": later, "item-f": later} {
		exec(`INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, updated_at, last_synced, parent_id, provider, project_id, completed_at) VALUES (?, ?, ?, ?, 'open', '', ?, ?, '', 'linear', '', NULL)`,
			id, repo, requiredChildrenEndRuleOrg, "title "+id, earlier, synced)
	}
	link := func(target, raw string, writer any, written interface{}) {
		exec(`INSERT INTO work_item_dependencies (org_id, source_work_item_id, target_work_item_id, relationship_type, relationship_type_raw, last_synced, relation_writer) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			requiredChildrenEndRuleOrg, "item-a", target, "relates_to", raw, written, writer)
	}
	link("item-b", "", "source", earlier)           // writer a read again, link not written again: removed
	link("item-c", "", "source", later)             // written again: live
	link("item-d", "", nil, earlier)                // writer unknown, only a read again: live
	link("item-e", "", nil, earlier)                // writer unknown, both read again: removed
	link("item-f", "jira_dev_status", nil, earlier) // kept kind, both read again: never ended

	provider := findProvider(t, devhealthfacts.NewProviders(query), contextfabric.FactRequiredChildren)
	subject := workItemSubject(repo, "item-a")
	result, err := provider.ReadFacts(ctx, storage.Principal{OrgID: requiredChildrenEndRuleOrg, RepositoryScopes: []string{"*"}}, contextfabric.FactQuery{
		Time: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, Kind: contextfabric.FactRequiredChildren, Subjects: []contextfabric.SubjectRef{subject},
	})
	if err != nil {
		t.Fatalf("ReadFacts: %v", err)
	}
	var got []string
	for _, fact := range result.Facts {
		got = append(got, *fact.Fields["required_child_work_item_id"].String)
	}
	sort.Strings(got)
	if want := "item-c,item-d,item-f"; strings.Join(got, ",") != want {
		t.Fatalf("required_children = %v, want %s (item-b and item-e were removed by the provider)", got, want)
	}
}
