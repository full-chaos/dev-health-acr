package devhealthsource

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/identity"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// The Issue <> Pull request hop of the entity tree comes from the ops link
// table of record work_graph_issue_pr, projected as LINKS_PULL_REQUEST from
// the issue work_item node to the pull_request node. RELATES_TO from
// work_item_dependencies stays as it is for issue-to-issue relations.
//
// Facts about the table (ops main):
//   - repo_id is the PULL REQUEST's repository, never the issue's. The issue's
//     own repo_id (zero UUID for a repo-less issue) comes from work_items, and
//     only that one derives the issue's canonical id.
//   - one row per (org, repo_id, work_item_id, pr_number); ReplacingMergeTree
//     on version_rank keeps the strongest tier at merge, so it is read FINAL.
//   - explicit_text and heuristic are a fallback only: a pull request or an
//     issue with a native link gets no lower-tier link (the entity-tree rule).
//     The ops workgraph.build job DELETES the stored lower-tier rows a native
//     link outranks (pre-step issue_pr_fallback_retraction), so a retracted
//     row is never read again and its edge is retracted on the graph side:
//     the falkorgraph projection removes every lower-tier LINKS_PULL_REQUEST
//     edge of an issue and of a pull request when a batch asserts a native
//     link of either (retractOutrankedLinks), or names an end a native row it
//     cannot project covers (an outranked-link tombstone). A work item row of
//     a pull request item names that item the same way (scanWorkItemRow): ops
//     deletes its lower-tier rows too. A lower-tier row a native row
//     still covers when this producer reads it is skipped and counted, never
//     projected, so the producer emits only links the tier rule allows.
//   - work_items is keyed by (org_id, repo_id, work_item_id) and a row names no
//     issue repository, so an id with several work item rows cannot be
//     resolved: nothing says which issue the link means, in either direction.
//     Such a row gives no edge and is counted (ambiguous_links). A wrong edge
//     crosses a grant: a repository-restricted caller reaches a repository-less
//     issue through its link (falkorgraph tree_walk.go admitted). A missed link
//     is a gap. An id with one row stays, in any repository.

// Edge property names. They are persisted on the graph edge by falkorgraph's
// projectRelationship, which is the only reason the tier survives projection.
const (
	// IssuePullRequestLinkTierProperty carries the link's provenance tier
	// exactly as ops spells it.
	IssuePullRequestLinkTierProperty = "link_provenance"
	// IssuePullRequestLinkRankProperty carries that tier's rank.
	IssuePullRequestLinkRankProperty = "link_provenance_rank"
)

// issuePullRequestLinkTierRank is the CLOSED acr vocabulary of ops' three
// link tiers and their ranks (native 3 > explicit_text 2 > heuristic 1), the
// same order as the table's version_rank. These are ops' tier names, not
// provider names. A provenance outside it is not projected and is counted.
var issuePullRequestLinkTierRank = map[string]int64{
	"native":        3,
	"explicit_text": 2,
	"heuristic":     1,
}

// The skip counters. Each skipped row advances the cursor, projects nothing
// and is counted at Info through the ignored ledger (ignored_relationship_type
// carries the value), never quarantined.
const (
	issuePullRequestLinkSkipUnknownProvenance = "issue_pull_request_link:unknown_provenance"
	issuePullRequestLinkSkipUnresolvedIssue   = "issue_pull_request_link:unresolved_work_item"
	issuePullRequestLinkSkipPullRequestTyped  = "issue_pull_request_link:pull_request_typed_work_item"
	issuePullRequestLinkSkipMissingPRNode     = "issue_pull_request_link:missing_pull_request_node"
	// issuePullRequestLinkSkipOutranked counts the explicit_text and
	// heuristic rows a native row of the organization covers (by the issue
	// or by the pull request) when they are read.
	issuePullRequestLinkSkipOutranked = "issue_pull_request_link:outranked_by_native"
	// issuePullRequestLinkSkipAmbiguous counts the rows whose work item id has
	// several work item rows (issuePullRequestLinkAmbiguous). The rows of a
	// pull-request-typed work item count: one can be what the link names.
	issuePullRequestLinkSkipAmbiguous = "issue_pull_request_link:ambiguous_links"
)

// issuePullRequestLinkNativeCover is the organization's native rows, read by
// the issue and by the pull request: the fallback-only rule's cover, the same
// set devhealthfacts' nativeCoverStatement reads. It reads only key and tier
// columns.
const issuePullRequestLinkNativeCover = "SELECT %s FROM work_graph_issue_pr WHERE org_id = {org_id:String} AND provenance = 'native'"

// issuePullRequestLinkOutranked is 1 for a lower-tier row whose issue or pull
// request a native row covers.
var issuePullRequestLinkOutranked = "toUInt8(l.provenance != 'native' AND (l.work_item_id IN (" +
	fmt.Sprintf(issuePullRequestLinkNativeCover, "work_item_id") + ") OR (l.repo_id, l.pr_number) IN (" +
	fmt.Sprintf(issuePullRequestLinkNativeCover, "repo_id, pr_number") + ")))"

// issuePullRequestLinkWorkItemJoin joins a link row to its work item: one row
// per work item id, so one link row is one row of the read. A pull-request-typed
// row counts in id_rows. The other columns mean one row only when id_rows is 1,
// and a reader decides issuePullRequestLinkAmbiguous before it reads them. It is
// the one join of the link producer and its edge count, so the two cannot
// differ.
const issuePullRequestLinkWorkItemJoin = `LEFT JOIN (
  SELECT org_id, work_item_id, count() AS id_rows, any(repo_id) AS repo_id, any(type) AS type,
         any(created_at) AS created_at, any(completed_at) AS completed_at, any(closed_at) AS closed_at
  FROM work_items FINAL
  WHERE org_id = {org_id:String}
  GROUP BY org_id, work_item_id
) AS w ON w.org_id = l.org_id AND w.work_item_id = l.work_item_id`

// issuePullRequestLinkAmbiguous is 1 for a link row whose id has several work
// item rows.
const issuePullRequestLinkAmbiguous = "toUInt8(ifNull(w.id_rows, 0) > 1)"

// pullRequestWorkItemTypes are the work_items.type values of a work item that
// IS a pull request. A link of record targets an issue, so such a row is
// skipped.
var pullRequestWorkItemTypes = map[string]struct{}{"pr": {}, "merge_request": {}}

// pullRequestCanonicalID is the pull_request node id queryPullRequests mints.
// Every producer site that mints a pull request node or points an edge at one
// calls it (CHAOS-12230), and the published canonical-id vectors
// (contracts/examples/v1/context_fabric_canonical_id_vectors.v1.json) are its
// output.
func pullRequestCanonicalID(repoID string, number int64) string {
	return fmt.Sprintf("pull_request:%s:%d", repoID, number)
}

// queryIssuePullRequestLinks projects work_graph_issue_pr as LINKS_PULL_REQUEST
// (work_item -> pull_request).
//
// Both joins are LEFT on purpose: an unresolved work item and a missing pull
// request node must be COUNTED, which an INNER join would hide. Existence is
// read from an explicit flag, so the statement is right whether or not the
// backend enables join_use_nulls. The edge is minted only when both ends
// exist, so it never points at an unwritten node.
//
// A lower-tier row a native row covers (issuePullRequestLinkOutranked) is
// skipped and counted: the fallback-only rule gives it no edge, and the native
// edge's projection retracts one written before the native link arrived.
//
// A row whose id is ambiguous (issuePullRequestLinkAmbiguous) is skipped and
// counted the same way. A native one still shows the provider attached an issue
// to that pull request, so it covers the pull request end and that pull
// request's lower-tier links go. It names no issue end: the issue is unknown,
// and covering one of the rows could retract a link of an unrelated issue.
//
// The edge carries no confidence and no evidence text: no sibling edge carries
// either, so the tier and its rank are the only properties.
//
// The edge window is the intersection of the two endpoints' windows (the
// table has no interval of its own), the rule every sibling edge follows.
// Authorization is the pull request's repository scope, the repository the
// link row names; each end is gated on its own scope as well. Evidence cites
// the issue's work item and the pull request.
func queryIssuePullRequestLinks(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	const rowKey = "concat(toString(l.repo_id), ':', l.work_item_id, ':', toString(l.pr_number))"
	statement := `SELECT l.work_item_id, toString(l.repo_id), l.pr_number, l.provenance, l.last_synced,
       toUInt8(ifNull(w.work_item_id, '') != ''), toString(w.repo_id), ifNull(w.type, ''),
       w.created_at, ` + nullableTimestamp("coalesce(w.completed_at, w.closed_at)") + `,
       toUInt8(ifNull(p.number, 0) > 0), ifNull(r.repo, ''),
       p.created_at, ` + nullableTimestamp("coalesce(p.merged_at, p.closed_at)") + `,
       ` + issuePullRequestLinkOutranked + `, ` + issuePullRequestLinkAmbiguous + `
FROM work_graph_issue_pr AS l FINAL
` + issuePullRequestLinkWorkItemJoin + `
LEFT JOIN git_pull_requests AS p FINAL ON p.org_id = l.org_id AND p.repo_id = l.repo_id AND p.number = l.pr_number
LEFT JOIN repos AS r FINAL ON r.id = l.repo_id AND r.org_id = l.org_id
WHERE l.org_id = {org_id:String}` + sincePredicate(cursor, "l.last_synced", rowKey) + orderBy("l.last_synced", rowKey)
	// covered is the ends this page has already named by an outranked-link
	// tombstone, so one end is named once per page.
	covered := map[string]bool{}
	return fetch(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var workItemID, prRepoID, provenance, issueRepoID, issueType, prRepoSlug string
		var rawNumber uint32
		var observedAt, issueCreatedAt, issueEndedAt, prCreatedAt, prEndedAt time.Time
		var issueResolved, issueHasEnded, prExists, prHasEnded, outranked, ambiguous uint8
		if err := r.Scan(&workItemID, &prRepoID, &rawNumber, &provenance, &observedAt,
			&issueResolved, &issueRepoID, &issueType, &issueCreatedAt, &issueHasEnded, &issueEndedAt,
			&prExists, &prRepoSlug, &prCreatedAt, &prHasEnded, &prEndedAt, &outranked, &ambiguous); err != nil {
			return nil, err
		}
		observedAt = observedAt.UTC()
		number := int64(rawNumber)
		rowSortKey := fmt.Sprintf("%s:%s:%d", prRepoID, workItemID, number)
		skip := func(reason string) ([]candidate, error) {
			return []candidate{{observedAt: observedAt, sortKey: rowSortKey, ignoredType: reason}}, nil
		}
		// A native row the producer cannot project still covers its ends, so
		// its skip names each end that has a node by a tombstone, and the
		// projection retracts that end's lower-tier links
		// (falkorgraph retractOutrankedLinks).
		type coveredEnd struct{ kind, id string }
		skipNative := func(reason string, ends ...coveredEnd) ([]candidate, error) {
			out := []candidate{{observedAt: observedAt, sortKey: rowSortKey, ignoredType: reason}}
			if strings.TrimSpace(provenance) != "native" {
				return out, nil
			}
			for _, end := range ends {
				if end.id == "" || covered[end.kind+"\x00"+end.id] {
					continue
				}
				covered[end.kind+"\x00"+end.id] = true
				tombstone := contractsv1.ContextFabricProjectionTombstone{
					Kind: end.kind, CanonicalID: end.id, Reason: "a native link the producer cannot project covers this end: " + reason,
					EffectiveAt: observedAt, SourceVersion: ClickHouseSourceVersion,
				}
				out = append(out, candidate{observedAt: observedAt, sortKey: rowSortKey, tombstone: &tombstone})
			}
			return out, nil
		}
		pullRequestEnd := coveredEnd{kind: contextfabric.TombstoneKindOutrankedPullRequestLinks}
		if prExists == 1 && strings.TrimSpace(prRepoSlug) != "" {
			pullRequestEnd.id = pullRequestCanonicalID(prRepoID, int64(rawNumber))
		}
		// The work item's node, when it has one: an id the identity rules
		// cannot derive names no node, so it has no edge to retract.
		issueEnd := coveredEnd{kind: contextfabric.TombstoneKindOutrankedIssueLinks}
		if issueResolved == 1 {
			if id, omitted, err := identity.Derive(identity.KindWorkItem, []string{issueRepoID, workItemID}, nil); err == nil && !omitted {
				issueEnd.id = id
			}
		}

		tier := strings.TrimSpace(provenance)
		rank, known := issuePullRequestLinkTierRank[tier]
		if !known {
			return skip(issuePullRequestLinkSkipUnknownProvenance)
		}
		if outranked == 1 {
			return skip(issuePullRequestLinkSkipOutranked)
		}
		if ambiguous == 1 {
			return skipNative(issuePullRequestLinkSkipAmbiguous, pullRequestEnd)
		}
		if issueResolved == 0 {
			return skipNative(issuePullRequestLinkSkipUnresolvedIssue, pullRequestEnd)
		}
		if _, isPullRequest := pullRequestWorkItemTypes[strings.ToLower(strings.TrimSpace(issueType))]; isPullRequest {
			// The work item may have been an issue when an earlier link of it
			// was projected, so its own lower-tier links go too.
			return skipNative(issuePullRequestLinkSkipPullRequestTyped, pullRequestEnd, issueEnd)
		}
		if pullRequestEnd.id == "" {
			return skipNative(issuePullRequestLinkSkipMissingPRNode, issueEnd)
		}

		// The issue's id uses the ISSUE's own repo_id from work_items. The
		// row's repo_id is the pull request's.
		issueCanonicalID, omitted, err := identity.Derive(identity.KindWorkItem, []string{issueRepoID, workItemID}, nil)
		if err != nil {
			return nil, err
		}
		if omitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		pullRequestID := pullRequestEnd.id

		validFrom, validTo := edgeValidity(
			requiredTime(issueCreatedAt), optionalTime(issueHasEnded, issueEndedAt),
			requiredTime(prCreatedAt), optionalTime(prHasEnded, prEndedAt))
		relationship := contractsv1.ContextFabricRelationshipProjection{
			RelationshipID: identity.DeriveRelationship(identity.RelationshipFamilyIssuePullRequestLink, issueCanonicalID, pullRequestID, string(contractsv1.ContextFabricRelationshipLinksPullRequest)),
			Type:           contractsv1.ContextFabricRelationshipLinksPullRequest,
			From:           contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItem, CanonicalID: issueCanonicalID, Label: contextfabric.ReadableSourceID(contextfabric.SubjectWorkItem, workItemID)},
			To:             contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectPullRequest, CanonicalID: pullRequestID, Label: identity.PullRequestLabel(number)},
			Properties: map[string]contractsv1.ContextFabricScalarValue{
				IssuePullRequestLinkTierProperty: stringScalar(tier),
				IssuePullRequestLinkRankProperty: intScalar(rank),
			},
			Derivation: contractsv1.ContextFabricDerivationCanonicalStructured, EpistemicStatus: contractsv1.ContextFabricEpistemicObserved,
			Authorization: repoAuthorization(prRepoSlug),
			EvidenceRefIDs: []string{
				contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityWorkItem, issueRepoID+":"+workItemID),
				contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityPullRequest, prRepoID+":"+fmt.Sprint(number)),
			},
			ObservedAt: observedAt, ValidFrom: validFrom, ValidTo: validTo, SourceVersion: ClickHouseSourceVersion,
		}
		return []candidate{{observedAt: observedAt, sortKey: rowSortKey, relationship: &relationship}}, nil
	})
}
