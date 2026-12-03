package v1

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

func (s ContextFabricSubjectRef) Validate() error {
	return s.validate(contextFabricWriteBounds)
}

func (s ContextFabricSubjectRef) validate(bounds contextFabricBounds) error {
	if !bounds.additiveOK(validContextFabricSubjectKind(s.Kind), string(s.Kind)) || !stringLengthBetween(s.CanonicalID, 1, 256) || !stringLengthBetween(s.Label, 1, 512) {
		return fmt.Errorf("subject reference violates v1 bounds")
	}
	if strings.TrimSpace(s.CanonicalID) != s.CanonicalID || strings.TrimSpace(s.Label) != s.Label {
		return fmt.Errorf("subject reference must be trimmed")
	}
	return nil
}

func (c ContextFabricSubjectCandidate) Validate() error {
	return c.validate(contextFabricWriteBounds)
}

func (c ContextFabricSubjectCandidate) validateStored() error {
	return c.validate(contextFabricLegacyBounds)
}

func (c ContextFabricSubjectCandidate) validate(bounds contextFabricBounds) error {
	if !stringLengthBetween(c.ReceiptID, 8, 256) || !bounds.additiveOK(validResolutionState(c.State), string(c.State)) || c.Confidence < 0 || c.Confidence > 1 {
		return fmt.Errorf("subject candidate identity, state, or confidence violates v1 bounds")
	}
	if err := c.Subject.validate(bounds); err != nil {
		return fmt.Errorf("subject: %w", err)
	}
	if len(c.MatchedTerms) > bounds.matchedTerms || len(c.MatchReasons) < 1 || len(c.MatchReasons) > bounds.matchReasons || !uniqueTrimmedStrings(c.MatchedTerms, bounds.matchedTermLength) || !uniqueTrimmedStrings(c.MatchReasons, bounds.matchReasonLength) {
		return fmt.Errorf("subject candidate match metadata violates v1 bounds")
	}
	if utf8.RuneCountInString(c.Provider) > ContextFabricProviderMaxLength {
		return fmt.Errorf("subject candidate provider violates v1 bounds")
	}
	if !validMatchMechanisms(c.MatchMechanisms) {
		return fmt.Errorf("subject candidate match mechanisms violate v1 bounds")
	}
	if !optionalEvidenceRefs(c.EvidenceRefIDs, bounds.candidateEvidenceRefs) {
		return fmt.Errorf("subject candidate evidence references violate v1 bounds")
	}
	return nil
}

func (r ContextFabricSubjectResolution) Validate() error {
	return r.validate(contextFabricWriteBounds)
}

func (r ContextFabricSubjectResolution) validate(bounds contextFabricBounds) error {
	if r.Candidates == nil || r.Committed == nil || len(r.Candidates) > ContextFabricResolutionCandidatesMaxCount || len(r.Committed) > ContextFabricResolutionCommittedMaxCount {
		return fmt.Errorf("subject resolution arrays violate v1 bounds")
	}
	seenReceipts := make(map[string]struct{}, len(r.Candidates))
	for _, candidate := range r.Candidates {
		if err := candidate.validate(bounds); err != nil {
			return fmt.Errorf("candidates: %w", err)
		}
		if _, exists := seenReceipts[candidate.ReceiptID]; exists {
			return fmt.Errorf("candidate receipt IDs must be unique")
		}
		seenReceipts[candidate.ReceiptID] = struct{}{}
	}
	if !uniqueSubjectsWithin(r.Committed, bounds) {
		return fmt.Errorf("committed subjects must be valid and unique")
	}
	// CommitDecisionDigests (CHAOS-4087) is additive-optional: nil is
	// valid (a resolution engine that predates this field, or a resolution
	// with nothing committed) and is the ONLY way to omit it -- once
	// present, its own doc comment's "one entry per committed subject"
	// claim is a hard invariant engine.go's own stamping logic always
	// satisfies, so a mismatch here is a real defect, not a forward-compat
	// gap to tolerate.
	if r.CommitDecisionDigests != nil {
		if len(r.CommitDecisionDigests) != len(r.Committed) || len(r.CommitDecisionDigests) > 250 {
			return fmt.Errorf("commit decision digests must have exactly one entry per committed subject")
		}
		committedSet := make(map[string]struct{}, len(r.Committed))
		for _, subject := range r.Committed {
			committedSet[subjectKey(subject)] = struct{}{}
		}
		// seenDigestSubjects (codex R1 finding): the count-and-membership
		// checks above accept two digests for the SAME committed subject and
		// none for another, since neither check requires the digest subjects
		// to be DISTINCT. Combined with r.Committed's own uniqueSubjects
		// guarantee above, rejecting a repeat here plus the count match
		// above forces a true bijection -- every committed subject gets
		// EXACTLY one digest, never a silently-skipped one reading as
		// fail-closed-unrecorded because a duplicate consumed its slot.
		seenDigestSubjects := make(map[string]struct{}, len(r.CommitDecisionDigests))
		for _, digest := range r.CommitDecisionDigests {
			if err := digest.validate(bounds); err != nil {
				return fmt.Errorf("commit decision digests: %w", err)
			}
			key := subjectKey(digest.Subject)
			if _, ok := committedSet[key]; !ok {
				return fmt.Errorf("commit decision digest names a subject not in committed")
			}
			if _, ok := seenDigestSubjects[key]; ok {
				return fmt.Errorf("commit decision digest names the same committed subject more than once")
			}
			seenDigestSubjects[key] = struct{}{}
		}
	}
	if !stringLengthBetween(r.ClarificationPrompt, 0, 2000) || strings.TrimSpace(r.ClarificationPrompt) != r.ClarificationPrompt {
		return fmt.Errorf("clarification prompt violates v1 bounds")
	}
	if err := validateInactiveHints(r.InactiveHints, bounds); err != nil {
		return err
	}
	// PriorSubjectReceiptDispositions (CHAOS-3478/CHAOS-3813) is
	// additive-optional exactly like CommitDecisionDigests above: nil is
	// valid and the ONLY way to omit it. Once present, bounded to the same
	// 20-receipt cap validateStructureReceiptField already enforces on the
	// request side (a response can never echo more than the request could
	// have carried) and each entry must itself be well-formed.
	if r.PriorSubjectReceiptDispositions != nil {
		if len(r.PriorSubjectReceiptDispositions) > 20 {
			return fmt.Errorf("prior subject receipt dispositions exceed v1 bounds")
		}
		for _, entry := range r.PriorSubjectReceiptDispositions {
			if err := entry.Validate(); err != nil {
				return fmt.Errorf("prior subject receipt dispositions: %w", err)
			}
		}
	}
	return nil
}

// Validate enforces CHAOS-4087's own bounds on one commit-decision digest
// entry: a structurally valid Subject, a recognized (possibly empty, the
// fail-closed "unrecorded" reading) CommitGate, and an IdentityProven value
// that gate could actually have produced (codex R1 finding: an
// unconstrained bool let a statistical gate like lone_floor claim a proven
// identity, which a trusting consumer would misclassify).
func (d ContextFabricCommitDecisionDigest) Validate() error {
	return d.validate(contextFabricWriteBounds)
}

// validate skips the gate-to-identity and lookup-to-alias pairings for an
// added gate or lookup token, since those pairings are defined per known
// member; any recorded lookup still needs a commit gate.
func (d ContextFabricCommitDecisionDigest) validate(bounds contextFabricBounds) error {
	if err := d.Subject.validate(bounds); err != nil {
		return fmt.Errorf("subject: %w", err)
	}
	gateKnown := validCommitGate(d.CommitGate)
	if !bounds.additiveOK(gateKnown, d.CommitGate) {
		return fmt.Errorf("commit gate is not a recognized value")
	}
	if gateKnown && !validCommitDecisionDigestIdentityProven(d.CommitGate, d.IdentityProven) {
		return fmt.Errorf("identity proven is not consistent with the commit gate")
	}
	switch d.IdentityLookup {
	case "":
	case "complete", "incomplete", "graph_lag", "not_run_time_axis", "not_wired":
		if d.CommitGate == "" {
			return fmt.Errorf("identity lookup is recorded without a commit gate")
		}
		if d.AliasLookupComplete != (d.IdentityLookup == "complete") {
			return fmt.Errorf("alias lookup complete is not consistent with the identity lookup state")
		}
	default:
		if !bounds.additiveOK(false, d.IdentityLookup) {
			return fmt.Errorf("identity lookup is not a recognized value")
		}
		if d.CommitGate == "" {
			return fmt.Errorf("identity lookup is recorded without a commit gate")
		}
	}
	return nil
}

// Validate enforces the current contract bounds (write path).
func (c ContextFabricCohort) Validate() error {
	return c.validate(contextFabricWriteBounds)
}

// validateStored enforces the legacy bounds for an already-persisted row.
func (c ContextFabricCohort) validateStored() error {
	return c.validate(contextFabricLegacyBounds)
}

func (c ContextFabricCohort) validate(bounds contextFabricBounds) error {
	// Population is the members the caller may read, counted before the list
	// was cut: never negative, never below the members listed, and a lower
	// bound is a statement about a population that is there.
	if c.Population < 0 || (c.Population > 0 && c.Population < len(c.Members)) || (c.Population == 0 && c.PopulationLowerBound) {
		return fmt.Errorf("cohort population violates v1 bounds")
	}
	// The cohort kind is bounded by the closed subject-kind vocabulary and
	// nothing narrower.
	//
	// It used to also require team or project. That extra conjunct was
	// unreachable for the entire life of the code that fed it: the cohort
	// kind came from a keyword matcher over model prose that could only
	// return those two values, so no test, no rig run and no production
	// request ever reached the bound. It was not a considered restriction
	// that had been validated in the field; it was a restriction nothing
	// had ever tested.
	//
	// Meanwhile the published schemas -- context_fabric_common.v1's
	// $defs.Cohort.properties.kind, the answer projection's ProjectedCohort,
	// and the MCP request/response documents that embed both -- advertised
	// all fifteen kinds, and ContextFabricProjectedCohort.Validate already
	// accepted all fifteen. Three artifacts said fifteen and this one said
	// two, on the same axis.
	//
	// When retrieval stopped guessing and began carrying the kind the
	// question actually declared, the bound became reachable and a
	// repository question invalidated the whole result: an HTTP 500, not a
	// degraded answer. The published schema is the promise, so the promise
	// is what this now enforces.
	//
	// This widens what the contract can CARRY. It does not widen what
	// discovery can BUILD: the retrieval seam keeps its own deny-by-default
	// allow-list of kinds a discovery arm can actually serve, refusing the
	// rest by name rather than constructing a document this validator would
	// then reject. That seam is deliberately narrower than this bound and is
	// pinned by its own tests.
	if !bounds.additiveOK(validContextFabricSubjectKind(c.Kind), string(c.Kind)) || c.Members == nil || len(c.Members) > ContextFabricCohortMembersMaxCount || len(c.Exclusions) > ContextFabricCohortExclusionsMaxCount || !boundedText(c.Rationale, 1, 4000, bounds) || (c.Complete && c.Truncated) {
		return fmt.Errorf("cohort violates v1 bounds")
	}
	seen := make(map[string]struct{}, len(c.Members))
	lastRank := 0
	// attentionRanks (codex round-2 finding): RankCohort assigns AttentionRank
	// as a DENSE 1..N ranking over every member it ranks -- checked here,
	// across all members, since a per-member validate() call cannot see
	// its siblings.
	attentionRanks := make(map[int]struct{}, len(c.Members))
	rankedCount := 0
	for _, member := range c.Members {
		if err := member.validate(bounds); err != nil {
			return fmt.Errorf("members: %w", err)
		}
		if member.Subject.Kind != c.Kind || member.Rank <= lastRank {
			return fmt.Errorf("cohort member kind or rank is invalid")
		}
		key := subjectKey(member.Subject)
		if _, exists := seen[key]; exists {
			return fmt.Errorf("cohort members must be unique")
		}
		seen[key] = struct{}{}
		lastRank = member.Rank
		if member.RankingComputed {
			if _, exists := attentionRanks[member.AttentionRank]; exists {
				return fmt.Errorf("cohort member attention ranks must be unique")
			}
			attentionRanks[member.AttentionRank] = struct{}{}
			rankedCount++
		}
	}
	for rank := 1; rank <= rankedCount; rank++ {
		if _, ok := attentionRanks[rank]; !ok {
			return fmt.Errorf("cohort member attention ranks must be a dense 1..N sequence over every ranked member")
		}
	}
	// ScoreMeaning: required exactly when ranking ran (mirrors
	// cohortMemberOutcomeRequired's own "brand-new field, gated on its own
	// presence too" shape), and never set on an unranked cohort -- there is
	// nothing to state a meaning for.
	if rankedCount > 0 && (bounds.cohortScoreMeaningRequired || c.ScoreMeaning != "") {
		if !validContextFabricCohortScoreMeaning(c.ScoreMeaning) {
			return fmt.Errorf("cohort score meaning is not a recognized value")
		}
	}
	if rankedCount == 0 && c.ScoreMeaning != "" {
		return fmt.Errorf("cohort score meaning set without any ranked member")
	}
	// JudgmentMismatch states a mismatch between the requested
	// judgment and ScoreMeaning -- meaningless, and refused, without a
	// ScoreMeaning to mismatch against.
	if c.JudgmentMismatch && c.ScoreMeaning == "" {
		return fmt.Errorf("cohort judgment mismatch set without a score meaning")
	}
	// CHAOS-4636: the group axis must close over the member list above --
	// every named member exists.
	//
	// CHAOS-4733: the cohort-level booleans must be AT LEAST AS
	// CONSERVATIVE as the conjunction/disjunction over the groups, not
	// exactly equal to it. Equality was the original CHAOS-4636 rule, and
	// it was wrong: a discovery-level cap (the whole cohort truncated
	// BEFORE any group existed) is a fact no individual group's own
	// Total-vs-presented ratio can carry -- a freshly built group's Total
	// equals its member count, so Validate forbids it from claiming
	// Truncated=true -- which means an honest cohort-level Truncated=true
	// can legitimately have zero groups individually marked truncated. What
	// the groups still forbid is the cohort claiming LESS than they show:
	// Complete=true is refused unless every group is complete (a grouped
	// cohort whose Complete said something its groups did not is exactly
	// the group-blind read this slice exists to prevent), and Truncated
	// false is refused while any group is truncated.
	if len(c.Groups) > 0 {
		if len(c.Groups) > ContextFabricCohortGroupsMaxCount {
			return fmt.Errorf("cohort violates v1 bounds")
		}
		if err := validateCohortGroups(c.Groups, c.Members, bounds); err != nil {
			return fmt.Errorf("groups: %w", err)
		}
		groupComplete, groupTruncated := CohortCompletenessFromGroups(c.Groups)
		if c.Complete && !groupComplete {
			return fmt.Errorf("cohort claims complete=true but its groups do not (group-derived complete=%v)", groupComplete)
		}
		if groupTruncated && !c.Truncated {
			return fmt.Errorf("cohort claims truncated=false but a group is truncated (group-derived truncated=%v)", groupTruncated)
		}
	}
	for _, exclusion := range c.Exclusions {
		if err := exclusion.validate(bounds); err != nil {
			return fmt.Errorf("exclusions: %w", err)
		}
		if exclusion.Subject.Kind != c.Kind {
			return fmt.Errorf("cohort exclusion kind is invalid")
		}
		if _, exists := seen[subjectKey(exclusion.Subject)]; exists {
			return fmt.Errorf("cohort exclusion duplicates a member")
		}
	}
	return nil
}

// contextFabricBounds carries every numeric bound where the Go validator
// and the published JSON Schema disagreed historically.
//
// Two sets exist because investigation results are IMMUTABLE. The published
// schema is the wire-contract source of truth, so WRITES must enforce it or
// the service emits documents that violate its own contract. But a row
// written by an older, looser binary cannot be rewritten, so a read path
// enforcing the corrected bound would make that row permanently unreadable
// -- an API 500 and an MCP retrieval failure for data that was correct when
// it was written.
//
// So: strict at write and at model-output acceptance, lenient at every read
// of persisted data. The looseness cannot grow, because no NEW row can be
// created at a legacy size.
//
// Every NUMERIC field here corresponds to a schema bound that
// TestSchemaAndGoBoundsAgree checks, so this struct cannot quietly drift from
// the contract again. closedFindingKinds is the one non-numeric member: a
// vocabulary gate rather than a size, carried here because bounds is already
// the channel that distinguishes a write from a stored read, and adding a
// second leniency channel would leave two places to consult.
type contextFabricBounds struct {
	// closedFindingKinds enforces the driver-category vocabulary on
	// ContextFabricFinding.Kind. TRUE on writes, FALSE on stored reads
	// (codex round-12): the write path never enforced this, so a stored row
	// may legitimately carry an out-of-vocabulary kind, and those rows are
	// immutable -- tightening the read path would make real answers
	// permanently unreadable to fix a defect that only new writes can
	// introduce.
	closedFindingKinds bool
	// rawTextLength measures a bounded text field's length on the RAW value
	// rather than the trimmed one. TRUE on writes, FALSE on stored reads
	// (codex round-13 F2). Every bounded text field was measured after
	// TrimSpace, so a value padded past the schema maximum -- raw 130,
	// trimmed 128 -- validated while being schema-invalid.
	//
	// Reads stay on the trimmed basis because the pre-branch write validator
	// ALSO trimmed (merge-base 81ac259b, validate_context_fabric_result.go:181,
	// a form dating to cd9b338/CHAOS-3770), so padded rows were legally
	// writable for the whole life of these fields and may exist in immutable
	// storage. Rejecting them on read would break reading data the service
	// itself accepted.
	rawTextLength bool
	// planAuthorizedRenderKinds enforces CHAOS-4637's rule that every render
	// shape's kind is one the answer plan authorized. TRUE on writes, FALSE
	// on stored reads, and the asymmetry is the whole point.
	//
	// Investigation results are IMMUTABLE. A stored row cannot be rewritten
	// to satisfy a rule introduced after it was written, so a read path
	// enforcing this would make a previously valid answer permanently
	// unreadable -- an API 500 and an MCP retrieval failure for a row that
	// was correct when it was written. That is this file's own documented
	// invariant (see ValidateStored), and the first version of this check
	// broke it: it sat in the shared validate() and therefore ran on both
	// paths (codex round 3, P1).
	//
	// Writes stay strict, so the looseness cannot grow: no NEW result can be
	// persisted carrying a shape its plan does not authorize, which is the
	// property the rule exists for. Identical reasoning and identical shape
	// to closedFindingKinds above.
	planAuthorizedRenderKinds bool
	// openVocabularies admits an unknown token in an ADDITIVE output
	// vocabulary. FALSE on writes and on model output, which stay closed;
	// TRUE on reads of a served or stored result, so a client built before
	// the server added a member still reads the answer. Frozen vocabularies
	// ignore it.
	openVocabularies bool

	cohortInclusionReasons      int
	cohortInclusionReasonLength int
	narrativeCount              int
	narrativeLength             int
	coverageEntries             int
	matchedTerms                int
	matchedTermLength           int
	matchReasons                int
	matchReasonLength           int
	pathEvidenceRefs            int
	pathWhyRelevantLength       int
	factParameterValueLength    int
	judgmentLength              int
	deterministicAnswerLength   int
	nestedEvidenceRefs          int
	interpretationTerms         int
	candidateEvidenceRefs       int
	cohortExclusionReasonLength int
	memberEvidenceRefs          int
	// cohortMemberRankingBasis/-Length bound CHAOS-4398's new RankingBasis
	// field. Both bound sets share ONE value: RankingBasis is a brand-new
	// field with no legacy persisted rows to stay lenient for (unlike every
	// other pair above, which predates this bounds split).
	cohortMemberRankingBasis       int
	cohortMemberRankingBasisLength int
	// cohortMemberDrivers/-ThresholdLabels bound CHAOS-4398 PR2's new
	// Drivers field. cohortMemberDrivers is 5 (one per signal family, never
	// more); cohortMemberDriverThresholdLabels is 4 (investment_mix's own
	// maximum sub-label count -- the only family with any today).
	cohortMemberDrivers               int
	cohortMemberDriverThresholdLabels int
	// cohortMemberDriversRequired is true on the write path only: PR1
	// (RankingBasis, no Drivers) already shipped and persisted real rows,
	// so a row read back via validateStored must tolerate RankingBasis
	// naming a family with no matching Drivers entry -- Drivers is PR2's
	// own brand-new field, unlike RankingBasis, which had no prior shape
	// to stay lenient for. A freshly produced row (Validate(), write
	// bounds) has no such excuse: RankCohort always computes both
	// together, so the write path enforces the full correspondence +
	// Sum(WeightContributed)==Score invariant.
	cohortMemberDriversRequired bool
	// cohortMemberOutcomeRequired (CHAOS-4398 PR3) is the SAME write-only
	// split as cohortMemberDriversRequired above, for Outcome/
	// MissingSignals -- PR1/PR2-era persisted rows never had them.
	cohortMemberOutcomeRequired bool
	// cohortMemberMissingSignals bounds MissingSignals -- 5 (one per
	// signal family, never more), same one-value-for-both-bound-sets
	// reasoning as cohortMemberDrivers.
	cohortMemberMissingSignals int
	// cohortMemberDriverConcentrationRequired (CHAOS-4398 PR3, codex R1)
	// is the SAME write-only split as cohortMemberOutcomeRequired above:
	// PR2 already shipped and persisted real investment_mix driver rows
	// before Concentration/ConcentrationMethod existed, so a row read back
	// via validateStored must tolerate an investment_mix driver with
	// neither field. A freshly produced row (Validate(), write bounds) has
	// no such excuse -- investmentMixSignal always sets both together.
	cohortMemberDriverConcentrationRequired bool
	// completenessRequired (CHAOS-4413) is the SAME write-only split as
	// cohortMemberOutcomeRequired above: Completeness is a brand-new field,
	// so every row persisted before this PR carries its zero value. A
	// freshly produced row (Validate(), write bounds) has no such excuse --
	// the engine always stamps it before Validate runs.
	completenessRequired bool
	// cohortScoreMeaningRequired (CHAOS-5774) is the SAME write-only split
	// as cohortMemberOutcomeRequired above: ScoreMeaning is a brand-new
	// field, so a row persisted before it existed carries its zero value.
	// A freshly produced row (Validate(), write bounds) has no such
	// excuse -- RankCohort always stamps it before Validate runs.
	cohortScoreMeaningRequired bool
}

// contextFabricRelationshipPathMaxNodes is the Go-enforced ceiling on path
// length. The published schema advertised 64 while Go rejected anything
// above this, so the contract promised what the service refused; the schema
// moved to this number rather than the reverse, because nothing the service
// actually produces changes -- the contract simply becomes honest.
const contextFabricRelationshipPathMaxNodes = 51

// contextFabricWriteBounds matches the published JSON Schema exactly.
var contextFabricWriteBounds = contextFabricBounds{
	closedFindingKinds:                      true,
	rawTextLength:                           true,
	planAuthorizedRenderKinds:               true,
	cohortInclusionReasons:                  32,
	cohortInclusionReasonLength:             1000,
	narrativeCount:                          ContextFabricLimitationsMaxCount,
	narrativeLength:                         ContextFabricLimitationMaxLength,
	coverageEntries:                         ContextFabricCoverageEntriesMaxCount,
	matchedTerms:                            32,
	matchedTermLength:                       512,
	matchReasons:                            32,
	matchReasonLength:                       1000,
	pathEvidenceRefs:                        200,
	pathWhyRelevantLength:                   2000,
	factParameterValueLength:                ContextFabricFactRequirementParameterValueMaxLength,
	judgmentLength:                          ContextFabricDirectJudgmentMaxLength,
	deterministicAnswerLength:               ContextFabricDeterministicAnswerMaxLength,
	nestedEvidenceRefs:                      ContextFabricNestedEvidenceRefIDsMaxCount,
	interpretationTerms:                     ContextFabricSubjectTermsMaxCount,
	candidateEvidenceRefs:                   100,
	cohortExclusionReasonLength:             1000,
	memberEvidenceRefs:                      100,
	cohortMemberRankingBasis:                16,
	cohortMemberRankingBasisLength:          128,
	cohortMemberDrivers:                     5,
	cohortMemberDriverThresholdLabels:       4,
	cohortMemberDriversRequired:             true,
	cohortMemberOutcomeRequired:             true,
	cohortMemberMissingSignals:              5,
	cohortMemberDriverConcentrationRequired: true,
	completenessRequired:                    true,
	cohortScoreMeaningRequired:              true,
}

// contextFabricLegacyBounds is what the Go validator alone used to accept.
// It exists ONLY so already-persisted rows stay readable.
var contextFabricLegacyBounds = contextFabricBounds{
	closedFindingKinds:                false,
	rawTextLength:                     false,
	planAuthorizedRenderKinds:         false,
	openVocabularies:                  true,
	cohortInclusionReasons:            50,
	cohortInclusionReasonLength:       1024,
	narrativeCount:                    250,
	narrativeLength:                   4000,
	coverageEntries:                   250,
	matchedTerms:                      100,
	matchedTermLength:                 512,
	matchReasons:                      100,
	matchReasonLength:                 1024,
	pathEvidenceRefs:                  500,
	pathWhyRelevantLength:             4000,
	factParameterValueLength:          1024,
	judgmentLength:                    8000,
	deterministicAnswerLength:         16000,
	nestedEvidenceRefs:                ContextFabricEvidenceRefIDsMaxCount,
	interpretationTerms:               100,
	candidateEvidenceRefs:             500,
	cohortExclusionReasonLength:       2000,
	memberEvidenceRefs:                500,
	cohortMemberRankingBasis:          16,
	cohortMemberRankingBasisLength:    128,
	cohortMemberDrivers:               5,
	cohortMemberDriverThresholdLabels: 4,
	cohortMemberDriversRequired:       false,
	cohortMemberOutcomeRequired:       false,
	cohortMemberMissingSignals:        5,
}

// Validate enforces the CURRENT contract bounds. This is the write path and
// the path every freshly produced result takes.
func (m ContextFabricCohortMember) Validate() error {
	return m.validate(contextFabricWriteBounds)
}

// validateStored enforces the LEGACY bounds, for revalidating a row that
// was already persisted. See the bounds block above for why the read path
// deliberately accepts more than the write path.
func (m ContextFabricCohortMember) validateStored() error {
	return m.validate(contextFabricLegacyBounds)
}

func (m ContextFabricCohortMember) validate(bounds contextFabricBounds) error {
	if err := m.Subject.validate(bounds); err != nil {
		return fmt.Errorf("subject: %w", err)
	}
	if m.Rank < 1 || len(m.InclusionReasons) < 1 || len(m.InclusionReasons) > bounds.cohortInclusionReasons || !uniqueTrimmedStrings(m.InclusionReasons, bounds.cohortInclusionReasonLength) || !optionalEvidenceRefs(m.EvidenceRefIDs, bounds.memberEvidenceRefs) {
		return fmt.Errorf("cohort member violates v1 bounds")
	}
	// RankingComputed is the explicit disambiguator (subject-model-and-
	// cohort-answers.md §4): false means ranking has not run, and every
	// other ranking field must then be absent/zero -- a Score/AttentionRank/
	// DataCompleteness present without RankingComputed would be exactly the
	// "was this really scored, or does it just look like it" ambiguity a
	// bare omitempty float64 could never resolve. True means all three are
	// REQUIRED together; RankingBasis alone may still be empty (zero
	// available signal families -- "nothing contributed", not a producer
	// bug).
	if !m.RankingComputed {
		if m.Score != nil || m.AttentionRank != 0 || m.DataCompleteness != "" || len(m.RankingBasis) > 0 || len(m.Drivers) > 0 || m.Outcome != "" || len(m.MissingSignals) > 0 {
			return fmt.Errorf("cohort member ranking fields set without ranking_computed")
		}
		return nil
	}
	// Score may be nil: the design's own zero-signal-family exception
	// (subject-model-and-cohort-answers.md §5b) -- an empty weight
	// denominator cannot be honestly turned into a number, and scoring it
	// 0 would render the least-observed member as the healthiest. A
	// present Score must still be a FINITE value in [0,100] -- codex
	// review: `< 0`/`> 100` alone both evaluate false for NaN, which would
	// otherwise pass through unrejected.
	if m.Score != nil && (math.IsNaN(*m.Score) || math.IsInf(*m.Score, 0) || *m.Score < 0 || *m.Score > 100) {
		return fmt.Errorf("cohort member score violates v1 bounds")
	}
	if m.AttentionRank < 1 {
		return fmt.Errorf("cohort member attention rank violates v1 bounds")
	}
	if !validContextFabricCohortDataCompleteness(m.DataCompleteness) || m.DataCompleteness == "" {
		return fmt.Errorf("cohort member data completeness is not a recognized value")
	}
	if m.Score == nil && (len(m.RankingBasis) > 0 || len(m.Drivers) > 0) {
		return fmt.Errorf("cohort member nil score must be paired with an empty ranking basis and no drivers")
	}
	// Outcome/MissingSignals (CHAOS-4398 PR3, design doc §8) are REQUIRED
	// whenever RankingComputed on the WRITE path -- a PR1/PR2-era
	// persisted row (Outcome never existed yet) must stay readable on the
	// legacy path, the SAME cohortMemberDriversRequired-style split
	// Drivers already uses; gated on Outcome's own presence too, so a
	// PR3-written row re-validated via the legacy path is still checked
	// fully (it was written under the strict rule, so it always passes).
	if bounds.cohortMemberOutcomeRequired || m.Outcome != "" {
		if !validContextFabricCohortMemberOutcome(m.Outcome) || m.Outcome == "" {
			return fmt.Errorf("cohort member outcome is not a recognized value")
		}
		// Score is present iff Outcome is qualified/provisional, nil iff
		// insufficient_evidence/not_applicable -- Outcome is the field a
		// consumer reads to know WHY a member has no Score, not
		// DataCompleteness (a pure data-availability measure, independent
		// of Outcome: a degraded-completeness member CAN still be
		// qualified/provisional with a real Score, e.g. investment_mix +
		// health alone clears the threshold with only 2 of 5 families).
		scoredOutcome := m.Outcome == ContextFabricCohortOutcomeQualified || m.Outcome == ContextFabricCohortOutcomeProvisional
		if (m.Score != nil) != scoredOutcome {
			return fmt.Errorf("cohort member score presence does not match outcome")
		}
		// MissingSignals is empty iff Outcome is qualified (nothing
		// missing); non-empty for every other Outcome (qualification
		// requires ALL 5 families, so anything short of qualified has left
		// at least one out).
		if (len(m.MissingSignals) == 0) != (m.Outcome == ContextFabricCohortOutcomeQualified) {
			return fmt.Errorf("cohort member missing_signals presence does not match outcome")
		}
	}
	if len(m.MissingSignals) > bounds.cohortMemberMissingSignals || !uniqueTrimmedStrings(m.MissingSignals, bounds.cohortMemberRankingBasisLength) {
		return fmt.Errorf("cohort member missing signals violate v1 bounds")
	}
	for _, entry := range m.MissingSignals {
		if _, isFamily := contextFabricCohortMemberDriverWeights[entry]; !isFamily {
			return fmt.Errorf("cohort member missing signal is not a recognized family name")
		}
	}
	if len(m.RankingBasis) > bounds.cohortMemberRankingBasis || !uniqueTrimmedStrings(m.RankingBasis, bounds.cohortMemberRankingBasisLength) {
		return fmt.Errorf("cohort member ranking basis violates v1 bounds")
	}
	for _, entry := range m.RankingBasis {
		if !validContextFabricCohortRankingBasisLabel(entry) {
			return fmt.Errorf("cohort member ranking basis is not a recognized closed-vocabulary value")
		}
	}
	if err := m.validateDrivers(bounds); err != nil {
		return err
	}
	return nil
}

// validateDrivers enforces CHAOS-4398 PR2's traceability invariant: Drivers
// is present iff RankingComputed && Score != nil (the nil-Score case is
// already forced empty above), one entry per available signal family with
// NO duplicates, its signal set is EXACTLY the family-name subset of
// RankingBasis (never a driver for a family RankingBasis never named, never
// a RankingBasis family with no matching driver), and -- the whole point --
// Sum(WeightContributed) reconstructs *Score to within float64 rounding.
// This is what makes "no narration a human can't trace to a number" an
// enforced contract property, not a convention.
func (m ContextFabricCohortMember) validateDrivers(bounds contextFabricBounds) error {
	// A PR1-era persisted row (RankingBasis populated, Drivers never
	// existed yet) must stay readable on the legacy path -- see
	// contextFabricBounds.cohortMemberDriversRequired's own doc comment.
	// Nothing further to check: there is nothing present to be internally
	// inconsistent. Gated on Score alone (codex R1 finding 1), not on
	// RankingBasis being non-empty: RankCohort's own construction makes
	// Score!=nil and a non-empty RankingBasis the SAME condition (both
	// derive from "at least one signal family was available"), but the
	// write-path check must not rely on a caller reproducing that
	// coincidence -- a member with a finite Score and an (incorrectly)
	// empty RankingBasis must still be rejected for missing Drivers.
	if len(m.Drivers) == 0 {
		if bounds.cohortMemberDriversRequired && m.Score != nil {
			return fmt.Errorf("cohort member has a score but no drivers")
		}
		return nil
	}
	if len(m.Drivers) > bounds.cohortMemberDrivers {
		return fmt.Errorf("cohort member drivers violate v1 bounds")
	}
	// basisFamilies/basisSubLabels split RankingBasis into its two entry
	// shapes: bare family names (e.g. "health.compounding_risk") and
	// investment_mix's own threshold sub-labels (e.g.
	// "investment_mix.reactive_share_high") -- codex R1 finding 3 found
	// the sub-label half was never cross-checked at all.
	basisFamilies := make(map[string]struct{}, len(m.RankingBasis))
	basisSubLabels := make(map[string]struct{}, len(m.RankingBasis))
	for _, entry := range m.RankingBasis {
		if _, isFamily := contextFabricCohortMemberDriverWeights[entry]; isFamily {
			basisFamilies[entry] = struct{}{}
		} else {
			basisSubLabels[entry] = struct{}{}
		}
	}

	seenSignals := make(map[string]struct{}, len(m.Drivers))
	var availableWeight float64
	for _, driver := range m.Drivers {
		if err := driver.validate(bounds); err != nil {
			return fmt.Errorf("cohort member drivers: %w", err)
		}
		if _, dup := seenSignals[driver.Signal]; dup {
			return fmt.Errorf("cohort member drivers must not repeat a signal family")
		}
		seenSignals[driver.Signal] = struct{}{}
		if _, inBasis := basisFamilies[driver.Signal]; !inBasis {
			return fmt.Errorf("cohort member driver names a signal family not present in ranking_basis")
		}
		// Codex R1 finding 4: only investment_mix's mix-shift sub-signal
		// makes a real prior-window comparison
		// (cohort_ranking.go's investmentMixSignal) -- every other family
		// always reads a single point in time.
		if driver.Window == ContextFabricCohortMemberDriverWindowCurrentVsPrior && driver.Signal != investmentMixSignalName {
			return fmt.Errorf("cohort member driver window current_vs_prior is only valid for investment_mix")
		}
		availableWeight += driver.Weight
	}
	// Present-but-partial Drivers (some basis families covered, others
	// not) is never valid, on EITHER path -- unlike total absence, this
	// shape could only come from a genuinely broken producer, never a
	// pre-PR2 row (which has none at all).
	for family := range basisFamilies {
		if _, hasDriver := seenSignals[family]; !hasDriver {
			return fmt.Errorf("cohort member ranking_basis names a signal family with no matching driver")
		}
	}

	// Second pass (needs availableWeight from the first): codex R1 finding
	// 2 -- checking only the AGGREGATE Sum(WeightContributed)==Score lets
	// compensating errors through (e.g. Value=0 with a nonzero
	// WeightContributed, offset by another driver's own error). Each
	// driver's WeightContributed must equal what scoreMember's formula
	// actually computes for it: 100*Weight*Value/availableWeight.
	claimedSubLabels := make(map[string]struct{}, len(m.RankingBasis))
	var weightContributedSum float64
	for _, driver := range m.Drivers {
		if availableWeight > 0 {
			expected := 100 * driver.Weight * driver.Value / availableWeight
			if math.Abs(driver.WeightContributed-expected) > 1e-6 {
				return fmt.Errorf("cohort member driver weight_contributed does not match its formula value")
			}
		}
		// Codex R3 finding 3: investmentMixSignal's Value is BY
		// CONSTRUCTION the sum of exactly the sub-weights of whichever
		// ThresholdLabels fired -- a driver claiming a label without the
		// matching contribution in Value (or vice versa) is fabricated.
		// Codex R3 finding 1: mix_shift_* is mutually exclusive (at most
		// one fires) and REQUIRES Window==current_vs_prior when present
		// (the reverse is not required: a prior-window comparison can
		// legitimately find no shift worth a label).
		var subWeightSum float64
		var mixShiftLabels int
		for _, label := range driver.ThresholdLabels {
			if _, claimed := basisSubLabels[label]; !claimed {
				return fmt.Errorf("cohort member driver threshold label is not present in ranking_basis")
			}
			claimedSubLabels[label] = struct{}{}
			subWeightSum += contextFabricInvestmentMixSubWeights[label]
			if _, isMixShift := contextFabricMixShiftLabels[label]; isMixShift {
				mixShiftLabels++
			}
		}
		if mixShiftLabels > 1 {
			return fmt.Errorf("cohort member driver claims more than one mutually-exclusive mix_shift label")
		}
		if mixShiftLabels == 1 && driver.Window != ContextFabricCohortMemberDriverWindowCurrentVsPrior {
			return fmt.Errorf("cohort member driver claims a mix_shift label without window current_vs_prior")
		}
		if driver.Signal == investmentMixSignalName && math.Abs(driver.Value-subWeightSum) > 1e-6 {
			return fmt.Errorf("cohort member driver value does not match the sum of its claimed threshold labels")
		}
		weightContributedSum += driver.WeightContributed
	}
	for label := range basisSubLabels {
		if _, claimed := claimedSubLabels[label]; !claimed {
			return fmt.Errorf("cohort member ranking_basis names a threshold label no driver claims")
		}
	}

	if m.Score != nil && math.Abs(weightContributedSum-*m.Score) > 1e-6 {
		return fmt.Errorf("cohort member drivers do not sum to score")
	}

	// Codex R3 finding 4: DataCompleteness must agree with how many
	// families actually contributed a driver -- mirrors scoreMember's own
	// switch (cohort_ranking.go): complete iff all 5, degraded iff <=2,
	// partial otherwise. Write-path only (bounds.cohortMemberDriversRequired):
	// a PR1-era row's DataCompleteness reflects its own RankingBasis
	// family count from before Drivers existed, which this len(m.Drivers)
	// check cannot see on the legacy read path.
	if bounds.cohortMemberDriversRequired {
		var want ContextFabricCohortDataCompleteness
		switch {
		case len(m.Drivers) == len(contextFabricCohortMemberDriverWeights):
			want = ContextFabricCohortDataComplete
		case len(m.Drivers) <= 2:
			want = ContextFabricCohortDataDegraded
		default:
			want = ContextFabricCohortDataPartial
		}
		if m.DataCompleteness != want {
			return fmt.Errorf("cohort member data_completeness does not match its driver count")
		}
	}
	return nil
}

// investmentMixSignalName mirrors internal/contextfabric/cohort_ranking.go's
// RankingSignalInvestmentMix constant (same cross-package literal-mirroring
// discipline as contextFabricCohortMemberDriverWeights above) -- the only
// signal whose driver may legally claim Window ==
// ContextFabricCohortMemberDriverWindowCurrentVsPrior.
const investmentMixSignalName = "investment_mix"

// Validate enforces the current contract bounds (write path) for one
// cohort member driver.
func (d ContextFabricCohortMemberDriver) Validate() error {
	return d.validate(contextFabricWriteBounds)
}

func (d ContextFabricCohortMemberDriver) validate(bounds contextFabricBounds) error {
	expectedWeight, knownSignal := contextFabricCohortMemberDriverWeights[d.Signal]
	if !knownSignal {
		return fmt.Errorf("cohort member driver signal is not a recognized closed-vocabulary value")
	}
	if d.Weight != expectedWeight {
		return fmt.Errorf("cohort member driver weight does not match its signal's formula weight")
	}
	if math.IsNaN(d.Value) || math.IsInf(d.Value, 0) || d.Value < 0 || d.Value > 1 {
		return fmt.Errorf("cohort member driver value violates v1 bounds")
	}
	if math.IsNaN(d.WeightContributed) || math.IsInf(d.WeightContributed, 0) || d.WeightContributed < 0 {
		return fmt.Errorf("cohort member driver weight_contributed violates v1 bounds")
	}
	if !validContextFabricCohortMemberDriverWindow(d.Window) {
		return fmt.Errorf("cohort member driver window is not a recognized value")
	}
	if len(d.ThresholdLabels) > bounds.cohortMemberDriverThresholdLabels || !uniqueTrimmedStrings(d.ThresholdLabels, bounds.cohortMemberRankingBasisLength) {
		return fmt.Errorf("cohort member driver threshold labels violate v1 bounds")
	}
	for _, label := range d.ThresholdLabels {
		if !validContextFabricCohortRankingBasisLabel(label) || !strings.HasPrefix(label, d.Signal+".") {
			return fmt.Errorf("cohort member driver threshold label is not a recognized value for its signal")
		}
	}
	// Concentration/ConcentrationMethod (CHAOS-4398 PR3) are present iff
	// Signal is investment_mix -- every other family never computes a
	// concentration measure. investmentMixSignal always sets both together
	// whenever the family is available (cohort_ranking.go), so a driver
	// entry (which only exists when its family WAS available) always
	// carries both for investment_mix, never one without the other.
	if d.Signal == investmentMixSignalName {
		if d.Concentration == nil {
			if bounds.cohortMemberDriverConcentrationRequired {
				return fmt.Errorf("cohort member investment_mix driver is missing concentration")
			}
		} else {
			if math.IsNaN(*d.Concentration) || math.IsInf(*d.Concentration, 0) || *d.Concentration < 0 || *d.Concentration > 1 {
				return fmt.Errorf("cohort member driver concentration violates v1 bounds")
			}
			if !validContextFabricCohortMemberDriverConcentrationMethod(d.ConcentrationMethod) {
				return fmt.Errorf("cohort member driver concentration_method is not a recognized value")
			}
		}
		if d.Concentration == nil && d.ConcentrationMethod != "" {
			return fmt.Errorf("cohort member driver concentration_method requires concentration")
		}
		if bounds.cohortMemberDriverConcentrationRequired && d.ConcentrationMethod == "" {
			return fmt.Errorf("cohort member investment_mix driver is missing concentration_method")
		}
	} else if d.Concentration != nil || d.ConcentrationMethod != "" {
		return fmt.Errorf("cohort member driver concentration is only valid for investment_mix")
	}
	// SourceClaimedFactIDs (CHAOS-4398 PR3b): shape-only here (bounds +
	// uniqueness). NEVER required unconditionally -- team-lead ruling:
	// "minting follows citation, not ranking", so a driver RankCohort
	// ranked but narrateCohortDriverJudgments never cited legitimately has
	// no SourceClaimedFactIDs at all (empty is a normal, valid shape, not
	// a legacy-only allowance). Present-if-cited is enforced the OTHER
	// direction instead: whenever a judgment resolves ClaimedFactIDs to a
	// driver's SourceClaimedFactIDs, validateCohortDriverClaimedFacts
	// (validate_context_fabric_helpers.go, called once from
	// validateAgainstSchemaVersion after the claimed-facts map is built)
	// requires that id to resolve to a ClaimedFact of the matching
	// FactKind -- the cross-reference half this per-driver method has no
	// access to (it needs r.ClaimedFacts).
	if len(d.SourceClaimedFactIDs) > ContextFabricDriverClaimedFactIDsMaxCount || !uniqueTrimmedStrings(d.SourceClaimedFactIDs, ContextFabricIdentifierRefMaxLength) {
		return fmt.Errorf("cohort member driver source_claimed_fact_ids violates v1 bounds")
	}
	return nil
}

func (e ContextFabricCohortExclusion) Validate() error {
	return e.validate(contextFabricWriteBounds)
}

func (e ContextFabricCohortExclusion) validate(bounds contextFabricBounds) error {
	if err := e.Subject.validate(bounds); err != nil {
		return fmt.Errorf("subject: %w", err)
	}
	if !boundedText(e.Reason, 1, bounds.cohortExclusionReasonLength, bounds) {
		return fmt.Errorf("cohort exclusion reason violates v1 bounds")
	}
	return nil
}

func (p ContextFabricRelationshipPath) Validate() error {
	return p.validate(contextFabricWriteBounds)
}

func (p ContextFabricRelationshipPath) validateStored() error {
	return p.validate(contextFabricLegacyBounds)
}

func (p ContextFabricRelationshipPath) validate(bounds contextFabricBounds) error {
	if !stringLengthBetween(p.PathID, 8, 256) || len(p.Nodes) < 2 || len(p.Nodes) > contextFabricRelationshipPathMaxNodes || len(p.Edges) != len(p.Nodes)-1 || !boundedText(p.WhyRelevant, 1, bounds.pathWhyRelevantLength, bounds) || !boundedEvidenceRefs(p.EvidenceRefIDs, bounds.pathEvidenceRefs, false) {
		return fmt.Errorf("relationship path violates v1 bounds")
	}
	if !uniqueSubjectsWithin(p.Nodes, bounds) {
		return fmt.Errorf("relationship path nodes must be valid and unique")
	}
	for index, edge := range p.Edges {
		if err := edge.validate(bounds); err != nil {
			return fmt.Errorf("edges: %w", err)
		}
		if edge.From != p.Nodes[index] || edge.To != p.Nodes[index+1] {
			return fmt.Errorf("relationship path edge continuity is invalid")
		}
	}
	return nil
}

func (e ContextFabricRelationshipEdge) Validate() error {
	return e.validate(contextFabricWriteBounds)
}

func (e ContextFabricRelationshipEdge) validate(bounds contextFabricBounds) error {
	if !bounds.additiveOK(validDerivationMethod(e.Derivation), string(e.Derivation)) || !bounds.additiveOK(validEpistemicStatus(e.EpistemicStatus), string(e.EpistemicStatus)) || !boundedEvidenceRefs(e.EvidenceRefIDs, bounds.memberEvidenceRefs, false) {
		return fmt.Errorf("relationship edge violates v1 bounds")
	}
	if !bounds.additiveOK(validContextFabricRelationshipType(e.Type), string(e.Type)) {
		return fmt.Errorf("%w: %q", ErrContextFabricUnknownRelationshipType, e.Type)
	}
	if err := e.From.validate(bounds); err != nil {
		return fmt.Errorf("from: %w", err)
	}
	if err := e.To.validate(bounds); err != nil {
		return fmt.Errorf("to: %w", err)
	}
	if err := validateTimeRange(e.ObservedAt, e.ValidFrom, e.ValidTo); err != nil {
		return err
	}
	return nil
}

func (d ContextFabricDriverJudgment) Validate() error {
	return d.validate(contextFabricWriteBounds)
}

func (d ContextFabricDriverJudgment) validate(bounds contextFabricBounds) error {
	if !stringLengthBetween(d.DriverID, ContextFabricModelMintedIDMinLength, ContextFabricModelMintedIDMaxLength) || !bounds.additiveOK(validDriverStanding(d.Standing), string(d.Standing)) || !bounds.additiveOK(validDriverCategory(ContextFabricDriverCategory(d.Category)), d.Category) || !boundedText(d.Title, 1, ContextFabricDriverTitleMaxLength, bounds) || !boundedText(d.Summary, 1, ContextFabricDriverSummaryMaxLength, bounds) || !bounds.additiveOK(validDerivationMethod(d.Derivation), string(d.Derivation)) || !bounds.additiveOK(validEpistemicStatus(d.EpistemicStatus), string(d.EpistemicStatus)) || d.Confidence < 0 || d.Confidence > 1 || !stringLengthBetween(d.Qualification, 0, ContextFabricDriverQualificationMaxLength) {
		return fmt.Errorf("driver judgment violates v1 bounds")
	}
	if d.Rank < 0 || d.Rank > ContextFabricDriverRankMaxValue {
		return fmt.Errorf("driver rank violates v1 bounds")
	}
	if d.SourceState != "" && !bounds.additiveOK(validSourceState(d.SourceState), string(d.SourceState)) {
		return fmt.Errorf("driver source state is not a member of the closed vocabulary")
	}
	if !stringLengthBetween(d.SourceStateNote, 0, ContextFabricDriverSourceStateNoteMaxLength) {
		return fmt.Errorf("driver source state note violates v1 bounds")
	}
	if len(d.AffectedSubjects) < ContextFabricDriverAffectedSubjectsMinCount || len(d.AffectedSubjects) > ContextFabricDriverAffectedSubjectsMaxCount || !uniqueSubjectsWithin(d.AffectedSubjects, bounds) || len(d.PathIDs) > ContextFabricDriverPathIDsMaxCount || !uniqueTrimmedStrings(d.PathIDs, ContextFabricIdentifierRefMaxLength) || !boundedEvidenceRefs(d.EvidenceRefIDs, bounds.nestedEvidenceRefs, true) {
		return fmt.Errorf("driver subject, path, or evidence references violate v1 bounds")
	}
	if len(d.ClaimedFactIDs) > ContextFabricDriverClaimedFactIDsMaxCount || !uniqueTrimmedStrings(d.ClaimedFactIDs, ContextFabricIdentifierRefMaxLength) {
		return fmt.Errorf("driver claimed fact references violate v1 bounds")
	}
	if d.Standing != ContextFabricDriverWithheld && len(d.PathIDs) == 0 && len(d.EvidenceRefIDs) == 0 {
		return fmt.Errorf("non-withheld driver lacks evidence closure")
	}
	// Category->FactKind closure is a stronger requirement than plain
	// evidence closure above: a driver whose Category names a
	// canonical-fact-shaped judgment (see
	// ContextFabricDriverCategoryRequiresClaimedFact) must cite a
	// ClaimedFactID even if it is withheld or already has evidence/path
	// references -- an evidence ref proves something was cited, not that
	// the cited value agrees with the canonical fact. Full cross-reference
	// (does the ID resolve, does its Kind match) happens at the result
	// level in validateDrivers, where the ClaimedFacts list is available;
	// this only enforces structural presence.
	if _, required := ContextFabricDriverCategoryRequiresClaimedFact(ContextFabricDriverCategory(d.Category)); required && len(d.ClaimedFactIDs) == 0 {
		return fmt.Errorf("driver category %q requires a claimed fact for value-level closure", d.Category)
	}
	if d.Standing == ContextFabricDriverWithheld && strings.TrimSpace(d.Qualification) == "" {
		return fmt.Errorf("withheld driver requires a qualification")
	}
	return nil
}

func (f ContextFabricFinding) Validate() error {
	return f.validate(contextFabricWriteBounds)
}

func (f ContextFabricFinding) validate(bounds contextFabricBounds) error {
	if !stringLengthBetween(f.FindingID, ContextFabricModelMintedIDMinLength, ContextFabricModelMintedIDMaxLength) || !boundedText(f.Kind, 1, ContextFabricFindingKindMaxLength, bounds) || !boundedText(f.Summary, 1, ContextFabricFindingSummaryMaxLength, bounds) || len(f.Subjects) > ContextFabricFindingSubjectsMaxCount || !uniqueSubjectsWithin(f.Subjects, bounds) || !boundedEvidenceRefs(f.EvidenceRefIDs, bounds.nestedEvidenceRefs, false) {
		return fmt.Errorf("finding violates v1 bounds")
	}
	if len(f.ClaimedFactIDs) > ContextFabricDriverClaimedFactIDsMaxCount || !uniqueTrimmedStrings(f.ClaimedFactIDs, ContextFabricIdentifierRefMaxLength) {
		return fmt.Errorf("finding claimed fact references violate v1 bounds")
	}
	// Finding.Kind is the category-equivalent field for findings and is
	// governed by the SAME closed vocabulary as DriverJudgment.Category --
	// the synthesis prompt has always said so, and
	// ContextFabricDriverCategoryRequiresClaimedFact has always read it that
	// way. Nothing enforced it (codex round-12), so a model could return
	// kind "source_disagreement" with valid evidence and produce a result
	// that validated. Closed on writes, deliberately not on stored reads --
	// see contextFabricBounds.closedFindingKinds.
	if bounds.closedFindingKinds && !validDriverCategory(ContextFabricDriverCategory(f.Kind)) {
		return fmt.Errorf("finding kind %q is not in the closed v1 vocabulary", f.Kind)
	}
	// See the matching comment in ContextFabricDriverJudgment.Validate --
	// Finding.Kind is the category-equivalent field for findings.
	if _, required := ContextFabricDriverCategoryRequiresClaimedFact(ContextFabricDriverCategory(f.Kind)); required && len(f.ClaimedFactIDs) == 0 {
		return fmt.Errorf("finding kind %q requires a claimed fact for value-level closure", f.Kind)
	}
	return nil
}

func (c ContextFabricClaimedFact) Validate() error {
	return c.validate(contextFabricWriteBounds)
}

func (c ContextFabricClaimedFact) validate(bounds contextFabricBounds) error {
	if !stringLengthBetween(c.ClaimID, ContextFabricModelMintedIDMinLength, ContextFabricModelMintedIDMaxLength) || !bounds.additiveOK(validClaimedFactKind(c.Kind), string(c.Kind)) || !stringLengthBetween(c.Field, 1, ContextFabricClaimedFieldMaxLength) || strings.TrimSpace(c.Field) != c.Field {
		return fmt.Errorf("claimed fact identity violates v1 bounds")
	}
	if utf8.RuneCountInString(c.FactID) > ContextFabricModelMintedIDMaxLength {
		return fmt.Errorf("claimed fact fact_id violates v1 bounds")
	}
	if err := c.validateDerivation(); err != nil {
		return err
	}
	if err := c.Subject.validate(bounds); err != nil {
		return fmt.Errorf("subject: %w", err)
	}
	if err := c.Value.Validate(); err != nil {
		return fmt.Errorf("value: %w", err)
	}
	if err := validateClaimedFactRows(c.Rows, c.Table); err != nil {
		return fmt.Errorf("rows: %w", err)
	}
	if err := validateClaimedFactTable(c.Table, c.Rows); err != nil {
		return fmt.Errorf("table: %w", err)
	}
	if err := validateClaimedFactRows(c.TimeSeriesRows, c.TimeSeriesTable); err != nil {
		return fmt.Errorf("time_series_rows: %w", err)
	}
	if err := validateTimeSeriesTable(c.TimeSeriesTable, c.TimeSeriesRows); err != nil {
		return fmt.Errorf("time_series_table: %w", err)
	}
	if err := validateClaimedFactRowsCombined(c.Rows, c.TimeSeriesRows); err != nil {
		return fmt.Errorf("rows+time_series_rows: %w", err)
	}
	if err := validateClaimedInvestmentMix(c.Kind, c.InvestmentMix, bounds); err != nil {
		return fmt.Errorf("investment_mix: %w", err)
	}
	if err := validateClaimedCompletionForecast(c.Kind, c.Subject, c.CompletionForecast); err != nil {
		return fmt.Errorf("completion_forecast: %w", err)
	}
	return nil
}

func (o ContextFabricSourceObservation) Validate() error {
	return o.validate(true, contextFabricWriteBounds)
}

func (o ContextFabricSourceObservation) validateStored() error {
	return o.validate(false, contextFabricLegacyBounds)
}

// validate optionally requires the source name to be exactly trimmed.
//
// The canonical validator only trimmed FOR LENGTH, so " work_items " passed
// while the projection -- which requires an exactly-trimmed name -- rejected
// it (codex round-5 R5-5). Writes now reject the padding; stored rows keep
// being accepted, and the projection trims on copy, so a legacy padded row
// stays readable and projectable.
//
// An added state token is admitted on a read; the reason requirement is keyed
// to the known non-available states, so it does not apply to one.
func (o ContextFabricSourceObservation) validate(requireTrimmed bool, bounds contextFabricBounds) error {
	if requireTrimmed && strings.TrimSpace(o.Source) != o.Source {
		return fmt.Errorf("source observation name must be trimmed")
	}
	stateKnown := validSourceState(o.State)
	if !stringLengthBetween(strings.TrimSpace(o.Source), 1, 128) || !bounds.additiveOK(stateKnown, string(o.State)) || !stringLengthBetween(o.Watermark, 0, 512) || !stringLengthBetween(o.Reason, 0, ContextFabricSourceObservationReasonMaxLength) {
		return fmt.Errorf("source observation violates v1 bounds")
	}
	// CHAOS-4690: display labels are optional (absent on legacy rows) but
	// bounded and trimmed when present.
	if !stringLengthBetween(o.Label, 0, ContextFabricCoverageDetailLabelMaxLength) || strings.TrimSpace(o.Label) != o.Label ||
		!stringLengthBetween(o.StateLabel, 0, ContextFabricCoverageDetailLabelMaxLength) || strings.TrimSpace(o.StateLabel) != o.StateLabel {
		return fmt.Errorf("source observation display labels violate v1 bounds")
	}
	if o.ObservedAt != nil && o.ObservedAt.IsZero() {
		return fmt.Errorf("source observation timestamp is invalid")
	}
	if stateKnown && o.State != ContextFabricSourceAvailable && strings.TrimSpace(o.Reason) == "" {
		return fmt.Errorf("non-available source requires a reason")
	}
	return nil
}

// Validate enforces the current contract (write path).
func (c ContextFabricCoverage) Validate() error {
	return c.validate(contextFabricWriteBounds)
}

// validateStored accepts the legacy source and degraded-reason counts for
// an already-persisted row. Same immutability argument as the cohort and
// narrative bounds.
func (c ContextFabricCoverage) validateStored() error {
	return c.validate(contextFabricLegacyBounds)
}

func (c ContextFabricCoverage) validate(bounds contextFabricBounds) error {
	// DegradedReasons has no non-nil requirement, unlike Sources: the JSON
	// Schema's Coverage.required is ["sources", "partial"] only --
	// degraded_reasons is genuinely optional there, and its Go tag is
	// `omitempty`, so an empty (non-nil) slice a caller sets in Go
	// legitimately round-trips through JSON as an OMITTED field and comes
	// back nil. A validator that rejected nil here would spuriously
	// reject its own valid output the moment anything re-decodes it from
	// JSON (as InvestigationResultStore implementations now do on every
	// Get -- CHAOS-3755 finding M2) even though nothing was ever actually
	// invalid.
	if c.Sources == nil || len(c.Sources) > bounds.coverageEntries || len(c.DegradedReasons) > bounds.coverageEntries || !uniqueTrimmedStrings(c.DegradedReasons, ContextFabricCoverageDegradedReasonMaxLength) {
		return fmt.Errorf("coverage violates v1 bounds")
	}
	seen := make(map[string]struct{}, len(c.Sources))
	for _, source := range c.Sources {
		validateSource := source.Validate
		if bounds.coverageEntries != contextFabricWriteBounds.coverageEntries {
			validateSource = source.validateStored
		}
		if err := validateSource(); err != nil {
			return fmt.Errorf("sources: %w", err)
		}
		if _, exists := seen[source.Source]; exists {
			return fmt.Errorf("coverage source names must be unique")
		}
		seen[source.Source] = struct{}{}
	}
	// CHAOS-4690: structured details are validated on the WRITE path only
	// (stored rows are immutable; a row persisted before the field existed
	// carries nil and a row persisted after was validated at write). nil
	// Details stays valid — optional-first — but a non-nil array must pass
	// the per-detail bounds, the code-conditioned field table, and the
	// dual-write derivation pairing with DegradedReasons.
	if c.Details != nil && bounds.coverageEntries == contextFabricWriteBounds.coverageEntries {
		if err := validateCoverageDetails(c.Details, c.DegradedReasons, bounds.coverageEntries); err != nil {
			return fmt.Errorf("coverage details: %w", err)
		}
	}
	return nil
}

// validateCompleteness (CHAOS-4413) requires exact equality between the
// completeness block and the document it describes -- the same discipline
// CHAOS-4415's render-shape point sources use: a terminal_status that
// disagreed with status, or a claimed_facts_count that disagreed with
// len(claimed_facts), would let a consumer reading ONLY the completeness
// block draw a different picture than the document it is supposedly
// summarizing.
//
// bounds.completenessRequired is FALSE on stored reads (contextFabricLegacyBounds):
// every row persisted before this field existed carries its exact zero
// value, and results are immutable, so that specific shape is excused on
// read -- see completenessRequired's own doc comment. Any other shape,
// on any path, is enforced in full: a NEW row cannot legally reach a
// half-stamped completeness block (the engine always computes and stamps
// the whole thing together, in one assignment, before Validate runs), so a
// non-zero-but-wrong value reads as corruption, not a legacy gap.
// expectedTerminalReason mirrors internal/contextfabric.answerTerminalReason
// byte-for-byte (that function's own doc comment explains the channel
// precedence and why each clause exists) -- kept as a literal duplicate,
// not a shared helper, because contracts/v1 cannot import contextfabric
// (contextfabric already imports this package). Any future change to one
// must be mirrored in the other, or this validator and the engine's own
// stamping would silently drift apart -- which is exactly the class of bug
// this function exists to catch on the OTHER three completeness fields.
func expectedTerminalReason(r ContextFabricInvestigationResult) ContextFabricTerminalReason {
	switch r.Status {
	case ContextFabricInvestigationComplete:
		return ""
	case ContextFabricInvestigationClarificationRequired:
		if r.SubjectResolution.ClarificationPrompt != "" || r.Interpretation.ClarificationReason != "" {
			return ContextFabricTerminalReasonClarificationDisclosed
		}
		return ContextFabricTerminalReasonUndisclosed
	default:
		if len(r.Coverage.DegradedReasons) > 0 {
			return ContextFabricTerminalReasonDegradedDisclosed
		}
		if len(r.Limitations) > 0 {
			return ContextFabricTerminalReasonLimitationDisclosed
		}
		if len(r.Warnings) > 0 {
			return ContextFabricTerminalReasonWarningDisclosed
		}
		return ContextFabricTerminalReasonUndisclosed
	}
}

func (r ContextFabricInvestigationResult) validateCompleteness(bounds contextFabricBounds) error {
	c := r.Completeness
	if !bounds.completenessRequired && c.IsZero() {
		return nil
	}
	if c.TerminalStatus != r.Status {
		return fmt.Errorf("terminal_status %q must equal status %q", c.TerminalStatus, r.Status)
	}
	// CHAOS-4413 (codex xhigh round-1 P2, confirmed): membership in the
	// closed vocabulary alone let a document claim ANY disclosed reason
	// regardless of which channel the document itself actually populated
	// -- status=partial with Coverage.DegradedReasons set would validate
	// under terminal_reason="warning_disclosed", telling a consumer the
	// wrong story. This re-derives the SAME precedence
	// internal/contextfabric.ComputeAnswerCompleteness uses (it cannot be
	// called from here -- contextfabric imports this package, not the
	// reverse) and requires an exact match, the same discipline every
	// other completeness field already gets.
	// An added terminal_reason token names a disclosure channel this build
	// cannot derive, so the equality check is left to known members.
	if want := expectedTerminalReason(r); c.TerminalReason != want &&
		!bounds.additiveUnknown(ValidContextFabricTerminalReason(c.TerminalReason), string(c.TerminalReason)) {
		return fmt.Errorf("terminal_reason %q does not match the document's own disclosure (want %q)", c.TerminalReason, want)
	}
	if c.ClaimedFactsCount != len(r.ClaimedFacts) {
		return fmt.Errorf("claimed_facts_count %d must equal len(claimed_facts) %d", c.ClaimedFactsCount, len(r.ClaimedFacts))
	}
	rows := 0
	for _, fact := range r.ClaimedFacts {
		rows += len(fact.Rows)
	}
	if c.RowsCount != rows {
		return fmt.Errorf("rows_count %d must equal the summed claimed-fact row counts %d", c.RowsCount, rows)
	}
	// CHAOS-5442: the block's refusal basis MIRRORS the result's, exactly
	// as terminal_status mirrors status, and is checked the same way. Two
	// surfaces carrying one fact must not be able to disagree about it --
	// a consumer reading only the self-contained disclosure block would
	// otherwise be told a different story than one reading the result.
	if c.RefusalBasis != r.RefusalBasis {
		return fmt.Errorf("completeness refusal_basis %q must equal the result's refusal_basis %q", c.RefusalBasis, r.RefusalBasis)
	}
	if err := r.validateStatusCorrection(); err != nil {
		return err
	}
	// Membership is checked on the NON-EMPTY value only: empty is the
	// ordinary case (the turn was not refused) and is deliberately not a
	// vocabulary member, so an allow-list membership test on it would
	// refuse every unrefused answer ever produced.
	if r.RefusalBasis != "" && !bounds.additiveOK(ValidContextFabricRefusalBasis(r.RefusalBasis), string(r.RefusalBasis)) {
		return fmt.Errorf("refusal_basis %q is not a vocabulary member", r.RefusalBasis)
	}
	// A REFUSAL CANNOT CLAIM TO HAVE ANSWERED. The gate refuses above
	// retrieval, so a refused turn has read no canonical fact and reached
	// no complete answer; a document carrying both a basis and a served
	// terminal is self-contradictory, and admitting it would let the field
	// become decoration on an ordinary answer rather than a statement
	// about the turn.
	if r.RefusalBasis != "" && r.Status == ContextFabricInvestigationComplete {
		return fmt.Errorf("refusal_basis %q cannot accompany status %q", r.RefusalBasis, r.Status)
	}
	if r.RefusalBasis != "" && len(r.ClaimedFacts) > 0 {
		return fmt.Errorf("refusal_basis %q cannot accompany %d claimed fact(s)", r.RefusalBasis, len(r.ClaimedFacts))
	}
	// THE CONTINUATION REFUSAL CARRIES ITS SENTENCE. The member is the machine
	// half and the fixed sentence is the only half a person reads, so a
	// refusal without it tells its two readers different stories. The
	// sentence is fixed, so presence is an exact-match test, never a prefix.
	//
	// ONE DIRECTION ONLY, like every other fixed disclosure. The sentence
	// alone is NOT evidence of a refusal: model caveats reach Limitations
	// unfiltered, and the turn this sentence tells the user to make carries it
	// verbatim in the conversation the model reads. A validator cannot tell
	// who wrote a string, so "sentence requires basis" would turn a model echo
	// on an ordinary answer into a failed turn.
	continuationSentence := false
	for _, limitation := range r.Limitations {
		if limitation == ContextFabricContinuationContextUnverifiableLimitation {
			continuationSentence = true
			break
		}
	}
	continuationBasis := r.RefusalBasis == ContextFabricRefusalBasisContinuationContextUnverifiable
	if continuationBasis && !continuationSentence {
		return fmt.Errorf("refusal_basis %q requires its fixed limitation sentence", r.RefusalBasis)
	}
	// CHAOS-5926: same one-direction pin, same reasoning, for the
	// subject-identity-unconfirmed refusal.
	subjectIdentitySentence := false
	for _, limitation := range r.Limitations {
		if limitation == ContextFabricSubjectIdentityUnconfirmedLimitation {
			subjectIdentitySentence = true
			break
		}
	}
	subjectIdentityBasis := r.RefusalBasis == ContextFabricRefusalBasisSubjectIdentityUnconfirmed
	if subjectIdentityBasis && !subjectIdentitySentence {
		return fmt.Errorf("refusal_basis %q requires its fixed limitation sentence", r.RefusalBasis)
	}
	return validateAnswerOutcomes(c, bounds)
}

// validateAnswerOutcomes enforces the outcome layer's two invariants at the
// wire boundary, so a document cannot carry a completeness its own rows
// contradict.
//
// bounds.completenessRequired is FALSE on stored reads for the same reason
// it is false above: results are immutable and every row persisted before
// the outcome layer existed carries an empty set and an empty state. A
// FRESHLY produced result has no such excuse -- the engine derives the state
// from the rows in one call, immediately before Validate -- so an empty
// state there reads as a half-stamped block, not as a legacy gap.
func validateAnswerOutcomes(c ContextFabricAnswerCompleteness, bounds contextFabricBounds) error {
	if len(c.Outcomes) > ContextFabricPlanRequirementOutcomeMaxCount {
		return fmt.Errorf("outcomes exceeds v1 bounds")
	}
	for index, row := range c.Outcomes {
		if err := validatePlanRequirementOutcomeRow(row, bounds); err != nil {
			return fmt.Errorf("outcomes[%d]: %w", index, err)
		}
	}
	if !bounds.completenessRequired && c.State == "" && len(c.Outcomes) == 0 {
		return nil
	}
	if !ValidContextFabricAnswerCompletenessState(c.State) {
		return fmt.Errorf("completeness state %q is not a vocabulary member", c.State)
	}
	// The single-authority check. State is a pure function of the rows, so
	// re-running that function here and requiring equality is what stops a
	// producer from stamping a state and then changing the document, or
	// from copying a state across a surface that narrowed again.
	want := DeriveContextFabricAnswerCompletenessState(c.Outcomes)
	if c.State == want {
		return nil
	}
	// THE LEGACY ARM, reachable from the STORED path only.
	//
	// bounds.completenessRequired is false exactly on stored reads -- the same
	// switch the empty-block exemption above already turns on. A FRESH result
	// has no equivalent excuse: the engine derives the state from the rows in
	// one call immediately before Validate, so a state the amended rule does
	// not produce is a half-stamped block, not a document from an older
	// deployment.
	//
	// Results are IMMUTABLE and the payload IS the document, so a result
	// stored before the read evaluator existed cannot be migrated into
	// agreement; without this arm every one of them becomes unreadable at
	// Store.Get, which validates on every read. What the arm admits is bounded
	// and named on the frozen function itself: the amended rule can only turn
	// that function's `complete` into `partial`, so the two disagree on
	// exactly one shape.
	if !bounds.completenessRequired && c.State == DeriveContextFabricAnswerCompletenessStateBeforeReadEvaluation(c.Outcomes) {
		return nil
	}
	return fmt.Errorf("completeness state %q does not match the state derived from its own outcome rows (want %q)", c.State, want)
}

func (v ContextFabricVersionSet) Validate() error {
	values := []string{v.ServiceVersion, v.ContractVersion, v.Backend, v.ProjectionVersion, v.QueryVersion, v.InterpretationVersion, v.SynthesisVersion, v.CanonicalServiceVersion}
	for _, value := range values {
		if !validVersion(value) {
			return fmt.Errorf("version metadata violates v1 bounds")
		}
	}
	// ModelIdentity (CHAOS-3782) is OPTIONAL, unlike every sibling above --
	// Codex round-2 finding #2: a row persisted before this field existed
	// (migration 0009, pre-0011) has no model identity captured at all,
	// and the immutable store must keep reading it back regardless --
	// Get() calls Validate() on every read, so a REQUIRED field here would
	// permanently break every pre-CHAOS-3782 stored result. Empty means
	// "unknown," distinct from "unwired" (the placeholder a FRESH
	// investigation gets when no model ran -- see Engine.Investigate --
	// which is itself a non-empty string and so still validates here).
	// This also has no reuse-eligibility consequence to special-case: a
	// row with no ModelIdentity also has no question_hash (it predates
	// answer reuse entirely, or was saved with reuse disabled), and
	// FindReusable already excludes every such row on that basis alone.
	if v.ModelIdentity != "" && !validModelIdentity(v.ModelIdentity) {
		return fmt.Errorf("version metadata violates v1 bounds")
	}
	if !stringLengthBetween(v.BackendVersion, 0, 256) || strings.TrimSpace(v.BackendVersion) != v.BackendVersion {
		return fmt.Errorf("backend_version violates v1 bounds")
	}
	if err := validateInterpretationProvenance(v.InterpretationSource, v.InterpretationModelIdentity); err != nil {
		return err
	}
	if v.SynthesisSource != "" && !ValidContextFabricSynthesisSource(v.SynthesisSource) {
		return fmt.Errorf("synthesis_source is invalid")
	}
	if v.CommitGateVersion != "" && (!stringLengthBetween(v.CommitGateVersion, 1, 256) || strings.TrimSpace(v.CommitGateVersion) != v.CommitGateVersion) {
		return fmt.Errorf("commit_gate_version violates v1 bounds")
	}
	return nil
}

// rawBoundedText is boundedText's write-path rule for contracts that have no
// stored-read counterpart: a REQUEST is validated once, at the door, and is
// never re-read from storage under legacy bounds.
//
// Requests are checked raw so a padded question is refused where the client
// can still act on it. Accepting it at the door and rejecting it later, when
// the engine echoed it into the result, is the compose-then-reject failure
// round 7 fixed -- and the request contract must not be the thing that
// manufactures it (codex round-13 F2 follow-up).
func rawBoundedText(value string, minimum, maximum int) bool {
	return boundedText(value, minimum, maximum, contextFabricWriteBounds)
}

// boundedText enforces a text field's length against the maximum the schema
// publishes. Writes measure the RAW value; stored reads measure the trimmed
// one -- see contextFabricBounds.rawTextLength for why the two differ.
//
// The minimum is always applied to the trimmed value: a field of nothing but
// whitespace is empty in every sense, and always was.
func boundedText(value string, minimum, maximum int, bounds contextFabricBounds) bool {
	if bounds.rawTextLength && utf8.RuneCountInString(value) > maximum {
		return false
	}
	return stringLengthBetween(strings.TrimSpace(value), minimum, maximum)
}

// factRequirementsMax is the model-facing cap on writes and the fixed
// fact-kind list bound on reads.
func factRequirementsMax(bounds contextFabricBounds) int {
	if bounds.openVocabularies {
		return ContextFabricFactKindListMaxItems
	}
	return ContextFabricFactRequirementsMaxCount
}

func (q ContextFabricInterpretedQuestion) Validate() error {
	return q.validate(contextFabricWriteBounds)
}

func (q ContextFabricInterpretedQuestion) validate(bounds contextFabricBounds) error {
	if !bounds.additiveOK(validInvestigationShape(q.Shape), string(q.Shape)) || !boundedText(q.RequestedJudgment, 1, ContextFabricRequestedJudgmentMaxLength, bounds) || len(q.SubjectTerms) > bounds.interpretationTerms || len(q.ComparisonTerms) > bounds.interpretationTerms || !uniqueTrimmedStrings(q.SubjectTerms, ContextFabricSubjectOrComparisonTermMaxLength) || !uniqueTrimmedStrings(q.ComparisonTerms, ContextFabricSubjectOrComparisonTermMaxLength) || len(q.FactRequirements) > factRequirementsMax(bounds) || !stringLengthBetween(q.ClarificationReason, 0, ContextFabricClarificationReasonMaxLength) {
		return fmt.Errorf("interpreted question violates v1 bounds")
	}
	if err := q.TimeContext.Validate(); err != nil {
		return fmt.Errorf("time_context: %w", err)
	}
	seen := make(map[ContextFabricFactKind]struct{}, len(q.FactRequirements))
	for _, requirement := range q.FactRequirements {
		if err := requirement.validate(bounds); err != nil {
			return fmt.Errorf("fact_requirements: %w", err)
		}
		if _, exists := seen[requirement.Kind]; exists {
			return fmt.Errorf("fact_requirements kinds must be unique")
		}
		seen[requirement.Kind] = struct{}{}
	}
	if q.ClarificationNeeded && strings.TrimSpace(q.ClarificationReason) == "" {
		return fmt.Errorf("clarification_needed requires a reason")
	}
	// CHAOS-3900 W1: the empty value is legitimate ("the model made no
	// pick" -- see ContextFabricWindowClass's own doc comment), so only a
	// NON-empty, out-of-vocabulary value is rejected.
	if q.WindowClass != "" && !bounds.additiveOK(ValidContextFabricWindowClass(q.WindowClass), string(q.WindowClass)) {
		return fmt.Errorf("window_class is invalid")
	}
	if q.WindowConfidence != "" && !bounds.additiveOK(ValidContextFabricWindowConfidence(q.WindowConfidence), string(q.WindowConfidence)) {
		return fmt.Errorf("window_confidence is invalid")
	}
	// The empty value is legitimate ("the model made no pick"), same shape
	// as WindowClass/WindowConfidence above -- see
	// ContextFabricInterpretedQuestion.RequestedJudgmentKind's own doc
	// comment.
	if q.RequestedJudgmentKind != "" && !bounds.additiveOK(ValidContextFabricRequestedJudgmentKind(q.RequestedJudgmentKind), string(q.RequestedJudgmentKind)) {
		return fmt.Errorf("requested_judgment_kind is invalid")
	}
	return nil
}

func (r ContextFabricFactRequirement) Validate() error {
	return r.validate(contextFabricWriteBounds)
}

func (r ContextFabricFactRequirement) validate(bounds contextFabricBounds) error {
	if !bounds.additiveOK(validFactKind(r.Kind), string(r.Kind)) || len(r.Subjects) > 250 || !uniqueSubjectsWithin(r.Subjects, bounds) || len(r.Parameters) > ContextFabricFactRequirementParametersMaxCount {
		return fmt.Errorf("fact requirement violates v1 bounds")
	}
	// Sorted, not a bare map range (CHAOS-3784 round-5 R5-1): Go
	// randomizes map iteration order per range, so ranging r.Parameters
	// directly would make WHICH parameter this rejects on -- and so which
	// one DiagnoseContextFabricFactRequirementBound (bound_diagnosis.go,
	// which already sorts) can correctly attribute -- nondeterministic
	// when more than one parameter violates a bound. Sorting here does not
	// change the accept/reject set (the same requirements are still
	// rejected either way); it only makes the first-reported violation,
	// among several, deterministic and equal to what diagnosis reports
	// (CHAOS-3784 round-3 R3-2's same fix, applied to this validator).
	keys := make([]string, 0, len(r.Parameters))
	for key := range r.Parameters {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := r.Parameters[key]
		if !stringLengthBetween(key, 1, ContextFabricFactRequirementParameterKeyMaxLength) || !stringLengthBetween(value, 0, bounds.factParameterValueLength) || strings.TrimSpace(key) != key || strings.TrimSpace(value) != value {
			return fmt.Errorf("fact requirement parameter violates v1 bounds")
		}
	}
	return nil
}

// Validate enforces the CURRENT contract on a result being produced or
// accepted. Use it for every write and for anything a caller is about to
// receive fresh.
func (r ContextFabricInvestigationResult) Validate() error {
	if err := validateSemanticReadingOnResult(r.SemanticReading, r.Status, contextFabricWriteBounds); err != nil {
		return err
	}
	return r.validate(contextFabricWriteBounds)
}

// ValidateStored revalidates a result read back from durable storage.
//
// It differs from Validate in exactly one way: bounds that were legitimately
// looser in an older binary are still accepted, because investigation
// results are IMMUTABLE. A stored row cannot be rewritten to satisfy a
// tightened bound, so a read path that enforced the new bound would make
// previously valid data permanently unreadable -- an API 500 and an MCP
// retrieval failure for a row that was correct when it was written.
//
// Writes stay strict, so the looseness cannot grow: no NEW row can be
// created at the legacy size. See the cohort inclusion-reason bounds block
// for the specific allowance and its origin.
func (r ContextFabricInvestigationResult) ValidateStored() error {
	if err := validateSemanticReadingOnResult(r.SemanticReading, r.Status, contextFabricLegacyBounds); err != nil {
		return err
	}
	return r.validate(contextFabricLegacyBounds)
}

// ValidateV2 enforces the CHAOS-4042 context_fabric_investigation_result.v2
// contract on a result being produced or accepted -- identical to Validate()
// in every field shape (see validateAgainstSchemaVersion), except
// schema_version must equal ContextFabricInvestigationResultSchemaV2, not
// the v1 constant. A result carrying the v1 schema_version is REJECTED here,
// and a result carrying the v2 schema_version is REJECTED by Validate(): the
// two entrypoints are deliberately never interchangeable, so nothing that
// goes through the v1 path can ever admit v2 (membership) semantics, or vice
// versa (the ruling's "a v1 offer must never acquire v2 membership
// semantics" / "do not reinterpret old persisted v1 receipts").
func (r ContextFabricInvestigationResult) ValidateV2() error {
	if err := validateSemanticReadingOnResult(r.SemanticReading, r.Status, contextFabricWriteBounds); err != nil {
		return err
	}
	return r.validateAgainstSchemaVersion(contextFabricWriteBounds, ContextFabricInvestigationResultSchemaV2)
}

// ValidateStoredV2 is ValidateV2's ValidateStored counterpart -- see
// ValidateStored's own doc comment for the legacy-bounds rationale, which
// applies identically here.
func (r ContextFabricInvestigationResult) ValidateStoredV2() error {
	if err := validateSemanticReadingOnResult(r.SemanticReading, r.Status, contextFabricLegacyBounds); err != nil {
		return err
	}
	return r.validateAgainstSchemaVersion(contextFabricLegacyBounds, ContextFabricInvestigationResultSchemaV2)
}

// ValidateStoredResult (CHAOS-4042 PR3) dispatches a read-back WIRE result
// to ValidateStoredV2 or ValidateStored by its OWN r.SchemaVersion --
// mirrors contextfabric.ValidateStoredResult (model.go), which does the
// identical dispatch for the internal type, but cannot be reused here: this
// package cannot import contextfabric (contextfabric imports contracts/v1,
// not the reverse). Every caller that revalidates a result already read
// back off the wire (MCP tool responses, the sidecar's own transport
// defense-in-depth check) must use this instead of calling
// r.ValidateStored() directly -- codex xhigh review finding, confirmed
// real: all three of internal/sidecar/api_client_investigation.go,
// internal/contracts/v1/validate_mcp_investigation.go (x2) called
// ValidateStored() unconditionally, which hardcodes the v1 schema_version
// constant and REJECTS any v2-stamped result outright. Silent while offer
// minting stays dark (PR2's own flag), but a flip-blocker: the instant a
// v2 result exists, every one of those three call sites would 500/fail a
// retrieval that ValidateStoredV2 would have accepted. Any other
// SchemaVersion value fails closed, matching this package's existing
// "unrecognized value fails loudly" discipline -- never a silent pass.
func ValidateStoredResult(r ContextFabricInvestigationResult) error {
	switch r.SchemaVersion {
	case ContextFabricInvestigationResultSchemaV2:
		return r.ValidateStoredV2()
	case ContextFabricInvestigationResultSchema:
		return r.ValidateStored()
	default:
		return fmt.Errorf("investigation result schema_version %q is not a recognized major", r.SchemaVersion)
	}
}

func (r ContextFabricInvestigationResult) validate(bounds contextFabricBounds) error {
	return r.validateAgainstSchemaVersion(bounds, ContextFabricInvestigationResultSchema)
}

// validateAgainstSchemaVersion is the shared field-shape check both the v1
// and v2 (CHAOS-4042) entrypoints run -- every field below is IDENTICAL
// between the two majors (the ruling's "JSON fields may remain identical");
// only the expected schema_version const differs, which is why this exists
// as a parameter rather than two near-duplicate ~150-line functions that
// could silently drift from each other.
func (r ContextFabricInvestigationResult) validateAgainstSchemaVersion(bounds contextFabricBounds, expectedSchemaVersion string) error {
	if r.SchemaVersion != expectedSchemaVersion || !stringLengthBetween(r.ResultID, 8, 256) || !stringLengthBetween(r.RequestID, 8, 256) || r.GeneratedAt.IsZero() || !boundedText(r.Question, 1, 8000, bounds) || !validInvestigationStatus(r.Status) {
		return fmt.Errorf("result identity or status violates v1 bounds")
	}
	// CHAOS-11975: the v2 major exists only for membership-verify anchor
	// options, so a v2 result carries at least one; a v1-shaped body
	// labelled v2 is refused on every path (write, stored read, stream
	// writer), as the published v2 schemas refuse it.
	if expectedSchemaVersion == ContextFabricInvestigationResultSchemaV2 && (r.StructureNeeds == nil || len(r.StructureNeeds.AnchorOptions) == 0) {
		return fmt.Errorf("a %s result must carry at least one structure_needs.anchor_options entry", ContextFabricInvestigationResultSchemaV2)
	}
	if err := r.Interpretation.validate(bounds); err != nil {
		return fmt.Errorf("interpretation: %w", err)
	}
	if err := r.SubjectResolution.validate(bounds); err != nil {
		return fmt.Errorf("subject_resolution: %w", err)
	}
	// CHAOS-4636: the plan is validated on both the write and the stored
	// path. It is absent on every result written before the planning stage
	// existed, and on any path that terminates before planning, so the rule
	// is vacuous for those rather than a reason they stop being readable --
	// the same "legacy rows keep working" discipline LimitationsDisplaced
	// below already applies.
	if r.AnswerPlan != nil {
		if err := r.AnswerPlan.validate(bounds); err != nil {
			return fmt.Errorf("answer_plan: %w", err)
		}
	}
	if err := validateRequirementJoin(r); err != nil {
		return err
	}
	if r.Cohort != nil {
		if err := r.Cohort.validate(bounds); err != nil {
			return fmt.Errorf("cohort: %w", err)
		}
		// A plan that declared a group axis and a cohort that carries no
		// groups is a planner defect that would otherwise be invisible:
		// the answer would silently be the flat one for a question that
		// asked per-group. Refused here rather than disclosed, because a
		// consumer cannot tell the difference from the outside.
		if r.AnswerPlan != nil && r.AnswerPlan.GroupKind != "" && len(r.Cohort.Members) > 0 && len(r.Cohort.Groups) == 0 {
			return fmt.Errorf("answer plan declares group kind %q but the cohort carries no groups", r.AnswerPlan.GroupKind)
		}
		for _, group := range r.Cohort.Groups {
			if r.AnswerPlan != nil && r.AnswerPlan.GroupKind != "" && group.Subject.Kind != r.AnswerPlan.GroupKind {
				return fmt.Errorf("cohort group %q has kind %q, which is not the plan's declared group kind %q", group.Subject.CanonicalID, group.Subject.Kind, r.AnswerPlan.GroupKind)
			}
		}
	}
	// DirectJudgment/CurrentState/DeterministicAnswer are server-composed
	// (RuntimeAnswerSynthesizer.Synthesize's compose* functions render and
	// truncate them to fit these exact lengths -- see
	// internal/contextfabric/model_runtime.go), never validated against the
	// model's own raw prose, so their bounds are not part of the
	// model-facing registry (ContextFabricModelFacingBounds) this file
	// otherwise draws from; likewise Paths, which ACR derives from the
	// graph, not the model.
	//
	// DeterministicAnswer's LOWER bound is decided by the terminal-form
	// predicate (context_fabric_deterministic_answer.go): required on a
	// supported result, and on every complete/partial one; may be empty on
	// a result with nothing read behind it.
	if !stringLengthBetween(r.DirectJudgment, 0, bounds.judgmentLength) || !stringLengthBetween(r.CurrentState, 0, bounds.judgmentLength) || !stringLengthBetween(r.DeterministicAnswer, contextFabricDeterministicAnswerMinLength(r), bounds.deterministicAnswerLength) ||
		r.StrongestPressures == nil || len(r.StrongestPressures) > ContextFabricStrongestPressuresMaxCount || !uniqueTrimmedStrings(r.StrongestPressures, ContextFabricStrongestPressureMaxLength) ||
		r.Drivers == nil || len(r.Drivers) > ContextFabricDriversMaxCount ||
		r.RemainingWork == nil || len(r.RemainingWork) > ContextFabricRemainingWorkMaxCount ||
		r.ReadinessGaps == nil || len(r.ReadinessGaps) > ContextFabricReadinessGapsMaxCount ||
		r.Paths == nil || len(r.Paths) > ContextFabricRelationshipPathsMaxCount ||
		r.Conflicts == nil || len(r.Conflicts) > ContextFabricConflictsMaxCount ||
		r.Limitations == nil || len(r.Limitations) > bounds.narrativeCount || !uniqueTrimmedStrings(r.Limitations, bounds.narrativeLength) ||
		r.EvidenceRefIDs == nil || !boundedEvidenceRefs(r.EvidenceRefIDs, ContextFabricEvidenceRefIDsMaxCount, true) ||
		r.Warnings == nil || len(r.Warnings) > bounds.narrativeCount || !uniqueTrimmedStrings(r.Warnings, bounds.narrativeLength) {
		return fmt.Errorf("result answer fields violate v1 bounds")
	}
	// LimitationsDisplaced is a COHERENCE rule, not only a range check. A
	// bare "count >= 0" would admit a result claiming losses it never
	// took, which is the same lie as hiding one -- a reader cannot check
	// this number against anything else in the document, so the contract
	// has to. A displacement only ever happens when a SERVICE-AUTHORED
	// disclosure had to be forced into a list that was already full, so a
	// positive count requires exactly that shape: the list at its cap,
	// carrying one of them.
	//
	// Legacy rows are unaffected: they carry zero, which makes the rule
	// vacuous for every result written before this field existed.
	if r.LimitationsDisplaced < 0 || r.LimitationsDisplaced > bounds.narrativeCount {
		return fmt.Errorf("result displaced-limitation count violates v1 bounds")
	}
	if r.LimitationsDisplaced > 0 {
		// "The list was full" is evaluated against the cap the ROW WAS
		// WRITTEN UNDER, not today's (round-17 finding 2). A displacement
		// only ever happens at a cap, so on the write path this is exactly
		// the current cap; on the lenient stored path it is anything from
		// the current cap up to the legacy ceiling, which is what a
		// 250-era displaced row legitimately looks like. Demanding the
		// current cap on both paths made a perfectly good stored answer
		// unreadable -- the same mistake the padded-text bounds made
		// before rawTextLength split them.
		//
		// The two ends are derived, not restated: the floor is the write
		// cap and the ceiling is whichever cap this validation is running
		// under, so on the write path the pair collapses to equality.
		full := len(r.Limitations) >= ContextFabricLimitationsMaxCount && len(r.Limitations) <= bounds.narrativeCount
		// ANY service-authored disclosure, not the retrieval-degradation
		// one by name (CHAOS-4098). This rule was written when
		// degradation was the only displacer; CHAOS-3781's historical
		// disclosures, CHAOS-4085's commit retraction and CHAOS-4098's
		// clarification override each displace too, and each produced a
		// result this rule REJECTED whenever the model returned a full
		// limitation list -- ErrInvalidResult for a displacement that
		// happened exactly as designed. Deriving the question from
		// ContextFabricServiceAuthoredLimitations instead of naming one
		// constant means a fifth disclosure cannot reintroduce it.
		//
		// This ADMITS documents the old form rejected and rejects none it
		// accepted, so it is not a tightening and needs no new major: the
		// field's own meaning (how many model caveats were dropped) is
		// unchanged, and every previously valid row carries the
		// degradation disclosure, which is still in the derived set.
		if !full || !HasContextFabricServiceAuthoredLimitation(r.Limitations) {
			return fmt.Errorf("result claims displaced limitations without the full list and disclosure that would require one")
		}
	}
	if r.Status == ContextFabricInvestigationComplete || r.Status == ContextFabricInvestigationPartial {
		if strings.TrimSpace(r.DirectJudgment) == "" {
			return fmt.Errorf("answer-capable result requires a direct judgment")
		}
	}
	if r.Status == ContextFabricInvestigationClarificationRequired && r.SubjectResolution.ClarificationPrompt == "" {
		return fmt.Errorf("clarification result requires a prompt")
	}
	claimed, err := validateClaimedFacts(r.ClaimedFacts, bounds)
	if err != nil {
		return err
	}
	if err := validateDrivers(r.Drivers, claimed, bounds); err != nil {
		return err
	}
	if r.Cohort != nil {
		if err := validateCohortDriverClaimedFacts(r.Cohort, claimed); err != nil {
			return err
		}
	}
	if err := validateFindings("remaining_work", r.RemainingWork, claimed, bounds); err != nil {
		return err
	}
	if err := validateFindings("readiness_gaps", r.ReadinessGaps, claimed, bounds); err != nil {
		return err
	}
	if err := validatePaths(r.Paths, bounds); err != nil {
		return err
	}
	if err := validateFindings("conflicts", r.Conflicts, claimed, bounds); err != nil {
		return err
	}
	if err := r.Coverage.validate(bounds); err != nil {
		return fmt.Errorf("coverage: %w", err)
	}
	// CHAOS-4690: EvidenceRefLabels, when present, must equal the result's
	// own evidence-ref closure EXACTLY — not merely be a subset — so an
	// unlabeled ref is unrepresentable on a fresh write (settled design
	// §3.2, sol r1 F4). nil stays valid (optional-first; legacy rows and
	// pre-composition paths). Write path only: stored rows are immutable
	// and were checked at write.
	if r.EvidenceRefLabels != nil && bounds.coverageEntries == contextFabricWriteBounds.coverageEntries {
		if err := validateEvidenceRefLabels(r); err != nil {
			return fmt.Errorf("evidence_ref_labels: %w", err)
		}
	}
	if err := r.validateVocabularyLabelsField(); err != nil {
		return err
	}
	if err := r.validateCompleteness(bounds); err != nil {
		return fmt.Errorf("completeness: %w", err)
	}
	if err := r.Versions.Validate(); err != nil {
		return fmt.Errorf("versions: %w", err)
	}
	if r.Temporal != nil {
		if err := r.Temporal.Validate(); err != nil {
			return fmt.Errorf("temporal: %w", err)
		}
		// The label must describe the SAME question the interpretation
		// ran on. A label whose axis or instant disagreed with the
		// interpreted one would let a result claim to speak for a time
		// the investigation never actually bounded its reads by.
		if !sameTimeContext(r.Temporal.Requested, r.Interpretation.TimeContext) {
			return fmt.Errorf("temporal: requested time context must equal the interpreted time context")
		}
	} else if r.Interpretation.TimeContext.Axis != ContextFabricTemporalCurrent {
		// The converse, and the more dangerous direction: a historical
		// investigation carrying no temporal label is exactly an answer
		// about a past time with nothing marking it as one (AC-3781-2).
		// Refuse it at the contract boundary rather than let a
		// composition bug ship a silently unlabeled historical answer.
		return fmt.Errorf("temporal: a non-current time axis requires a temporal label")
	}
	// CHAOS-3900 W1: EffectiveEvidenceWindow is legal only when a window
	// could genuinely be in play -- the current axis, mirroring
	// EvidenceWindow's own axis-legality rule on the wire request.
	if r.EffectiveEvidenceWindow != nil {
		if r.Interpretation.TimeContext.Axis != ContextFabricTemporalCurrent {
			return fmt.Errorf("%w: axis %q", ErrEvidenceWindowAxisInvalid, r.Interpretation.TimeContext.Axis)
		}
		if err := r.EffectiveEvidenceWindow.validateWithin(bounds); err != nil {
			return fmt.Errorf("effective_evidence_window: %w", err)
		}
	}
	if r.WindowClarification != nil {
		if err := r.WindowClarification.Validate(); err != nil {
			return fmt.Errorf("window_clarification: %w", err)
		}
	}
	if r.StructureNeeds != nil {
		if err := r.StructureNeeds.validate(bounds); err != nil {
			return fmt.Errorf("structure_needs: %w", err)
		}
	}
	if err := validateFactScopeCensus(r.FactScopeCensus, bounds); err != nil {
		return err
	}
	if err := validateFactScopeCensusOmitted(r.FactScopeCensus, r.FactScopeCensusOmitted); err != nil {
		return err
	}
	// One entry per CARRIED member (design brief §2.1) -- bounded by the
	// closed frame-member vocabulary's own size, not an offer-list cap.
	if len(r.ConfirmedStructure) > ContextFabricStructureNeedKindCount {
		return fmt.Errorf("confirmed_structure exceeds v1 bounds")
	}
	seenConfirmedMembers := make(map[ContextFabricStructureNeedKind]struct{}, len(r.ConfirmedStructure))
	for i, entry := range r.ConfirmedStructure {
		if err := entry.validate(bounds); err != nil {
			return fmt.Errorf("confirmed_structure[%d]: %w", i, err)
		}
		if _, exists := seenConfirmedMembers[entry.Member]; exists {
			return fmt.Errorf("confirmed_structure[%d]: member %q already carried -- one entry per member", i, entry.Member)
		}
		seenConfirmedMembers[entry.Member] = struct{}{}
	}
	// Bounded by ContextFabricStructureNeedKindCount members (kind/anchor/
	// handle/window) times each member's own mint-time offer-set cap
	// (contextFabricStructureNeedsMaxOptions) -- the design brief's own
	// "copies at most the offer set's own mint-time bound PER MEMBER"
	// rule, not a single flat cap across every member.
	if len(r.StructureOfferSnapshot) > ContextFabricStructureNeedKindCount*contextFabricStructureNeedsMaxOptions {
		return fmt.Errorf("structure_offer_snapshot exceeds v1 bounds")
	}
	for i, entry := range r.StructureOfferSnapshot {
		if err := entry.validate(bounds); err != nil {
			return fmt.Errorf("structure_offer_snapshot[%d]: %w", i, err)
		}
	}
	// CHAOS-4415: every number a render shape plots must resolve, inside
	// THIS document, to the cohort score / driver weight / claimed-fact
	// row cell the point itself names -- see validateRenderShapes for why
	// exact equality is the load-bearing part.
	if err := validateRenderShapes(r.RenderShapes, renderShapeSourcesFromResult(r)); err != nil {
		return fmt.Errorf("render shapes: %w", err)
	}
	if bounds.planAuthorizedRenderKinds {
		if err := validateRenderShapesAgainstPlan(r.RenderShapes, r.AnswerPlan); err != nil {
			return fmt.Errorf("render shapes: %w", err)
		}
	}

	return nil
}

// validateRenderShapesAgainstPlan is CHAOS-4637's plan-tracing refusal:
// every render shape must trace to a plan item, and a shape whose kind the
// plan does not authorize is REFUSED rather than drawn.
//
// It is deliberately a second, independent gate rather than trust in the
// selector. SelectRenderShapes already consults the plan, but selection is
// one code path and a result also arrives here from storage, from a replay,
// and from any future producer -- and North Star check 10 ("rich views are
// conditional on intent, never default") is worth stating as a property of
// the DOCUMENT, not as a property of one function that happened to check.
//
// WRITE PATH ONLY (bounds.planAuthorizedRenderKinds). Results are immutable,
// so enforcing a NEW rule on stored reads would make a previously valid
// answer permanently unreadable -- see that field's own comment.
//
// The two nil-ish cases authorize everything, for the same non-regression
// reason planAuthorizesRenderKind gives: a result written before the
// planning stage existed carries no plan, and a plan that declared no
// render kinds has declared no restriction. Inferring a restriction from
// silence is how a chart quietly disappears.
//
// SCOPED TO RENDER SHAPES, deliberately, and not to fact reads. The plan's
// FactKinds may only WIDEN what the engine reads -- the unconditional
// ranking-kind injection CHAOS-4636 had to restore is the proof -- so
// requiring every claimed fact to trace to a plan fact kind would reject
// correct answers. Cohort membership is already plan-traced by the group
// kind check earlier in this function.
func validateRenderShapesAgainstPlan(shapes []ContextFabricRenderShape, plan *ContextFabricAnswerPlan) error {
	if plan == nil || len(plan.RenderKinds) == 0 || len(shapes) == 0 {
		return nil
	}
	authorized := make(map[ContextFabricRenderKind]struct{}, len(plan.RenderKinds))
	for _, kind := range plan.RenderKinds {
		authorized[kind] = struct{}{}
	}
	for _, shape := range shapes {
		if _, ok := authorized[shape.Kind]; !ok {
			return fmt.Errorf("shape %q has kind %q, which the answer plan does not authorize", shape.ShapeID, shape.Kind)
		}
	}
	return nil
}

// Validate enforces CHAOS-3781's temporal-label bounds (AC-3781-2). See
// ContextFabricTemporalLabel's doc comment for what the type means; this
// enforces the two invariants that make it trustworthy -- the label only
// ever appears on a historical axis, and Effective never widens beyond
// Requested.
func (l ContextFabricTemporalLabel) Validate() error {
	if err := l.Requested.Validate(); err != nil {
		return fmt.Errorf("requested: %w", err)
	}
	if err := l.Effective.Validate(); err != nil {
		return fmt.Errorf("effective: %w", err)
	}
	if l.Requested.Axis == ContextFabricTemporalCurrent {
		return fmt.Errorf("a temporal label is only meaningful on a historical time axis")
	}
	if l.Effective.Axis != l.Requested.Axis {
		return fmt.Errorf("effective axis must equal requested axis")
	}
	if !validContextFabricTemporalGrain(l.Grain) {
		return fmt.Errorf("temporal grain is invalid")
	}
	// Effective is narrower than or equal to Requested, never wider. Both
	// Validate calls above already proved the pointers each axis requires
	// are non-nil, so these dereferences are safe.
	switch l.Requested.Axis {
	case ContextFabricTemporalValidTime, ContextFabricTemporalObservedTime:
		if l.Effective.AsOf.After(*l.Requested.AsOf) {
			return fmt.Errorf("effective as_of cannot be after the requested as_of")
		}
	case ContextFabricTemporalRange:
		if l.Effective.Start.Before(*l.Requested.Start) || l.Effective.End.After(*l.Requested.End) {
			return fmt.Errorf("effective window cannot extend beyond the requested window")
		}
	}
	return nil
}

func validContextFabricTemporalGrain(grain ContextFabricTemporalGrain) bool {
	switch grain {
	case ContextFabricGrainInstant, ContextFabricGrainDay, ContextFabricGrainNone:
		return true
	default:
		return false
	}
}

// sameTimeContext compares two ContextFabricTimeContext values by VALUE,
// including through their *time.Time fields. Go's == on the struct would
// compare the pointers themselves, so two contexts naming the same instant
// through different pointers would compare unequal -- which is the normal
// case here, since the label is composed separately from the
// interpretation it must agree with. time.Time.Equal is used rather than
// == so a UTC and a same-instant non-UTC value still match.
func sameTimeContext(a, b ContextFabricTimeContext) bool {
	return a.Axis == b.Axis &&
		sameOptionalTime(a.AsOf, b.AsOf) &&
		sameOptionalTime(a.Start, b.Start) &&
		sameOptionalTime(a.End, b.End)
}

func sameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// validateRequirementJoin enforces that the plan's requirement rows and the
// completeness block's outcome rows describe THE SAME requirements.
//
// It exists because validating the two arrays separately is not the same as
// validating the document. Each array's own rules were enforced -- every plan
// row well formed and uniquely identified, every outcome row well formed and
// agreeing with its own obligation -- and a document whose plan described
// `state/subject/project` beside an outcome row naming
// `state/subject/repository` still passed, because nothing compared them.
// That is the whole value of publishing both: they are joinable, and a join
// that only holds by construction is a join no reader can rely on.
//
// BOTH DIRECTIONS, because each catches a different defect. An outcome naming
// a requirement the plan does not describe means the identity came from
// somewhere other than the derivation. A plan requirement no outcome accounts
// for means a row was planned and then dropped before the seed. Checking one
// direction would leave the other silent.
//
// VACUOUS BY DESIGN when either array is absent, and that is not a hole. A
// turn that derived no requirements has neither, and a result written before
// this layer existed has neither; requiring one to imply the other would make
// every such document invalid. The rule binds exactly when both are present,
// which is when a reader would actually try to join them.
func validateRequirementJoin(r ContextFabricInvestigationResult) error {
	if r.AnswerPlan == nil || len(r.AnswerPlan.Requirements) == 0 {
		return nil
	}
	// NO "every row is unattributed" ESCAPE. An earlier revision returned
	// early when no outcome row carried an identity, reasoning that an
	// unattributed narrowing is a legal state. It is -- but that escape made
	// the rule NON-TOTAL in the one direction that matters: a document with
	// populated plan requirements and only unattributed rows bypassed the
	// "every planned requirement is accounted for" half entirely, which is
	// precisely the state the seed exists to make impossible. A plan that
	// derived requirements always seeds an attributed row per requirement, so
	// zero attributed rows beside a non-empty plan is not an honest absence,
	// it is a lost seed.
	//
	// Individual unattributed rows stay legal and are skipped below; what is
	// no longer legal is ALL of them being unattributed while the plan
	// describes requirements.

	planned := make(map[string]ContextFabricPlanRequirement, len(r.AnswerPlan.Requirements))
	for _, requirement := range r.AnswerPlan.Requirements {
		planned[requirement.Requirement] = requirement
	}
	accounted := make(map[string]bool, len(r.Completeness.Outcomes))
	for _, row := range r.Completeness.Outcomes {
		if row.Requirement == "" {
			continue
		}
		requirement, described := planned[row.Requirement]
		if !described {
			return fmt.Errorf(
				"completeness names an outcome for requirement %q, which the answer plan does not describe",
				row.Requirement)
		}
		if err := validateRowAgainstPlanRequirement(row, requirement); err != nil {
			return err
		}
		accounted[row.Requirement] = true
	}
	for _, requirement := range r.AnswerPlan.Requirements {
		if !accounted[requirement.Requirement] {
			return fmt.Errorf(
				"answer plan describes requirement %q, which no outcome row accounts for",
				requirement.Requirement)
		}
	}
	return nil
}

// validateRowAgainstPlanRequirement checks an outcome row against what its plan
// requirement itself declares, so the join is more than an identity-string
// match. It reads only the kind the requirement declares and the
// obligation-to-kind mirror this package already
// holds; which coordinates name a countable population stays with the
// derivation, never here.
func validateRowAgainstPlanRequirement(row ContextFabricPlanRequirementOutcomeRow, requirement ContextFabricPlanRequirement) error {
	// Only the computed direction: the byte-maximal fixture plans every
	// requirement as a computation on purpose, so a read obligation planned
	// as computed is not refused here.
	if contextFabricAnswerObligationKindByObligation[row.Obligation] == contextFabricObligationKindComputed &&
		requirement.Kind != contextFabricObligationKindComputed {
		return fmt.Errorf(
			"outcome row for requirement %q is for the computed obligation %q, but the answer plan declares the requirement as %q",
			row.Requirement, row.Obligation, requirement.Kind)
	}
	return nil
}

// validateFactScopeCensusOmitted is the one rule for the omitted count that
// accompanies a census: non-negative, and the listed rows plus the omitted
// ones can never exceed the number of decisions the resolver can make (each
// named policy identifies exactly one cell).
func validateFactScopeCensusOmitted(records []ContextFabricFactScopeCensusRecord, omitted int) error {
	if omitted < 0 {
		return fmt.Errorf("fact_scope_census_omitted must be non-negative")
	}
	if len(records)+omitted > ContextFabricFactScopeCensusMaxCount {
		return fmt.Errorf("fact_scope_census exceeds v1 bounds")
	}
	return nil
}

// validateFactScopeCensus is the ONE rule for the served fact-scope census
// (CHAOS-5405 D-d), called by BOTH the canonical result validator and the
// answer-projection validator.
//
// It exists as a function because it was inline in the result validator and
// the projection validator checked nothing at all (codex r3 P2, reproduced
// before this fix: a projection carrying unknown tokens, negative bounds and a
// contradictory measurement validated clean). The API and MCP paths call the
// PROJECTION validator, so the stricter boundary was the one nobody crossed.
//
// One function rather than a second copy: two lists of the same vocabulary is
// how the two boundaries end up disagreeing about the same document, which is
// the shape this file keeps removing.
func validateFactScopeCensus(records []ContextFabricFactScopeCensusRecord, bounds contextFabricBounds) error {
	// CHAOS-5405 D-d: the served fact-scope census. Bounded and range-checked
	// here because the published schema declares these bounds, and a schema
	// that promises what the write path does not enforce lets the service
	// emit a document violating its own contract -- the exact gap
	// TestSchemaAndGoBoundsAgree exists to close.
	//
	// authorized_population_count is checked only when PRESENT: nil is its
	// ruled value for a census that did not complete, and a nil-is-invalid
	// rule here would forbid the very state the field was made nullable for.
	if len(records) > ContextFabricFactScopeCensusMaxCount {
		return fmt.Errorf("fact_scope_census exceeds v1 bounds")
	}
	for i, record := range records {
		if record.TargetLimit < 0 {
			return fmt.Errorf("fact_scope_census[%d]: target_limit must be non-negative", i)
		}
		if record.AdmittedCount < 0 {
			return fmt.Errorf("fact_scope_census[%d]: admitted_count must be non-negative", i)
		}
		if record.AuthorizedPopulationCount != nil && *record.AuthorizedPopulationCount < 0 {
			return fmt.Errorf("fact_scope_census[%d]: authorized_population_count must be non-negative", i)
		}
		// POPULATION_MEASURED AND THE COUNT MUST AGREE (codex r2 F3).
		// nil means the census did not complete and 0 means it completed
		// and found none -- the ONE distinction this record exists to
		// carry. A document asserting `population_measured: false` beside
		// a non-null count, or `true` beside a null one, contradicts
		// itself about exactly that, and both were accepted before this
		// check. Neither is a shape a producer can reach; both are shapes
		// a WRITER can reach, which is what a validator is for.
		if record.PopulationMeasured != (record.AuthorizedPopulationCount != nil) {
			return fmt.Errorf("fact_scope_census[%d]: population_measured=%t disagrees with authorized_population_count -- a measured population carries a count and an unmeasured one carries null",
				i, record.PopulationMeasured)
		}
		// Every string here is a CLOSED TOKEN the domain mints, and this
		// is where that is enforced (codex r2 F3: only the length was
		// checked, so arbitrary values passed). The vocabularies are the
		// ones this package already owns and ContextFabricCoverageDetail
		// already validates against -- no second authority is introduced
		// here, and none may be: a list restated in this file is a list
		// that will drift.
		//
		// THE RUNTIME LENGTH CHECK IS GONE, and its absence is the point.
		// A non-empty value must be a MEMBER, and every member is far shorter
		// than the ceiling, so a length guard beside a membership guard can
		// never be the thing that rejects anything: the battery deleted it and
		// all 5266 tests still passed. A guard no test can kill is not
		// defence in depth, it is code that reads like a check and is not one.
		// ContextFabricFactScopeCensusTokenMaxLength remains as the WIRE
		// declaration, which is what the published schemas carry and what
		// TestSchemaAndGoBoundsAgree binds; membership is the stronger
		// enforcement and is the one that runs.
		//
		// EMPTY IS LEGAL for every field, and deliberately so: basis and
		// axis are genuinely empty on a rung that refused before either
		// was resolved, and rejecting them would reject the very rows D-e
		// added to make a refusal legible. Same `!= ""` guard
		// ContextFabricCoverageDetail.Validate uses on its own tokens.
		for _, field := range []struct {
			name  string
			value string
			valid func(string) bool
		}{
			{"requirement_kind", record.RequirementKind, func(v string) bool {
				return bounds.additiveOK(validFactKind(ContextFabricFactKind(v)), v)
			}},
			{"origin_kind", record.OriginKind, func(v string) bool {
				return bounds.additiveOK(ValidContextFabricSubjectKind(ContextFabricSubjectKind(v)), v)
			}},
			{"policy", record.Policy, func(v string) bool {
				return stringInVocabulary(v, contextFabricFactScopePolicies[:])
			}},
			{"basis", record.Basis, func(v string) bool {
				return stringInVocabulary(v, contextFabricFactScopeBases[:])
			}},
			{"axis", record.Axis, func(v string) bool {
				return ValidContextFabricTemporalAxis(ContextFabricTemporalAxis(v))
			}},
			{"outcome", record.Outcome, func(v string) bool {
				return stringInVocabulary(v, contextFabricFactScopeOutcomes[:])
			}},
		} {
			if field.value != "" && !field.valid(field.value) {
				return fmt.Errorf("fact_scope_census[%d]: %s %q is not a member of its closed vocabulary", i, field.name, field.value)
			}
		}
	}
	return nil
}

func validateInactiveHints(hints []ContextFabricInactiveHint, bounds contextFabricBounds) error {
	if len(hints) > ContextFabricInactiveHintsMax {
		return fmt.Errorf("inactive hints exceed v1 bounds")
	}
	for _, hint := range hints {
		if err := hint.Subject.validate(bounds); err != nil {
			return fmt.Errorf("inactive hints: %w", err)
		}
		if hint.Answer != TeamInactiveReason || hint.Subject.Kind != ContextFabricSubjectTeam {
			return fmt.Errorf("inactive hints must answer %s for a team", TeamInactiveReason)
		}
		if hint.ActiveCanonicalID != "" && !stringLengthBetween(hint.ActiveCanonicalID, 1, 512) {
			return fmt.Errorf("inactive hint active canonical id violates v1 bounds")
		}
	}
	return nil
}

// validateStatusCorrection holds the correction record and its mirror to the
// document: the mirror equals the source, and a record names a status the
// authority is allowed to have served (never complete), a direction that
// starts from the stated model status, and, when it names a deciding row,
// one the completeness block carries.
func (r ContextFabricInvestigationResult) validateStatusCorrection() error {
	source, mirror := r.StatusCorrection, r.Completeness.StatusCorrection
	if (source == nil) != (mirror == nil) || (source != nil && *source != *mirror) {
		return fmt.Errorf("completeness status_correction must equal the result's status_correction")
	}
	if source == nil {
		return nil
	}
	if r.Status != ContextFabricInvestigationPartial && r.Status != ContextFabricInvestigationDegraded {
		return fmt.Errorf("status_correction cannot accompany status %q", r.Status)
	}
	from, ok := ContextFabricStatusCorrectionModelStatus(source.Direction)
	if !ok {
		return fmt.Errorf("status_correction direction %q is not a vocabulary member", source.Direction)
	}
	if source.ReplacedStatus != from {
		return fmt.Errorf("status_correction replaced_status %q does not match direction %q", source.ReplacedStatus, source.Direction)
	}
	if to, _ := ContextFabricStatusCorrectionServedStatus(source.Direction); to != r.Status {
		return fmt.Errorf("status_correction direction %q does not end at the served status %q", source.Direction, r.Status)
	}
	if source.DecidingOutcome != "" && !ValidContextFabricPlanRequirementOutcome(source.DecidingOutcome) {
		return fmt.Errorf("status_correction deciding_outcome %q is not a vocabulary member", source.DecidingOutcome)
	}
	if (source.DecidingRequirement == "") != (source.DecidingOutcome == "") {
		return fmt.Errorf("status_correction deciding_requirement and deciding_outcome are present together or not at all")
	}
	if source.DecidingRequirement != "" {
		for _, row := range r.Completeness.Outcomes {
			if row.Requirement == source.DecidingRequirement && row.Outcome == source.DecidingOutcome {
				return nil
			}
		}
		return fmt.Errorf("status_correction deciding_requirement and deciding_outcome name no completeness outcome row")
	}
	return nil
}

// validateDerivation checks the derived_from/operation pair's shape. It
// cannot check the arithmetic: that needs the supplied fact bundle, which
// SynthesisDraft.ValidateAgainst holds.
func (c ContextFabricClaimedFact) validateDerivation() error {
	if len(c.DerivedFrom) == 0 && c.Operation == "" {
		return nil
	}
	if len(c.DerivedFrom) == 0 || c.Operation == "" {
		return fmt.Errorf("claimed fact derived_from and operation must be set together")
	}
	if c.FactID != "" {
		return fmt.Errorf("claimed fact derived_from excludes fact_id")
	}
	if len(c.DerivedFrom) > ContextFabricDerivationInputsMaxItems {
		return fmt.Errorf("claimed fact derived_from violates v1 bounds")
	}
	switch c.Operation {
	case ContextFabricDerivationSum:
		if len(c.DerivedFrom) < 2 {
			return fmt.Errorf("claimed fact derivation sum needs at least two inputs")
		}
	case ContextFabricDerivationDifference, ContextFabricDerivationRatio:
		if len(c.DerivedFrom) != 2 {
			return fmt.Errorf("claimed fact derivation %s needs exactly two inputs", c.Operation)
		}
	default:
		return fmt.Errorf("claimed fact derivation operation is not in the closed set")
	}
	for _, input := range c.DerivedFrom {
		if !stringLengthBetween(input.FactID, 1, ContextFabricModelMintedIDMaxLength) || !stringLengthBetween(input.Field, 1, ContextFabricClaimedFieldMaxLength) || strings.TrimSpace(input.Field) != input.Field {
			return fmt.Errorf("claimed fact derivation input violates v1 bounds")
		}
	}
	if c.Value.Integer == nil && c.Value.Number == nil {
		return fmt.Errorf("claimed fact derivation value must be numeric")
	}
	return nil
}
