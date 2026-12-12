package falkorgraph

// CHAOS-15269: a work item node that a relationship, a content record or an
// episode references before the work item's own entity is projected must not
// take the referencing record's repository scope. A dependency edge carries the
// repositories of both of its ends (only the source's when the target's
// repository does not resolve), and a PART_OF edge carries the child's, so a
// stub seeded with that scope admitted a caller granted only the other end's
// repository. The stub fails closed until the work item's own entity write
// sets its scope. The write payloads come from the real projection writers and
// are judged by the real graphrank and directread gates.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/directread"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/graphrank"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

func workItemStub15269(repository, id string) contextfabric.SubjectRef {
	return contextfabric.SubjectRef{Kind: contextfabric.SubjectWorkItem, CanonicalID: "work_item.v2:" + repository + ":" + id, Label: id}
}

func TestAReferencedWorkItemStubAdmitsNoRepositoryScopedCaller(t *testing.T) {
	ctx := context.Background()
	one, two := workItemStub15269("repo-one", "A"), workItemStub15269("repo-two", "B")
	caller := storage.Principal{OrgID: "org-1", RepositoryScopes: []string{"acme/repo-one"}}
	unrestricted := storage.Principal{OrgID: "org-1"}
	scopes := map[string][]string{"both ends": {"acme/repo-one", "acme/repo-two"}, "target repository not resolved": {"acme/repo-one"}}
	types := []contractsv1.ContextFabricRelationshipType{
		contractsv1.ContextFabricRelationshipBlocks, contractsv1.ContextFabricRelationshipRelatesTo, contractsv1.ContextFabricRelationshipDuplicates,
		contractsv1.ContextFabricRelationshipRelatedTo, contractsv1.ContextFabricRelationshipPartOf,
	}
	for scopeName, scope := range scopes {
		for _, relationType := range types {
			for _, otherIsFrom := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s other end from=%v", relationType, scopeName, otherIsFrom), func(t *testing.T) {
					from, to, otherSide := one, two, "toAttrs"
					if otherIsFrom {
						from, to, otherSide = two, one, "fromAttrs"
					}
					adapter, writes := capturingAdapter(t)
					edge := contextfabric.RelationshipProjection{RelationshipID: "rel_15269", Type: relationType, From: from, To: to}
					edge.Derivation, edge.EpistemicStatus = contextfabric.DerivationCanonicalStructured, contextfabric.EpistemicObserved
					edge.Authorization = contextfabric.AuthorizationScope{RepositorySlugs: scope}
					edge.ObservedAt, edge.SourceVersion = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), "v1"
					if err := adapter.projectRelationship(ctx, "key", "org-1", edge); err != nil {
						t.Fatal(err)
					}
					w := (*writes)[len(*writes)-1]
					other := attrsOf(t, w, otherSide)
					if graphrank.AuthorizedAttributes(caller, contextfabric.RequestedScope{}, other) {
						t.Errorf("the repo-two work item stub admits a caller granted only repo-one: authorization_repositories = %v", other[propAuthzRepos])
					}
					nodes := map[string][]graphrank.CandidateNode{graphrank.SubjectKey(two): {{Attributes: other}}}
					if got := graphrank.AuthorizeStoredSubjectNodes(caller, []contextfabric.SubjectRef{two}, nodes); got[0] != contextfabric.StoredSubjectDenied {
						t.Errorf("subject gate outcome for the repo-two work item stub = %v, want denied", got[0])
					}
					if !graphrank.AuthorizedAttributes(unrestricted, contextfabric.RequestedScope{}, other) {
						t.Error("an unrestricted caller must still see the work item stub")
					}
					fromAdmitted := graphrank.AuthorizedAttributes(caller, contextfabric.RequestedScope{}, attrsOf(t, w, "fromAttrs"))
					toAdmitted := graphrank.AuthorizedAttributes(caller, contextfabric.RequestedScope{}, attrsOf(t, w, "toAttrs"))
					if got := directread.EdgeGate(caller, graphrank.NormalizeRelation(string(relationType)), attrsOf(t, w, "edgeAttrs"), fromAdmitted, toAdmitted); got == directread.EdgeVisible {
						t.Error("the edge is served to a caller granted only repo-one while the repo-two end is a stub")
					}
				})
			}
		}
	}
}

func TestAContentOrEpisodeWorkItemStubAdmitsNoRepositoryScopedCaller(t *testing.T) {
	ctx := context.Background()
	two := workItemStub15269("repo-two", "B")
	caller := storage.Principal{OrgID: "org-1", RepositoryScopes: []string{"acme/repo-one"}}
	at := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	scope := contextfabric.AuthorizationScope{RepositorySlugs: []string{"acme/repo-one"}}
	t.Run("content", func(t *testing.T) {
		adapter, writes := capturingAdapter(t)
		content := contextfabric.ContentProjection{ContentID: "content_15269", Subject: two, Title: "note", Body: "body", ContentDigest: "sha256:abcdefgh", Untrusted: true}
		content.Authorization, content.EvidenceRefIDs, content.ObservedAt, content.SourceVersion = scope, []string{"evidence_content"}, at, "v1"
		if err := adapter.projectContent(ctx, "key", "org-1", content); err != nil {
			t.Fatal(err)
		}
		if attrs := attrsOf(t, (*writes)[len(*writes)-1], "subjectAttrs"); graphrank.AuthorizedAttributes(caller, contextfabric.RequestedScope{}, attrs) {
			t.Errorf("the content attachment stub of a work item admits a repository-scoped caller: authorization_repositories = %v", attrs[propAuthzRepos])
		}
	})
	t.Run("episode", func(t *testing.T) {
		adapter, writes := capturingAdapter(t)
		episode := contextfabric.EpisodeProjection{EpisodeID: "episode_15269", Subject: two, Goal: "goal", Outcome: "ok", Summary: "sum"}
		episode.Authorization, episode.EvidenceRefIDs, episode.SourceVersion = scope, []string{"evidence_episode"}, "v1"
		episode.StartedAt, episode.EndedAt = at, at.Add(time.Minute)
		if err := adapter.projectEpisode(ctx, "key", "org-1", episode); err != nil {
			t.Fatal(err)
		}
		if attrs := attrsOf(t, (*writes)[len(*writes)-1], "subjectAttrs"); graphrank.AuthorizedAttributes(caller, contextfabric.RequestedScope{}, attrs) {
			t.Errorf("the episode attachment stub of a work item admits a repository-scoped caller: authorization_repositories = %v", attrs[propAuthzRepos])
		}
	})
}

func TestTheWorkItemEntityWriteReplacesTheStubScope(t *testing.T) {
	ctx := context.Background()
	one, two := workItemStub15269("repo-one", "A"), workItemStub15269("repo-two", "B")
	adapter, writes := capturingAdapter(t)
	edge := contextfabric.RelationshipProjection{RelationshipID: "rel_15269", Type: contractsv1.ContextFabricRelationshipBlocks, From: one, To: two}
	edge.Derivation, edge.EpistemicStatus = contextfabric.DerivationCanonicalStructured, contextfabric.EpistemicObserved
	edge.Authorization = contextfabric.AuthorizationScope{RepositorySlugs: []string{"acme/repo-one", "acme/repo-two"}}
	edge.ObservedAt, edge.SourceVersion = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), "v1"
	if err := adapter.projectRelationship(ctx, "key", "org-1", edge); err != nil {
		t.Fatal(err)
	}
	if cypher := (*writes)[len(*writes)-1].cypher; !strings.Contains(cypher, "ON CREATE SET b += $toAttrs") || strings.Contains(cypher, "ON MATCH SET b +=") {
		t.Fatalf("the work item stub attrs must be written ON CREATE only, so a later edge cannot re-scope the node:\n%s", cypher)
	}
	entity := contextfabric.EntityProjection{Subject: two, Aliases: []string{}, PreviousNames: []string{}, ProviderIDs: map[string]string{}}
	entity.Authorization = contextfabric.AuthorizationScope{RepositorySlugs: []string{"acme/repo-two"}}
	entity.EvidenceRefIDs, entity.ObservedAt, entity.SourceVersion = []string{"evidence_work_item_b"}, time.Date(2026, 10, 1, 0, 1, 0, 0, time.UTC), "v1"
	if err := adapter.projectEntity(ctx, "key", "org-1", entity); err != nil {
		t.Fatal(err)
	}
	attrs := attrsOf(t, (*writes)[len(*writes)-1], "attrs")
	if !graphrank.AuthorizedAttributes(storage.Principal{OrgID: "org-1", RepositoryScopes: []string{"acme/repo-two"}}, contextfabric.RequestedScope{}, attrs) {
		t.Error("after the entity write, a caller granted the work item's own repository must be admitted")
	}
	if graphrank.AuthorizedAttributes(storage.Principal{OrgID: "org-1", RepositoryScopes: []string{"acme/repo-one"}}, contextfabric.RequestedScope{}, attrs) {
		t.Error("after the entity write, a caller granted only the other end's repository must be denied")
	}
}
