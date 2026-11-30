package devhealthsource

import (
	"context"
	"fmt"
	"strings"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/identity"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// membershipEdgeKeys is every population membershipEdgeCountSQL reports. The
// source returns each one, zero included.
var membershipEdgeKeys = []contextfabric.EdgeCountKey{
	{Relation: contractsv1.ContextFabricRelationshipBelongsToProject, Arm: contextfabric.EdgeArmTransition},
	{Relation: contractsv1.ContextFabricRelationshipBelongsToProject, Arm: contextfabric.EdgeArmWorkItemColumn},
}

// encodeSegmentSQL is identity.EncodeSegment over a SQL expression.
func encodeSegmentSQL(expr string) string {
	return strings.Replace(identity.SQLSegmentEncodeFragment, "col", expr, 1)
}

// derivedIDFitsSQL is the SQL form of identity.Derive's length guard: true when
// the canonical id of kind built from the segment expressions is within
// identity.MaxNaturalKeyBytes. A producer omits a row whose id is longer (it
// returns a progress candidate and no entity or edge), so a count of what the
// producer projects keeps only the rows for which this holds.
func derivedIDFitsSQL(kind string, segments ...string) string {
	parts := []string{"'" + kind + ".v2:'"}
	for i, segment := range segments {
		if i > 0 {
			parts = append(parts, "':'")
		}
		parts = append(parts, encodeSegmentSQL(segment))
	}
	return fmt.Sprintf("length(concat(%s)) <= %d", strings.Join(parts, ", "), identity.MaxNaturalKeyBytes)
}

// membershipEdgeCountSQL counts the BELONGS_TO_PROJECT edges the producer
// asserts, per arm: one per distinct relationship identity (subject, resolved
// project, and for a transition interval its event). It reads the producer's own
// row source (membershipRows) and keeps the rows querySubjectProjectMemberships
// turns into an edge: not malformed, not a duplicate add, a project that
// resolves to exactly one row, not a column-superseded retraction, and canonical
// ids (work item, project) the producer does not omit for their length.
//
// It runs one thread: the peak under the projector's statement cap follows the
// per-thread buffers, and the count is exact at any thread count.
func membershipEdgeCountSQL(ingest bool) string {
	return `SELECT source, uniqExact(subject_kind, repo_id_str, subject_id, provider, resolved_project_id, event_id) AS edge_count
FROM (` + membershipRows(cursorState{}, ingest, false) + `)
WHERE is_malformed = 0 AND is_duplicate_add = 0 AND key_resolution_count = 1 AND source != '` + columnSupersededSource + `'
  AND (subject_kind != 'work_item' OR ` + derivedIDFitsSQL(identity.KindWorkItem, "repo_id_str", "subject_id") + `)
  AND ` + derivedIDFitsSQL(identity.KindProject, "provider", "resolved_project_id") + `
GROUP BY source
SETTINGS max_threads = 1`
}

// ProjectionSourceEdgeCounts implements contextfabric.ProjectionSourceEdgeCounts.
// A disabled source projects nothing, so it reports no edge populations.
func (s *TeamsProjectsSource) ProjectionSourceEdgeCounts(ctx context.Context, orgID string) (_ map[contextfabric.EdgeCountKey]int64, err error) {
	if !s.enabled {
		return map[contextfabric.EdgeCountKey]int64{}, nil
	}
	if strings.TrimSpace(orgID) == "" {
		return nil, fmt.Errorf("devhealthsource: organization is required")
	}
	defer func() { s.ingest.forgetOn(err) }()
	ingest, _ := s.ingest.availableAt(ctx, s.client, s.logger, sourcePlan{now: s.now}.clock())
	rows, err := s.client.Query(ctx, membershipEdgeCountSQL(ingest), []contextpacket.ClickHouseBinding{{Name: "org_id", Value: orgID}})
	if err != nil {
		return nil, fmt.Errorf("devhealthsource: count %s edges: %w", contractsv1.ContextFabricRelationshipBelongsToProject, err)
	}
	defer rows.Close()
	counts := make(map[contextfabric.EdgeCountKey]int64, len(membershipEdgeKeys))
	for _, key := range membershipEdgeKeys {
		counts[key] = 0
	}
	for rows.Next() {
		var arm string
		var total uint64
		if err := rows.Scan(&arm, &total); err != nil {
			return nil, fmt.Errorf("devhealthsource: scan %s edge count: %w", contractsv1.ContextFabricRelationshipBelongsToProject, err)
		}
		key := contextfabric.EdgeCountKey{Relation: contractsv1.ContextFabricRelationshipBelongsToProject, Arm: arm}
		if _, known := counts[key]; !known {
			return nil, fmt.Errorf("devhealthsource: %s edge count returned unknown arm %q", contractsv1.ContextFabricRelationshipBelongsToProject, arm)
		}
		counts[key] = int64(total)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("devhealthsource: count %s edges: %w", contractsv1.ContextFabricRelationshipBelongsToProject, err)
	}
	owned, err := runEdgePopulations(ctx, s.client, orgID, ownedByTeamPopulations())
	if err != nil {
		return nil, err
	}
	for key, total := range owned {
		counts[key] = total
	}
	return counts, nil
}

// EdgeCountKeys implements contextfabric.ProjectionSourceEdgeCounts.
func (s *TeamsProjectsSource) EdgeCountKeys() []contextfabric.EdgeCountKey {
	if !s.enabled {
		return nil
	}
	keys := append([]contextfabric.EdgeCountKey(nil), membershipEdgeKeys...)
	for _, population := range ownedByTeamPopulations() {
		keys = append(keys, population.keys()...)
	}
	return keys
}

// DeferredEdgeRelations implements contextfabric.ProjectionSourceEdgeCounts:
// every relation type this source produces is measured.
func (s *TeamsProjectsSource) DeferredEdgeRelations() []contextfabric.RelationshipType {
	return nil
}

// ProjectionSourceEdgeCounts implements contextfabric.ProjectionSourceEdgeCounts.
// Each population is counted over the producer's own joins (edge_counts_relations.go).
func (s *ClickHouseProjectionSource) ProjectionSourceEdgeCounts(ctx context.Context, orgID string) (map[contextfabric.EdgeCountKey]int64, error) {
	if s.endedLinksBound > 0 {
		ctx = withEndedLinkMemo(s.endedLinksBound, ctx)
	}
	return runEdgePopulations(ctx, s.client, orgID, clickHouseEdgePopulations)
}

// EdgeCountKeys implements contextfabric.ProjectionSourceEdgeCounts.
func (s *ClickHouseProjectionSource) EdgeCountKeys() []contextfabric.EdgeCountKey {
	var keys []contextfabric.EdgeCountKey
	for _, population := range clickHouseEdgePopulations {
		keys = append(keys, population.keys()...)
	}
	return keys
}

// DeferredEdgeRelations implements contextfabric.ProjectionSourceEdgeCounts: the
// produced relation types no population measures.
func (s *ClickHouseProjectionSource) DeferredEdgeRelations() []contextfabric.RelationshipType {
	measured := map[contextfabric.RelationshipType]bool{}
	for _, key := range s.EdgeCountKeys() {
		measured[key.Relation] = true
	}
	var deferred []contextfabric.RelationshipType
	for _, relation := range ProducedRelationshipTypes() {
		if !measured[relation] {
			deferred = append(deferred, relation)
		}
	}
	return deferred
}
