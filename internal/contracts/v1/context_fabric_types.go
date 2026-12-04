package v1

import (
	"errors"
	"strings"
	"time"
)

// ErrContextFabricUnknownRelationshipType is returned, wrapped with the
// offending value, whenever a relationship projection or edge names a type
// outside ContextFabricRelationshipType's closed vocabulary. Named and
// exported -- rather than folded into a generic bounds-violation string --
// so a caller can assert on it directly with errors.Is. The H4 lesson
// (TRD §19.5.5) is that an unrecognized value must fail loudly, never be
// silently admitted or silently dropped.
var ErrContextFabricUnknownRelationshipType = errors.New("context fabric: unknown relationship type")

const (
	ContextFabricInvestigationRequestSchema = "context_fabric_investigation_request.v1"
	ContextFabricInvestigationResultSchema  = "context_fabric_investigation_result.v1"
	ContextFabricProjectionBatchSchema      = "context_fabric_projection_batch.v1"
)

// ContextFabricProjectionCursorMaxLength bounds a projection batch's Cursor
// and NextCursor, in bytes of the opaque string.
const ContextFabricProjectionCursorMaxLength = 512

// ContextFabricProjectionBatch{Max...} are the v1 semantic (Go-level)
// per-batch item bounds ContextFabricProjectionBatch.Validate() enforces
// -- stricter than the JSON Schema's wire-format maxItems ceiling, which
// is a looser bound this application-level policy sits inside of.
// Exported (CHAOS-3753 codex round-2 finding K4) so a producer -- e.g.
// devhealthsource's fullSnapshot -- can detect an aggregate-oversized
// batch itself, before ever calling Validate(), rather than duplicating
// these numbers and risking drift.
const (
	ContextFabricProjectionBatchMaxEntities      = 1000
	ContextFabricProjectionBatchMaxRelationships = 5000
	ContextFabricProjectionBatchMaxContents      = 1000
	ContextFabricProjectionBatchMaxEpisodes      = 1000
	ContextFabricProjectionBatchMaxTombstones    = 5000
)

// ContextFabricReservedOrganizationScopePrefix is the reserved namespace a
// synthesized Organization entity uses to encode organization-wide
// authorization inside AuthorizationScope.ProjectIDs -- ContextFabric has
// no dedicated organization-scope field yet (see
// docs/design/context-fabric-projection-worker.md, "Flagged for 1B/1C
// org-level authorization review"). Only an entity/content/episode
// projection whose Subject.Kind is ContextFabricSubjectOrganization may
// ever carry a ProjectIDs value inside this namespace -- Validate() below
// rejects any other producer that does, at the contract boundary, rather
// than leaving it to convention (CHAOS-3753 codex finding W2): a real
// project ID that happened to collide with this prefix would otherwise
// incorrectly inherit organization-wide authorization once downstream
// scope filtering exists.
const ContextFabricReservedOrganizationScopePrefix = "acr-context-fabric:org-scope:"

// ContextFabricIsReservedOrganizationScopeID reports whether id falls
// inside the reserved organization-scope namespace -- see
// ContextFabricReservedOrganizationScopePrefix.
func ContextFabricIsReservedOrganizationScopeID(id string) bool {
	return strings.HasPrefix(id, ContextFabricReservedOrganizationScopePrefix)
}

// The sentinel values a node or edge carries in its repository authorization
// list when it has no repository to name. Each says WHY the repository is
// absent; none is a repository. Minted by the projectors, read by the graph
// authorization gate, so they are named once here.
const (
	ContextFabricNoRepositorySentinel           = "acr-context-fabric:no-repository"
	ContextFabricOrphanedRepositorySentinel     = "acr-context-fabric:orphaned-repository"
	ContextFabricUnresolvedRepositorySentinel   = "acr-context-fabric:unresolved-repository"
	ContextFabricNoProjectOwnershipSentinel     = "acr-context-fabric:no-project-repository-ownership"
	ContextFabricNoTeamOwnershipSentinel        = "acr-context-fabric:no-team-repository-ownership"
	ContextFabricTeamOwnershipOverBoundSentinel = "acr-context-fabric:team-repository-ownership-over-bound"
	ContextFabricReferencedEndpointStubSentinel = "acr-context-fabric:unresolved-referenced-endpoint"
)

// ContextFabricIsRepositoryAbsenceSentinel reports whether entry is one of the
// named values above: an entry that records that no repository is present.
func ContextFabricIsRepositoryAbsenceSentinel(entry string) bool {
	switch entry {
	case ContextFabricNoRepositorySentinel,
		ContextFabricOrphanedRepositorySentinel,
		ContextFabricUnresolvedRepositorySentinel,
		ContextFabricNoProjectOwnershipSentinel,
		ContextFabricNoTeamOwnershipSentinel,
		ContextFabricTeamOwnershipOverBoundSentinel,
		ContextFabricReferencedEndpointStubSentinel:
		return true
	}
	return false
}

type ContextFabricInvestigationStatus string

const (
	ContextFabricInvestigationComplete              ContextFabricInvestigationStatus = "complete"
	ContextFabricInvestigationPartial               ContextFabricInvestigationStatus = "partial"
	ContextFabricInvestigationDegraded              ContextFabricInvestigationStatus = "degraded"
	ContextFabricInvestigationClarificationRequired ContextFabricInvestigationStatus = "clarification_required"
	ContextFabricInvestigationNoMatch               ContextFabricInvestigationStatus = "no_match"
)

type ContextFabricInvestigationShape string

const (
	ContextFabricShapeSingleSubject    ContextFabricInvestigationShape = "single_subject"
	ContextFabricShapeExplicitCohort   ContextFabricInvestigationShape = "explicit_cohort"
	ContextFabricShapeDiscoveredCohort ContextFabricInvestigationShape = "discovered_cohort"
	ContextFabricShapeOpen             ContextFabricInvestigationShape = "open"
)

var contextFabricInvestigationShapes = [...]ContextFabricInvestigationShape{
	ContextFabricShapeSingleSubject,
	ContextFabricShapeExplicitCohort,
	ContextFabricShapeDiscoveredCohort,
	ContextFabricShapeOpen,
}

// ContextFabricInvestigationShapeCount is the closed vocabulary's size.
const ContextFabricInvestigationShapeCount = len(contextFabricInvestigationShapes)

// ContextFabricInvestigationShapeVocabulary returns the closed
// investigation-shape vocabulary in published order, per
// ContextFabricSubjectKindVocabulary's own precedent.
func ContextFabricInvestigationShapeVocabulary() [ContextFabricInvestigationShapeCount]ContextFabricInvestigationShape {
	return contextFabricInvestigationShapes
}

// ValidContextFabricInvestigationShape reports membership in the closed
// vocabulary. The empty value is not a member, matching
// ValidContextFabricSubjectKind's own rule.
func ValidContextFabricInvestigationShape(value ContextFabricInvestigationShape) bool {
	for _, member := range contextFabricInvestigationShapes {
		if member == value {
			return true
		}
	}
	return false
}

type ContextFabricSubjectKind string

const (
	ContextFabricSubjectOrganization ContextFabricSubjectKind = "organization"
	ContextFabricSubjectTeam         ContextFabricSubjectKind = "team"
	ContextFabricSubjectProject      ContextFabricSubjectKind = "project"
	ContextFabricSubjectRepository   ContextFabricSubjectKind = "repository"
	ContextFabricSubjectWorkItem     ContextFabricSubjectKind = "work_item"
	ContextFabricSubjectPullRequest  ContextFabricSubjectKind = "pull_request"
	ContextFabricSubjectDeployment   ContextFabricSubjectKind = "deployment"
	ContextFabricSubjectIncident     ContextFabricSubjectKind = "incident"
	ContextFabricSubjectDocument     ContextFabricSubjectKind = "document"
	ContextFabricSubjectDecision     ContextFabricSubjectKind = "decision"
	ContextFabricSubjectEpisode      ContextFabricSubjectKind = "episode"
	ContextFabricSubjectMetric       ContextFabricSubjectKind = "metric"
	// ContextFabricSubjectPullRequestReview and ContextFabricSubjectCIRun
	// (CHAOS-3753 codex finding C7) are additive v1 enum values -- new
	// entity kinds a producer may emit, not a change in meaning for any
	// existing one, so this stays v1 per contracts/AGENTS.md ("narrowed
	// values...require a new major version"; this is a widening).
	ContextFabricSubjectPullRequestReview ContextFabricSubjectKind = "pull_request_review"
	ContextFabricSubjectCIRun             ContextFabricSubjectKind = "ci_pipeline_run"
	// ContextFabricSubjectWorkItemRef (CHAOS-3898 §1.5, P5) is a NON-
	// AUTHORITATIVE stub subject kind for a work_item_dependency/
	// work_item_hierarchy edge's target when the row's raw target id does
	// not resolve to a real work_items row at projection time. It carries
	// no authorization scope of its own, is never internal-node-excluded
	// the way a document/episode observation is (it IS user-visible, as
	// the honest "we don't know what this is yet" placeholder), and is
	// never a fact-eligible or census-eligible subject -- see
	// devhealthfacts' and the census registry's own kind allowlists,
	// neither of which lists it. It heals deterministically: once the
	// same raw target id resolves on a later sync, the producer emits the
	// real edge AND tombstones the ref-form edge/node in the SAME batch
	// (design brief §1.5, ProjectionTombstone). This is an additive v1
	// enum value, same widening discipline as
	// ContextFabricSubjectPullRequestReview/ContextFabricSubjectCIRun
	// above.
	ContextFabricSubjectWorkItemRef ContextFabricSubjectKind = "work_item_ref"
)

type ContextFabricResolutionState string

const (
	ContextFabricResolutionCommitted  ContextFabricResolutionState = "committed"
	ContextFabricResolutionProposed   ContextFabricResolutionState = "proposed"
	ContextFabricResolutionAmbiguous  ContextFabricResolutionState = "ambiguous"
	ContextFabricResolutionUnresolved ContextFabricResolutionState = "unresolved"
)

// ContextFabricSubjectMatchMechanism names HOW a subject candidate was
// proposed (CHAOS-3778 / AC-3778-6): a reader can tell a vector match from an
// exact match, an alias match, and a graph match. This is a CLOSED enum --
// adding a member is a contract change, not an implementation detail, because
// the corroboration band in graphrank counts DISTINCT members (see
// ValidContextFabricSubjectMatchMechanism and graphrank.CorroboratedConfidence).
type ContextFabricSubjectMatchMechanism string

const (
	// ContextFabricMatchExact is an exact canonical identity or label match.
	ContextFabricMatchExact ContextFabricSubjectMatchMechanism = "exact"
	// ContextFabricMatchAlias is a match on an approved alias or previous name.
	ContextFabricMatchAlias ContextFabricSubjectMatchMechanism = "alias"
	// ContextFabricMatchProviderKey is a match on an upstream provider key.
	ContextFabricMatchProviderKey ContextFabricSubjectMatchMechanism = "provider_key"
	// ContextFabricMatchLexical is a full-text/keyword retrieval match.
	ContextFabricMatchLexical ContextFabricSubjectMatchMechanism = "lexical"
	// ContextFabricMatchVector is an embedding-similarity retrieval match.
	ContextFabricMatchVector ContextFabricSubjectMatchMechanism = "vector"
	// ContextFabricMatchTraversalParent is a match reached by walking from a
	// matched observation (document/episode) to its canonical parent entity.
	ContextFabricMatchTraversalParent ContextFabricSubjectMatchMechanism = "traversal_parent"
)

type ContextFabricTemporalAxis string

const (
	ContextFabricTemporalCurrent      ContextFabricTemporalAxis = "current"
	ContextFabricTemporalValidTime    ContextFabricTemporalAxis = "valid_time"
	ContextFabricTemporalObservedTime ContextFabricTemporalAxis = "observed_time"
	ContextFabricTemporalRange        ContextFabricTemporalAxis = "range"
)

// contextFabricTemporalAxes is the ContextFabricTemporalAxis closed
// vocabulary as a list, so a validator can derive membership instead of
// restating the four members in a second switch.
//
// The published schemas declare the same four as a JSON Schema `enum` on
// TimeContext.axis; a test asserts the two agree in BOTH directions, which is
// what makes this a mirror rather than a duplicate.
var contextFabricTemporalAxes = [...]ContextFabricTemporalAxis{
	ContextFabricTemporalCurrent,
	ContextFabricTemporalValidTime,
	ContextFabricTemporalObservedTime,
	ContextFabricTemporalRange,
}

// ContextFabricTemporalAxisVocabulary returns a copy of the closed axis
// vocabulary, for the schema-parity test.
func ContextFabricTemporalAxisVocabulary() [len(contextFabricTemporalAxes)]ContextFabricTemporalAxis {
	return contextFabricTemporalAxes
}

// ValidContextFabricTemporalAxis reports whether value is a member of the
// closed axis vocabulary. The EMPTY value is NOT a member; a caller for which
// "unset" is legal says so explicitly, exactly as ValidContextFabricSubjectKind
// requires.
func ValidContextFabricTemporalAxis(value ContextFabricTemporalAxis) bool {
	for _, member := range contextFabricTemporalAxes {
		if member == value {
			return true
		}
	}
	return false
}

type ContextFabricDriverStanding string

const (
	ContextFabricDriverPrincipal    ContextFabricDriverStanding = "principal"
	ContextFabricDriverContributing ContextFabricDriverStanding = "contributing"
	ContextFabricDriverSymptom      ContextFabricDriverStanding = "symptom"
	ContextFabricDriverContext      ContextFabricDriverStanding = "context"
	ContextFabricDriverWithheld     ContextFabricDriverStanding = "withheld"
)

type ContextFabricDerivationMethod string

const (
	ContextFabricDerivationCanonicalStructured     ContextFabricDerivationMethod = "canonical_structured"
	ContextFabricDerivationDeterministicProjection ContextFabricDerivationMethod = "deterministic_projection"
	ContextFabricDerivationGraphAssociated         ContextFabricDerivationMethod = "graph_associated"
	ContextFabricDerivationModelExtracted          ContextFabricDerivationMethod = "model_extracted"
	ContextFabricDerivationRuleInferred            ContextFabricDerivationMethod = "rule_inferred"
)

type ContextFabricEpistemicStatus string

const (
	ContextFabricEpistemicObserved       ContextFabricEpistemicStatus = "observed"
	ContextFabricEpistemicSourceAsserted ContextFabricEpistemicStatus = "source_asserted"
	ContextFabricEpistemicInferred       ContextFabricEpistemicStatus = "inferred"
	ContextFabricEpistemicDisputed       ContextFabricEpistemicStatus = "disputed"
	ContextFabricEpistemicSuperseded     ContextFabricEpistemicStatus = "superseded"
	ContextFabricEpistemicUnknown        ContextFabricEpistemicStatus = "unknown"
)

// ContextFabricRelationshipType is the closed vocabulary for
// ContextFabricRelationshipProjection.Type and
// ContextFabricRelationshipEdge.Type (CHAOS-3779, closing drift item D9 /
// the H4 lesson recorded in the TRD's §19.5.5). Before this type existed,
// both fields were free strings of 1 to 128 bytes: a typo or a novel
// spelling from a projection source would enter the graph silently and
// degrade driver discovery the same way the H4 free-form category strings
// did. Every producer and every reader now shares exactly one closed list.
//
// Membership is additive-only after this point (removing or renaming a
// member is a new major contract version -- see contracts/AGENTS.md and
// §19.5.4's "do not rename an existing projected type without a
// migration"). The six pre-existing types
// (BelongsToRepository/BelongsToPullRequest/CorrelatedWithIncident/
// RelatedTo/DocumentedBy/HasEpisode) keep their exact wire spelling.
//
// RelatesTo and Duplicates are admitted, not mapped onto RelatedTo:
// live ClickHouse work_item_dependencies.relationship_type carries
// 'relates_to' and 'duplicates' today (verified against the running
// database, TRD §19.13 Correction 1), and both are semantically distinct
// from the generic RelatedTo association DOCUMENTED_BY/HAS_EPISODE-style
// producers use, and from each other -- folding 'duplicates' into
// RelatedTo would silently discard the "this is a duplicate" signal a
// reader needs.
type ContextFabricRelationshipType string

const (
	// Pre-existing six -- see this type's doc comment. Spelling is frozen.
	ContextFabricRelationshipBelongsToRepository    ContextFabricRelationshipType = "BELONGS_TO_REPOSITORY"
	ContextFabricRelationshipBelongsToPullRequest   ContextFabricRelationshipType = "BELONGS_TO_PULL_REQUEST"
	ContextFabricRelationshipCorrelatedWithIncident ContextFabricRelationshipType = "CORRELATED_WITH_INCIDENT"
	ContextFabricRelationshipRelatedTo              ContextFabricRelationshipType = "RELATED_TO"
	ContextFabricRelationshipDocumentedBy           ContextFabricRelationshipType = "DOCUMENTED_BY"
	ContextFabricRelationshipHasEpisode             ContextFabricRelationshipType = "HAS_EPISODE"
	// ContextFabricRelationshipBlocks (CHAOS-3779): work_item_dependencies
	// rows with relationship_type='blocks'. Already flowed into the graph
	// before this type closed the vocabulary (TRD §19.13 Correction 1);
	// this makes it a deliberate, tested, and recognized member.
	ContextFabricRelationshipBlocks ContextFabricRelationshipType = "BLOCKS"
	// ContextFabricRelationshipPartOf (CHAOS-3779): work_items.parent_id
	// hierarchy. New producer; see devhealthsource's queryWorkItemHierarchy.
	ContextFabricRelationshipPartOf ContextFabricRelationshipType = "PART_OF"
	// ContextFabricRelationshipRelatesTo and ContextFabricRelationshipDuplicates
	// (CHAOS-3779): the other two live work_item_dependencies.relationship_type
	// values -- see this type's doc comment for why they are admitted
	// rather than mapped onto ContextFabricRelationshipRelatedTo.
	ContextFabricRelationshipRelatesTo  ContextFabricRelationshipType = "RELATES_TO"
	ContextFabricRelationshipDuplicates ContextFabricRelationshipType = "DUPLICATES"
	// ContextFabricRelationshipBelongsToProject and
	// ContextFabricRelationshipOwnedByTeam (CHAOS-3802): the two containment
	// edges the newly-projected team and project subject kinds need --
	// work_item -> project (work_items.project_id) and both work_item ->
	// team (work_item_team_attributions), project -> team
	// (team_project_ownership) and, since CHAOS-6561, repository -> team
	// (team_repo_ownership). Additive v1 members, following the same
	// precedent as CHAOS-3779's four above. The repository -> team edge
	// widened no contract surface: OWNED_BY_TEAM has no endpoint-kind
	// validator, and its evidence refs reuse the existing repository and team
	// evidence entity types.
	//
	// Overloading the existing PART_OF for containment was considered and
	// rejected: the closed vocabulary exists so semantics stay distinct, and
	// graphrank's traversal corroboration must be able to tell a work-item
	// HIERARCHY (PART_OF) from ownership/containment. Like PART_OF, neither
	// member belongs in graphrank's relationMeaningTable -- both are
	// structural facts, not driver signals (see that table's doc comment for
	// why PART_OF, BELONGS_TO_REPOSITORY, CORRELATED_WITH_INCIDENT,
	// RELATED_TO, RELATES_TO and DUPLICATES are all absent from it too).
	ContextFabricRelationshipBelongsToProject ContextFabricRelationshipType = "BELONGS_TO_PROJECT"
	ContextFabricRelationshipOwnedByTeam      ContextFabricRelationshipType = "OWNED_BY_TEAM"
	// ContextFabricRelationshipLinksPullRequest: work_item -> pull_request,
	// the Issue <> Pull request hop of the entity tree, projected from the
	// ops link table of record work_graph_issue_pr. It carries the link's
	// provenance tier (native, explicit_text or heuristic) and that tier's
	// rank as edge properties. Additive v1 member, same precedent as the
	// members above. RELATES_TO from work_item_dependencies stays as it is
	// for issue-to-issue relations. Like the other structural members it is
	// not a graphrank driver signal.
	ContextFabricRelationshipLinksPullRequest ContextFabricRelationshipType = "LINKS_PULL_REQUEST"
)

// contextFabricRelationshipTypes is the one list of the closed vocabulary. The
// validator reads it. The display words are a table of their own, and
// TestTheListTheTableAndTheSchemaNameOneSet holds that table and the published
// schema to this list, so a member cannot be accepted and go unworded.
var contextFabricRelationshipTypes = [...]ContextFabricRelationshipType{
	ContextFabricRelationshipBelongsToRepository,
	ContextFabricRelationshipBelongsToPullRequest,
	ContextFabricRelationshipCorrelatedWithIncident,
	ContextFabricRelationshipRelatedTo,
	ContextFabricRelationshipDocumentedBy,
	ContextFabricRelationshipHasEpisode,
	ContextFabricRelationshipBlocks,
	ContextFabricRelationshipPartOf,
	ContextFabricRelationshipRelatesTo,
	ContextFabricRelationshipDuplicates,
	ContextFabricRelationshipBelongsToProject,
	ContextFabricRelationshipOwnedByTeam,
	ContextFabricRelationshipLinksPullRequest,
}

// ContextFabricRelationshipTypeVocabulary returns the closed vocabulary.
func ContextFabricRelationshipTypeVocabulary() [len(contextFabricRelationshipTypes)]ContextFabricRelationshipType {
	return contextFabricRelationshipTypes
}

type ContextFabricSourceState string

const (
	ContextFabricSourceAvailable     ContextFabricSourceState = "available"
	ContextFabricSourceStale         ContextFabricSourceState = "stale"
	ContextFabricSourceUnavailable   ContextFabricSourceState = "unavailable"
	ContextFabricSourceUnconfigured  ContextFabricSourceState = "unconfigured"
	ContextFabricSourceUnauthorized  ContextFabricSourceState = "unauthorized"
	ContextFabricSourceNoData        ContextFabricSourceState = "no_data"
	ContextFabricSourceTruncated     ContextFabricSourceState = "truncated"
	ContextFabricSourceConflicted    ContextFabricSourceState = "conflicted"
	ContextFabricSourceNotApplicable ContextFabricSourceState = "not_applicable"
	// ContextFabricSourcePruned (CHAOS-3783) means the fact-read planner
	// decided, before any fan-out, that this source could not contribute to
	// this investigation, and therefore never ran it. It is an additive v1
	// enum value -- a new value a producer may emit, not a change in
	// meaning for any existing one -- exactly like
	// ContextFabricSubjectPullRequestReview/ContextFabricSubjectCIRun
	// (CHAOS-3753 codex finding C7); a widening stays v1 per
	// contracts/AGENTS.md.
	//
	// It is deliberately DISTINCT from not_applicable, which consumers
	// already switch on. not_applicable is a statement the provider itself
	// made after running ("I do not apply here"); pruned is a statement the
	// PLANNER made instead of running it ("you could not have applied
	// here"). The two carry different diagnostic meaning: a wrong
	// not_applicable is a provider bug, a wrong pruned is a planner bug,
	// and only the latter is findable by auditing pruning decisions. A
	// consumer that wants the count of skipped-without-running sources --
	// CHAOS-3746's in-flight surface among them -- reads this state rather
	// than parsing the free-text Reason.
	//
	// A pruned source carries NO facts and is NOT a degradation: the
	// absence is fully explained by the accompanying Reason, so it must
	// never set Coverage.Partial or add a degraded reason. See
	// contextfabric.factStateDegrades/stateRejectsFacts and
	// docs/design/context-fabric-fact-planning.md.
	ContextFabricSourcePruned ContextFabricSourceState = "pruned"
)

type ContextFabricConversationRole string

const (
	ContextFabricConversationUser      ContextFabricConversationRole = "user"
	ContextFabricConversationAssistant ContextFabricConversationRole = "assistant"
)

type ContextFabricFactKind string

const (
	ContextFabricFactIdentity                ContextFabricFactKind = "identity"
	ContextFabricFactMembership              ContextFabricFactKind = "membership"
	ContextFabricFactStatus                  ContextFabricFactKind = "status"
	ContextFabricFactActualCompletion        ContextFabricFactKind = "actual_completion"
	ContextFabricFactWork                    ContextFabricFactKind = "work"
	ContextFabricFactBlockers                ContextFabricFactKind = "blockers"
	ContextFabricFactRequiredChildren        ContextFabricFactKind = "required_children"
	ContextFabricFactPullRequests            ContextFabricFactKind = "pull_requests"
	ContextFabricFactReviews                 ContextFabricFactKind = "reviews"
	ContextFabricFactContinuousIntegration   ContextFabricFactKind = "continuous_integration"
	ContextFabricFactDeployments             ContextFabricFactKind = "deployments"
	ContextFabricFactIncidents               ContextFabricFactKind = "incidents"
	ContextFabricFactMetrics                 ContextFabricFactKind = "metrics"
	ContextFabricFactHealth                  ContextFabricFactKind = "health"
	ContextFabricFactWorkload                ContextFabricFactKind = "workload"
	ContextFabricFactInvestment              ContextFabricFactKind = "investment"
	ContextFabricFactReadiness               ContextFabricFactKind = "readiness"
	ContextFabricFactOperationalDeficiencies ContextFabricFactKind = "operational_deficiencies"
	ContextFabricFactSourceHealth            ContextFabricFactKind = "source_health"
	ContextFabricFactEvidence                ContextFabricFactKind = "evidence"
	// ContextFabricFactFlow and ContextFabricFactLandscape (CHAOS-4364) are
	// v1 ADDITIVE fact kinds: delivery-flow/bottleneck signals
	// (work_item_cycle_times, work_item_metrics_daily, repo_metrics_daily's
	// PR pickup/review columns) and IC landscape/area ownership
	// (ic_landscape_rolling_30d ⋈ team_project_ownership), both team- and
	// project-keyed via real table joins/rollups the same way CHAOS-4347
	// widened FactMetrics -- see
	// internal/contextfabric/devhealthfacts/flow.go and landscape.go.
	ContextFabricFactFlow      ContextFabricFactKind = "flow"
	ContextFabricFactLandscape ContextFabricFactKind = "landscape"
	// ContextFabricFactSecurityAlerts is a v1 ADDITIVE fact kind: stored
	// security alert counts per repository (security_alerts), counts only.
	ContextFabricFactSecurityAlerts ContextFabricFactKind = "security_alerts"
	ContextFabricFactCommitment     ContextFabricFactKind = "commitment"
	// ContextFabricFactFileHotspots is a v1 ADDITIVE fact kind: the stored
	// file hotspot rows of a repository's latest run (file_hotspot_daily).
	ContextFabricFactFileHotspots ContextFabricFactKind = "file_hotspots"
)

// ContextFabricFactCardinality is a CLAIM kind and NOT a requestable one, and
// the distinction is the whole reason it is declared here instead of inside
// contextFabricFactKinds below.
//
// Every other member of this type names something a PRODUCER READS. This one
// names something the SERVER COMPUTED: the `membership_cardinality` step's
// result, minted as a claim so the count an answer states is a field a reader
// can address rather than a number in prose. It has no producer by
// construction -- the step "consumes the resolved member set and reads no fact
// at all" -- so it can never be served as a fact requirement.
//
// IT IS DELIBERATELY ABSENT FROM contextFabricFactKinds, and that absence is
// load-bearing twice over. That array is rendered verbatim as the
// interpretation prompt's closed set, so adding this to it would advertise to
// the model a kind it may REQUEST and nothing can serve -- manufacturing the
// exact `no_declaring_producer` shape that vocabulary exists to let us report.
// And the prompt's version is a hardcoded literal that the answer-reuse key
// depends on, so changing the prompt's content without bumping it would reuse
// answers produced under a prompt that no longer exists.
//
// Admitted by validClaimedFactKind, refused by validFactKind. Both directions
// are pinned; neither is an accident of where the constant sits.
const ContextFabricFactCardinality ContextFabricFactKind = "cardinality"

// contextFabricFactKinds is the closed fact-kind vocabulary in published
// order -- the SINGLE declaration every other check derives from:
// validFactKind, the fact_requirements count bound, the interpretation
// prompt's closed-set sentence, and the schema-parity proof.
//
// It is an ARRAY, not a slice, so len() is a compile-time constant and
// ContextFabricFactRequirementsMaxCount can be derived from it rather than
// transcribed. Adding or removing a kind therefore moves the bound, the
// prompt, and the parity assertions together; the only thing left to update
// by hand is the published schema, and a test fails until that happens.
//
// It is UNEXPORTED, and that is load-bearing (codex round-10 F2). As an
// exported array var its elements were assignable by any importing package:
// validation reads the vocabulary live, while the interpretation prompt
// snapshots it at init, so a single in-process write desynchronized them --
// the validator would accept a kind the prompt never advertised and the
// schema does not publish. Callers get ContextFabricFactKindVocabulary()
// instead, which returns a COPY, so there is no writable path to the
// declaration the validator actually consults.
var contextFabricFactKinds = [...]ContextFabricFactKind{
	ContextFabricFactIdentity,
	ContextFabricFactMembership,
	ContextFabricFactStatus,
	ContextFabricFactActualCompletion,
	ContextFabricFactWork,
	ContextFabricFactBlockers,
	ContextFabricFactRequiredChildren,
	ContextFabricFactPullRequests,
	ContextFabricFactReviews,
	ContextFabricFactContinuousIntegration,
	ContextFabricFactDeployments,
	ContextFabricFactIncidents,
	ContextFabricFactMetrics,
	ContextFabricFactHealth,
	ContextFabricFactWorkload,
	ContextFabricFactInvestment,
	ContextFabricFactReadiness,
	ContextFabricFactOperationalDeficiencies,
	ContextFabricFactSourceHealth,
	ContextFabricFactEvidence,
	ContextFabricFactFlow,
	ContextFabricFactLandscape,
	ContextFabricFactSecurityAlerts,
	ContextFabricFactCommitment,
	ContextFabricFactFileHotspots,
}

// ContextFabricFactKindCount is the size of the closed fact-kind vocabulary,
// as a compile-time constant.
const ContextFabricFactKindCount = len(contextFabricFactKinds)

// ContextFabricFactKindListMaxItems is the published maxItems of every list of
// fact kinds (and of fact_requirements). It is a fixed protocol bound, not the
// vocabulary size: fact kinds are an additive vocabulary, so a server that adds
// one must not break a client that cached the schema. Reads accept up to it;
// writes still cap at ContextFabricFactKindCount.
const ContextFabricFactKindListMaxItems = 64

// ContextFabricFactKindVocabulary returns the closed fact-kind vocabulary in
// published order.
//
// The return type is an ARRAY, so the value is copied to the caller: writing
// to it cannot reach the declaration validFactKind consults. A slice return
// would hand back an alias and reintroduce exactly the mutable-vocabulary
// defect this shape exists to prevent (codex round-10 F2), so it must stay
// an array even though a slice would be marginally more convenient to range
// over.
func ContextFabricFactKindVocabulary() [ContextFabricFactKindCount]ContextFabricFactKind {
	return contextFabricFactKinds
}

// ContextFabricEvidenceEntityType is the closed vocabulary for the
// <entity-type> segment of an acr-minted "acr:v1:<entity-type>:<id>"
// evidence ref (CHAOS-4698). Every acr producer that mints a ref -- rather
// than reading one back from a legacy stored row -- takes this type instead
// of an arbitrary string, so a new segment cannot compile without joining
// contextFabricEvidenceEntityLabels in the SAME change: the same totality
// discipline ContextFabricFactKind already has. This closes CHAOS-4690's
// sol r1 F4 "honest limit" for acr-minted refs only -- legacy stored rows
// can still carry an unregistered segment (pre-enum data, or another
// system's ref), so ContextFabricEvidenceRefLabel keeps parsing and
// labeling by raw string and RecordEvidenceLabelFallback keeps counting
// what it finds unregistered there.
type ContextFabricEvidenceEntityType string

const (
	ContextFabricEvidenceEntityAIArtifact         ContextFabricEvidenceEntityType = "ai-artifact"
	ContextFabricEvidenceEntityAIRun              ContextFabricEvidenceEntityType = "ai-run"
	ContextFabricEvidenceEntityCI                 ContextFabricEvidenceEntityType = "ci"
	ContextFabricEvidenceEntityCommit             ContextFabricEvidenceEntityType = "commit"
	ContextFabricEvidenceEntityCommitFile         ContextFabricEvidenceEntityType = "commit-file"
	ContextFabricEvidenceEntityComplexity         ContextFabricEvidenceEntityType = "complexity"
	ContextFabricEvidenceEntityDeployment         ContextFabricEvidenceEntityType = "deployment"
	ContextFabricEvidenceEntityDeploymentIncident ContextFabricEvidenceEntityType = "deployment-incident"
	// The five ".v2" kinds (CHAOS-7252) replace the five retired kinds above
	// and below whose ids joined colon-capable components with a bare ':'.
	// Their id segments are escaped (EncodedEvidenceEntityType), so one ref
	// names one row; see internal/contextfabric/evidenceref.
	ContextFabricEvidenceEntityDeploymentIncidentV2 ContextFabricEvidenceEntityType = "deployment-incident.v2"
	ContextFabricEvidenceEntityEpisode              ContextFabricEvidenceEntityType = "episode"
	ContextFabricEvidenceEntityGraph                ContextFabricEvidenceEntityType = "graph"
	ContextFabricEvidenceEntityHotspot              ContextFabricEvidenceEntityType = "hotspot"
	ContextFabricEvidenceEntityIncident             ContextFabricEvidenceEntityType = "incident"
	ContextFabricEvidenceEntityOrganization         ContextFabricEvidenceEntityType = "organization"
	ContextFabricEvidenceEntityProject              ContextFabricEvidenceEntityType = "project"
	ContextFabricEvidenceEntityProjectTeam          ContextFabricEvidenceEntityType = "project-team"
	ContextFabricEvidenceEntityProjectTeamV2        ContextFabricEvidenceEntityType = "project-team.v2"
	ContextFabricEvidenceEntityPullRequest          ContextFabricEvidenceEntityType = "pull-request"
	ContextFabricEvidenceEntityRepository           ContextFabricEvidenceEntityType = "repository"
	ContextFabricEvidenceEntityReview               ContextFabricEvidenceEntityType = "review"
	// review.v2 replaces review, whose id "<repo>:<review_id>" left out the
	// pull request number of the review's key, so one ref could name the
	// same review id on two pull requests of one repository.
	ContextFabricEvidenceEntityReviewV2             ContextFabricEvidenceEntityType = "review.v2"
	ContextFabricEvidenceEntityReviewOutcome        ContextFabricEvidenceEntityType = "review-outcome"
	ContextFabricEvidenceEntityTeam                 ContextFabricEvidenceEntityType = "team"
	ContextFabricEvidenceEntityWorkItem             ContextFabricEvidenceEntityType = "work-item"
	ContextFabricEvidenceEntityWorkItemDependency   ContextFabricEvidenceEntityType = "work-item-dependency"
	ContextFabricEvidenceEntityWorkItemHierarchy    ContextFabricEvidenceEntityType = "work-item-hierarchy"
	ContextFabricEvidenceEntityWorkItemTeam         ContextFabricEvidenceEntityType = "work-item-team"
	ContextFabricEvidenceEntityWorkItemDependencyV2 ContextFabricEvidenceEntityType = "work-item-dependency.v2"
	ContextFabricEvidenceEntityWorkItemHierarchyV2  ContextFabricEvidenceEntityType = "work-item-hierarchy.v2"
	ContextFabricEvidenceEntityWorkItemTeamV2       ContextFabricEvidenceEntityType = "work-item-team.v2"
)

// contextFabricEvidenceEntityTypes is the closed evidence-entity-type
// vocabulary in published order -- the SINGLE declaration validEvidenceEntityType
// and the totality test both derive from, mirroring contextFabricFactKinds.
// UNEXPORTED for the same reason (codex round-10 F2): an exported slice/array
// var would be a second writable path to the set the validator consults.
// Callers get ContextFabricEvidenceEntityTypeVocabulary(), a copy.
var contextFabricEvidenceEntityTypes = [...]ContextFabricEvidenceEntityType{
	ContextFabricEvidenceEntityAIArtifact,
	ContextFabricEvidenceEntityAIRun,
	ContextFabricEvidenceEntityCI,
	ContextFabricEvidenceEntityCommit,
	ContextFabricEvidenceEntityCommitFile,
	ContextFabricEvidenceEntityComplexity,
	ContextFabricEvidenceEntityDeployment,
	ContextFabricEvidenceEntityDeploymentIncident,
	ContextFabricEvidenceEntityDeploymentIncidentV2,
	ContextFabricEvidenceEntityEpisode,
	ContextFabricEvidenceEntityGraph,
	ContextFabricEvidenceEntityHotspot,
	ContextFabricEvidenceEntityIncident,
	ContextFabricEvidenceEntityOrganization,
	ContextFabricEvidenceEntityProject,
	ContextFabricEvidenceEntityProjectTeam,
	ContextFabricEvidenceEntityProjectTeamV2,
	ContextFabricEvidenceEntityPullRequest,
	ContextFabricEvidenceEntityRepository,
	ContextFabricEvidenceEntityReview,
	ContextFabricEvidenceEntityReviewV2,
	ContextFabricEvidenceEntityReviewOutcome,
	ContextFabricEvidenceEntityTeam,
	ContextFabricEvidenceEntityWorkItem,
	ContextFabricEvidenceEntityWorkItemDependency,
	ContextFabricEvidenceEntityWorkItemDependencyV2,
	ContextFabricEvidenceEntityWorkItemHierarchy,
	ContextFabricEvidenceEntityWorkItemHierarchyV2,
	ContextFabricEvidenceEntityWorkItemTeam,
	ContextFabricEvidenceEntityWorkItemTeamV2,
}

// contextFabricRetiredEvidenceEntityTypes are vocabulary members no producer
// may mint any more (CHAOS-7252). Their ids joined two or more colon-capable
// components with a bare ':' or (review) left out a column of the row's key,
// so one ref string could name two rows. Refs of
// these kinds already sit in stored results and client transcripts, so the
// kinds stay in the vocabulary (labels, trace values, the persisted-record
// route) -- but EvidenceRefID refuses them, and each has a ".v2" successor.
var contextFabricRetiredEvidenceEntityTypes = map[ContextFabricEvidenceEntityType]ContextFabricEvidenceEntityType{
	ContextFabricEvidenceEntityDeploymentIncident: ContextFabricEvidenceEntityDeploymentIncidentV2,
	ContextFabricEvidenceEntityProjectTeam:        ContextFabricEvidenceEntityProjectTeamV2,
	ContextFabricEvidenceEntityReview:             ContextFabricEvidenceEntityReviewV2,
	ContextFabricEvidenceEntityWorkItemDependency: ContextFabricEvidenceEntityWorkItemDependencyV2,
	ContextFabricEvidenceEntityWorkItemHierarchy:  ContextFabricEvidenceEntityWorkItemHierarchyV2,
	ContextFabricEvidenceEntityWorkItemTeam:       ContextFabricEvidenceEntityWorkItemTeamV2,
}

// RetiredEvidenceEntityType reports whether entityType is retired for
// minting, and names its ".v2" successor.
func RetiredEvidenceEntityType(entityType ContextFabricEvidenceEntityType) (successor ContextFabricEvidenceEntityType, retired bool) {
	successor, retired = contextFabricRetiredEvidenceEntityTypes[entityType]
	return successor, retired
}

// EncodedEvidenceEntityType reports whether entityType's id is a list of
// ':'-joined segments, each escaped by the identity segment codec ('%' ->
// "%25" first, then ':' -> "%3A"), so that every ':' in the id is a
// separator. Exactly the ".v2" successors of the retired kinds.
func EncodedEvidenceEntityType(entityType ContextFabricEvidenceEntityType) bool {
	for _, successor := range contextFabricRetiredEvidenceEntityTypes {
		if successor == entityType {
			return true
		}
	}
	return false
}

// ContextFabricEvidenceEntityTypeCount is the size of the closed
// evidence-entity-type vocabulary, as a compile-time constant.
const ContextFabricEvidenceEntityTypeCount = len(contextFabricEvidenceEntityTypes)

// ContextFabricEvidenceEntityTypeVocabulary returns the closed
// evidence-entity-type vocabulary in published order. An ARRAY return, so
// the caller gets a copy (see contextFabricFactKinds' doc comment).
func ContextFabricEvidenceEntityTypeVocabulary() [ContextFabricEvidenceEntityTypeCount]ContextFabricEvidenceEntityType {
	return contextFabricEvidenceEntityTypes
}

// EvidenceRefID builds the canonical "acr:v1:<entity-type>:<id>" evidence
// ref (CHAOS-4698) from a closed-vocabulary entity type, so a producer
// cannot mint a segment outside contextFabricEvidenceEntityLabels. The wire
// format itself is unchanged -- this only closes what can construct it.
//
// PANICS if entityType is outside contextFabricEvidenceEntityTypes. This is
// NOT defense against untrusted input -- entityType is always a Go source
// value at all ~84 call sites, never derived from a request at runtime --
// it is defense against Go's own named-string-type escape hatch: because
// ContextFabricEvidenceEntityType is `type X string`, an UNTYPED string
// constant coerces to it silently at compile time (EvidenceRefID("service",
// id) compiles and type-checks even though ContextFabricEvidenceEntityType
// declares no "service" member -- codex round-2 P2, EXECUTED). The closed
// vocabulary is therefore not actually closed at the Go type-checker; this
// guard is what makes "cannot mint a segment outside the registry" true in
// practice rather than only in the type signature. A caller that manages to
// pass an unregistered value has a bug at the CALL SITE (a typo, or a
// literal that should have been a named constant) -- panicking there, at
// construction, is strictly stronger than the alternative of silently
// minting the ref and letting it surface later as a fallback-label metric
// tick, which is the exact defect class this ticket exists to close.
func EvidenceRefID(entityType ContextFabricEvidenceEntityType, id string) string {
	if !validEvidenceEntityType(entityType) {
		panic("contracts: EvidenceRefID called with an entity type outside the closed vocabulary: " + string(entityType) + " -- add it to contextFabricEvidenceEntityTypes and contextFabricEvidenceEntityLabels in the SAME change")
	}
	if successor, retired := contextFabricRetiredEvidenceEntityTypes[entityType]; retired {
		panic("contracts: EvidenceRefID called with the retired entity type " + string(entityType) + " -- mint its successor " + string(successor) + " through internal/contextfabric/evidenceref (CHAOS-7252)")
	}
	return ContextFabricEvidenceRefPrefix + string(entityType) + ":" + id
}

// RowKeyedEvidenceRef reports whether ref names ONE source row by its own key:
// a repository, pull request, work item, CI run, deployment, incident, team,
// project or one of the injective ".v2" edge kinds (work-item-dependency, work-item-hierarchy,
// work-item-team, deployment-incident, project-team, review). Such a ref is
// expanded from the row, authorized live by the kind's own gate (the caller's
// repository grant, or the ownership gate for a team or project), and needs no stored
// answer; every other kind names a subject that many stored results cite and
// is expanded only in the scope of the answer that returned it.
func RowKeyedEvidenceRef(ref string) bool {
	rest, ok := strings.CutPrefix(ref, ContextFabricEvidenceRefPrefix)
	if !ok {
		return false
	}
	entity, id, ok := strings.Cut(rest, ":")
	if !ok || id == "" {
		return false
	}
	switch ContextFabricEvidenceEntityType(entity) {
	case ContextFabricEvidenceEntityPullRequest, ContextFabricEvidenceEntityWorkItem,
		ContextFabricEvidenceEntityRepository, ContextFabricEvidenceEntityCI,
		ContextFabricEvidenceEntityDeployment, ContextFabricEvidenceEntityReviewV2,
		ContextFabricEvidenceEntityIncident, ContextFabricEvidenceEntityTeam, ContextFabricEvidenceEntityProject,
		ContextFabricEvidenceEntityWorkItemDependencyV2, ContextFabricEvidenceEntityWorkItemHierarchyV2,
		ContextFabricEvidenceEntityWorkItemTeamV2, ContextFabricEvidenceEntityDeploymentIncidentV2,
		ContextFabricEvidenceEntityProjectTeamV2:
		return true
	}
	return false
}

// ContextFabricEvidenceRefPrefix starts every ref EvidenceRefID mints. A
// reader that recognizes or splits such a ref uses this constant; it never
// spells the prefix itself.
const ContextFabricEvidenceRefPrefix = "acr:v1:"

// ContextFabricDriverCategory is a closed vocabulary for
// ContextFabricDriverJudgment.Category / ContextFabricFinding.Kind values
// that assert something canonical-fact-shaped (as opposed to a
// graph-associated or purely narrative category, e.g. "relationship" or
// "narrative", which are additive free-text values outside this table by
// design). ContextFabricDriverCategoryFactKind is the ONLY mechanism that
// decides whether a driver/finding must cite a ClaimedFact -- it is an
// exact-match lookup against this closed map, never a substring/keyword
// match over Category, Title, or Summary text (CHAOS-3755 must-do: value
// closure has to be enum-driven, not string-matched, or wording alone could
// dodge it in either direction).
type ContextFabricDriverCategory string

const (
	ContextFabricDriverCategoryStatus       ContextFabricDriverCategory = "status"
	ContextFabricDriverCategoryCompletion   ContextFabricDriverCategory = "actual_completion"
	ContextFabricDriverCategoryWork         ContextFabricDriverCategory = "work"
	ContextFabricDriverCategoryBlockers     ContextFabricDriverCategory = "blockers"
	ContextFabricDriverCategoryReviews      ContextFabricDriverCategory = "reviews"
	ContextFabricDriverCategoryCI           ContextFabricDriverCategory = "continuous_integration"
	ContextFabricDriverCategoryDeployments  ContextFabricDriverCategory = "deployments"
	ContextFabricDriverCategoryIncidents    ContextFabricDriverCategory = "incidents"
	ContextFabricDriverCategoryHealth       ContextFabricDriverCategory = "health"
	ContextFabricDriverCategoryWorkload     ContextFabricDriverCategory = "workload"
	ContextFabricDriverCategoryInvestment   ContextFabricDriverCategory = "investment"
	ContextFabricDriverCategoryReadiness    ContextFabricDriverCategory = "readiness"
	ContextFabricDriverCategoryDeficiency   ContextFabricDriverCategory = "operational_deficiency"
	ContextFabricDriverCategorySourceHealth ContextFabricDriverCategory = "source_health"
	// ContextFabricDriverCategoryRelationship and
	// ContextFabricDriverCategoryNarrative are graph-associated /
	// inference-only categories. They are intentionally absent from
	// contextFabricDriverCategoryFactKind: no canonical fact backs a
	// relationship-derived or purely narrative judgment, so no
	// ClaimedFactID requirement applies to them.
	ContextFabricDriverCategoryRelationship ContextFabricDriverCategory = "relationship"
	ContextFabricDriverCategoryNarrative    ContextFabricDriverCategory = "narrative"
)

// contextFabricDriverCategories is the closed driver-category vocabulary in
// published order -- the SINGLE declaration validDriverCategory derives from,
// and now also the vocabulary ContextFabricFinding.Kind is checked against.
//
// Finding.Kind is the category-equivalent field for findings and has always
// been governed by the same closed set in the synthesis prompt and in
// ContextFabricDriverCategoryRequiresClaimedFact. It was simply never
// ENFORCED (codex round-12): Finding.validate checked only non-emptiness and
// length, and the published schema left the field an unrestricted string
// while DriverJudgment.category carried this exact enum. A model could emit
// kind "source_disagreement" with valid evidence and produce a canonical
// result that validated -- the prompt advertising a closed set the contract
// did not keep.
//
// Unexported behind an accessor for the same reason as the fact-kind
// vocabulary: an exported array var's elements are assignable, and a caller
// mutating the vocabulary would desynchronize validation from the schema and
// the prompt.
var contextFabricDriverCategories = [...]ContextFabricDriverCategory{
	ContextFabricDriverCategoryStatus,
	ContextFabricDriverCategoryCompletion,
	ContextFabricDriverCategoryWork,
	ContextFabricDriverCategoryBlockers,
	ContextFabricDriverCategoryReviews,
	ContextFabricDriverCategoryCI,
	ContextFabricDriverCategoryDeployments,
	ContextFabricDriverCategoryIncidents,
	ContextFabricDriverCategoryHealth,
	ContextFabricDriverCategoryWorkload,
	ContextFabricDriverCategoryInvestment,
	ContextFabricDriverCategoryReadiness,
	ContextFabricDriverCategoryDeficiency,
	ContextFabricDriverCategorySourceHealth,
	ContextFabricDriverCategoryRelationship,
	ContextFabricDriverCategoryNarrative,
}

// ContextFabricDriverCategoryCount is the size of the closed driver-category
// vocabulary, as a compile-time constant.
const ContextFabricDriverCategoryCount = len(contextFabricDriverCategories)

// ContextFabricDriverCategoryVocabulary returns the closed driver-category
// vocabulary in published order. The return type is an ARRAY, so the value is
// copied to the caller -- see ContextFabricFactKindVocabulary for why that
// matters.
func ContextFabricDriverCategoryVocabulary() [ContextFabricDriverCategoryCount]ContextFabricDriverCategory {
	return contextFabricDriverCategories
}

// contextFabricDriverCategoryFactKind is the closed Category->FactKind
// table. See ContextFabricDriverCategoryRequiresClaimedFact.
var contextFabricDriverCategoryFactKind = map[ContextFabricDriverCategory]ContextFabricFactKind{
	ContextFabricDriverCategoryStatus:       ContextFabricFactStatus,
	ContextFabricDriverCategoryCompletion:   ContextFabricFactActualCompletion,
	ContextFabricDriverCategoryWork:         ContextFabricFactWork,
	ContextFabricDriverCategoryBlockers:     ContextFabricFactBlockers,
	ContextFabricDriverCategoryReviews:      ContextFabricFactReviews,
	ContextFabricDriverCategoryCI:           ContextFabricFactContinuousIntegration,
	ContextFabricDriverCategoryDeployments:  ContextFabricFactDeployments,
	ContextFabricDriverCategoryIncidents:    ContextFabricFactIncidents,
	ContextFabricDriverCategoryHealth:       ContextFabricFactHealth,
	ContextFabricDriverCategoryWorkload:     ContextFabricFactWorkload,
	ContextFabricDriverCategoryInvestment:   ContextFabricFactInvestment,
	ContextFabricDriverCategoryReadiness:    ContextFabricFactReadiness,
	ContextFabricDriverCategoryDeficiency:   ContextFabricFactOperationalDeficiencies,
	ContextFabricDriverCategorySourceHealth: ContextFabricFactSourceHealth,
}

// ContextFabricDriverCategoryRequiresClaimedFact reports whether category
// asserts a canonical-fact-shaped judgment and, if so, which FactKind it is
// shaped after. A driver or finding in a category this returns true for
// must cite at least one ClaimedFactID resolving to a ContextFabricClaimedFact
// of the matching Kind (see ContextFabricDriverJudgment.Validate /
// ContextFabricFinding.Validate) -- ordinary EvidenceRefIDs/PathIDs closure
// is not sufficient for these categories, because it proves something was
// cited, not that the cited value agrees with the canonical fact.
func ContextFabricDriverCategoryRequiresClaimedFact(category ContextFabricDriverCategory) (ContextFabricFactKind, bool) {
	kind, ok := contextFabricDriverCategoryFactKind[category]
	return kind, ok
}

type ContextFabricInvestigationRequest struct {
	SchemaVersion        string                             `json:"schema_version"`
	RequestID            string                             `json:"request_id"`
	Question             string                             `json:"question"`
	Conversation         []ContextFabricConversationTurn    `json:"conversation,omitempty"`
	PriorSubjectReceipts []ContextFabricBoundSubjectReceipt `json:"prior_subject_receipts,omitempty"`
	// PriorWindowReceipts (CHAOS-3900 W1) names winr_-prefixed receipts
	// from an earlier stored result's own ContextFabricWindowClarification
	// -- a NEW, PARALLEL field to PriorSubjectReceipts rather than an
	// overload of it: a window receipt's match target (a stored
	// WindowOption, not a SubjectCandidate) and its effect (confirms an
	// evidence window, never binds a subject) are both different, so
	// conflating the two fields would let a namespace mismatch silently
	// fall through to the wrong matcher instead of failing loudly at
	// validation (see Validate's winr_-prefix check).
	PriorWindowReceipts []ContextFabricBoundSubjectReceipt `json:"prior_window_receipts,omitempty"`
	// PriorKindReceipts, PriorAnchorReceipts, and PriorHandleReceipts
	// (CHAOS-3900 P1, pivot-intent design brief §2.1) name kindr_/ancr_/
	// handr_-prefixed receipts from an earlier stored result's own
	// StructureNeeds offer sets -- three MORE new, PARALLEL fields
	// following PriorWindowReceipts' own precedent exactly: each match
	// target and effect differs (kind narrows the census scope, anchor
	// binds the 3896 discriminator, handle binds a keyed source row), so
	// none of the four (nor PriorSubjectReceipts) may ever accept another's
	// namespace -- see Validate's closed structure-receipt-prefix check.
	PriorKindReceipts   []ContextFabricBoundSubjectReceipt `json:"prior_kind_receipts,omitempty"`
	PriorAnchorReceipts []ContextFabricBoundSubjectReceipt `json:"prior_anchor_receipts,omitempty"`
	PriorHandleReceipts []ContextFabricBoundSubjectReceipt `json:"prior_handle_receipts,omitempty"`
	// PriorCandidateReceipts (CHAOS-4012) names candr_-prefixed receipts
	// from an earlier stored result's own StructureNeeds.CandidateOptions --
	// a FIFTH, PARALLEL field following the same precedent: a candidate
	// receipt's match target (a stored ContextFabricCandidateOption) and
	// effect (binds a specific ranked-candidate subject, never narrows a
	// census scope) differ from all four other namespaces, so it may never
	// accept another's prefix either -- see Validate's closed
	// structure-receipt-prefix check.
	PriorCandidateReceipts []ContextFabricBoundSubjectReceipt `json:"prior_candidate_receipts,omitempty"`
	// ParentResultID names the investigation result THIS turn follows, for a
	// client that has a conversation but no receipt to redeem.
	//
	// WHY A FIELD AND NOT A SIXTH RECEIPT NAMESPACE. Every prior_*_receipts
	// field answers "which OFFER did the caller accept" -- each one names a
	// specific already-minted option inside a stored result, and redeeming it
	// CONFIRMS an axis. This field answers a different and weaker question:
	// "which turn came before this one." An offer-driven client that was
	// offered nothing has nothing to redeem, and on the measured chain that
	// is exactly what happens -- turn 3 names no prior result at all, so
	// every same-conversation carry misses with miss_no_reference and the
	// server asks a question it already has the answer to. A receipt cannot
	// express "I am continuing" because a receipt is an acceptance, and there
	// was nothing to accept.
	//
	// WHAT IT GRANTS: nothing by itself. It SEEDS the same-conversation carry
	// walk (carryReferencedResultIDs) beside the receipt-borne ids, and
	// nothing else. It is deliberately NOT a subject hint -- naming a prior
	// result must never bind that result's subjects into this turn, which is
	// why resolvePriorSubjectHints reads request.PriorSubjectReceipts and
	// never this field. Every guard the receipt path already applies to a
	// referenced prior result applies here unchanged: an org-scoped store
	// read, the graph-epoch taint gate, and the requirement that the named
	// result actually carry a confirmed value on the axis being carried.
	//
	// BEARER SEMANTICS, stated rather than left implicit: within one
	// organization this is a bearer reference -- a caller who names any
	// result id belonging to their org inherits that result's confirmed axes.
	// The containment is that result ids carry 128 bits of entropy
	// (newInvestigationResultID) and that the guards above are applied on
	// every hop, not that the id is secret from anyone entitled to the org.
	// Bounded exactly like a receipt's own ResultID (8..256) rather than
	// pinned to the generator's current shape, so this field and
	// prior_*_receipts[].result_id can never disagree about what a
	// well-formed result id is.
	ParentResultID string `json:"parent_result_id,omitempty"`
	// ExpectedKinds and SubjectHandles (CHAOS-3972 P3, pivot-intent design
	// brief §2.3/§2.0) are the caller's own EXPLICIT structure fields --
	// the wire concept structure.go's own P1.B scope note deferred to this
	// ticket. Per the DP12(b) uniform surface split, a value here NEVER
	// mints question_stated by itself: on the MCP surface it enters at
	// inferred_default/explicit_unattributed (drives census-narrowing and
	// offer-shaping only; a decisive outcome still requires the matching
	// kindr_/handr_ receipt, or -- for kind -- the §2.0 kind-insensitivity
	// proof) EXCEPT that a single subject_handle whose kind is anchored on a
	// repository is also resolved against the one repository the request
	// committed, through the keyed census; on every other surface (panel/web_assertion) an explicit
	// value keeps 3900 v5.2's ordinary question_stated rule. (EvidenceWindow
	// no longer splits by surface: a supplied window is committed on every
	// surface, CHAOS-6557.) See canonicalizeStructure (structure.go) for the
	// resolution mechanics and the explicit-vs-receipt conflict rule.
	ExpectedKinds []ContextFabricSubjectKind `json:"expected_kinds,omitempty"`
	// SubjectHandles names grammar-typed handle values the caller already
	// knows (design brief §2.3: "a grammar-VALID handle that keys a unique
	// source row is still redeemed via its offered receipt, one turn").
	// PatternID must name one of the closed handle-grammar registry
	// entries this deployment discloses via StructureNeeds.AcceptedGrammars
	// -- never free text or a caller-supplied regex.
	SubjectHandles []ContextFabricRequestedHandle `json:"subject_handles,omitempty"`
	// SuppliedInterpretation is an interpretation the caller ran on its own
	// model. When present the service runs no interpretation call: the
	// supplied output is validated as a model output is, and resolution,
	// authorization, retrieval and answer assembly run unchanged.
	SuppliedInterpretation *ContextFabricSuppliedInterpretation `json:"supplied_interpretation,omitempty"`
	// SuppliedSynthesis is the answer draft the caller wrote on its own
	// model from a synthesis input. It requires synthesis_mode client.
	SuppliedSynthesis *ContextFabricSuppliedSynthesis `json:"supplied_synthesis,omitempty"`
	// SynthesisMode "client" asks the service to skip its own synthesis call
	// and return the synthesis input for the caller's model to write the
	// answer. Absent or "server" is the service's own synthesis.
	SynthesisMode  ContextFabricSynthesisMode        `json:"synthesis_mode,omitempty"`
	RequestedScope ContextFabricRequestedScope       `json:"requested_scope,omitempty"`
	TimeContext    ContextFabricTimeContext          `json:"time_context"`
	Options        ContextFabricInvestigationOptions `json:"options"`
	Consumer       ContextFabricConsumerInfo         `json:"consumer"`
}

// ContextFabricExpectedKindsMaxCount bounds ExpectedKinds -- the closed
// ContextFabricSubjectKind vocabulary's own size (15 members), so this
// bound can never reject a caller naming every kind at once while still
// rejecting a malformed, unbounded list.
const ContextFabricExpectedKindsMaxCount = 15

// ContextFabricRequestedHandle is one caller-supplied explicit subject_handle
// value (CHAOS-3972 P3, design brief §2.3): a typed (kind, pattern_id, value)
// triple the engine grammar-validates before it may become a receipt-bound
// HandleOption offer. Mirrors ContextFabricHandleOption's own Kind/PatternID/
// Value fields exactly -- deliberately NOT SourceColumn or the offer
// identity fields, which are things the SERVER computes, never something a
// caller sends (the same asymmetry ContextFabricRequestedEvidenceWindow
// draws against ContextFabricEffectiveEvidenceWindow).
type ContextFabricRequestedHandle struct {
	Kind      ContextFabricSubjectKind `json:"kind"`
	PatternID string                   `json:"pattern_id"`
	Value     string                   `json:"value"`
}

type ContextFabricConversationTurn struct {
	TurnID    string                        `json:"turn_id"`
	Role      ContextFabricConversationRole `json:"role"`
	Content   string                        `json:"content"`
	CreatedAt time.Time                     `json:"created_at"`
}

type ContextFabricBoundSubjectReceipt struct {
	ResultID  string `json:"result_id"`
	ReceiptID string `json:"receipt_id"`
}

// ContextFabricPriorSubjectReceiptDisposition is the closed vocabulary for
// what happened to one PriorSubjectReceipts entry (CHAOS-3478/CHAOS-3813:
// "a veto the caller cannot see is the silent drop reborn" -- the SAME
// design brief §2.1 rule ContextFabricStructureDisposition already applies
// to structure receipts, extended to the plural, best-effort prior-subject
// list). Unlike structure receipts, a skipped prior-subject receipt does
// NOT veto the investigation (resolvePriorSubjectHints' own doc comment:
// "skipped, never trusted outright, and never treated as an error" is
// deliberate conversational degradation for a plural hint list, not an
// oversight) -- this vocabulary discloses that outcome instead of hiding
// it, mirroring the reasons EngineTelemetry.RecordPriorSubjectReceiptSkipReason
// already reports server-side.
type ContextFabricPriorSubjectReceiptDisposition string

const (
	ContextFabricPriorSubjectReceiptApplied                ContextFabricPriorSubjectReceiptDisposition = "applied"
	ContextFabricPriorSubjectReceiptSkippedUnloadable      ContextFabricPriorSubjectReceiptDisposition = "skipped_unloadable"
	ContextFabricPriorSubjectReceiptSkippedNoMatch         ContextFabricPriorSubjectReceiptDisposition = "skipped_no_match"
	ContextFabricPriorSubjectReceiptSkippedStaleGraphEpoch ContextFabricPriorSubjectReceiptDisposition = "skipped_stale_graph_epoch"
	ContextFabricPriorSubjectReceiptSkippedFailedReauth    ContextFabricPriorSubjectReceiptDisposition = "skipped_failed_reauth"
)

func ValidContextFabricPriorSubjectReceiptDisposition(value ContextFabricPriorSubjectReceiptDisposition) bool {
	switch value {
	case ContextFabricPriorSubjectReceiptApplied, ContextFabricPriorSubjectReceiptSkippedUnloadable,
		ContextFabricPriorSubjectReceiptSkippedNoMatch, ContextFabricPriorSubjectReceiptSkippedStaleGraphEpoch,
		ContextFabricPriorSubjectReceiptSkippedFailedReauth:
		return true
	default:
		return false
	}
}

// ContextFabricPriorSubjectReceiptEntry is the wire-visible disposition for
// ONE PriorSubjectReceipts entry the caller sent -- one entry per carried
// receipt, INCLUDING skipped ones (CHAOS-3478/CHAOS-3813), same
// "echo every carried item" rule ContextFabricConfirmedStructureEntry
// already follows for structure receipts. PriorResultID/ReceiptID echo the
// caller's own ContextFabricBoundSubjectReceipt so a reader can match this
// entry back to the request without re-sending it.
type ContextFabricPriorSubjectReceiptEntry struct {
	PriorResultID string                                      `json:"prior_result_id"`
	ReceiptID     string                                      `json:"receipt_id"`
	Disposition   ContextFabricPriorSubjectReceiptDisposition `json:"disposition"`
}

type ContextFabricRequestedScope struct {
	RepositorySlugs []string                   `json:"repository_slugs,omitempty"`
	ProjectIDs      []string                   `json:"project_ids,omitempty"`
	TeamIDs         []string                   `json:"team_ids,omitempty"`
	SubjectHints    []ContextFabricSubjectHint `json:"subject_hints,omitempty"`
	// ProjectNarrowing is NOT a wire field (CHAOS-12229): the service's own
	// resolution of ProjectIDs to canonical project identities, set once per
	// investigation from the project nodes. nil means no resolution ran, and a
	// requested project narrowing then keeps the unverified path. It never
	// widens a request: it only lets stated project membership decide.
	ProjectNarrowing *ContextFabricProjectNarrowing `json:"-"`
}

// ContextFabricProjectNarrowing is a requested project narrowing resolved to
// canonical project.v2 identities (CHAOS-12229). Identities holds the
// identities the requested raw ids resolved to, each exactly one; Complete is
// true only when every requested id resolved to exactly one identity. A
// requested id that resolved to none, or to more than one (the same raw id
// under two providers), is not in Identities and makes Complete false: it is
// never widened to a guess.
type ContextFabricProjectNarrowing struct {
	Identities []string
	Complete   bool
}

type ContextFabricSubjectHint struct {
	Kind   ContextFabricSubjectKind `json:"kind"`
	ID     string                   `json:"id,omitempty"`
	Label  string                   `json:"label,omitempty"`
	Source string                   `json:"source"`
}

type ContextFabricTimeContext struct {
	Axis  ContextFabricTemporalAxis `json:"axis"`
	AsOf  *time.Time                `json:"as_of,omitempty"`
	Start *time.Time                `json:"start,omitempty"`
	End   *time.Time                `json:"end,omitempty"`
	// EvidenceWindow (CHAOS-3900 W1) is the caller's requested evidence
	// window -- legal ONLY on the current axis (see Validate); a window on
	// any other axis is a named invariant violation, never a silent drop,
	// because a non-current axis's own Start/End/AsOf already IS the
	// window that axis answers for.
	EvidenceWindow *ContextFabricRequestedEvidenceWindow `json:"evidence_window,omitempty"`
}

// ContextFabricTemporalGrain names the coarsest source grain that
// contributed to a historical answer (CHAOS-3781, AC-3781-2). A closed
// vocabulary, not a free string: drift item D9 records free-string
// vocabularies in this contract as a governance gap, and a caller must be
// able to branch on this value rather than parse prose.
type ContextFabricTemporalGrain string

const (
	// ContextFabricGrainInstant: every contributing source answered at the
	// exact requested instant. Only reachable when every source that
	// contributed derives its answer from an immutable event timestamp.
	ContextFabricGrainInstant ContextFabricTemporalGrain = "instant"
	// ContextFabricGrainDay: at least one contributing source answers at
	// day grain (the daily rollup tables), so the answer speaks for the
	// most recent day at or before the requested instant, NOT for the
	// instant itself. A caller must not read instant precision from it.
	ContextFabricGrainDay ContextFabricTemporalGrain = "day"
	// ContextFabricGrainNone: no source could speak for the requested
	// time at all, so the answer carries no fact coverage on this axis.
	// This is the honest steady state for the observed_time axis, where
	// no canonical source retains observation history -- see
	// ContextFabricTemporalLabel's doc comment.
	ContextFabricGrainNone ContextFabricTemporalGrain = "none"
)

// ContextFabricTemporalLabel states the time an answer actually speaks
// for, which is not always the time that was requested (CHAOS-3781, TRD
// §19.8, AC-3781-2).
//
// Present only on a non-current time axis; nil means the answer is about
// current state, which is what every result meant before CHAOS-3781.
// Interpretation.TimeContext already round-trips what the caller ASKED
// for, so this type exists for what that field cannot express: the
// EFFECTIVE time after each source's own grain is applied, and whether
// every source could speak for it at all.
//
// Why Requested and Effective are both full ContextFabricTimeContext
// values rather than loose timestamp fields: the axis-shape rules
// (as_of for a point-in-time axis, ordered start/end for a range, and
// neither for current) are already defined and validated exactly once, on
// that type. Restating them here as parallel pointers would let the two
// definitions drift.
//
// Effective is always NARROWER than or equal to Requested, never wider:
// a point-in-time Effective.AsOf is at or before Requested.AsOf, and a
// range's effective window sits inside the requested one. An answer may
// only ever speak for less time than was asked about, never more --
// widening it would be the false historical answer the H6 refusal existed
// to prevent.
type ContextFabricTemporalLabel struct {
	// Requested is the time context the investigation ran on, after
	// interpretation. It equals Interpretation.TimeContext.
	Requested ContextFabricTimeContext `json:"requested"`
	// Effective is the time this answer speaks for once every
	// contributing source's grain is applied. Same axis as Requested.
	Effective ContextFabricTimeContext `json:"effective"`
	// Grain is the coarsest contributing source grain. See
	// ContextFabricTemporalGrain.
	Grain ContextFabricTemporalGrain `json:"grain"`
	// CoverageComplete is true only when every source consulted could
	// speak for the requested time. False means at least one source
	// reported that it cannot answer for that time, and its limitation is
	// recorded in Coverage.Sources and Limitations (AC-3781-5). It is
	// deliberately NOT a restatement of Coverage.Partial: a source can be
	// partial for reasons that have nothing to do with time.
	CoverageComplete bool `json:"coverage_complete"`
}

// ContextFabricSourceObservationReasonMaxLength and
// ContextFabricCoverageDegradedReasonMaxLength are the contract's own
// bounds on the two coverage explanation strings.
//
// Named because internal/contextfabric clamps every reason it emits to
// them before composing a result (fact_registry.go's appendFactCoverage),
// and until CHAOS-3746 that clamp was a hand-copied 2000 whose comment
// said it "mirrors" this bound. A mirror is not a derivation: widening
// the contract would leave the clamp shortening explanations for no
// reason, and narrowing it would let the clamp emit a result the
// validator then rejects in full -- losing the answer, not just the
// explanation.
//
// They are equal today and still separate constants, because they bound
// different strings: a degraded entry is BUILT from a reason and is
// strictly longer (it carries a "<kind>: " prefix), so sharing one
// constant would be a coincidence dressed as a relation.
const (
	ContextFabricSourceObservationReasonMaxLength = 2000
	ContextFabricCoverageDegradedReasonMaxLength  = 2000
)

// ContextFabricSerializedBytesMin and ContextFabricSerializedBytesMax bound
// ContextFabricInvestigationOptions.MaxSerializedBytes: the largest single
// investigation response this service will serve.
//
// Named rather than inline (CHAOS-3795) because the number is load-bearing
// somewhere else entirely. The MCP sidecar caps every hosted response body
// it will read at its own ceiling, and the claim that the ceiling can never
// truncate a legitimate answer is an arithmetic relation between the two
// values -- see TestSidecarCeilingClearsTheServingBudget in
// internal/sidecar. A relation between two literals is not checkable; a
// relation between two constants is.
//
// This is the SERVING budget for one response, deliberately not the
// contract's aggregate maximum across a full expansion (hundreds of MiB).
// The sidecar reads one response at a time, so one response is the quantity
// its ceiling has to clear.
const (
	ContextFabricSerializedBytesMin = 8192
	ContextFabricSerializedBytesMax = 1 << 20
)

// ContextFabricMaxCohortMembersLimit (CHAOS-4418) is the upper bound
// ContextFabricInvestigationOptions.Validate() enforces on MaxCohortMembers
// -- exported (rather than left as validate_context_fabric_request.go's own
// inline literal) so a caller elsewhere in this module that needs to
// derive a capacity FROM this bound (e.g. internal/runtime/hosted's
// ClickHouse client MaxResultRows, sized for the worst-case repository
// count in one cohort-shaped fact request) references the SAME constant
// the validator enforces, rather than a second, independently-chosen
// number that could silently drift from it. A relation between two
// literals is not checkable; a relation between two constants is (see
// ContextFabricSerializedBytesMin/Max's own comment above, and
// internal/sidecar's TestSidecarCeilingClearsTheServingBudget).
const ContextFabricMaxCohortMembersLimit = 250

// ContextFabricMaxSubjectCandidatesLimit is the upper bound
// ContextFabricInvestigationOptions.Validate() enforces on
// MaxSubjectCandidates. It is also the most subjects one resolution can commit:
// the resolver's caller-hint exit finalizes at that option and drops every hint
// past it as it drops an unauthorized one. A caller that needs a larger set
// authorized sends more calls, each inside this bound (authorizeCohortGroups,
// the answer reuse recheck).
const ContextFabricMaxSubjectCandidatesLimit = 50

// The list bounds of an investigation result that name subjects. Named rather
// than inline so the answer reuse recheck can add them up: its cap is a
// relation over these bounds, and it is checkable only over constants (see
// ContextFabricSerializedBytesMin/Max above). The validators read these same
// constants, and answer_bound_fixtures proves each one past its limit.
const (
	ContextFabricResolutionCandidatesMaxCount = 50
	ContextFabricResolutionCommittedMaxCount  = 250
	ContextFabricCohortMembersMaxCount        = 250
	ContextFabricCohortExclusionsMaxCount     = 250
	ContextFabricRelationshipPathsMaxCount    = 250
)

type ContextFabricInvestigationOptions struct {
	MaxSubjectCandidates int `json:"max_subject_candidates"`
	MaxCohortMembers     int `json:"max_cohort_members"`
	MaxRelationshipPaths int `json:"max_relationship_paths"`
	MaxDrivers           int `json:"max_drivers"`
	MaxEvidenceRefs      int `json:"max_evidence_refs"`
	// MaxSerializedBytes is the hard bound on the body served: a result that
	// measures over it is delivered as the bounded projection sized to it,
	// and a request above the service ceiling is refused.
	MaxSerializedBytes int `json:"max_serialized_bytes"`
	// AnswerBudgetBytes is the target the engine sheds the canonical result
	// toward (rows, members). Optional; absent means MaxSerializedBytes, so a
	// caller that sets one knob sees the shedding it always saw. It never
	// exceeds MaxSerializedBytes.
	AnswerBudgetBytes  int  `json:"answer_budget_bytes,omitempty"`
	AllowClarification bool `json:"allow_clarification"`
	IncludeDebug       bool `json:"include_debug"`
	// WindowConfirmationMode (CHAOS-3900 W2, design brief §4) selects
	// whether an INFERRED (non-confirmed) evidence window additionally
	// nudges the caller via a disclosed Warnings sentence, beside the
	// WindowClarification data every inferred window already carries
	// regardless of mode. Empty means the DW3-ruled default: headless, no
	// additional Warnings sentence. CHAOS-4040 (sol-max ruling
	// 2026-08-21): the mode itself never determines whether the request
	// blocks -- every inferred window is now gated to a
	// confirmation-required terminal regardless of this field; see
	// ContextFabricWindowConfirmationMode's own doc comment.
	WindowConfirmationMode ContextFabricWindowConfirmationMode `json:"window_confirmation_mode,omitempty"`
}

type ContextFabricConsumerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Surface string `json:"surface"`
}

type ContextFabricSubjectRef struct {
	Kind        ContextFabricSubjectKind `json:"kind"`
	CanonicalID string                   `json:"canonical_id"`
	Label       string                   `json:"label"`
}

// ContextFabricProviderMaxLength bounds the candidate provider cue in runes.
const ContextFabricProviderMaxLength = 64

type ContextFabricSubjectCandidate struct {
	ReceiptID      string                       `json:"receipt_id"`
	Subject        ContextFabricSubjectRef      `json:"subject"`
	State          ContextFabricResolutionState `json:"state"`
	MatchedTerms   []string                     `json:"matched_terms,omitempty"`
	MatchReasons   []string                     `json:"match_reasons"`
	Confidence     float64                      `json:"confidence"`
	EvidenceRefIDs []string                     `json:"evidence_ref_ids,omitempty"`
	// Provider names the source provider of the subject when exactly one
	// provider identifies the node, so a caller can tell two same-label
	// subjects apart; absent otherwise.
	Provider string `json:"provider,omitempty"`
	// MatchMechanisms records WHICH retrieval mechanisms proposed this
	// candidate (CHAOS-3778 / AC-3778-6). Additive and optional in v1: every
	// InvestigationResult persisted before CHAOS-3778 was serialized without
	// it, and those snapshots must still validate on replay, so this field is
	// never required and an empty value is never an error. A reader that finds
	// it empty learns only "this result predates mechanism recording", never
	// "no mechanism matched".
	MatchMechanisms []ContextFabricSubjectMatchMechanism `json:"match_mechanisms,omitempty"`
}

// ContextFabricInactiveHint is the answer for one subject hint that names an
// inactive team. Answer is always TeamInactiveReason. ActiveCanonicalID is the
// one active team of the same name the caller may read, as a pointer only: no
// fact of it is read for this answer.
type ContextFabricInactiveHint struct {
	Subject           ContextFabricSubjectRef `json:"subject"`
	Answer            string                  `json:"answer"`
	ActiveCanonicalID string                  `json:"active_canonical_id,omitempty"`
}

// ContextFabricInactiveHintsMax bounds inactive_hints.
const ContextFabricInactiveHintsMax = 50

type ContextFabricSubjectResolution struct {
	Candidates          []ContextFabricSubjectCandidate `json:"candidates"`
	Committed           []ContextFabricSubjectRef       `json:"committed"`
	ClarificationPrompt string                          `json:"clarification_prompt,omitempty"`
	// InactiveHints names each caller-supplied subject hint that resolved to
	// an inactive team the caller may read. The hint is answered as that team
	// and is never searched for, so a same-named active team is not served in
	// its place; the active team of that name is named only by id.
	// Additive-optional: absent means no hint named an inactive team.
	InactiveHints []ContextFabricInactiveHint `json:"inactive_hints,omitempty"`
	// PriorSubjectReceiptDispositions (CHAOS-3478/CHAOS-3813) is the
	// wire-visible fate of every PriorSubjectReceipts entry THIS request
	// carried -- additive-optional: nil means "the request carried none, or
	// this call returned before receipt resolution could run" (an earlier
	// window/structure veto short-circuits before resolvePriorSubjectHints
	// -- see that function's own doc comment), never "every receipt
	// applied". Once present it carries exactly one entry per carried
	// receipt, in the caller's own order, including skipped ones -- closing
	// the gap where a well-formed but unresolvable receipt was silently
	// dropped with no wire signal (CHAOS-3813).
	PriorSubjectReceiptDispositions []ContextFabricPriorSubjectReceiptEntry `json:"prior_subject_receipt_dispositions,omitempty"`
	// RetrievalDegraded reports that a retrieval MECHANISM was unavailable
	// for this resolution -- CHAOS-3778's vector step timed out, errored, or
	// was fenced off -- so the candidate set may be narrower than a healthy
	// run would produce (codex round-1 F4).
	//
	// It is a single boolean, not a taxonomy, on purpose: every cause has the
	// same consequence for a reader ("retrieval saw less than it should"),
	// and naming causes here would leak retrieval internals into an
	// answer-facing contract. The operator-facing detail lives in telemetry.
	//
	// REQUEST-SCOPED. It describes THIS resolution, not the organization's
	// recent health, which is what makes it usable as an input to the
	// engine's own coverage and limitation handling.
	//
	// IT REPORTS MECHANISM AVAILABILITY, NOT CORPUS COMPLETENESS (codex
	// round-2 R2-4). A node that carries no vector -- because a projection
	// batch's embedding step failed and cleared it, or because projection has
	// not reached it yet -- is a DATA GAP, and a later query that runs the
	// vector mechanism successfully over the rest of the corpus reports no
	// degradation. That is intended: such a node is still fully reachable
	// lexically, since both retrieval paths index the same text, so it is
	// findable one way instead of two rather than lost. Degradation means the
	// query could not run one of its retrieval strategies AT ALL, so every
	// subject was searched one way short. Reporting data gaps here would make
	// the field fire on nearly every answer during any re-embedding backlog,
	// and a partial-coverage signal that is always on carries no information.
	//
	// Additive-optional in v1: absent means "not reported", never "healthy".
	// Every result persisted before CHAOS-3778 lacks it and must still
	// validate on replay.
	RetrievalDegraded bool `json:"retrieval_degraded,omitempty"`
	// GraphNotProjected reports that this resolution is empty because the
	// organization's graph has never been projected at all (CHAOS-4077,
	// contextfabric.ErrGraphNotProjected), never because a search ran and
	// genuinely found nothing. Distinct from an ordinary empty pool for
	// the same reason RetrievalDegraded is distinct from an ordinary
	// narrow one: the two situations look identical in Candidates/
	// Committed (both empty) but call for a different operator response
	// -- run the projector for this org, not "investigate why the search
	// missed a real subject".
	//
	// Additive-optional in v1, same convention as RetrievalDegraded:
	// absent means "not reported", never "the graph is projected".
	GraphNotProjected bool `json:"graph_not_projected,omitempty"`
	// OutsideRequestedRepositories (CHAOS-12360) counts the distinct subjects
	// a subject term matched that only the requested repository narrowing
	// refused. It holds only subjects the caller's own grant admits, and it is
	// zero for a project-only caller (CHAOS-12446). A terminal result states it
	// through its limitation sentence, which is the only form that leaves the
	// process.
	OutsideRequestedRepositories int `json:"-"`
	// WorkItemLinkLimitation (CHAOS-12456) is the fixed sentence a restricted
	// caller is owed when no work item resolved or a link read failed, or "".
	// A terminal states either sentence; an answer states the failed read's. The
	// sentence is the only form that leaves the process.
	WorkItemLinkLimitation string `json:"-"`
	// CensusLimitation (CHAOS-12467) is the sentence a turn owes when a census
	// counted a subject this result does not list in full, or "". It is set only
	// when nothing committed. A terminal states it, and with nothing listed it is
	// what the terminal says in place of "found no candidate". The sentence is the
	// only form that leaves the process.
	CensusLimitation string `json:"-"`
	// ExactLabelKind (CHAOS-12600) is the kind a bare-name comparison was
	// resolved under because each side matched exactly one subject of that kind
	// by its full label, or "". The answer states it as a fixed limitation
	// sentence, which is the only form that leaves the process.
	ExactLabelKind ContextFabricSubjectKind `json:"-"`
	// WorkItemLinkScopeUnread (CHAOS-12505) is set when the census of the
	// question's work-item handle under a requested repository scope ran and the
	// keyed link read that scopes it failed or was cut. Nothing then shows that
	// no work item matched, so a terminal does not say it. In-process only.
	WorkItemLinkScopeUnread bool `json:"-"`
	// NamedRepositoryLinkLimitation (CHAOS-12505, ruling 3) is the fixed sentence
	// an answer owes when a work item committed beside one named repository: a
	// pull request link joins them (with its tier), none does, or the link could
	// not be read. "" otherwise. The sentence is the only form that leaves the
	// process.
	NamedRepositoryLinkLimitation string `json:"-"`
	// CaseTwinReadingLimitations (CHAOS-12663) holds one sentence per term a
	// case-exact label match committed over a subject whose label differs from
	// it only in case: which subject the term was read as, and the other
	// same-name subjects, so the user can name one of them instead. Empty
	// otherwise. The sentences are the only form that leaves the process.
	CaseTwinReadingLimitations []string `json:"-"`
	// UnansweredHandlesLimitation (CHAOS-12557) is the fixed sentence an answer
	// owes when the question names several subjects by their identifiers beside
	// one repository and states no kind: the answer is the repository's, and does
	// not answer for them. "" otherwise. The sentence is the only form that leaves
	// the process.
	UnansweredHandlesLimitation string `json:"-"`
	// CandidatesUncut (CHAOS-14389) is the subject set one ranking pass
	// offered when no search was truncated, no retrieval way failed and the
	// candidate budget cut nothing. nil when any of those happened. In-process
	// only; WholeCandidates is the resolution-wide claim built from it.
	CandidatesUncut []ContextFabricSubjectRef `json:"-"`
	// WholeCandidates (CHAOS-14389) is the candidate set the resolution proved
	// is every subject its searches found for the caller. nil means not proven.
	// In-process only: the hosted API states it to the MCP server with
	// ContextFabricSubjectCandidatesCompleteHeader, never in a body.
	WholeCandidates []ContextFabricSubjectRef `json:"-"`
	// CommitDecisionDigests (CHAOS-4087) is a small, closed-vocabulary
	// summary of WHICH MECHANISM committed each subject in Committed --
	// persisted so a wrong commit discovered later from a STORED result
	// has a durable link to the decision that produced it, closing the gap
	// a live-sink-only trace stream and a tryReuse hit (which serves an
	// old result without re-emitting any correlating trace) both leave
	// open. See ContextFabricCommitDecisionDigest's own doc comment for
	// the exact fields and their fail-closed zero value.
	//
	// One entry PER SUBJECT in Committed whenever this resolution runs
	// through a commit path that records at all -- len(CommitDecisionDigests)
	// == len(Committed), or the field is entirely absent (a resolution
	// engine that predates CHAOS-4087, or a test double that returns a
	// bare SubjectResolution). Each entry self-identifies via its own
	// Subject field, so a consumer never has to trust positional
	// correspondence with Committed. A committed subject with no digest
	// actually recorded for it STILL gets an entry here, with
	// CommitGate=="" -- the fail-closed "nothing recorded" reading, never
	// silently omitted.
	//
	// Additive-optional in v1, same convention as GraphNotProjected/
	// RetrievalDegraded above: absent means "not reported", never "no
	// digest exists".
	CommitDecisionDigests []ContextFabricCommitDecisionDigest `json:"commit_decision_digests,omitempty"`
}

// ContextFabricCommitDecisionDigest (CHAOS-4087) is the wire-safe,
// persisted counterpart to contextfabric.CommitBasis -- see that
// (internal-only, never-wire) type's own doc comment for the exact
// boundary this type sits on the allowed side of: IdentityProven is a
// DERIVED boolean projection of CommitBasis.IdentityProven(), never the
// raw internal enum itself.
type ContextFabricCommitDecisionDigest struct {
	// Subject is which committed subject (kind + canonical id) this digest
	// describes -- ContextFabricSubjectResolution.CommitDecisionDigests'
	// own doc comment for why this makes each entry self-identifying
	// rather than positionally correlated with Committed.
	Subject ContextFabricSubjectRef `json:"subject"`
	// CommitGate is the closed-vocabulary name of the commit path that
	// fired for this subject -- the SAME vocabulary
	// graphrank.ResolutionTraceEvent.CommitGate already uses for the
	// identical concept, live-only ("caller_hint_short_circuit" |
	// "pre_committed_exact_hint" | "exact_index" | "identity_fast_path" |
	// "lone_floor" | "top_of_two" | "vector_margin_rescue" |
	// "evidence_census").
	//
	// Empty is the FAIL-CLOSED zero value: it means NOTHING recorded a
	// digest for this subject, never "recorded and clean." A consumer
	// must check CommitGate != "" before trusting the three fields below
	// at all -- an unrecorded digest and a recorded-but-clean one are
	// deliberately indistinguishable in every OTHER field, which is
	// exactly the point: there is nothing safe to infer from an
	// unrecorded digest.
	CommitGate string `json:"commit_gate,omitempty"`
	// IdentityProven reports whether this subject's commit stood on a
	// PROVEN identity (a caller-supplied canonical id, or an
	// authoritative keyed identity under a completely-enumerated identity
	// universe) rather than a score comparison among candidates. Only
	// meaningful when CommitGate != "".
	IdentityProven bool `json:"identity_proven,omitempty"`
	// SearchTruncated/AliasLookupComplete mirror the SAME resolution-wide
	// signals ResolutionTraceEvent's decision-stage event already carries,
	// live-only, persisted here so a stored result answers "was the
	// search truncated / was alias lookup complete" without a live trace
	// consumer having been attached at request time. Only meaningful when
	// CommitGate != "".
	SearchTruncated     bool `json:"search_truncated,omitempty"`
	AliasLookupComplete bool `json:"alias_lookup_complete,omitempty"`
	// IdentityLookup is the state the keyed identity read established for
	// this resolution: complete, incomplete, graph_lag, not_run_time_axis or
	// not_wired. Empty means unrecorded (a stored digest from before the
	// field, or a gate that runs no identity read). AliasLookupComplete is
	// true exactly when it is complete.
	IdentityLookup string `json:"identity_lookup,omitempty"`
}

type ContextFabricCohort struct {
	Kind       ContextFabricSubjectKind       `json:"kind"`
	Members    []ContextFabricCohortMember    `json:"members"`
	Exclusions []ContextFabricCohortExclusion `json:"exclusions,omitempty"`
	Rationale  string                         `json:"rationale"`
	Complete   bool                           `json:"complete"`
	Truncated  bool                           `json:"truncated"`
	// Groups (CHAOS-4636) is the group axis of a GROUPED cohort answer --
	// "the project statuses for EACH team". It is absent on every flat
	// cohort, which is every cohort this contract carried before it.
	//
	// Members stays the flattened union and stays authoritative; a group
	// names its members by canonical id into it (see
	// ContextFabricCohortGroup for why the members are referenced rather
	// than nested). When Groups is present, Complete and Truncated above
	// are the CONJUNCTION/disjunction over the groups
	// (CohortCompletenessFromGroups), so a reader that ignores Groups gets
	// a conservative summary of the whole union instead of a boolean that
	// happened to describe only the first group.
	Groups []ContextFabricCohortGroup `json:"groups,omitempty"`
	// ScoreMeaning (CHAOS-5774) is the closed-vocabulary statement of what
	// Score/AttentionRank/RankingBasis/Drivers actually MEASURE, minted by
	// RankCohort alongside RankingFormulaVersion. Present iff at least one
	// member has RankingComputed=true; empty on an unranked cohort (offers-
	// only discovery, or a request that never reached ranking). Carried on
	// the WIRE, not only in telemetry, so a consumer -- human, synthesis
	// prompt, or downstream renderer -- reads what the ranking means as
	// DATA rather than inferring it from the formula's own signal names.
	ScoreMeaning ContextFabricCohortScoreMeaning `json:"score_meaning,omitempty"`
	// JudgmentMismatch is a server-computed, closed boolean
	// disclosure: true when the investigation's own requested_judgment asked
	// for a judgment (today: a performance/productivity comparison) that
	// ScoreMeaning does not support. Never model-authored and never set
	// without ScoreMeaning also being set -- there is nothing to mismatch
	// against on an unranked cohort. A consumer reads this instead of
	// re-deriving the same mismatch from requested_judgment text.
	JudgmentMismatch bool `json:"judgment_mismatch,omitempty"`
	// Population is how many members the caller may read, counted before the
	// answer item limit cut the list. Set on a work-item cohort when serving,
	// after synthesis, so it never reaches the model; absent otherwise.
	// Members holds at most Population entries. Absent for an empty cohort
	// (Members and the projected total say zero then).
	Population int `json:"population,omitempty"`
	// PopulationLowerBound: Population is a count of what was read and the
	// real population can be larger.
	PopulationLowerBound bool `json:"population_lower_bound,omitempty"`
}

type ContextFabricCohortMember struct {
	Subject ContextFabricSubjectRef `json:"subject"`
	// Rank is UNCHANGED by CHAOS-4398 -- it stays the pre-existing pool
	// order (append order out of discovery), never redefined to mean
	// score order. AttentionRank below is the new, score-derived order;
	// keeping the two separate is what
	// docs/design/context-fabric-subject-model-and-cohort-answers.md §4
	// ratified after review found the alternative (repurposing Rank)
	// ambiguous for any consumer that persisted or cited a Rank value
	// before ranking existed.
	Rank             int      `json:"rank"`
	InclusionReasons []string `json:"inclusion_reasons"`
	EvidenceRefIDs   []string `json:"evidence_ref_ids,omitempty"`
	// RankingComputed, AttentionRank, Score, RankingBasis, and
	// DataCompleteness are CHAOS-4398's additive v1 ranking fields
	// (docs/design/context-fabric-subject-model-and-cohort-answers.md §4).
	// RankingComputed is the explicit disambiguator: false (the zero
	// value) means ranking has not run for this cohort (an offers-only
	// discovery, or a request that never confirmed a window) -- every
	// other ranking field is then absent/zero too. Once a ranking pass
	// (internal/contextfabric.RankCohort) runs, RankingComputed is true
	// and Score/AttentionRank/DataCompleteness are ALWAYS set together;
	// RankingBasis is empty exactly when zero signal families were
	// available for this member (DataCompleteness still reads "degraded"
	// -- an empty basis is what "nothing contributed" means, not a
	// producer bug).
	RankingComputed bool `json:"ranking_computed,omitempty"`
	// AttentionRank is the score-derived order (1 = highest Score, ties
	// broken by pool order / Rank) -- present iff RankingComputed. Never
	// reorders Members itself: the wire array stays in POOL order always,
	// so a consumer that only reads Rank/array order sees byte-identical
	// behavior to before this ticket.
	AttentionRank int `json:"attention_rank,omitempty"`
	// Score is the deterministic, server-computed attention score in
	// [0,100], present iff RankingComputed. A pointer (not omitempty
	// float64): a real computed score of exactly 0.0 must round-trip
	// distinctly from "never ranked" -- see the field's own contract test.
	// Never model-authored: the same discipline AGENTS.md states for
	// canonical theme roll-up applies here -- a model narrates this
	// number, it never computes or overrides it (see
	// internal/contextfabric/model_runtime.go's Rows guard for the
	// sibling discipline on ClaimedFact.Rows).
	Score *float64 `json:"score,omitempty"`
	// RankingBasis names the closed-vocabulary signals (e.g.
	// "investment_mix.reactive_share_high", "health.compounding_risk") that
	// contributed to Score, in the deterministic formula's own term order --
	// never free-form model prose.
	RankingBasis []string `json:"ranking_basis,omitempty"`
	// DataCompleteness states how many of the formula's signal families this
	// member actually had rows for -- complete (all contributed), partial
	// (at least one missing, renormalized over what's available), or
	// degraded (two or fewer contributed). This is a DATA-AVAILABILITY
	// measure only, independent of Outcome below: a member can be
	// DataCompleteness=degraded (e.g. only investment_mix + health
	// available) yet still Outcome=provisional with a real Score, because
	// those two families' combined weight clears the qualification
	// threshold. Present iff RankingComputed.
	DataCompleteness ContextFabricCohortDataCompleteness `json:"data_completeness,omitempty"`
	// Outcome (CHAOS-4398 PR3, design doc §8, replacing the binary
	// qualify/does-not-qualify in the contract doc's own §4.2) is the
	// per-member qualification verdict: "qualified" (all 5 families
	// available), "provisional" (available family weight is 50-99 of the
	// 100-point formula total), "insufficient_evidence" (available weight
	// <50, or fewer than 2 families available), or "not_applicable" (ZERO
	// applicable signals -- e.g. no WorkUnits and no health/deficiency/
	// readiness/workload data at all). Score is present iff Outcome is
	// qualified or provisional; nil iff Outcome is insufficient_evidence or
	// not_applicable (validated below) -- Outcome is the field a consumer
	// reads to know WHY a member has no Score, RankingBasis, or Drivers,
	// not DataCompleteness. Required (non-empty) whenever RankingComputed.
	Outcome ContextFabricCohortMemberOutcome `json:"outcome,omitempty"`
	// MissingSignals names the RankingSignal* families that were NOT
	// available for this member (the complement of RankingBasis's own
	// family-name entries) -- empty exactly when Outcome is qualified,
	// non-empty for every other Outcome. It exists so a consumer reading
	// Outcome=insufficient_evidence (or not_applicable) can state WHICH
	// signals are missing without re-deriving the complement itself.
	MissingSignals []string `json:"missing_signals,omitempty"`
	// Drivers (CHAOS-4398 PR2) is the evidence-bearing breakdown of Score:
	// one entry per signal family RankCohort found available for this
	// member (the exact same set as RankingBasis's family-name entries),
	// each carrying the numbers a human -- or synthesis -- can retrace
	// Score from, never narration prose. Sum(WeightContributed) across
	// Drivers reconstructs Score bit-for-bit (validated below). Present
	// iff RankingComputed; empty exactly when Score is nil (Outcome is
	// insufficient_evidence or not_applicable), mirroring RankingBasis's
	// own null-vs-omit rule -- a family absent from this slice entirely
	// means "unavailable for this member", never a zero-filled entry.
	Drivers []ContextFabricCohortMemberDriver `json:"drivers,omitempty"`
}

// ContextFabricCohortMemberOutcome is CHAOS-4398 PR3's closed vocabulary
// for ContextFabricCohortMember.Outcome (design doc §8).
type ContextFabricCohortMemberOutcome string

const (
	ContextFabricCohortOutcomeQualified            ContextFabricCohortMemberOutcome = "qualified"
	ContextFabricCohortOutcomeProvisional          ContextFabricCohortMemberOutcome = "provisional"
	ContextFabricCohortOutcomeInsufficientEvidence ContextFabricCohortMemberOutcome = "insufficient_evidence"
	ContextFabricCohortOutcomeNotApplicable        ContextFabricCohortMemberOutcome = "not_applicable"
)

// ContextFabricCohortScoreMeaning is the closed vocabulary for
// ContextFabricCohort.ScoreMeaning -- see that field's own doc comment.
// Extendable: a future ranking formula that measures something else (e.g. a
// real performance/productivity signal, if one is ever ratified) adds a new
// member here rather than repurposing "attention".
type ContextFabricCohortScoreMeaning string

const (
	// ContextFabricCohortScoreMeaningAttention: Score/AttentionRank measure
	// adverse pressure (operational deficiencies, readiness gaps, workload
	// pressure, health risk, investment-mix concentration) -- the ONLY
	// meaning cohort_ranking.go's formula can produce today. It is never a
	// performance, productivity, capability, or quality measure.
	ContextFabricCohortScoreMeaningAttention ContextFabricCohortScoreMeaning = "attention"
)

// ContextFabricCohortMemberDriver is CHAOS-4398 PR2's structured,
// evidence-bearing record of ONE signal family's contribution to a cohort
// member's Score. It exists so a driver can be cited by number, not by a
// free-text claim a reader cannot check: Signal names which of the five
// RankingSignal* families this is (closed vocabulary, mirrors
// RankingBasis's own family-name entries), Value is the family's own
// [0,1] contribution (the same value internal/contextfabric's scoring
// functions compute), Weight is that family's fixed formula weight, and
// WeightContributed is the actual points this family added to Score
// (100*Weight*Value/availableWeight) -- summing WeightContributed across
// every driver on a member reconstructs Score exactly.
//
// Documented asymmetry (CHAOS-4398 PR2 R4, codex R3 findings 2/5): the
// Go write-path validator (validateDrivers, validate_context_fabric_result.go)
// is the AUTHORITY on this shape's cross-array/cross-field invariants --
// one driver per RankingBasis family with no duplicates, and a persisted
// row's fields are never silently null/zero. The published JSON Schema is
// a permissive STRUCTURAL SUPERSET: Draft 2020-12's declarative
// constraints cannot express "these two fields must both be present,
// not just individually null-safe". The schema does enforce, with
// contains/maxContains, one driver per signal in a member and the
// mix_shift_* rules (at most one label, and it requires window
// current_vs_prior); "the driver signals match ranking_basis exactly"
// stays Go-only.
// A payload the schema accepts is not guaranteed valid; a payload Go's
// write-path accepts always is. Tracked follow-up: CHAOS-4416.
type ContextFabricCohortMemberDriver struct {
	Signal            string  `json:"signal"`
	Value             float64 `json:"value"`
	Weight            float64 `json:"weight"`
	WeightContributed float64 `json:"weight_contributed"`
	// Window states whether this family's Value reflects a single point in
	// time ("current") or a comparison against a prior comparable window
	// ("current_vs_prior") -- today only investment_mix's mix-shift
	// sub-signal makes a prior-window comparison; every other family (and
	// investment_mix itself when no prior-window data exists) is "current".
	Window ContextFabricCohortMemberDriverWindow `json:"window"`
	// ThresholdLabels is the subset of this driver's Signal's own
	// RankingBasis sub-labels that fired (e.g.
	// "investment_mix.reactive_share_high") -- empty when the family
	// contributed a plain value with no named threshold crossed. Every
	// entry is a member of RankingBasis and is prefixed by Signal + ".".
	ThresholdLabels []string `json:"threshold_labels,omitempty"`
	// Concentration/ConcentrationMethod (CHAOS-4398 PR3) make the
	// investment_mix family's mix_concentrated threshold evidence checkable
	// by number, present iff Signal=="investment_mix" and the family was
	// available. ConcentrationMethod is a closed vocabulary named
	// generically -- "max_share" today (the largest single canonical theme
	// share), "hhi" once CHAOS-4414 lands a real Herfindahl-Hirschman Index
	// -- so a future method swap changes the METHOD value, never the field
	// name or shape. Absent for every other signal.
	Concentration       *float64 `json:"concentration,omitempty"`
	ConcentrationMethod string   `json:"concentration_method,omitempty"`
	// SourceClaimedFactIDs (CHAOS-4398 PR3b, R4-style ruling) is the
	// PROVENANCE this driver's own [0,1] Value was computed FROM: one or
	// more ClaimedFactIDs resolving to a ContextFabricClaimedFact of the
	// matching FactKind (ContextFabricDriverCategoryRequiresClaimedFact's
	// table) IN THIS SAME RESULT's ClaimedFacts. RankCohort mints these
	// claims itself at ranking time -- one per (member, signal family) it
	// actually reads a raw canonical value from, citing the REAL value the
	// ranker read (e.g. the raw compounding_risk score, the raw severity
	// string, the raw estimate_coverage_ratio) -- the model never invents
	// or is asked to invent them, and the narrator (§5a) never mints them
	// either: it only RESOLVES a driver to the IDs already recorded here.
	// This is "citation, not minting" at the narration layer -- see
	// ContextFabricDriverJudgment.ClaimedFactIDs' own requirement for why
	// EvidenceRefIDs/PathIDs closure is not sufficient for these
	// categories. Required (non-empty) whenever this driver's family was
	// available (WeightContributed's own availability, mirroring
	// Concentration's presence rule) -- one canonical value was always
	// read to compute the driver, so a claim always exists to cite.
	// investment_mix is the one family that can carry MORE than one ID: its
	// [0,1] Value is a composite of up to 4 sub-signal booleans
	// (reactive_share/deliberate_share/mix_concentrated/mix_shift, §5 Term
	// 1 sub-formula), each read from its own theme_distribution row, so a
	// single driver can cite multiple source claims.
	SourceClaimedFactIDs []string `json:"source_claimed_fact_ids,omitempty"`
}

// ContextFabricCohortMemberDriverWindow is CHAOS-4398 PR2's closed
// vocabulary for ContextFabricCohortMemberDriver.Window.
type ContextFabricCohortMemberDriverWindow string

const (
	ContextFabricCohortMemberDriverWindowCurrent        ContextFabricCohortMemberDriverWindow = "current"
	ContextFabricCohortMemberDriverWindowCurrentVsPrior ContextFabricCohortMemberDriverWindow = "current_vs_prior"
)

// ContextFabricCohortDataCompleteness is CHAOS-4398's closed vocabulary for
// how many of RankCohort's signal families a cohort member's Score actually
// drew from. The empty string means "ranking has not run" -- see
// ContextFabricCohortMember's own doc comment.
type ContextFabricCohortDataCompleteness string

const (
	ContextFabricCohortDataComplete ContextFabricCohortDataCompleteness = "complete"
	ContextFabricCohortDataPartial  ContextFabricCohortDataCompleteness = "partial"
	ContextFabricCohortDataDegraded ContextFabricCohortDataCompleteness = "degraded"
)

type ContextFabricCohortExclusion struct {
	Subject ContextFabricSubjectRef `json:"subject"`
	Reason  string                  `json:"reason"`
}

type ContextFabricRelationshipPath struct {
	PathID         string                          `json:"path_id"`
	Nodes          []ContextFabricSubjectRef       `json:"nodes"`
	Edges          []ContextFabricRelationshipEdge `json:"edges"`
	WhyRelevant    string                          `json:"why_relevant"`
	EvidenceRefIDs []string                        `json:"evidence_ref_ids"`
	Truncated      bool                            `json:"truncated"`
}

type ContextFabricRelationshipEdge struct {
	Type            ContextFabricRelationshipType `json:"type"`
	From            ContextFabricSubjectRef       `json:"from"`
	To              ContextFabricSubjectRef       `json:"to"`
	Derivation      ContextFabricDerivationMethod `json:"derivation"`
	EpistemicStatus ContextFabricEpistemicStatus  `json:"epistemic_status"`
	ObservedAt      *time.Time                    `json:"observed_at,omitempty"`
	ValidFrom       *time.Time                    `json:"valid_from,omitempty"`
	ValidTo         *time.Time                    `json:"valid_to,omitempty"`
	EvidenceRefIDs  []string                      `json:"evidence_ref_ids"`
}

const ContextFabricDriverRankMaxValue = 10000

type ContextFabricDriverJudgment struct {
	DriverID         string                      `json:"driver_id"`
	Standing         ContextFabricDriverStanding `json:"standing"`
	Category         string                      `json:"category"`
	Title            string                      `json:"title"`
	Summary          string                      `json:"summary"`
	AffectedSubjects []ContextFabricSubjectRef   `json:"affected_subjects"`
	PathIDs          []string                    `json:"path_ids,omitempty"`
	EvidenceRefIDs   []string                    `json:"evidence_ref_ids"`
	// ClaimedFactIDs references ContextFabricInvestigationResult.ClaimedFacts
	// entries this driver's judgment rests on -- the canonical-observation
	// leg of the graph-association/source-assertion/canonical-observation/
	// inference distinction. Required (non-empty) whenever Category matches
	// ContextFabricDriverCategoryRequiresClaimedFact; optional otherwise.
	ClaimedFactIDs  []string                      `json:"claimed_fact_ids,omitempty"`
	Derivation      ContextFabricDerivationMethod `json:"derivation"`
	EpistemicStatus ContextFabricEpistemicStatus  `json:"epistemic_status"`
	Confidence      float64                       `json:"confidence"`
	Qualification   string                        `json:"qualification,omitempty"`
	// Rank is the order the engine states among drivers of one standing,
	// 1 first. Zero means the engine stated none. It is not a score.
	Rank int `json:"rank,omitempty"`
	// SourceState is the state of the fact read this driver rests on, set
	// only when the read is usable but not complete (truncated or stale).
	// Absent means available.
	// Additive v1 optional field.
	SourceState ContextFabricSourceState `json:"source_state,omitempty"`
	// SourceStateNote is server-owned plain text naming the served
	// SourceState and its cause, set only when the service corrected the
	// state a draft carried. Summary is never edited; the note is stated
	// next to it. Additive v1 optional field.
	SourceStateNote string `json:"source_state_note,omitempty"`
	// SummaryCorrected is true when the service corrected the draft's
	// SourceState, so Summary may not describe the served state. Additive
	// v1 optional field.
	SummaryCorrected bool `json:"summary_corrected,omitempty"`
	Current          bool `json:"current"`
}

type ContextFabricFinding struct {
	FindingID      string                    `json:"finding_id"`
	Kind           string                    `json:"kind"`
	Summary        string                    `json:"summary"`
	Subjects       []ContextFabricSubjectRef `json:"subjects,omitempty"`
	EvidenceRefIDs []string                  `json:"evidence_ref_ids"`
	// ClaimedFactIDs mirrors ContextFabricDriverJudgment.ClaimedFactIDs --
	// see that field's doc comment.
	ClaimedFactIDs []string `json:"claimed_fact_ids,omitempty"`
}

// ContextFabricClaimedFact is a synthesis-time restatement of a single
// canonical fact field the answer relies on. It exists so evidence closure
// can be checked at VALUE level by exact code (deep equality), not by
// trusting free-text prose: ContextFabricInvestigationResult.Validate does
// not itself compare ClaimedFacts against canonical fact values (Validate
// only checks wire-shape bounds and internal referential integrity -- it has
// no canonical fact bundle to compare against), but
// SynthesisDraft.ValidateAgainst in internal/contextfabric does, before a
// result is ever built. See docs/design/context-fabric-result-semantics.md
// for the full four-way evidence distinction this type is part of.
// ContextFabricDerivationOperation is the CLOSED set of arithmetic a derived
// claim may state. sum takes two or more inputs; difference (first minus
// second) and ratio (first over second) take exactly two.
type ContextFabricDerivationOperation string

const (
	ContextFabricDerivationSum        ContextFabricDerivationOperation = "sum"
	ContextFabricDerivationDifference ContextFabricDerivationOperation = "difference"
	ContextFabricDerivationRatio      ContextFabricDerivationOperation = "ratio"

	// ContextFabricDerivationInputsMaxItems bounds DerivedFrom.
	ContextFabricDerivationInputsMaxItems = 8
)

// ContextFabricDerivationInput names one served canonical fact value a
// derived claim is computed from: the fact's id and the field read on it.
type ContextFabricDerivationInput struct {
	FactID string `json:"fact_id"`
	Field  string `json:"field"`
}

type ContextFabricClaimedFact struct {
	ClaimID string                   `json:"claim_id"`
	Kind    ContextFabricFactKind    `json:"kind"`
	Subject ContextFabricSubjectRef  `json:"subject"`
	Field   string                   `json:"field"`
	Value   ContextFabricScalarValue `json:"value"`
	// FactID is the OPTIONAL id of the one canonical fact this claim
	// restates (CanonicalFact.ID, as supplied in the synthesis input). When
	// present and it names a fact of this claim's Kind and Subject, the claim
	// is grounded against THAT fact alone; absent, grounding closes over the
	// claim's whole (Kind, Subject) group as before. Additive: a consumer
	// that ignores it is unaffected.
	FactID string `json:"fact_id,omitempty"`
	// DerivedFrom and Operation are the OPTIONAL, additive pair that makes a
	// claim a DERIVATION: Value is the result of Operation applied to the
	// named canonical facts' field values, in order. Present together or not
	// at all. A derivation is grounded only when every input resolves to a
	// supplied numeric fact of this claim's Subject and Value is
	// reproducible from them; it never carries FactID (the inputs are the
	// citation). Field names what the derived value measures and is not
	// looked up on a fact.
	DerivedFrom []ContextFabricDerivationInput   `json:"derived_from,omitempty"`
	Operation   ContextFabricDerivationOperation `json:"operation,omitempty"`
	// Rows is an OPTIONAL, additive renderable table (CHAOS-4347): a fact
	// whose evidence is genuinely a set of rows -- e.g. a project's
	// per-team metrics rollup, where summing counts across teams is sound
	// but averaging their rates is not -- carries them here instead of
	// forcing one lossy scalar into Value. Field/Value stay required and
	// carry the claim's primary scalar either way, so every pre-4347
	// consumer that only reads Field/Value is unaffected.
	//
	// This intentionally does NOT reuse ContextFabricScalarValue as the
	// carrier: that type is also the projection-write contract's only
	// admitted property value (ContextFabricEntityProjection.Properties),
	// which documents "nested objects and arrays remain disallowed" as a
	// deliberate invariant for that surface. ContextFabricClaimedFactRow
	// is a new, answer-surface-only shape so widening a claim can never
	// widen what a projection batch is allowed to write.
	Rows []ContextFabricClaimedFactRow `json:"rows,omitempty"`
	// Table is the OPTIONAL declaration of what Rows IS (CHAOS-4637 /
	// CHAOS-4627): the producer's own closed Shape, composite Key and
	// Measures, carried to the wire so selection keys on a DECLARATION
	// rather than inferring an axis and a set of measures from row
	// geometry. Absent means undeclared, and undeclared means never
	// charted -- today's behaviour and CHAOS-4627's ruled safe default.
	// See ContextFabricClaimedFactTable for why it carries no rows.
	//
	// Table/Rows keep their CURRENT meaning and preference UNCHANGED by
	// CHAOS-4682 (design doc §5.1 P2, orchestrator ruling 2026-09-01):
	// when a fact carries a legacy (non-time_series) table alongside a
	// CHAOS-4645 time_series one, this pair still serves the LEGACY table,
	// byte-for-byte what it served before P2. Changing what an EXISTING
	// field denotes is a P3 cutover question, not P2's -- P2 is strictly
	// additive. See TimeSeriesTable/TimeSeriesRows below for the second
	// table P2 adds.
	Table *ContextFabricClaimedFactTable `json:"table,omitempty"`
	// TimeSeriesRows is CHAOS-4682's (§5.1 P2) ADDITIVE second table: the
	// CHAOS-4645 time_series rows riding ALONGSIDE the legacy field Rows
	// already serves, present only when a fact carries a legacy table AND
	// a time_series table at once (a dual-table fact -- e.g. a project's
	// team_breakdown alongside its daily_workload). Before P2, that
	// time_series table existed at the producer, passed validation, and
	// never reached the wire at all, because Table/Rows can name only one
	// field and CHAOS-4645 rules the legacy field wins it. Nil on a
	// single-table fact (its one table is already served by Rows above)
	// and nil when the fact's several Rows-shaped fields are ambiguous in
	// the same way that already defeats Table/Rows (two time_series
	// fields, or two non-time_series fields) -- see
	// canonicalTimeSeriesField's own doc comment for the exact rule.
	TimeSeriesRows []ContextFabricClaimedFactRow `json:"time_series_rows,omitempty"`
	// TimeSeriesTable declares what TimeSeriesRows IS, the same way Table
	// declares Rows -- see ContextFabricClaimedFactTable for why it
	// carries no rows of its own. Its Shape is always
	// ContextFabricFactTableShapeTimeSeries when present: that is the
	// entire reason this pair exists, distinct from Table's own Shape,
	// which is never time_series whenever this pair is populated (see the
	// note above).
	TimeSeriesTable *ContextFabricClaimedFactTable `json:"time_series_table,omitempty"`
	// InvestmentMix (CHAOS-12160) is the OPTIONAL, additive disclosure of
	// which attribution produced an investment claim's value about a
	// project: the project's own work units, or its owning teams' roll-up,
	// with the work units of each. Set by the server from the claim's
	// grounding fact, never model-authored. See
	// ContextFabricClaimedInvestmentMix.
	//
	// jsonschema:"-" keeps it out of the model output schema, which is
	// inferred from this type (genkitruntime inferSchemaMap): a field the
	// server stamps and strips from a draft is never offered to the model to
	// write. The draft strip stays (StripModelAuthoredClaimedFactTableContent)
	// for a reply or a supplied draft that carries it anyway.
	InvestmentMix *ContextFabricClaimedInvestmentMix `json:"investment_mix,omitempty" jsonschema:"-"`
	// CompletionForecast (CHAOS-12608) is the OPTIONAL, additive forecast of a
	// team workload claim's grounding fact, set by the server and never by a
	// model; see ContextFabricClaimedCompletionForecast.
	CompletionForecast *ContextFabricClaimedCompletionForecast `json:"completion_forecast,omitempty" jsonschema:"-"`
}

// ContextFabricClaimedFactRow is one row of a claimed fact's OPTIONAL
// renderable table (CHAOS-4347). Fields are LEAF ContextFabricScalarValue
// entries -- a row never nests another table, so a renderable claim's shape
// is bounded by construction. See ContextFabricClaimedFact.Rows.
type ContextFabricClaimedFactRow struct {
	Fields map[string]ContextFabricScalarValue `json:"fields"`
}

type ContextFabricSourceObservation struct {
	Source     string                   `json:"source"`
	State      ContextFabricSourceState `json:"state"`
	ObservedAt *time.Time               `json:"observed_at,omitempty"`
	Watermark  string                   `json:"watermark,omitempty"`
	Reason     string                   `json:"reason,omitempty"`
	// Label and StateLabel (CHAOS-4690 item 4) are the contract-carried
	// display labels for this source chip, stamped by the engine from the
	// display-label registry (context_fabric_display_labels.go) so a
	// consumer never needs a prefix→label table. Optional-first: absent on
	// every result written before they existed.
	Label      string `json:"label,omitempty"`
	StateLabel string `json:"state_label,omitempty"`
}

type ContextFabricCoverage struct {
	Sources         []ContextFabricSourceObservation `json:"sources"`
	Partial         bool                             `json:"partial"`
	DegradedReasons []string                         `json:"degraded_reasons,omitempty"`
	// Details (CHAOS-4690 item 1) is the structured form of every coverage
	// reason this investigation composed — one detail per observation, from
	// BOTH producers (canonical-fact registry and the graph reader). The
	// degrading details' Raw strings, in order, ARE DegradedReasons (the
	// strings are derived from the details by the coverage normalizer, so
	// the two cannot drift while both ship). Optional-first: nil on every
	// result written before this field existed; when non-nil the write path
	// enforces the pairing (validateCoverageDetails).
	Details []ContextFabricCoverageDetail `json:"details,omitempty"`
}

type ContextFabricVersionSet struct {
	ServiceVersion  string `json:"service_version"`
	ContractVersion string `json:"contract_version"`
	// Backend names the graph retrieval capability class (e.g. "graph"),
	// not the vendor or product backing it. The public answer contract
	// must not name a specific vendor: a vendor swap is an operational
	// change, not a client-visible contract change.
	Backend string `json:"backend"`
	// BackendVersion is an opaque version token for the backend
	// implementation in force. Callers must treat it as opaque -- it is
	// not guaranteed to follow any particular scheme and must not be
	// parsed for vendor identity or capability.
	BackendVersion          string `json:"backend_version,omitempty"`
	ProjectionVersion       string `json:"projection_version"`
	QueryVersion            string `json:"query_version"`
	InterpretationVersion   string `json:"interpretation_version"`
	SynthesisVersion        string `json:"synthesis_version"`
	CanonicalServiceVersion string `json:"canonical_service_version"`
	// ModelIdentity names the provider and model of the call that produced
	// this result: its synthesis, or the interpretation call when the result
	// ended without a synthesis (SynthesisVersion then reads not_synthesized)
	// (e.g. "openai-compatible/gpt-5-nano"), never a
	// bare vendor name on its own -- the same provider-shaped rule
	// §19.3.6 applies to configuration applies here. It is one of the
	// dimensions CHAOS-3782 answer reuse binds to (TRD §19.7.2, AC-3782-7):
	// a result generated under one model identity is never reused once the
	// organization's configured model changes, even if the prompt/model
	// version strings captured in SynthesisVersion happen to collide.
	//
	// omitempty (Codex round-3 finding 2): the field is genuinely
	// OPTIONAL -- a pre-0011 payload, or one written with answer reuse
	// disabled, never carried it (see the schema's own minLength:1
	// description). Without omitempty, decoding such a legacy payload
	// yields the Go zero value "", and re-marshaling emits
	// "model_identity":"" -- a PRESENT empty string, which violates the
	// schema's minLength:1 even though absence itself is allowed. A
	// result read then written back unchanged (Get -> re-serve, or any
	// round trip) would fail schema validation purely from this
	// asymmetry.
	ModelIdentity string `json:"model_identity,omitempty"`
	// InterpretationSource and InterpretationModelIdentity name who
	// interpreted the question of this result: the service's own model
	// ("server", "<provider>/<model>") or the caller's ("client",
	// "client-supplied/<declared model or undeclared>"). Both are absent
	// when no interpretation ran on the turn. A stored result written before
	// the fields existed is served, from answer reuse and by id, with the
	// source "server" and no model identity when its InterpretationVersion
	// names a version, and with neither field when that version is the
	// "unwired" placeholder of a turn that ended before interpretation.
	InterpretationSource        ContextFabricInterpretationSource `json:"interpretation_source,omitempty"`
	InterpretationModelIdentity string                            `json:"interpretation_model_identity,omitempty"`
	// SynthesisSource names who wrote the answer of this result: the
	// service's own model ("server") or the caller's ("client"). Absent when
	// no synthesis step ran on the turn.
	SynthesisSource ContextFabricSynthesisSource `json:"synthesis_source,omitempty"`
	// CommitGateVersion names the commit gate the service ran when it stored
	// this result (CHAOS-4090). Set on a read of a stored result; absent for a
	// result stored before the gate existed.
	CommitGateVersion string `json:"commit_gate_version,omitempty"`
}

type ContextFabricInterpretedQuestion struct {
	Shape               ContextFabricInvestigationShape `json:"shape"`
	RequestedJudgment   string                          `json:"requested_judgment"`
	SubjectTerms        []string                        `json:"subject_terms,omitempty"`
	ComparisonTerms     []string                        `json:"comparison_terms,omitempty"`
	TimeContext         ContextFabricTimeContext        `json:"time_context"`
	FactRequirements    []ContextFabricFactRequirement  `json:"fact_requirements"`
	ClarificationNeeded bool                            `json:"clarification_needed"`
	ClarificationReason string                          `json:"clarification_reason,omitempty"`
	// WindowClass/WindowConfidence (CHAOS-3900 W1, promoted from the W0
	// shadow-only receipt-only capture -- see chaos3900_window_vocab.go)
	// is the model's own sanitized, closed-vocabulary evidence-window
	// classification pick. This is the ONLY latitude a model has over an
	// evidence window: never a timestamp, never a duration. Additive
	// optional in v1: every interpretation produced before CHAOS-3900 W1
	// lacks these, and an absent value is a legitimate "the model made no
	// pick" state the engine's post-pass (graphrank.ClassifyWindow) falls
	// back from, never an error.
	WindowClass      ContextFabricWindowClass      `json:"window_class,omitempty"`
	WindowConfidence ContextFabricWindowConfidence `json:"window_confidence,omitempty"`
	// RequestedJudgmentKind is the model's own closed-
	// vocabulary classification of what BASIS RequestedJudgment asks for --
	// e.g. a performance comparison versus an attention/pressure one.
	// Deliberately a SEPARATE field from RequestedJudgment's own free text:
	// the free text stays whatever the model wrote, and this field is the
	// one thing a downstream consumer (JudgmentMismatch) may key a decision
	// on, the same "closed pick beside free text" shape WindowClass already
	// uses beside the request's own time phrasing. Empty is legitimate --
	// "the model made no pick" -- never derived from RequestedJudgment's
	// own text by any downstream consumer: a judgment's KIND is the
	// interpreter's job to name, never a keyword scan over free text.
	RequestedJudgmentKind ContextFabricRequestedJudgmentKind `json:"requested_judgment_kind,omitempty"`
}

// ContextFabricRequestedJudgmentKind is ContextFabricInterpretedQuestion.RequestedJudgmentKind's
// closed vocabulary. Extendable: a future judgment basis (e.g. a real
// productivity/quality measure, if one is ever ratified) adds a new member
// here.
type ContextFabricRequestedJudgmentKind string

const (
	// ContextFabricRequestedJudgmentKindPerformance: the question asks for
	// a performance/productivity comparison or ranking.
	ContextFabricRequestedJudgmentKindPerformance ContextFabricRequestedJudgmentKind = "performance"
	// ContextFabricRequestedJudgmentKindAttention: the question asks which
	// subjects need attention, are struggling, or are under pressure --
	// the ONE basis cohort_ranking.go's formula can actually support.
	ContextFabricRequestedJudgmentKindAttention ContextFabricRequestedJudgmentKind = "attention"
)

var contextFabricRequestedJudgmentKinds = [...]ContextFabricRequestedJudgmentKind{
	ContextFabricRequestedJudgmentKindPerformance,
	ContextFabricRequestedJudgmentKindAttention,
}

// ContextFabricRequestedJudgmentKindCount is the closed vocabulary's size.
const ContextFabricRequestedJudgmentKindCount = len(contextFabricRequestedJudgmentKinds)

// ContextFabricRequestedJudgmentKindVocabulary returns the closed
// requested-judgment-kind vocabulary in published order.
func ContextFabricRequestedJudgmentKindVocabulary() [ContextFabricRequestedJudgmentKindCount]ContextFabricRequestedJudgmentKind {
	return contextFabricRequestedJudgmentKinds
}

// ValidContextFabricRequestedJudgmentKind reports whether value is a member
// of the closed vocabulary. The empty value is deliberately not valid here
// -- see ContextFabricInterpretedQuestion.RequestedJudgmentKind's own doc
// comment for the "absent" case callers handle explicitly.
func ValidContextFabricRequestedJudgmentKind(value ContextFabricRequestedJudgmentKind) bool {
	for _, kind := range contextFabricRequestedJudgmentKinds {
		if value == kind {
			return true
		}
	}
	return false
}

type ContextFabricFactRequirement struct {
	Kind       ContextFabricFactKind     `json:"kind"`
	Subjects   []ContextFabricSubjectRef `json:"subjects,omitempty"`
	Parameters map[string]string         `json:"parameters,omitempty"`
}

type ContextFabricInvestigationResult struct {
	SchemaVersion     string                           `json:"schema_version"`
	ResultID          string                           `json:"result_id"`
	RequestID         string                           `json:"request_id"`
	GeneratedAt       time.Time                        `json:"generated_at"`
	Status            ContextFabricInvestigationStatus `json:"status"`
	Question          string                           `json:"question"`
	Interpretation    ContextFabricInterpretedQuestion `json:"interpretation"`
	SubjectResolution ContextFabricSubjectResolution   `json:"subject_resolution"`
	// AnswerPlan (CHAOS-4636) is what this question was PLANNED to be
	// answered with: the family it resolved to, the fact roles and render
	// kinds it authorizes, the budget it was built against, and every
	// narrowing step actually taken.
	//
	// It is persisted, not merely computed, for two reasons. It is the
	// caller's disclosure -- "showing 2 of 3 teams, 3 of N projects each"
	// is a true partial answer only if the caller is told, which is North
	// Star checks 5 and 12 together. And it is the diagnosis: after this
	// slice a 413 is a PLANNER defect, and the plan on the result is what
	// names which number was wrong, rather than the failure having to be
	// re-derived by re-running with instrumentation added afterward.
	//
	// Absent on every result produced before the planning stage existed,
	// and on any path that terminates before planning.
	AnswerPlan         *ContextFabricAnswerPlan        `json:"answer_plan,omitempty"`
	Cohort             *ContextFabricCohort            `json:"cohort,omitempty"`
	DirectJudgment     string                          `json:"direct_judgment"`
	CurrentState       string                          `json:"current_state"`
	StrongestPressures []string                        `json:"strongest_pressures"`
	Drivers            []ContextFabricDriverJudgment   `json:"drivers"`
	RemainingWork      []ContextFabricFinding          `json:"remaining_work"`
	ReadinessGaps      []ContextFabricFinding          `json:"readiness_gaps"`
	Paths              []ContextFabricRelationshipPath `json:"paths"`
	Conflicts          []ContextFabricFinding          `json:"conflicts"`
	Limitations        []string                        `json:"limitations"`
	// LimitationsDisplaced counts model-authored limitations the engine
	// dropped to fit the retrieval-degradation disclosure inside
	// ContextFabricLimitationsMaxCount (CHAOS-3746).
	//
	// It exists because the loss cannot be inferred from Limitations
	// itself: a displaced list and a list that simply had room are the
	// same length and the same shape, both ending with the disclosure. A
	// consumer told nothing would read a list with content silently
	// removed as a complete one, which is the exact class the projection
	// budget exists to prevent -- so the canonical result declares it too,
	// rather than leaving it to be re-derived by something that cannot.
	//
	// Zero for every result written before this field existed, and for
	// every result where nothing was displaced, so it is omitempty.
	LimitationsDisplaced int      `json:"limitations_displaced,omitempty"`
	EvidenceRefIDs       []string `json:"evidence_ref_ids"`
	// ClaimedFacts is the closed, checkable set of canonical fact
	// restatements every fact-shaped driver/finding in this result cites
	// by ClaimID. See ContextFabricClaimedFact's doc comment for why this
	// exists and docs/design/context-fabric-result-semantics.md for the
	// full evidence-kind distinction (canonical observation vs graph
	// association vs source assertion vs inference).
	ClaimedFacts []ContextFabricClaimedFact `json:"claimed_facts"`
	Coverage     ContextFabricCoverage      `json:"coverage"`
	// EvidenceRefLabels (CHAOS-4690 item 4) maps every evidence ref id
	// reachable on this result (the same closure synthesis grounding walks:
	// result-level refs, drivers, findings, cohort members, paths and their
	// edges, candidates) to its contract-carried display label
	// (ContextFabricEvidenceRefLabel), so a consumer never needs an
	// entity-type→label table. Optional-first: nil on every result written
	// before this field existed; when non-nil the write path enforces EXACT
	// key equality with the result's own closure — an unlabeled ref is
	// unrepresentable on a fresh write.
	// FactScopeCensus (CHAOS-5405, D-d) is one record per ATTEMPTED
	// requirement/origin-policy decision: what population was measured, how
	// much of it the caller was authorized to see, how much was admitted, and
	// whether the answer was cut short.
	//
	// IT IS SERVED, not merely logged, because two distinctions the answer
	// depends on cannot be recovered from anything else on this result. A
	// MEASURED ZERO and an UNMEASURED population are both "no facts" to a
	// reader -- admitted_count = 0 alone never proves emptiness. And a
	// coverage detail names a policy only when a GAP was recorded
	// (fact_registry.go), so a SUCCESSFUL expansion names no policy anywhere,
	// which makes two yardstick arms impossible to prove same-policy after
	// the fact.
	//
	// Counts from overlapping origin groups are NOT additive, and
	// authorized_population_count always means the CALLER-VISIBLE population,
	// never the organization's unrestricted one.
	//
	// Optional-first: nil on every result written before this field existed,
	// and on any path that resolved no scope at all.
	FactScopeCensus []ContextFabricFactScopeCensusRecord `json:"fact_scope_census,omitempty"`
	// FactScopeCensusOmitted counts the scope decisions the census does NOT
	// list because the request's serialized byte budget could not carry every
	// row beside the smallest valid answer (ContextFabricFactScopeCensusRowCeiling).
	// A reader who sees N records and a positive count here knows the census is
	// a bounded sample of the decisions made, never the whole set; the rows
	// kept are the ones that explain the served answer first. Zero, and absent
	// from the wire, whenever every decision fits -- which is every request at
	// the default budget.
	//
	// Optional-first, additive: absent on every result written before this
	// field existed. The only cause is the byte budget, so there is no reason
	// code to carry.
	FactScopeCensusOmitted int               `json:"fact_scope_census_omitted,omitempty"`
	EvidenceRefLabels      map[string]string `json:"evidence_ref_labels,omitempty"`
	// VocabularyLabels (CHAOS-12413) maps "<vocabulary>:<value>" to the
	// served display label (ContextFabricVocabularyLabel), for the values in
	// this result, so a consumer looks a word up and needs no table: a new
	// value needs no consumer change. A value with no entry takes the
	// consumer's generic path. Additive and optional, but the result root is
	// additionalProperties:false, so an old pin REFUSES it. The serve function
	// composes it on a served copy, behind a default-off flag, and nothing
	// stores it: contextfabric.ServeVocabularyLabels (CHAOS-12416).
	VocabularyLabels map[string]string       `json:"vocabulary_labels,omitempty"`
	Versions         ContextFabricVersionSet `json:"versions"`
	// DeterministicAnswer is the service's own answer sentence. Required on
	// every SUPPORTED result (ContextFabricResultSupported: a claimed fact
	// AND a citable evidence ref) and on every complete/partial one; may be
	// empty on a result with nothing read behind it, whose disclosure fields
	// carry the explanation instead. See context_fabric_deterministic_answer.go.
	DeterministicAnswer string   `json:"deterministic_answer"`
	Warnings            []string `json:"warnings"`
	// Reused marks whether this result was served from the immutable
	// result store instead of a fresh investigation (CHAOS-3782, TRD
	// §19.7, AC-3782-2). When true, ResultID and GeneratedAt above are NOT
	// this request's own identifier and timestamp -- they are the
	// identifier and generation time of the reused result, unchanged from
	// when it was first produced. A caller can always tell a reused answer
	// from a fresh one by this field alone.
	Reused bool `json:"reused"`
	// Temporal states the time this answer speaks for on a historical
	// time axis (CHAOS-3781, AC-3781-2). nil on the current axis, which
	// keeps every pre-CHAOS-3781 result byte-identical: an additive
	// optional field stays inside v1 per the contract-first rule.
	Temporal *ContextFabricTemporalLabel `json:"temporal,omitempty"`
	// EffectiveEvidenceWindow (CHAOS-3900 W1) is the evidence window this
	// answer actually speaks for, once canonicalization has run -- nil
	// when no window is in play for this investigation (a non-current
	// axis, or a resolved class that carries no window at all, e.g.
	// state_snapshot). Additive optional field, same contract-first
	// discipline as Temporal: absent on every result generated before
	// this field existed.
	EffectiveEvidenceWindow *ContextFabricEffectiveEvidenceWindow `json:"effective_evidence_window,omitempty"`
	// WindowClarification (CHAOS-3900 W1) carries every window option this
	// result offered, when it offered any -- see
	// ContextFabricWindowClarification's own doc comment for why it lives
	// on the canonical result rather than projection-only.
	WindowClarification *ContextFabricWindowClarification `json:"window_clarification,omitempty"`
	// StructureNeeds (CHAOS-3900 P1) is the disclosure block naming which
	// intent-frame members (kind/anchor/handle/window) are missing or
	// ambiguous, with typed receipt-bound offers per member -- present
	// whenever this round ends short of decisive. nil on a decisive
	// result that needed no clarification at all.
	StructureNeeds *ContextFabricStructureNeeds `json:"structure_needs,omitempty"`
	// ConfirmedStructure (CHAOS-3900 P1) is the wire-visible disposition
	// for every structure member THIS request carried (receipt or
	// explicit field), including vetoed ones -- present whenever the
	// request carried any structure receipt or explicit structure field,
	// one entry per carried member (design brief §2.1's silent-drop
	// closure).
	ConfirmedStructure []ContextFabricConfirmedStructureEntry `json:"confirmed_structure,omitempty"`
	// StructureOfferSnapshot (CHAOS-3900 P1) echoes the SOURCE offer set
	// for every redeemed member on a DECISIVE result only (design brief
	// §2.1's B5 gap: StructureNeeds itself appears only on non-decisive
	// terminals, so a decisive result reached via confirmation would
	// otherwise lose the (offered, selected) pair the Bridge needs).
	// Construction-bounded (never post-hoc truncated) and
	// CANONICAL-STORAGE-ONLY -- it is deliberately absent from
	// ContextFabricAnswerProjection; ConfirmedStructure above is what
	// projects.
	StructureOfferSnapshot []ContextFabricStructureOfferSnapshotEntry `json:"structure_offer_snapshot,omitempty"`
	// RenderShapes (CHAOS-4415 slice 1) is the OPTIONAL set of renderable
	// shapes this answer warrants -- today a per-team attention-score bar
	// chart and a stacked per-driver contribution breakdown. (A dated
	// trend line was also produced at first and was WITHDRAWN by
	// CHAOS-4616; the kind and rule remain in the vocabulary with no
	// producer.) Absent (nil) on every answer no deterministic selection rule
	// fired for, which is the common case and the point: North Star check
	// 10 makes rich views conditional on intent, never default.
	//
	// Built by internal/contextfabric.SelectRenderShapes AFTER synthesis
	// validation, from this result's OWN cohort and claimed facts, and
	// every number in it is checked back against them by
	// validateRenderShapes. See context_fabric_render_shapes.go for the
	// full design. Additive optional v1 field: a consumer that ignores it
	// reads a byte-identical answer to the pre-4415 one.
	RenderShapes []ContextFabricRenderShape `json:"render_shapes,omitempty"`
	// Completeness (CHAOS-4413) promotes the CHAOS-4386 answer-rate
	// terminal-state measurement into the public contract -- always
	// present, on every status, so "why did this answer stop here" and
	// "how much of an answer is here" are literal contract fields rather
	// than telemetry a consumer never sees. See
	// ContextFabricAnswerCompleteness's own doc comment. Stamped by
	// internal/contextfabric.ComputeAnswerCompleteness on the FINAL result,
	// after every composer including the commit-affirmation gate and
	// render-shape selection, immediately before Validate -- the same
	// placement CHAOS-4415's RenderShapes uses and for the same reason: no
	// later stage can change Status/ClaimedFacts/Coverage/Limitations/
	// Warnings out from under it.
	Completeness ContextFabricAnswerCompleteness `json:"completeness"`
	// RefusalBasis (CHAOS-5442) names WHY the server refused to act on
	// this question's frame, over the closed ContextFabricRefusalBasis
	// vocabulary; empty on every turn that was not refused.
	//
	// IT IS THE SOURCE, and Completeness.RefusalBasis is its mirror --
	// exactly the Status/Completeness.TerminalStatus relationship, and
	// stamped the same way, by ComputeAnswerCompleteness copying this
	// field. The duplication is what makes the disclosure survive: the
	// completeness block is recomputed from the stored result on every
	// read (internal/api's result route) and copied verbatim onto the
	// bounded answer projection, so a basis that lived ONLY in the block
	// would be silently dropped by the first recomputation and would never
	// reach a projected consumer at all.
	//
	// Additive and optional: a consumer that ignores it reads a
	// byte-identical answer to the pre-5442 one, and every result written
	// before this field existed reads back with it empty -- which is the
	// correct value, because none of them was refused by a gate that did
	// not yet exist.
	RefusalBasis ContextFabricRefusalBasis `json:"refusal_basis,omitempty"`
	// StatusCorrection discloses that the server's outcome-derived
	// completeness authority replaced the status the model authored: what it
	// was, what it is served as, and the outcome row that decided it. It is
	// the source and Completeness.StatusCorrection its mirror, the
	// RefusalBasis arrangement. Absent when the served status is the model's
	// own label. Additive and optional.
	StatusCorrection *ContextFabricStatusCorrection `json:"status_correction,omitempty"`
	// SemanticReading is present only on a READ of a stored
	// clarification whose answerability needed the stored accepted reading
	// and could not load it. See context_fabric_semantic_reading.go.
	SemanticReading *ContextFabricSemanticReading `json:"semantic_reading,omitempty"`
}

// ContextFabricScalarValue is the only free-form value admitted by the public
// projection-control contract. Nested objects and arrays remain disallowed.
type ContextFabricScalarValue struct {
	String  *string  `json:"string,omitempty"`
	Integer *int64   `json:"integer,omitempty"`
	Number  *float64 `json:"number,omitempty"`
	Boolean *bool    `json:"boolean,omitempty"`
	Null    bool     `json:"null,omitempty"`
}

type ContextFabricProjectionBatch struct {
	SchemaVersion       string                                `json:"schema_version"`
	BatchID             string                                `json:"batch_id"`
	OrgID               string                                `json:"org_id"`
	Source              string                                `json:"source"`
	SourceVersion       string                                `json:"source_version"`
	Cursor              string                                `json:"cursor"`
	NextCursor          string                                `json:"next_cursor"`
	GeneratedAt         time.Time                             `json:"generated_at"`
	FullSnapshot        bool                                  `json:"full_snapshot"`
	CompleteEnumeration bool                                  `json:"complete_enumeration"`
	Entities            []ContextFabricEntityProjection       `json:"entities"`
	Relationships       []ContextFabricRelationshipProjection `json:"relationships"`
	Contents            []ContextFabricContentProjection      `json:"contents"`
	Episodes            []ContextFabricEpisodeProjection      `json:"episodes"`
	Tombstones          []ContextFabricProjectionTombstone    `json:"tombstones"`
}

type ContextFabricAuthorizationScope struct {
	RepositorySlugs []string `json:"repository_slugs,omitempty"`
	ProjectIDs      []string `json:"project_ids,omitempty"`
	TeamIDs         []string `json:"team_ids,omitempty"`
}

type ContextFabricEntityProjection struct {
	Subject ContextFabricSubjectRef `json:"subject"`
	Aliases []string                `json:"aliases,omitempty"`
	// ProviderAliases (CHAOS-3884, additive) are provider-qualified
	// identity variants (e.g. "github:full-chaos/dev-health-acr"),
	// distinct from Aliases' bare-name-shaped handles so a resolver can
	// tell MatchAlias (bare name) apart from MatchProviderKey (provider
	// variant) even though both flow through the identical
	// projection/write/read path (falkorgraph: propAliases vs
	// propProviderAliases). Same bounds/uniqueness/no-"|" discipline as
	// Aliases -- see Validate().
	ProviderAliases []string                            `json:"provider_aliases,omitempty"`
	PreviousNames   []string                            `json:"previous_names,omitempty"`
	ProviderIDs     map[string]string                   `json:"provider_ids,omitempty"`
	Properties      map[string]ContextFabricScalarValue `json:"properties,omitempty"`
	Authorization   ContextFabricAuthorizationScope     `json:"authorization"`
	// ProjectIdentities (CHAOS-12226) is a work item's CURRENT project
	// membership, as canonical project.v2 identities from its own project
	// link (never from repositories, issue-key prefixes or team ownership).
	// nil: the producer did not state it. An empty list: stated, and the work
	// item is in no project. On a pull request (CHAOS-12308) it is the union
	// of the sets of the issues linked to it by actual link rows, and the
	// entity property ContextFabricProjectMembershipTierProperty names the
	// weakest contributing tier. Only a work-item or a pull-request entity
	// may carry it, and it is never "*". The graph writes it as
	// authorization_project_identities.
	ProjectIdentities *[]string  `json:"project_identities,omitempty"`
	EvidenceRefIDs    []string   `json:"evidence_ref_ids"`
	ObservedAt        time.Time  `json:"observed_at"`
	ValidFrom         *time.Time `json:"valid_from,omitempty"`
	ValidTo           *time.Time `json:"valid_to,omitempty"`
	SourceVersion     string     `json:"source_version"`
}

// ContextFabricProjectMembershipTierProperty is the pull request entity
// property that names the WEAKEST link tier among the links contributing to
// its ProjectIdentities (CHAOS-12308). No existing field can hold it: the tier
// of a link lives on each LINKS_PULL_REQUEST edge, which an authorization
// decision on the node never reads, and ProjectIdentities is a set of
// identities with no per-entry provenance. A consumer names this tier and
// never presents a lower tier as native.
const ContextFabricProjectMembershipTierProperty = "project_membership_tier"

type ContextFabricRelationshipProjection struct {
	RelationshipID  string                              `json:"relationship_id"`
	Type            ContextFabricRelationshipType       `json:"type"`
	From            ContextFabricSubjectRef             `json:"from"`
	To              ContextFabricSubjectRef             `json:"to"`
	Properties      map[string]ContextFabricScalarValue `json:"properties,omitempty"`
	Derivation      ContextFabricDerivationMethod       `json:"derivation"`
	EpistemicStatus ContextFabricEpistemicStatus        `json:"epistemic_status"`
	Authorization   ContextFabricAuthorizationScope     `json:"authorization"`
	EvidenceRefIDs  []string                            `json:"evidence_ref_ids"`
	ObservedAt      time.Time                           `json:"observed_at"`
	ValidFrom       *time.Time                          `json:"valid_from,omitempty"`
	ValidTo         *time.Time                          `json:"valid_to,omitempty"`
	SourceVersion   string                              `json:"source_version"`
}

type ContextFabricContentProjection struct {
	ContentID      string                          `json:"content_id"`
	Subject        ContextFabricSubjectRef         `json:"subject"`
	Title          string                          `json:"title"`
	Body           string                          `json:"body"`
	ContentDigest  string                          `json:"content_digest"`
	Authorization  ContextFabricAuthorizationScope `json:"authorization"`
	EvidenceRefIDs []string                        `json:"evidence_ref_ids"`
	ObservedAt     time.Time                       `json:"observed_at"`
	SourceVersion  string                          `json:"source_version"`
	Untrusted      bool                            `json:"untrusted"`
}

type ContextFabricEpisodeProjection struct {
	EpisodeID      string                          `json:"episode_id"`
	Subject        ContextFabricSubjectRef         `json:"subject"`
	Goal           string                          `json:"goal"`
	Outcome        string                          `json:"outcome"`
	Summary        string                          `json:"summary"`
	Authorization  ContextFabricAuthorizationScope `json:"authorization"`
	EvidenceRefIDs []string                        `json:"evidence_ref_ids"`
	StartedAt      time.Time                       `json:"started_at"`
	EndedAt        time.Time                       `json:"ended_at"`
	SourceVersion  string                          `json:"source_version"`
}

type ContextFabricProjectionTombstone struct {
	Kind          string    `json:"kind"`
	CanonicalID   string    `json:"canonical_id"`
	Reason        string    `json:"reason"`
	EffectiveAt   time.Time `json:"effective_at"`
	SourceVersion string    `json:"source_version"`
}

type ContextFabricProjectionReceipt struct {
	BatchID           string    `json:"batch_id"`
	AppliedAt         time.Time `json:"applied_at"`
	BackendWatermark  string    `json:"backend_watermark"`
	EntitiesApplied   int       `json:"entities_applied"`
	EdgesApplied      int       `json:"edges_applied"`
	ContentsApplied   int       `json:"contents_applied"`
	EpisodesApplied   int       `json:"episodes_applied"`
	TombstonesApplied int       `json:"tombstones_applied"`
}

type ContextFabricProjectionWatermark struct {
	OrgID            string    `json:"org_id"`
	Source           string    `json:"source"`
	Cursor           string    `json:"cursor"`
	SourceVersion    string    `json:"source_version"`
	ProjectedAt      time.Time `json:"projected_at"`
	BackendWatermark string    `json:"backend_watermark"`
}

type ContextFabricProjectionCheckpoint struct {
	OrgID  string `json:"org_id"`
	Source string `json:"source"`
	// Epoch is the CHAOS-3898 S2a per-epoch checkpoint dimension (design
	// brief §3.4): which graph epoch this cursor describes. The zero value
	// (0) is the legacy/pre-migration epoch -- every checkpoint written
	// before this field existed, and every checkpoint an unmigrated caller
	// writes today, is an epoch-0 checkpoint by construction, so this field
	// requires no behavior change from any existing caller. Not part of any
	// external wire contract (this type has no JSON Schema/OpenAPI/MCP
	// surface); the json tag exists only for parity with its sibling
	// fields.
	Epoch            int64     `json:"epoch"`
	Cursor           string    `json:"cursor"`
	SourceVersion    string    `json:"source_version"`
	BackendWatermark string    `json:"backend_watermark"`
	UpdatedAt        time.Time `json:"updated_at"`
	// RowsApplied (CHAOS-4305) is a durable, monotonic count of rows this
	// (org, epoch, source) checkpoint has applied to the backend, advanced
	// in the SAME CAS statement that moves Cursor
	// (pgprojection.CheckpointStore.CompareAndSwapProjectionCheckpoint/
	// ...ForEpoch) -- it can never diverge from the cursor it travels with.
	// This closes the checkpoint<->cf_build_source_progress non-atomicity
	// gap: projectionrun.Coordinator's runBuildPair now seeds each tick's
	// row-count accumulator from this field (via ProjectionRun.RowsApplied)
	// instead of from cf_build_source_progress.rows_projected, a
	// separately-written value that could go durably stale if
	// RecordSourceProgress failed for a whole drain. Same "not part of any
	// external wire contract" status as Epoch above -- the json tag exists
	// only for parity with its sibling fields.
	RowsApplied int64 `json:"rows_applied"`
	// RebuildOwed is the durable form of "a version refusal was seen on this
	// (org, epoch, source) and no batch has applied since". Written by
	// SetProjectionRebuildOwed; cleared by the checkpoint CAS itself.
	RebuildOwed bool `json:"rebuild_owed"`
}

type ContextFabricCapabilities struct {
	Enabled                        bool                          `json:"enabled"`
	SupportsOpenQuestions          bool                          `json:"supports_open_questions"`
	SupportsPriorSubjectReceipts   bool                          `json:"supports_prior_subject_receipts"`
	SupportedRequestSchemaVersions []string                      `json:"supported_request_schema_versions"`
	SupportedResultSchemaVersions  []string                      `json:"supported_result_schema_versions"`
	Limits                         ContextFabricCapabilityLimits `json:"limits"`
}

type ContextFabricCapabilityLimits struct {
	MaxSubjectCandidates int `json:"max_subject_candidates"`
	MaxCohortMembers     int `json:"max_cohort_members"`
	MaxRelationshipPaths int `json:"max_relationship_paths"`
	MaxDrivers           int `json:"max_drivers"`
	MaxEvidenceRefs      int `json:"max_evidence_refs"`
	MaxSerializedBytes   int `json:"max_serialized_bytes"`
}

// contextFabricSubjectKinds is the ContextFabricSubjectKind closed
// vocabulary in published order -- the SAME 15 members
// validContextFabricSubjectKind has always accepted, lifted out of that
// function's switch so there is exactly ONE list rather than a switch and
// a separately-maintained copy. validContextFabricSubjectKind now
// delegates here (validate_context_fabric_helpers.go), so the two cannot
// drift.
//
// Order matches the const block above: the original twelve, then
// CHAOS-3753 C7's pull_request_review/ci_pipeline_run, then CHAOS-3898
// P5's work_item_ref. Append, never reorder -- the same discipline
// ContextFabricStructureNeedKindVocabulary's own doc comment states.
//
// This adds NO wire surface: it exports a vocabulary and a predicate over
// an enum that already exists and is already validated. No JSON field, no
// schema property, no OpenAPI path, no MCP tool argument changes.
var contextFabricSubjectKinds = [...]ContextFabricSubjectKind{
	ContextFabricSubjectOrganization,
	ContextFabricSubjectTeam,
	ContextFabricSubjectProject,
	ContextFabricSubjectRepository,
	ContextFabricSubjectWorkItem,
	ContextFabricSubjectPullRequest,
	ContextFabricSubjectDeployment,
	ContextFabricSubjectIncident,
	ContextFabricSubjectDocument,
	ContextFabricSubjectDecision,
	ContextFabricSubjectEpisode,
	ContextFabricSubjectMetric,
	ContextFabricSubjectPullRequestReview,
	ContextFabricSubjectCIRun,
	ContextFabricSubjectWorkItemRef,
}

// ContextFabricSubjectKindCount is the closed vocabulary's size.
const ContextFabricSubjectKindCount = len(contextFabricSubjectKinds)

// ContextFabricSubjectKindVocabulary returns the closed subject-kind
// vocabulary in published order. An array return, copied on every call,
// per ContextFabricStructureNeedKindVocabulary's own precedent.
func ContextFabricSubjectKindVocabulary() [ContextFabricSubjectKindCount]ContextFabricSubjectKind {
	return contextFabricSubjectKinds
}

// ValidContextFabricSubjectKind reports whether value is a member of the
// closed subject-kind registry. Exported counterpart of the long-standing
// unexported validContextFabricSubjectKind, for callers OUTSIDE this
// package that need to close a subject-kind-typed field against the
// registry -- CHAOS-4632's SanitizeGroupKind is the first.
//
// The EMPTY value is not a member. A caller that treats "unset" as legal
// handles that case explicitly, exactly as ValidContextFabricWindowClass
// requires of its own callers.
func ValidContextFabricSubjectKind(value ContextFabricSubjectKind) bool {
	for _, member := range contextFabricSubjectKinds {
		if member == value {
			return true
		}
	}
	return false
}

// ContextFabricFactScopeCensusRecord is one attempted requirement/origin
// scope decision, as served (CHAOS-5405, D-d).
//
// AuthorizedPopulationCount is a POINTER on purpose. A measured population of
// zero and a population that was never measured are DIFFERENT facts about the
// answer, and a plain int makes them the same wire value -- which is the exact
// ambiguity this record exists to remove. PopulationMeasured carries no
// omitempty for the same reason: a `false` that vanishes from the document
// reads as an absent field rather than as "the census did not complete".
type ContextFabricFactScopeCensusRecord struct {
	RequirementKind string `json:"requirement_kind"`
	OriginKind      string `json:"origin_kind"`
	Policy          string `json:"policy"`
	Basis           string `json:"basis"`
	Axis            string `json:"axis"`
	Outcome         string `json:"outcome"`
	// TargetLimit is the bound actually applied, so a reader never has to
	// assume the constant.
	TargetLimit int `json:"target_limit"`
	// PopulationMeasured is false whenever the census did not complete; then
	// AuthorizedPopulationCount is null and the counts below describe only
	// what was observed before the traversal stopped.
	PopulationMeasured bool `json:"population_measured"`
	// AuthorizedPopulationCount is the caller-visible authorized population,
	// null when unmeasured. A proved-empty population is measured=true with
	// a count of 0.
	AuthorizedPopulationCount *int `json:"authorized_population_count"`
	AdmittedCount             int  `json:"admitted_count"`
	Truncated                 bool `json:"truncated"`
}
