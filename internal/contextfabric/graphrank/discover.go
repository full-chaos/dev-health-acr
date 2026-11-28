package graphrank

import (
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// ResolvedEdge is a candidate relationship edge whose endpoints the backend
// has already fully resolved to SubjectRef -- however it needed to (a
// first-hop-trusted node from its own search results, a second-hop
// fetch-and-verify against an org-agnostic UUID lookup, or a single
// whole-path query that never needed the distinction at all). AdmitEdges
// owns none of that resolution or the I/O it took -- zepgraph's
// DiscoverContext (before its CHAOS-3771 deletion) had the Zep-shaped
// second-hop machinery, deliberately NOT here: a backend where every
// lookup is already structurally scoped to one organization (e.g.
// falkorgraph's one-graph-per-org) has no second-hop concept to inject, and
// forcing one into this shared package would leak a Zep-specific shape into
// every other backend.
type ResolvedEdge struct {
	UUID string
	// Name is the raw, backend-reported relation name; AdmitEdges applies
	// NormalizeRelation itself.
	Name     string
	Fact     string
	From, To contextfabric.SubjectRef
	// Relevance is an adapter-declared, already-normalized confidence -- see
	// NormalizedRelevance for why this is a distinct type and not a float64.
	Relevance *NormalizedRelevance
	Score     *float64
	// Attributes must carry "epistemic_status" (string) and "evidence_refs"
	// ([]string, graphrank's shared convention -- see EvidenceRefs).
	Attributes map[string]interface{}
	// CreatedAt/ValidAt/InvalidAt/ExpiredAt are RFC3339Nano-formatted
	// timestamps (or empty/nil).
	CreatedAt string
	ValidAt   *string
	InvalidAt *string
	ExpiredAt *string
	// EndpointProjectNarrowingUnproven: a requested project narrowing
	// admitted at least one of this edge's endpoints only on the "*" project
	// list (ProjectNarrowingUnproven, CHAOS-12231). The endpoint's attributes
	// are not carried on the edge, so the reader that authorized the
	// endpoints records it here. It decides nothing.
	EndpointProjectNarrowingUnproven bool
	// EndpointLowerTierPullRequests: LowerTierEndpoints of this edge's
	// endpoints, for the count the reader discloses per tier (CHAOS-12308).
	EndpointLowerTierPullRequests map[string]string
}

// AdmitEdgesResult is AdmitEdges' output.
type AdmitEdgesResult struct {
	Paths            []contextfabric.RelationshipPath
	Drivers          []contextfabric.DriverJudgment
	EvidenceRefIDs   []string
	FactRequirements []contextfabric.FactRequirement
	// DroppedUnknownRelationshipTypeCount and
	// DroppedUnknownRelationshipTypeNames record every candidate edge
	// AdmitEdges excluded because its Type failed
	// ContextFabricRelationshipType's closed vocabulary (CHAOS-3779 codex
	// round-1 finding H1). Before this, such an edge was dropped by the
	// same generic `path.Validate() != nil` continue as any other
	// malformed edge -- no metric, no degraded-coverage signal -- which is
	// the H4 silent-admission-failure shape, just relocated to the READ
	// path (a write-path producer bug, a partial rollback leaving legacy
	// data, or a future contract downgrade could all put an
	// out-of-vocabulary type in the graph). AdmitEdges stays pure (no I/O,
	// per its own doc comment): it only counts and names the dropped
	// types, deduplicated and sorted for determinism. The caller (e.g.
	// falkorgraph.DiscoverContext, the only I/O boundary in this call
	// chain) is responsible for marking Coverage.Partial/DegradedReasons
	// and for logging -- see that function's doc comment.
	DroppedUnknownRelationshipTypeCount int
	DroppedUnknownRelationshipTypeNames []string
	// DroppedSelfLoopCount (CHAOS-3888) counts edges excluded because
	// edge.From == edge.To, one of the two conditions the loop below folds
	// into a single `continue` alongside the internal-bookkeeping-endpoint
	// exclusion (isInternal). Counted separately, the same "return the
	// dropped count as a plain value" convention
	// DroppedUnknownRelationshipTypeCount already established just above --
	// a self-loop is a distinct, nameable reason an operator may want to
	// watch, where an internal-bookkeeping endpoint is routine and already
	// expected on every call.
	DroppedSelfLoopCount int
}

// AdmitEdges applies the evidence-budget-bounded admission decision to an
// already-endpoint-resolved candidate edge list, building
// RelationshipPaths and DriverJudgments. edges must already be in the
// backend's intended admission order, since admission order determines which
// edges win the scarce path and evidence budgets (Codex N2); AdmitEdges does
// not re-sort.
//
// The order (RankEdgesByOrigin, GraphWalkVersion): the committed subjects take
// turns in resolution order, then the full-text matches take turns in match
// order (a tier's unused budget goes to the next); a subject with no edges left
// gives its turns to the others; turns run within each run of equal
// confidence. Within a committed subject: first its own edges whose type the
// question names (NamedByQuestion), then the edges whose driver would be about
// it (DriverSubject, the predicate the drivers built here and the commit gate
// reading them share), then its other own edges, then the edges it reaches
// further out; within each group, and within a full-text match, descending
// relevance then ascending edge id. Each edge belongs to the subject that
// reaches it in the fewest hops over the resolved edges: an edge with a subject
// at one end is that subject's own; a tie goes to the earliest subject. An
// edge's id spelling therefore orders it only among one subject's edges.
//
// Self-loop and internal-bookkeeping-endpoint exclusion happen here (pure,
// no I/O) rather than trusting the caller to have filtered them, since both
// checks need nothing but the already-resolved SubjectRefs.
//
// Ported from the admission-loop body of zepgraph.(*Adapter).DiscoverContext.
func AdmitEdges(orgID string, edges []ResolvedEdge, options contextfabric.InvestigationOptions, isInternal func(contextfabric.SubjectRef) bool) AdmitEdgesResult {
	paths := make([]contextfabric.RelationshipPath, 0, len(edges))
	drivers := make([]contextfabric.DriverJudgment, 0, len(edges))
	evidenceSet := make(map[string]struct{})
	requirements := make(map[contextfabric.FactKind]contextfabric.FactRequirement)
	droppedUnknownCount := 0
	droppedUnknownSeen := make(map[string]struct{})
	droppedSelfLoopCount := 0
	for _, edge := range edges {
		// CHAOS-3888: isSelfLoop counted separately, BEFORE the combined
		// condition below decides whether to continue -- the combined
		// condition itself is unchanged (same edges excluded, same order),
		// this only adds visibility into which of its two arms fired.
		if isSelfLoop := edge.From == edge.To; isSelfLoop || isInternal(edge.From) || isInternal(edge.To) {
			if isSelfLoop {
				droppedSelfLoopCount++
			}
			continue
		}
		evidence := UniqueSorted(EvidenceRefs(edge.Attributes))
		if len(evidence) == 0 {
			continue
		}
		// Codex finding G5: Options.MaxEvidenceRefs must bound the FINAL
		// result's entire evidence surface -- every path's and driver's own
		// EvidenceRefIDs, not just the separately truncated aggregate list
		// below. Checked here, before a path/driver is admitted at all,
		// against the *projected* size (evidenceSet is not mutated yet --
		// N3, below) so Paths, DriverCandidates, and the aggregate
		// EvidenceRefIDs stay consistent with the same bounded evidence set
		// by construction.
		if maxEvidence := options.MaxEvidenceRefs; maxEvidence > 0 {
			projected := len(evidenceSet)
			for _, id := range evidence {
				if _, exists := evidenceSet[id]; !exists {
					projected++
				}
			}
			if projected > maxEvidence {
				continue
			}
		}
		relationship := contextfabric.RelationshipEdge{
			Type: contextfabric.RelationshipType(NormalizeRelation(edge.Name)), From: edge.From, To: edge.To,
			Derivation: contextfabric.DerivationGraphAssociated, EpistemicStatus: edgeEpistemicStatus(edge),
			ObservedAt: ParseOptionalTime(edge.CreatedAt), ValidFrom: ParseOptionalTimePtr(edge.ValidAt), ValidTo: edgeValidTo(edge),
			EvidenceRefIDs: evidence,
		}
		pathID := DeterministicUUID("context-fabric-path", orgID, edge.UUID)
		path := contextfabric.RelationshipPath{
			PathID: pathID, Nodes: []contextfabric.SubjectRef{edge.From, edge.To}, Edges: []contextfabric.RelationshipEdge{relationship},
			WhyRelevant: edgeFact(edge), EvidenceRefIDs: evidence, Truncated: false,
		}
		if err := path.Validate(); err != nil {
			// H1 (CHAOS-3779 codex round-1): an edge whose Type is outside
			// the closed relationship-type vocabulary must not vanish
			// silently -- count it and remember its (normalized) name so
			// the caller can mark Coverage.Partial and log it, exactly
			// like a failed endpoint lookup already does. Every OTHER
			// path.Validate() failure (a malformed subject, an oversized
			// field, ...) still just continues, unrecorded -- unknown
			// relationship type is the one call-out this issue owns.
			if errors.Is(err, contractsv1.ErrContextFabricUnknownRelationshipType) {
				droppedUnknownCount++
				droppedUnknownSeen[NormalizeRelation(edge.Name)] = struct{}{}
			}
			continue
		}
		// N3: the shared evidence set is only mutated once the path this
		// evidence belongs to has actually been accepted. Committing it
		// earlier (before path.Validate()) meant a malformed edge could
		// permanently consume its share of a scarce evidence budget even
		// though its own path was rejected and never admitted -- silently
		// crowding out a later, genuinely valid edge.
		for _, id := range evidence {
			evidenceSet[id] = struct{}{}
		}
		paths = append(paths, path)
		if about, drives := DriverSubject(edge); drives {
			standing, category, factKind, _ := relationMeaning(edge.Name)
			driver := contextfabric.DriverJudgment{
				DriverID: DeterministicUUID("context-fabric-driver", orgID, edge.UUID), Standing: standing, Category: category,
				Title: relationTitle(edge.Name, edge.To.Label), Summary: edgeFact(edge), AffectedSubjects: []contextfabric.SubjectRef{about},
				PathIDs: []string{pathID}, EvidenceRefIDs: evidence, Derivation: contextfabric.DerivationGraphAssociated,
				EpistemicStatus: contextfabric.EpistemicInferred, Confidence: ResultConfidence(edge.Relevance, edge.Score), Current: edge.InvalidAt == nil && edge.ExpiredAt == nil,
			}
			if driver.Confidence == 0 {
				driver.Confidence = 0.55
			}
			if err := driver.Validate(); err == nil {
				drivers = append(drivers, driver)
				requirements[factKind] = contextfabric.FactRequirement{Kind: factKind}
			}
		}
	}
	if len(paths) > options.MaxRelationshipPaths {
		paths = paths[:options.MaxRelationshipPaths]
	}
	if len(drivers) > options.MaxDrivers {
		drivers = drivers[:options.MaxDrivers]
	}
	factRequirements := make([]contextfabric.FactRequirement, 0, len(requirements))
	for _, requirement := range requirements {
		factRequirements = append(factRequirements, requirement)
	}
	sort.Slice(factRequirements, func(i, j int) bool { return factRequirements[i].Kind < factRequirements[j].Kind })
	evidence := make([]string, 0, len(evidenceSet))
	for id := range evidenceSet {
		evidence = append(evidence, id)
	}
	sort.Strings(evidence)
	droppedUnknownNames := make([]string, 0, len(droppedUnknownSeen))
	for name := range droppedUnknownSeen {
		droppedUnknownNames = append(droppedUnknownNames, name)
	}
	sort.Strings(droppedUnknownNames)
	return AdmitEdgesResult{
		Paths: paths, Drivers: drivers, EvidenceRefIDs: evidence, FactRequirements: factRequirements,
		DroppedUnknownRelationshipTypeCount: droppedUnknownCount, DroppedUnknownRelationshipTypeNames: droppedUnknownNames,
		DroppedSelfLoopCount: droppedSelfLoopCount,
	}
}

// SortEdgesByRelevance sorts edges descending by ResultConfidence, tie-broken
// by UUID for determinism -- the exact ordering AdmitEdges' admission budget
// assumes it was given (Codex N2: admission order must not depend on
// whatever order the backend happened to return edges in). A backend calls
// this on its raw search results before resolving endpoints (first-hop
// trust, second-hop fetch, or otherwise), since sorting only needs the
// relevance/score/UUID fields already present pre-resolution.
func SortEdgesByRelevance(edges []CandidateEdge) []CandidateEdge {
	sorted := append([]CandidateEdge(nil), edges...)
	sort.SliceStable(sorted, func(i, j int) bool {
		ri, rj := ResultConfidence(sorted[i].Relevance, sorted[i].Score), ResultConfidence(sorted[j].Relevance, sorted[j].Score)
		if ri != rj {
			return ri > rj
		}
		return sorted[i].UUID < sorted[j].UUID
	})
	return sorted
}

// RankEdgesByOrigin ranks edges for a budget several origin subjects share.
// Tier by tier (tiers[0]'s origins before tiers[1]'s); within a tier, by
// confidence first (higher first), and within each run of equal confidence the
// origins of the tier take turns (InterleaveByOrigin), so one origin's turn never
// puts its lower-confidence edge ahead of another origin's higher one. Within one
// origin and run, edges go by class (class[id], lower first; an edge with no
// class is class 0), then by ascending id. An edge's id spelling therefore
// orders it only among one origin's edges of one class and confidence. Edges of
// origins in no tier follow, by confidence, then class, then id.
func RankEdgesByOrigin(edges []CandidateEdge, originOf map[string]string, class map[string]int, tiers ...[]string) []CandidateEdge {
	ranked := SortEdgesByRelevance(edges)
	sort.SliceStable(ranked, func(i, j int) bool {
		ci, cj := ResultConfidence(ranked[i].Relevance, ranked[i].Score), ResultConfidence(ranked[j].Relevance, ranked[j].Score)
		if ci != cj {
			return ci > cj
		}
		return class[ranked[i].UUID] < class[ranked[j].UUID]
	})
	tierOf := make(map[string]int)
	for index, tier := range tiers {
		for _, origin := range tier {
			if _, seen := tierOf[origin]; !seen {
				tierOf[origin] = index
			}
		}
	}
	byTier := make([][]CandidateEdge, len(tiers))
	var untiered []CandidateEdge
	for _, edge := range ranked {
		if index, ok := tierOf[originOf[edge.UUID]]; ok {
			byTier[index] = append(byTier[index], edge)
		} else {
			untiered = append(untiered, edge)
		}
	}
	out := make([]CandidateEdge, 0, len(ranked))
	for index, tier := range tiers {
		run := byTier[index]
		for len(run) > 0 {
			end := 1
			level := ResultConfidence(run[0].Relevance, run[0].Score)
			for end < len(run) && ResultConfidence(run[end].Relevance, run[end].Score) == level {
				end++
			}
			out = append(out, InterleaveByOrigin(run[:end], originOf, tier)...)
			run = run[end:]
		}
	}
	return append(out, untiered...)
}

// DriverSubject reports the subject an edge's driver is about, when the edge
// makes a driver at all (a relationship type that carries one, its From end).
// AdmitEdges builds drivers with it, and the post-synthesis commit gate reads
// those drivers, so a ranker that asks it can never disagree with them.
func DriverSubject(edge ResolvedEdge) (contextfabric.SubjectRef, bool) {
	if !MakesDriver(edge.Name) {
		return contextfabric.SubjectRef{}, false
	}
	return edge.From, true
}

// MakesDriver reports whether an edge of this relationship type makes a
// driver, about its From end (DriverSubject).
func MakesDriver(relationship string) bool {
	_, _, _, relevant := relationMeaning(relationship)
	return relevant
}

// InterleaveByOrigin orders ranked edges for one budget that several origin
// subjects share: each origin in turn gives its next edge, origins in the
// given order, each origin's own edges in their ranked order. An origin with
// no edges left gives its turns to the others, so the total budget is
// unchanged. Edges whose origin is not listed follow, in ranked order.
//
// The id tie-break of SortEdgesByRelevance orders edges WITHIN one origin;
// across origins it would let the spelling of one origin's relationship ids
// decide whether another origin's edges fit the budget at all.
func InterleaveByOrigin(ranked []CandidateEdge, originOf map[string]string, origins []string) []CandidateEdge {
	queues := make(map[string][]CandidateEdge, len(origins))
	listed := make(map[string]bool, len(origins))
	order := make([]string, 0, len(origins))
	for _, origin := range origins {
		if !listed[origin] {
			listed[origin] = true
			order = append(order, origin)
		}
	}
	var unlisted []CandidateEdge
	for _, edge := range ranked {
		origin := originOf[edge.UUID]
		if !listed[origin] {
			unlisted = append(unlisted, edge)
			continue
		}
		queues[origin] = append(queues[origin], edge)
	}
	out := make([]CandidateEdge, 0, len(ranked))
	for remaining := len(ranked) - len(unlisted); remaining > 0; {
		for _, origin := range order {
			if queue := queues[origin]; len(queue) > 0 {
				out = append(out, queue[0])
				queues[origin] = queue[1:]
				remaining--
			}
		}
	}
	return append(out, unlisted...)
}

// DiscoveredCohort discovers a subjectless team/project cohort from a
// backend's first-hop search result nodes, when the interpreted question
// shape calls for one. Pure: only reads already-fetched nodes, no I/O of its
// own, so (unlike DiscoverContext's old second-hop machinery) it needed no
// change to stay shared. Ported from
// zepgraph.(*Adapter).discoveredCohort.
//
// Returns (cohort, authzDropped, kindScopedAuthzDropped, declaredKind, basis).
// declaredKind is the member kind THE FRAME DECLARED -- the served kind on a
// discovery, the REFUSED kind on member_kind_unservable, and empty where the
// frame declared none at all. It is returned rather than read back off the
// cohort precisely so a refusal is attributable: a refused turn has no cohort
// to read a kind from, and "which member kind did this question declare" is
// the question a refusal leaves open. It is never the value the cohort is
// built from -- see cohortKindFromFrame's own doc comment for that split.
//
// authzDropped
// (CHAOS-3888) counts every node this call excluded specifically because
// AuthorizedAttributes denied it -- distinct from (and counted independently
// of) the unauthorized-node, wrong-kind, or internal-bookkeeping exclusions
// the loop below also makes, none of which is an authorization event. This
// span is deliberately UNSCOPED by subject kind: the exact-name arm's source
// pool mixes repository/project/team nodes in one fetch
// (chaos4348ExactNameCandidates' exactNameKinds), so authzDropped is an
// aggregate "how much did authorization narrow this call's whole candidate
// pool" signal, unchanged since CHAOS-3888. Mirrors AdmitEdgesResult's own
// "return the dropped count as a plain value, let the I/O-boundary caller
// decide what to do with it" convention -- this function stays pure, no
// telemetry call of its own.
//
// kindScopedAuthzDropped (CHAOS-4577) counts the STRICT SUBSET of those same
// denials whose subject actually matches this call's requested cohort kind
// (and is not internal) -- i.e. it answers "how many of the things that
// were actually candidates for THIS cohort got denied", not "how much did
// authorization narrow the whole multi-kind exact-name pool". A caller that
// wants to know whether the whole cohort was denied by authorization (as
// opposed to a sibling-kind node being denied for an unrelated reason, or
// there genuinely being no matching subject at all) must use this value, not
// authzDropped -- codex round-1 P2, reproduced: a "which teams" cohort with
// zero teams but one unauthorized repository node previously reported
// authzDropped=1 even though no team was ever denied.
// poolTruncated reports that the CANDIDATE POOL handed to this call was
// already cut before assembly -- the backend's retrieval stopped short of the
// matches that exist, so a member this cohort does not carry may exist and
// simply never reached `nodes`. It is the caller's fact to supply because
// only the I/O boundary knows what its own queries dropped, and this function
// stays pure; the same split the authzDropped counters use.
//
// It is a SEPARATE input from `len(members) >= MaxCohortMembers` because the
// two are different losses that this function cannot tell apart from the node
// slice alone: the cap is this function trimming a pool it saw all of, and
// poolTruncated is the pool never having been whole. Deriving completeness
// from the retained length alone -- which is what this function did -- means a
// four-of-six pool below the cap reports Complete=true, Truncated=false, and a
// count served over it reads as a census. That is the discovery-level cap
// CHAOS-4733 ruled is carried on the COHORT's own Truncated (option (b) of its
// acceptance criteria: "a reader must read cohort.truncated, not assume a
// capped discovery always shows up as some group's truncated=true"), so it is
// carried here rather than re-derived downstream.
// population is how many DISTINCT, AUTHORIZED, kind-matching members the pool
// held, counted WITHOUT the render cap -- the number a `count` obligation is
// asking for, as opposed to `len(Members)`, which is how many the answer has
// room to carry.
//
// THE TWO WERE THE SAME NUMBER AND THAT IS THE DEFECT THIS CLOSES. The cap
// (discovery.Request.Options.MaxCohortMembers) is clamped from the RESPONSE
// ITEM BUDGET before retrieval runs -- every cohort member costs one item
// before a fact or driver is charged -- so it is sized for what the answer can
// RENDER, not for what exists. Counting inside the append loop and stopping at
// the cap therefore made the population unobservable by construction: an
// organization with 36 projects and a 14-item allowance could only ever report
// 14, and `Declared` (which exists to say how many were there to carry) was
// pinned to `Served`. Counting continues past the cap and only the APPEND
// stops, so the count is taken before the render clamp rather than after it.
//
// It is still bounded by what reached `nodes`: a pool the backend already cut
// reports `poolTruncated`, and the completeness this function derives from it
// is unchanged. This counter says "of the pool, this many matched", never "of
// the organization".
func DiscoveredCohort(principal storage.Principal, discovery contextfabric.GraphDiscoveryRequest, nodes []CandidateNode, poolTruncated bool, isInternal func(contextfabric.SubjectRef) bool) (*contextfabric.Cohort, int, int, contextfabric.SubjectKind, CohortKindBasis, int) {
	kind, declaredKind, basis := cohortKindFromFrame(discovery.Frame)
	if discovery.AnchorFactOnly {
		return nil, 0, 0, declaredKind, CohortKindAnchorFactOnly, 0
	}
	if basis != CohortKindFromFrameMemberKind {
		return nil, 0, 0, declaredKind, basis, 0
	}
	members := make([]contextfabric.CohortMember, 0)
	seen := make(map[string]struct{})
	authzDropped := 0
	kindScopedAuthzDropped := 0
	population := 0
	for _, node := range nodes {
		subject, subjectOK := NodeSubject(node)
		kindMatches := subjectOK && subject.Kind == kind && !isInternal(subject)
		if !AuthorizedAttributes(principal, discovery.Request.RequestedScope, node.Attributes) {
			authzDropped++
			if kindMatches {
				kindScopedAuthzDropped++
			}
			continue
		}
		if !kindMatches {
			continue
		}
		key := SubjectKey(subject)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		// COUNTED BEFORE THE CAP IS CONSULTED, and deduped by the same
		// `seen` set the members use, so a subject two arms both returned
		// counts once here exactly as it would once there.
		population++
		if len(members) >= discovery.Request.Options.MaxCohortMembers {
			// The cohort has all the members it can carry; keep walking the
			// pool so the remainder is still counted. `continue`, not
			// `break`: a `break` here is precisely what made the population
			// unobservable.
			continue
		}
		members = append(members, contextfabric.CohortMember{
			Subject: subject, Rank: len(members) + 1,
			InclusionReasons: []string{"Graph retrieval associated this subject with the requested organization-level condition."},
			EvidenceRefIDs:   EvidenceRefs(node.Attributes),
		})
	}
	if len(members) == 0 {
		return nil, authzDropped, kindScopedAuthzDropped, declaredKind, basis, population
	}
	// Either loss forbids a completeness claim, and both are the same claim
	// to a reader: members of this kind exist that this cohort does not
	// carry. Complete and Truncated stay mutually exclusive (the v1
	// validator refuses a cohort that is both -- see
	// validate_context_fabric_result.go's cohort bounds), so they are
	// derived from one condition rather than two.
	// DELIBERATELY STILL DERIVED FROM THE CAP, not from `population >
	// len(members)`, even though the population is now known here. The two
	// disagree on exactly one case -- a pool holding exactly
	// MaxCohortMembers matches, which the cap calls truncated and the
	// population calls complete -- and that is a completeness change, a
	// different claim from the count this change exists to make observable.
	// Tightening it belongs with its own before/after evidence rather than
	// riding along here, and the conservative reading loses nothing: it
	// over-discloses incompleteness, never under-discloses it.
	cappedAtCohortLimit := len(members) >= discovery.Request.Options.MaxCohortMembers
	membersMayBeMissing := cappedAtCohortLimit || poolTruncated
	return &contextfabric.Cohort{
		Kind: kind, Members: members, Exclusions: []contextfabric.CohortExclusion{},
		Rationale: "Subjects were discovered from the authorized Context Fabric graph using the user's open-ended cohort question.",
		Complete:  !membersMayBeMissing, Truncated: membersMayBeMissing,
	}, authzDropped, kindScopedAuthzDropped, declaredKind, basis, population
}

func edgeEpistemicStatus(edge ResolvedEdge) contextfabric.EpistemicStatus {
	value := contextfabric.EpistemicStatus(StringAttribute(edge.Attributes, "epistemic_status"))
	switch value {
	case contextfabric.EpistemicObserved, contextfabric.EpistemicSourceAsserted, contextfabric.EpistemicInferred, contextfabric.EpistemicDisputed, contextfabric.EpistemicSuperseded, contextfabric.EpistemicUnknown:
		return value
	default:
		return contextfabric.EpistemicUnknown
	}
}

func edgeValidTo(edge ResolvedEdge) *time.Time {
	if parsed := ParseOptionalTimePtr(edge.InvalidAt); parsed != nil {
		return parsed
	}
	return ParseOptionalTimePtr(edge.ExpiredAt)
}

func edgeFact(edge ResolvedEdge) string {
	if fact := strings.TrimSpace(edge.Fact); fact != "" {
		// CHAOS-12619: a stored fact names an end by its raw source id.
		return contextfabric.RepairRawEdgeFact(fact, edge.Name, edge.From, edge.To)
	}
	return "The graph associated the two subjects through " + strings.ToLower(edge.Name) + "."
}

// relationMeaning classifies a graph edge into a driver candidate's
// standing, category, and the FactKind the edge suggests is worth
// requesting from the canonical fact registry.
//
// Category is always "relationship" here, regardless of which edge type
// matched: every candidate this feeds into is
// Derivation: DerivationGraphAssociated by construction (see AdmitEdges) --
// a graph-discovered association, not a canonical-fact-backed observation.
// Before main's CHAOS-3755 closed driver-category vocabulary
// (contractsv1.ContextFabricDriverCategoryRequiresClaimedFact /
// validDriverCategory), the more descriptive per-edge-type strings this
// function originally returned ("dependency"/"pressure"/"signal", ported
// unmodified from the pre-CHAOS-3755 zepgraph.relationMeaning this package
// was extracted from) were harmless free text. Once Category started
// gating BOTH a closed-enum-membership check and a ClaimedFactID
// requirement, those exact strings became invalid category values --
// driver.Validate() rejects every candidate silently (see the
// `if err := driver.Validate(); err == nil` guard in AdmitEdges),
// degrading graph-derived driver discovery repo-wide for every backend
// that calls AdmitEdges. factKind is unaffected: it still differentiates
// by edge type and is used only to request that FactKind from the
// canonical fact registry (requirements[factKind]), which is a request,
// not a claim.
// relationMeaningTable is THE driver-admission table (AC-3779-2: this is
// the only edge-type -> standing/category/factKind mapping in the
// repository -- grep-verified during CHAOS-3779; a duplicate is a defect,
// because a rebase silently reintroduced the pre-H4 strings from a
// duplicated copy once already). It is also the AC-3779-9 producer
// cross-check: every key here MUST have a real projection producer,
// verified by TestEveryRecognizedRelationshipTypeHasAProducer in
// cmd/acr-projector.
//
// Before CHAOS-3779 this table recognized nine types
// (BLOCKS/BLOCKED_BY/REQUIRES/DEPENDS_ON/CAUSES/CONTRIBUTES_TO/PRESSURES/
// INDICATES/SYMPTOM_OF) but only BLOCKS had a producer -- the other eight
// were dead code (drift item D12), silently falling every one of those
// edge types to the default context standing forever, because nothing
// ever wrote them. CHAOS-3779 prunes the eight unproducable entries
// instead of inventing producers with no deterministic source (§19.5.3
// lists no source for CAUSES/CONTRIBUTES_TO/PRESSURES/INDICATES/
// SYMPTOM_OF, and REQUIRES/DEPENDS_ON are synonym spellings
// work_item_dependencies never emits).
//
// BLOCKED_BY specifically was checked for the inverse-direction hazard
// before pruning (review caution: dropping it would be an H4-shaped defect
// IF the read path ever surfaced a 'blocks' row under an inverted name when
// traversal reached it from the blocked side). It does not: edgesOfNode
// (falkorgraph/queries.go) reads propRelationType verbatim off the stored
// edge in BOTH directions of its UNION query, and toCandidateEdge is the
// only call site in the repository that ever constructs a
// CandidateEdge.Name from a graph-read edge (grep-verified) -- there is no
// direction-conditional rewriting anywhere. A 'blocks' row always surfaces
// as literal "BLOCKS", correctly oriented, regardless of which endpoint's
// traversal found it. See falkorgraph's
// TestDiscoverContextFromBlockedSideStillSurfacesBLOCKSNotAnInvertedName,
// which proves this end to end from the blocked side. A recognizer
// entry with no producer is a defect, not a placeholder -- see
// ContextFabricRelationshipType's doc comment for the closed vocabulary
// this table draws its keys from.
//
// PART_OF (the other CHAOS-3779 producer, work_items.parent_id hierarchy)
// is intentionally absent: it is structural (a work-item hierarchy fact),
// not itself a driver signal the way a blocker is, so it stays a plain
// graph-associated path relationship without a DriverJudgment -- exactly
// like BELONGS_TO_REPOSITORY, CORRELATED_WITH_INCIDENT, RELATED_TO,
// RELATES_TO, and DUPLICATES.
//
// factKind is also the fact kind a question names when it asks about this
// relationship (NamedByQuestion). With namedFrom empty, an edge of the type is
// named at either end of the origin; else only for an origin at its From end,
// of a namedFrom kind. drives says whether the relationship
// makes a driver at all. OWNED_BY_TEAM answers the identity a question asks for
// only as ownership, from a project or a repository (the owning team is part of
// their identity, as the repository identity fact's owning_teams table is); a
// work item's OWNED_BY_TEAM edge is a team attribution, not ownership
// (directread OwnedByKinds). A team is the To end of its ownership edges, so a
// team's identity question names none of them: its identity facts are scoped
// by its work-item attributions (fact_scope.go), which the ownership edges
// must not crowd out. It is never a driver, so it changes neither
// drivers nor the commit gate.
var relationMeaningTable = map[string]struct {
	standing  contextfabric.DriverStanding
	category  string
	factKind  contextfabric.FactKind
	drives    bool
	namedFrom []contextfabric.SubjectKind
}{
	"BLOCKS":        {contextfabric.DriverPrincipal, "relationship", contextfabric.FactBlockers, true, nil},
	"OWNED_BY_TEAM": {factKind: contextfabric.FactIdentity, namedFrom: []contextfabric.SubjectKind{contextfabric.SubjectProject, contextfabric.SubjectRepository}},
}

// RecognizedRelationshipTypes returns relationMeaningTable's keys -- see
// its doc comment. Exported for the AC-3779-9 cross-wiring test in
// cmd/acr-projector, which is the only caller today.
func RecognizedRelationshipTypes() []string {
	types := make([]string, 0, len(relationMeaningTable))
	for name := range relationMeaningTable {
		types = append(types, name)
	}
	sort.Strings(types)
	return types
}

func relationMeaning(name string) (contextfabric.DriverStanding, string, contextfabric.FactKind, bool) {
	entry, ok := relationMeaningTable[NormalizeRelation(name)]
	if !ok || !entry.drives {
		return contextfabric.DriverContext, "relationship", contextfabric.FactEvidence, false
	}
	return entry.standing, entry.category, entry.factKind, true
}

// NamedByQuestion reports whether a question that requires these fact kinds
// asks about an edge of this relationship type whose From end is of kind from,
// for an origin at the edge's From end (originAtFrom) or its To end: its
// relationMeaningTable fact kind is one of them and, when the entry names From
// kinds, the origin is the From end and from is one of them.
func NamedByQuestion(relationship string, from contextfabric.SubjectKind, originAtFrom bool, requirements []contextfabric.FactRequirement) bool {
	entry, ok := relationMeaningTable[NormalizeRelation(relationship)]
	if !ok || (len(entry.namedFrom) > 0 && (!originAtFrom || !slices.Contains(entry.namedFrom, from))) {
		return false
	}
	for _, requirement := range requirements {
		if requirement.Kind == entry.factKind {
			return true
		}
	}
	return false
}

func relationTitle(name, target string) string {
	return contextfabric.RelationTitleWords(NormalizeRelation(name)) + ": " + target
}
