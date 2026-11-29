package graphrank

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/auth"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/hintsource"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// questionProvenanceMarker is the BOUNDED provenance CHAOS-3838's
// question-level SearchQuestion pass records as a candidate's MatchedTerms
// entry (and folds into its ReceiptID derivation), in place of the raw
// question text (codex round-1 P1, fix A).
//
// The raw question is caller-supplied free text with no length bound --
// unlike an interpretation's extracted SubjectTerms, which are short
// phrases -- and contractsv1's SubjectCandidate.Validate() rejects any
// MatchedTerms entry over 512 characters (matchedTermLength,
// contextFabricWriteBounds, internal/contracts/v1/validate_context_fabric_result.go).
// That bound is unexported and therefore cannot be referenced directly from
// here; this literal is deliberately far under it, and
// TestResolveSubjects_SearchQuestionOversizedQuestionStaysContractValid
// cross-checks against the REAL exported Validate() (never a mirrored
// numeric constant), so a future contract tightening trips a test here
// rather than silently reintroducing the P1.
//
// Bracket-wrapped and lowercase so it cannot plausibly collide with a real
// extracted subject term (SubjectTerms are short bare phrases -- "auth
// service", "PR 52" -- never bracket-wrapped). A coincidental collision
// would just dedupe under MergeCandidates' UniqueSorted union, which is
// harmless, not a correctness bug -- this is a legibility choice, not a
// uniqueness guarantee this package enforces.
const questionProvenanceMarker = "[full question]"

// censusProvenanceMarker (CHAOS-3896 Slice C) is mergeCensusAttestedSatisfier's
// own synthetic MatchedTerms/ReceiptID provenance for a satisfier merged in
// from the source census's keyed graph-existence read -- the SAME
// "bracket-wrapped, never plausibly caller-typed" discipline
// questionProvenanceMarker documents, distinguished from it so a reader
// correlating MatchedTerms can tell a question-pass find from a
// census-recovered one.
const censusProvenanceMarker = "[census witness]"

// withoutProvenanceMarkers takes both markers off every candidate as it leaves the
// resolver. They are internal provenance for the merge, and matched_terms is
// served: a refused re-decision and a lone commit both carried one out. Validation
// allows a candidate with no term, which a marker-only candidate then is. The
// markers are reserved: SubjectTerms never yields one, so every marker here is
// synthetic, and the term cap can never drop a real term that only shares its text.
func withoutProvenanceMarkers(candidates []contextfabric.SubjectCandidate) {
	marker := func(term string) bool { return isProvenanceMarker(term) }
	for index, candidate := range candidates {
		if slices.ContainsFunc(candidate.MatchedTerms, marker) {
			candidates[index].MatchedTerms = slices.DeleteFunc(slices.Clone(candidate.MatchedTerms), marker)
		}
	}
}

// isProvenanceMarker reports whether term is one of the two reserved markers.
func isProvenanceMarker(term string) bool {
	return term == censusProvenanceMarker || term == questionProvenanceMarker
}

// matchedTermsCap mirrors contractsv1's own unexported MatchedTerms entry
// count bound (matchedTerms:32, contextFabricWriteBounds) -- see
// questionProvenanceMarker's doc comment for why it is mirrored rather than
// referenced, and which test cross-checks it against the real Validate().
const matchedTermsCap = 32

// capMatchedTermsAfterMerge enforces matchedTermsCap on every candidate,
// dropping ONLY entries equal to marker -- a synthetic provenance literal
// never something a caller typed -- to restore the bound (codex round-1 P1,
// fix A, second half, generalized -- CHAOS-3896 Slice C codex xhigh review
// finding, confirmed and fixed). A candidate already carrying
// matchedTermsCap real, user-meaningful extracted terms overflows by
// exactly one once a synthetic marker unions in; the marker is the entry
// dropped to restore the bound, never a real term.
//
// Walks the WHOLE map rather than tracking which keys the merge touched:
// cheap at resolution scale (at most a few dozen candidates), and simpler
// than threading a touched-set through mergeSearchResults for a property
// that is a pure function of each candidate's own final MatchedTerms. A
// candidate that already exceeded the cap from real terms ALONE (a
// pre-existing, unrelated gap: mergeSearchResults' shared per-term path has
// never capped MatchedTerms) is left as-is here -- this function's job is
// only to keep a PREVIOUSLY-valid candidate valid after a synthetic marker
// unions in, not to retrofit a bound onto per-term merging this ticket did
// not touch.
//
// TWO callers, TWO distinct markers (codex xhigh review finding, CHAOS-3896
// Slice C, confirmed and fixed): questionProvenanceMarker after the
// question-level pass (unchanged, below), and censusProvenanceMarker after
// mergeCensusAttestedSatisfier's own merge
// (mergeCensusAttestedSatisfier, further down this file) -- an EARLIER
// version of this ticket added the census merge without ever re-capping
// for ITS OWN synthetic marker, so a candidate already sitting at exactly
// matchedTermsCap real terms overflowed to 33 once the census witness
// unioned in, and contractsv1's SubjectCandidate.Validate()
// (validate_context_fabric_result.go) rejected the WHOLE investigation
// result at engine.go's result.Validate() call -- a valid census recovery
// converted into a hard validation failure instead of a successful commit.
func capMatchedTermsAfterMerge(candidatesBySubject map[string]contextfabric.SubjectCandidate, marker string) {
	for key, candidate := range candidatesBySubject {
		if len(candidate.MatchedTerms) <= matchedTermsCap {
			continue
		}
		trimmed := make([]string, 0, len(candidate.MatchedTerms))
		for _, term := range candidate.MatchedTerms {
			if term == marker {
				continue
			}
			trimmed = append(trimmed, term)
		}
		candidate.MatchedTerms = trimmed
		candidatesBySubject[key] = candidate
	}
}

// ResolveDeps carries the backend I/O ResolveSubjects needs. Every function
// field is required.
type ResolveDeps struct {
	// WorkItemKeyPrefix is the read behind bindQuestionHandles. nil leaves every
	// ticket key unbound, as does a read that fails.
	WorkItemKeyPrefix WorkItemKeyPrefixFunc
	// questionHandles is bindQuestionHandles' answer for this turn, read once in
	// ResolveSubjectsWithCommitBasis so resolveSubjects and commitNamedHandle see
	// the same set. ResolveDeps is a per-call copy, as outsideRequested is.
	// questionHandlesBound tells an empty set from a set never read: a test that
	// calls commitNamedHandle directly has no turn.
	questionHandles      []BoundHandle
	questionHandlesBound bool
	// ExactHint looks up a subject by exact canonical identity, scoped to
	// the calling organization. ok=false with a nil error means "not
	// found" -- a safe non-match, not an error.
	ExactHint func(ctx context.Context, subject contextfabric.SubjectRef) (node CandidateNode, ok bool, err error)
	// ExactHintInactive is optional. After ExactHint found nothing for a team
	// hint, it reports whether the hint names an inactive team the caller may
	// read, and the one active team of the same name the caller may read
	// ("" when none or more than one). nil means no hint is ever reported
	// inactive.
	ExactHintInactive func(ctx context.Context, subject contextfabric.SubjectRef) (activeTwinID string, inactive bool, err error)
	// Search performs bounded node-scoped hybrid search for term.
	//
	// degraded reports that a retrieval MECHANISM was unavailable for this
	// call -- e.g. CHAOS-3778's vector step timed out, errored, or was fenced
	// off -- so the candidate set may be narrower than a healthy run would
	// produce. It is distinct from truncated: truncated means "there were
	// more results than the budget could show", degraded means "one way of
	// finding results did not run at all". A backend with no optional
	// mechanism always reports false.
	//
	// truncated reports whether the backend's own bound on this result set
	// (e.g. a server-side row LIMIT) means genuinely competing candidates
	// could have been left out before ResolveSubjects ever saw them -- see
	// ResolveFromMergedCandidates' searchTruncated parameter for what that
	// means for auto-commit eligibility. A backend with no such bound (or
	// one that fetched a generous superset with no risk of missing a real
	// competitor) always reports false.
	Search func(ctx context.Context, term string, limit int) (candidates []CandidateNode, truncated bool, degraded bool, err error)
	// Traverse implements observation-to-entity traversal for a matched
	// document/episode node -- see TraverseObservationToSubject, which a
	// backend's own Traverse implementation should call with its own
	// GetNodeEdges/GetNode-equivalent I/O bound in, forwarding allowExactMatch
	// unchanged (codex round-2 P1) -- see NodeCandidate's doc comment for what
	// it gates and why.
	Traverse func(ctx context.Context, term string, observation CandidateNode, allowExactMatch bool) (contextfabric.SubjectCandidate, ObservationTraversal)
	// IsInternal reports whether subject is one of the backend's own
	// bookkeeping nodes (see NodeCandidate's isInternal parameter).
	IsInternal func(contextfabric.SubjectRef) bool
	// TraversalDegraded optionally reports how many Traverse calls in this
	// ResolveSubjects call ended in ObservationTraversalErrored. May be nil.
	TraversalDegraded func(ctx context.Context, orgID string, count int)
	// SubjectCandidatesAuthzDropped (CHAOS-3888) optionally reports how many
	// candidate nodes this ResolveSubjects call found -- via the caller's
	// own explicit SubjectHints (ExactHint) or via per-term/question hybrid
	// search (mergeSearchResults) -- and then excluded SPECIFICALLY because
	// AuthorizedAttributes denied them, as opposed to any other reason
	// NodeCandidate declines a node (not a valid subject, or an internal
	// bookkeeping node). Mirrors TraversalDegraded's exact convention: nil
	// means this backend does not report the signal, and the count is a
	// single aggregate over the whole call, not per-term.
	//
	// Before this ticket, an authorization-filtered candidate was
	// indistinguishable from one that simply never existed -- both
	// disappeared into the same `!ok { continue }`, so a user-facing
	// no_match was structurally identical whether nothing matched or
	// something did and authorization hid it. This is the seam that makes
	// that distinction observable, request-scoped, and content-safe (a
	// count only, never which candidate or why beyond "authorization").
	SubjectCandidatesAuthzDropped func(ctx context.Context, orgID string, count int)
	// SearchQuestion optionally runs ONE additional retrieval pass over the
	// full interpreted QUESTION text, rather than one extracted subject
	// term (CHAOS-3838 / spec L11 -- the "union" read-side lever). Nil
	// means this backend has no such capability (or a configured mechanism
	// declined -- e.g. vector retrieval is off), and ResolveSubjects treats
	// that exactly like "found nothing", never as an error.
	//
	// Called AT MOST ONCE per ResolveSubjects call, after every per-term
	// Search call has already run -- never once per term -- which is what
	// keeps this to the ticket's stated budget of one extra provider call
	// per resolution rather than one per term. Its result merges into the
	// SAME candidatesBySubject map, through the SAME NodeCandidate/
	// MergeCandidates/traversal path every per-term Search result does, so
	// a subject the question-level pass finds competes and corroborates
	// identically to one a term-level pass finds -- see mergeSearchResults.
	SearchQuestion func(ctx context.Context, question string, limit int) (candidates []CandidateNode, truncated bool, degraded bool, err error)
	// SearchKind (CHAOS-4038) is an optional, kind-scoped SUPPLEMENTAL
	// retrieval call: the SAME term-search semantics as Search, additionally
	// constrained to return only nodes of exactly kind, at a small fixed
	// limit -- a coverage FLOOR, never a competing top-K. Nil means this
	// backend has no such capability, and ResolveSubjects skips the whole
	// coverage-floor pass, byte-identical to before this ticket -- the same
	// "not implemented" convention SearchQuestion/AliasLookup already use.
	//
	// Search/SearchQuestion share ONE cross-kind top-K budget
	// (request.Options.MaxSubjectCandidates): a genuinely-present but
	// comparatively lower-relevance-scored kind can be starved out of
	// candidatesBySubject entirely by a more common kind filling that same
	// budget. kindOfferMaterial (chaos3900_structure_offers.go) can then
	// never offer the starved kind, however it is written, because it is a
	// pure reducer over whatever pool it is handed -- CHAOS-4038's own
	// measurement (gen-trial-chaos3742_twoturn) found the oracle kind
	// missing from the pool in the overwhelming majority of positive-arm
	// expected_kind cases. applyKindCoverageFloor
	// (chaos4038_kind_coverage.go) calls this AFTER every other retrieval
	// pass has already run, ONLY for a kind in kindCoverageFloorKinds still
	// absent from candidatesBySubject at that point, and ONLY when
	// confirmedKind is nil (a request that already confirmed a kind has
	// nothing left to disambiguate on this axis) -- strictly additive,
	// exactly like SearchQuestion's own union contract: for the four census
	// kinds (pull_request/work_item/ci_run/pull_request_review), results
	// merge through the SAME NodeCandidate/MergeCandidates/mergeSearchResults
	// path every other pass uses, so a coverage-floor find competes and
	// corroborates identically to one an ordinary pass found, and can only
	// ever ADD a subject or lose an exact-confidence tie to one an earlier
	// pass already found (mergeSearchResults' own last-processed-loses-ties
	// convention). repository/project/team (isAliasLookupScopedKind) are
	// DIFFERENT since CHAOS-4271 codex round 1, finding 1: their finds merge
	// into applyKindCoverageFloor's own private offerOnlyPool, never into
	// candidatesBySubject, so they reach the expected_kind offer but can
	// never rank, corroborate, or commit as this function's own caller
	// (resolve.go) would -- see applyKindCoverageFloor's doc comment
	// (chaos4038_kind_coverage.go) for the full accounting.
	//
	// Scoped to kindCoverageFloorKinds -- CHAOS-4271: all seven offerable
	// kinds, including repository/project/team. A kind AliasLookup above
	// already matched is already present in pool by the time this runs, so
	// applyKindCoverageFloor's own pool-presence check (missingCoverageKinds)
	// skips it without ever reaching this call -- only a kind still absent
	// (whether AliasLookup ran, matched nothing, or does not exist for this
	// backend) reaches SearchKind. A backend with no kind-scoped query path
	// can safely leave this nil.
	SearchKind func(ctx context.Context, term string, kind contextfabric.SubjectKind, limit int) (candidates []CandidateNode, truncated bool, degraded bool, err error)
	// outsideRequested is this resolution's own set of subjects only the
	// requested repository narrowing refused
	// (recordOutsideRequestedRepository). The resolver allocates it; a merge
	// outside a resolution has none and records nothing.
	outsideRequested map[string]struct{}
	// ExactNameCandidates (CHAOS-4348) returns EVERY repository/project/team
	// node (isAliasLookupScopedKind) in this organization's authorized,
	// temporally-valid scope, ONCE per resolution -- not term-scoped, not
	// ranked. applyExactNameArm (chaos4348_reachability.go) filters this
	// fixed set against each of this resolution's OWN terms with the exact
	// same equality check NodeCandidate already applies (label/alias/
	// provider-alias, case-insensitive) -- so a term that equals a node's
	// name exactly reaches candidatesBySubject THROUGH THE REAL Search/merge
	// path (NodeCandidate/mergeSearchResults/identityCollision), never a
	// side pool. Nil means this backend has no such capability and the arm
	// is skipped, byte-identical to before this ticket -- the same
	// "not implemented" convention every other optional hook here uses.
	//
	// Why NOT reuse SearchKind (fulltext, ranked, top-K-bounded): CHAOS-4348
	// found live that repository/project/team names routinely lose the
	// fulltext ranking race against the FAR more numerous other-kind nodes
	// that happen to share a token (verified: kiac's own "chaos-ops" project,
	// crowded out of the top 15 fulltext results entirely by unrelated
	// pull_request/deployment/ci_pipeline_run nodes containing "chaos" or
	// "ops", even though its OWN label equals the term exactly). A ranked
	// top-K query cannot fix that -- the node is not merely low-ranked, it
	// can fail to be RETURNED at all under a small limit. An unranked
	// equality scan over the (small: tens, not tens-of-thousands) set of
	// repository/project/team nodes has no such failure mode.
	//
	// Why always-on rather than hint-gated (unlike the kind-hinted
	// supplemental pass below): an EXACT name match is never a false
	// positive by construction -- NodeCandidate's own matched/aliasMatched/
	// providerMatched checks are what decide relevance, and a term that
	// matches nothing exactly changes nothing. "Always on" costs one cheap,
	// cacheable, unranked query per resolution, not per term.
	//
	// Multi-claimant safety: results feed the SAME identity/identityTerms
	// side-channel every other pass here does (never nil, unlike
	// applyKindCoverageFloor's deliberate nil for these three kinds) -- a
	// SECOND node whose label/alias exactly equals the SAME term (a project
	// and a team both named "chaos-ops", say) trips the EXISTING
	// identityCollision guard (chaos3884_identity.go) exactly as it already
	// does for AliasLookup/ordinary-search exact matches, suppressing an
	// unsafe auto-commit without a new mechanism.
	// truncated (codex review, HIGH; resolved as a disclosure fix, not a
	// new commit-safety gate) reports whether this backend's own fetch
	// bound could have hidden a real match or a same-name rival -- see
	// falkorgraph's own exactNameCandidateQueryLimit doc comment for the
	// "request one more row than the budget" mechanism this expects, AND
	// for why folding this into searchTruncated does NOT block the
	// exactIndex commit gate specifically (resolution.go's own, pre-existing
	// doc comment there: an exact-label match is deliberately allowed to
	// outrank ANY truncation signal, identically for ordinary Search's own
	// exact matches). What this DOES do: reach every other gate that reads
	// searchTruncated (LoneFloor/TopFloor/tied-statistical-top) honestly,
	// and make an incomplete fetch visible in the run's own artifacts
	// instead of silently claiming completeness it did not have. A backend
	// that always returns false here is claiming its own fetch is
	// genuinely unbounded/exhaustive -- never a default to reach for
	// blindly.
	ExactNameCandidates func(ctx context.Context) (candidates []CandidateNode, truncated bool, err error)
	// VectorMechanismConfigured (CHAOS-4154) reports whether this deployment
	// has a LIVE vector-similarity mechanism at all (falkorgraph: a.embedder
	// != nil) -- distinct from VectorMarginCommitThreshold/CalibratedTopK
	// below, which describe whether the CHAOS-3829 margin RESCUE is
	// calibrated, not whether the mechanism runs. The confirmed-kind
	// truncation-scoping mechanism (chaos4154_confirmed_kind_scope.go) needs
	// this because SearchKind has no kind-scoped vector-arm counterpart --
	// kindScopedFulltextSearchNodes' own doc comment (falkorgraph) is
	// explicit that calibrating one blind, with no live corpus to validate
	// an over-fetch depth against, is exactly the kind of guess this repo's
	// CHAOS-3834/CHAOS-3829 calibration discipline rejects. So an exhaustive
	// per-term SearchKind pass can prove the LEXICAL channel complete, but
	// can only be trusted to prove the WHOLE candidate population complete
	// (sol-max's CHAOS-4154 ruling, amendment 2: "SearchQuestion() is also
	// candidate-producing... without one of [the three completeness
	// contracts], kindScopedComplete is a false proof") when this field is
	// false -- no live vector mechanism exists to have surfaced a same-kind
	// rival the lexical pass could not see. false (the zero value) is the
	// safe default for any backend that does not set this: it makes the
	// confirmed-kind-scoped bypass a permanent no-op rather than a false
	// completeness claim, exactly matching a backend with no vector arm at
	// all.
	VectorMechanismConfigured bool
	// ConfirmedKindVectorCensus (CHAOS-4155 Phase 1, SHADOW ONLY -- see
	// chaos4155_confirmed_kind_vector_scope.go's own doc comment for the
	// full design and why this is deliberately NOT the mechanism that lets
	// VectorMechanismConfigured==true stop forcing plan_incomplete) is an
	// optional exact, count-closed, kind-scoped vector completeness
	// census. nil is a safe default for any backend that does not
	// implement this, matching every other optional ResolveDeps hook's
	// nil convention -- attemptConfirmedKindVectorCensus (this file's own
	// call site) reports ConfirmedKindVectorScopeNotAttempted immediately
	// when it is nil. falkorgraph's own production implementation is
	// ALWAYS wired non-nil (codex R1 review, Medium, confirmed: an
	// earlier version of this comment implied the hook itself stays nil
	// absent the env var, which is not what reader.go does) -- it is the
	// FUNCTION BODY that degenerates to a zero-backend-call
	// ConfirmedKindVectorScopeNotAttempted whenever
	// ACR_CONTEXT_FABRIC_CONFIRMED_KIND_VECTOR_CENSUS_MAX_COMPARISONS is
	// unset or no embedder is configured -- so "zero cost" here means no
	// query/embed calls, not a literally-skipped Go function call.
	//
	// Deliberately NO error return: a shadow-arm failure must never fail
	// the resolution it is only observing -- unlike SearchKind, whose
	// failure propagates because a truncated/failed READ genuinely
	// invalidates the population the caller is about to decide over, this
	// census decides NOTHING (see buildConfirmedKindScopedSnapshot's own
	// call site, chaos4154_confirmed_kind_scope.go: this outcome is never
	// consulted for scopeState). Any internal error (dependency failure,
	// count-closure mismatch, malformed row) is captured AS a returned
	// State value instead.
	ConfirmedKindVectorCensus func(ctx context.Context, kind contextfabric.SubjectKind, terms []string) ConfirmedKindVectorCensusOutcome
	// KindScopedSemantic (CHAOS-10941) is an optional kind-scoped semantic
	// retrieval for a frame/receipt/caller-hinted repository/project/team
	// kind: a paraphrase that shares no token with the node ("self-hosted CI
	// executor setup repository") cannot reach it through any lexical arm,
	// and the unscoped vector arm is crowded by high-population kinds and
	// withheld on a historical axis. Its finds are OFFER-ONLY: they never
	// enter candidatesBySubject, never commit, never register an identity
	// claim (applyKindScopedSemanticOffers). nil = no-op, same convention as
	// every optional hook here.
	KindScopedSemantic func(ctx context.Context, term string, kind contextfabric.SubjectKind, limit int) (candidates []CandidateNode, truncated bool, degraded bool, err error)
	// VectorMarginCommitThreshold is CHAOS-3829's per-embedder-identity
	// calibrated M (falkorgraph's retrieval_policy.go RetrievalPolicy.
	// VectorMarginCommitThreshold): the vector-arm top-1/top-2 similarity
	// margin ResolveFromMergedCandidates' commit-path carve-out requires
	// before it will auto-commit a corroborated-but-otherwise-ambiguous
	// top-1. Zero means "uncalibrated for this identity" -- the SAME
	// zero-means-unchanged convention OverFetchMultiplier/EfRuntime already
	// use -- and disables the carve-out entirely, byte-identical to
	// pre-CHAOS-3829 behavior. A backend with no calibrated identity (or no
	// vector retrieval at all) leaves this at its zero value.
	VectorMarginCommitThreshold float64
	// CalibratedTopK is CHAOS-3829 codex r5 K1's (accepted) companion to
	// VectorMarginCommitThreshold: the lexical/vector search depth
	// CalibrateMarginFromReport's oracle measured corroboration AT (pinned
	// 20 for the shipped identity, RetrievalPolicy.CalibratedTopK). Zero
	// means "uncalibrated", the same convention every other calibrated field
	// on this struct uses, and -- together with MaxResultsCap below --
	// disables the carve-out just as surely as
	// VectorMarginCommitThreshold==0 does; see
	// ResolveFromMergedCandidates' effectiveSearchLimit/calibratedTopK
	// envelope for why both bounds are required.
	CalibratedTopK int
	// MaxResultsCap is the backend's own configured per-call result-row cap
	// (falkorgraph: a.config.MaxResults, ACR_CONTEXT_FABRIC_FALKOR_MAX_RESULTS)
	// -- CHAOS-3829 codex r5 K2's (accepted) fix input. ResolveSubjects uses
	// it to compute the REAL, cap-clamped per-call returned-row bound
	// (effectiveSearchLimit) that ResolveFromMergedCandidates' commit-path
	// carve-out gates on, rather than trusting the caller's nominal
	// request.Options.MaxSubjectCandidates alone -- see
	// ResolveFromMergedCandidates' own doc comment (codex r5 K2) for the
	// hazard a mismatched cap otherwise opens. Zero (or <=0) means "no known
	// cap": effectiveSearchLimit then falls back to the request-side value
	// unclamped, which a backend with no such cap (or one that never
	// truncates below the request) can safely leave as the zero value.
	MaxResultsCap int
	// CommitGatePolicy is CHAOS-3857's sweep/measurement override for
	// ResolveFromMergedCandidatesWithGate's three commit-gate thresholds
	// (LoneFloor/TopFloor/TopGap). The ZERO VALUE means "not overridden":
	// ResolveSubjects falls back to graphrank.DefaultCommitGatePolicy()
	// (the calibrated production thresholds), NOT to a zero-threshold
	// policy that would auto-commit everything -- see the call site below.
	// This is a DIFFERENT zero-value convention than
	// VectorMarginCommitThreshold/CalibratedTopK above (whose zero means
	// "carve-out disabled"), because a zero commit-gate floor is never a
	// meaningful "off" state the way a zero margin/topK is; it would be
	// the most PERMISSIVE possible policy, the opposite of what an unset
	// override should mean. A backend with no override leaves this at its
	// zero value and gets exactly today's calibrated behavior.
	CommitGatePolicy CommitGatePolicy
	// RawSignalObserver (CHAOS-3858, measurement-only) is an optional,
	// nil-by-default hook: when set, ResolveSubjects reports the raw
	// pre-remap signal (CandidateNode.VectorSimilarity,
	// LexicalMatchedTerms/LexicalTermCount) for every ACCEPTED candidate --
	// i.e. AFTER NodeCandidate's own authorization/acceptance check, never
	// before, so this cannot become the kind of pre-authorization existence
	// oracle vectorArmSimilarity's own doc comment (mergeSearchResults)
	// warns about: it only ever describes a candidate the caller's own
	// result already contains. No production caller sets this -- every real
	// deployment leaves it nil, and a nil observer is never invoked, so
	// this has no effect on any resolution decision. Exists to let a
	// measurement harness (never a production consumer) compare the raw
	// signal against the remapped Confidence without touching any commit
	// gate.
	RawSignalObserver RawSignalObserver
	// AliasLookup (CHAOS-3884, optional) is a COMPLETE, keyed identity-claimant
	// read: given this resolution's own subject terms, return every subject
	// (any isAliasLookupScopedKind kind -- slice 1: repository, project,
	// team, see that registry's own doc comment for why work_item is
	// deliberately excluded) whose canonical label OR alias/provider-alias
	// set contains any of terms (normalized via NormalizeAliasTerm), keyed
	// by which ORIGINAL term (as passed in, not normalized) it was found
	// for. Unlike Search, this MUST NOT be a ranked/truncatable relevance
	// search -- see the design doc's Option C for the completeness argument
	// (a bounded full-population enumeration over the org's
	// identity-bearing source data, matched in Go, existence-checked
	// against the graph before ever being returned here). Every returned
	// CandidateNode's Mechanism MUST be set to the key class that matched
	// (MatchExact for a label hit, MatchAlias for a bare-name/native-key
	// hit, MatchProviderKey for a provider-variant hit) -- NodeCandidate
	// trusts this AS DECLARED for a lookup-sourced node rather than
	// re-deriving it from attribute text.
	//
	// FromKeyedIdentityLookup MUST be true for every returned CandidateNode
	// UNLESS this SAME call also had at least one claimant fail its own
	// existence check (graph-missing) -- decision 1 (team-lead amendment,
	// 2026-08-17, settled): when that happens, EVERY survivor of the call
	// must have FromKeyedIdentityLookup false instead, not just complete
	// (below). This is not optional hardening: identityCollision
	// (resolution.go) counts the CANDIDATE set, not the table set
	// completeness is proven over, so a claimant that silently vanished
	// from that count would otherwise let a surviving sibling's
	// confidence=1 identity-trust bump (NodeCandidate's identityTrusted,
	// gated on FromKeyedIdentityLookup alone, independent of complete)
	// clear LoneFloor/TopFloor/the CHAOS-3829 rescue on a claim this call
	// never actually proved unique -- complete=false ALONE only ever
	// disabled the one dedicated fast-path switch case, not those three
	// other sites. See falkorgraph's own AliasLookup closure
	// (reader.go) for the reference implementation of this rule.
	//
	// complete=false whenever this resolution's identity view could not be
	// guaranteed complete: a per-call row budget was exceeded, the read
	// timed out, a source-table claimant could not be confirmed present in
	// the graph (existence-check failure folds into incompleteness HERE,
	// rather than as a separately-threaded flag), or this resolution's time
	// axis is non-current (temporal authority stays with the graph; a
	// historical-axis question simply never gets this mechanism -- the
	// implementation decides this via whatever temporal state it already
	// captures for Search/SearchQuestion, exactly the same closure-capture
	// shape those two use rather than a redundant parameter here). false is
	// always the safe default -- it disables the dedicated identity fast
	// path (ResolveFromMergedCandidatesWithGate), and -- ONLY when paired
	// with the FromKeyedIdentityLookup rule above -- never silently commits
	// on an unverified population via any other gate either. nil means
	// "this backend does not implement it" -- ResolveSubjects treats that
	// exactly like complete=false, same convention as SearchQuestion. A
	// genuine backend FAULT (as opposed to a completeness gap) returns a
	// non-nil err, aborting the whole resolution exactly like Search()'s
	// own error handling.
	AliasLookup func(ctx context.Context, orgID string, terms []string) (claimantsByTerm map[string][]CandidateNode, complete bool, err error)
	// ResolutionTracer (CHAOS-3884, team-lead ruling 2026-08-17) is an
	// optional, nil-by-default per-stage event emitter for the resolution
	// CORE -- proof a resolution actually REACHED a mechanism/stage, not
	// an inference from that mechanism's own unit tests passing in
	// isolation. Same shape/pattern as RawSignalObserver: no production
	// caller is required to set it, and a nil tracer is never invoked, so
	// this has no effect on any resolution decision. See ResolutionTracer's
	// own doc comment for the corpus-safety discipline every event field
	// is held to.
	ResolutionTracer ResolutionTracer

	// OperandResolutionSink is the INFO-level, CONTEXT-TAKING observable for
	// comparison resolution. Optional and nil-safe: a backend that does not
	// set it costs nothing and resolves identically.
	//
	// It is a SEPARATE dependency from ResolutionTracer, not an extension of
	// it, for two structural reasons: that tracer builds its own
	// context.Background() so it cannot carry the request context these events
	// exist to correlate by, and it emits at Debug, which is off on a
	// production rig. See comparison_telemetry.go.
	OperandResolutionSink OperandResolutionSink
	// CensusFunc (CHAOS-3899, SHADOW ONLY -- design brief v5 §6 Slice A) is
	// the shadow evidence round's census execution dependency. nil by
	// default -- the same "not wired" convention every other optional
	// dependency here uses (RawSignalObserver, ResolutionTracer): a nil
	// CensusFunc means the shadow round NEVER RUNS, at zero cost, and every
	// existing/production caller that does not set this field gets
	// byte-identical behavior to before this ticket. See
	// RunShadowEvidenceRound's own doc comment for what runs when it is
	// set, and why the round can never influence `resolution` regardless.
	CensusFunc CensusFunc
	// WorkItemLinksUnread reports that a work-item link read of the call failed,
	// so an item it did not prove is unknown, not unlinked, whatever committed.
	// Nil means no such read.
	WorkItemLinksUnread func() bool
	// TeamOwnedRepositories returns the repositories a team currently owns that
	// the caller may read, at most limit (CHAOS-12557: a handle named beside a
	// team is read in them). complete is false when the read was cut or the team
	// owns more. nil: no handle beside a team is read, and today's answer stands.
	TeamOwnedRepositories func(ctx context.Context, team contextfabric.SubjectRef, limit int) (repositories []contextfabric.SubjectRef, complete bool, err error)
	// LinkScopedWorkItemsOf returns, of ids, the work items in a requested
	// repository scope, each with the strongest tier of its admitted links: a
	// read keyed on the ids (CHAOS-12505), decided by the repository walk's own
	// rule. complete is false when the read was cut. nil: a work-item census
	// under a requested repository scope cannot be read, and the round says so
	// (census incomplete).
	LinkScopedWorkItemsOf func(ctx context.Context, scope contextfabric.RequestedScope, ids []string) (tiers map[string]string, complete bool, err error)
	// TeamNarrowing decides subjects under the request's team narrowing by the
	// ownership reach rule (CHAOS-12346; team_narrowing_resolution.go). nil
	// when the request narrows by no team, or the backend does not wire it:
	// resolution is then unchanged.
	TeamNarrowing TeamNarrowingFunc
	// HandleGrammarChecker (CHAOS-3972 P3) is contextfabric.Engine's own
	// offer-time grammar dependency, threaded through unchanged so
	// explicitHandleOfferMaterial (chaos3900_structure_offers.go) can
	// validate request.SubjectHandles the SAME way the production
	// composition root wires it for redemption-time re-verification (see
	// HandleGrammarChecker's own doc comment, internal/contextfabric/structure.go).
	// nil means an explicit subject_handle can never become an offer --
	// the SAME safe degradation HandleGrammarChecker's own doc comment
	// describes.
	HandleGrammarChecker contextfabric.HandleGrammarChecker
	// AnchorMembershipOffersEnabled (CHAOS-4042, team-lead ruling: ship
	// PR2's interim verifier DARK) gates whether anchorOfferMaterial may
	// ever mint a v2 (membership-verify) ambiguous-claimant AnchorOption.
	// false (every production deployment today) is byte-identical to
	// pre-CHAOS-4042 behavior -- no request can mint a v2 anchor offer.
	// PR3 landed the production verifier's remaining two pieces --
	// graphrank.VerifyAnchorClaimantMembership now reconciles against the
	// graph under the redemption request's own pinned binding AND
	// re-authorizes the selected claimant (see that function's own doc
	// comment) -- but this flag STILL stays false in every PR3 commit: the
	// flip to enabled-by-default is a separate, human-ratified
	// per-deployment decision (ACR_CONTEXT_FABRIC_ANCHOR_MEMBERSHIP_ENABLED),
	// never bundled into a code change. Tests that exercise the v2 offer
	// path set this to true directly, bypassing the env gate entirely --
	// see anchorOfferMaterial's own doc comment.
	AnchorMembershipOffersEnabled bool
}

// ResolutionTracer receives ResolveSubjects' own per-stage trace events.
// ONE method, like RawSignalObserver, so adding a new event FIELD later
// never changes this interface's signature -- only ResolutionTraceEvent
// grows.
//
// CORPUS-SAFETY (non-negotiable, built in from the first field, not a
// later hardening pass): every field ResolutionTraceEvent carries is a
// COUNT, ENUM, SUBJECT IDENTIFIER (kind+canonical_id -- the graph's own
// stable id, already the shape trialCandidateMatchProvenance/corpus
// provenance use elsewhere), CONFIDENCE NUMBER, or BOOL. NEVER raw term
// text, NEVER question text, NEVER alias/label/attribute content. A
// caller that needs to correlate two events about the SAME term without
// exposing the term itself must hash it (TermHash below -- the identical
// SHA-256 discipline the corpus's own provenance hash already uses), never
// pass the term string. A resolution trace is the single most likely
// corpus-leak vector this ticket could build; this rule has no exception.
type ResolutionTracer interface {
	Trace(event ResolutionTraceEvent)
}

// traceSummaryIDCap bounds every folded-summary event's own id array
// (RankedCutSummary's own precedent; CorroborationSummary/SurvivorVerdictSummary/
// IdentityGateSummary all reuse it) independently of whatever per-resolution
// budget produced the underlying candidate set -- MaxSubjectCandidates and
// similar knobs are per-deployment tuning values with no upper bound of
// their own, so a large-org resolution must not be able to make any one of
// these Info lines unbounded (the scale ruling: a 1000-candidate crowd must
// not produce a 1000-id array in one log line). A shared constant, not one
// per fold, so every future fold this file adds inherits the same ceiling
// without re-deriving it.
const traceSummaryIDCap = 25

// discardableDecisionTracer (CHAOS-4154, codex R2, Medium, confirmed) wraps
// a real ResolutionTracer for exactly one ResolveFromMergedCandidatesWithGateAndBasis
// call whose OWN resolution the caller may go on to discard. It holds back
// only the "decision"-stage event that call produces -- every other stage
// (corroboration, etc.) still reaches real immediately, unbuffered -- until
// keep() is called, which the caller does only when it actually retains
// this call's resolution. Never call Trace concurrently with itself or with
// keep(): this type has no synchronization, matching every other
// single-goroutine caller in this file.
//
// Why this exists: every OTHER "decision"-stage producer in this file
// traces unconditionally because the resolution it decides IS the one
// returned (see the CHAOS-3896 evidence-census re-decision, which
// unconditionally keeps whatever ResolveFromMergedCandidatesWithGateAndBasis
// returns). CHAOS-4154's own scoped re-decision is the first case in this
// file where that is NOT true -- it is discarded whenever it does not
// commit -- so tracing it unconditionally could leave a "decision" event
// as the LAST one describing a resolution that was never returned,
// contradicting the "last decision event describes the returned
// resolution" invariant readers of this trace (production and this
// ticket's own test helpers alike) rely on.
type discardableDecisionTracer struct {
	real ResolutionTracer
	// captured (CHAOS-4096: widened from *ResolutionTraceEvent to a slice)
	// holds back EVERY "decision"-stage event the wrapped call produces,
	// not just one -- the wrapped call can now emit one per committed
	// subject (a multi-subject commit), and a single-slot capture would
	// silently drop every one but the last when keep() replays it.
	captured          []ResolutionTraceEvent
	capturedRankedCut []ResolutionTraceEvent
	// capturedCorroboration (CHAOS-4417, codex R1 P2, confirmed): a
	// "corroboration" event (resolution.go) names ONE candidate that
	// reached the wrapped call's own population -- exactly the signal a
	// consumer like the two-turn harness's expected_subject_in_pool field
	// (chaos3742_two_turn_confirmation_test.go) reads as proof a candidate
	// reached the REAL, committable pool. Before this field existed,
	// "corroboration" fell through to the unconditional pass-through
	// below and reached the real tracer immediately even when the scoped
	// resolution it describes was ultimately discarded (never merged into
	// 'pool', never kept) -- corrupting that reachability signal for every
	// candidate in a scoped-but-not-kept population. Held back and
	// replayed on keep() exactly like ranked_cut/decision.
	capturedCorroboration []ResolutionTraceEvent
}

// offersOnlyDecisionTracer (CHAOS-4234, codex round-1 finding 3) tags
// every "decision" stage event with OfferedUnderWindowGate=true before
// forwarding it, and passes every other stage through unchanged. Used
// ONLY at the offers-only pass's own first-pass decision call site
// (resolveSubjects, above) -- see that call site's own comment for why
// the tag matters: the resolution this decision belongs to is discarded
// unconditionally, so "Outcome=committed" on an untagged event would read
// as a real commit to anything consuming ResolutionTraceEvent without
// also cross-referencing which mode produced it.
type offersOnlyDecisionTracer struct{ real ResolutionTracer }

func (o offersOnlyDecisionTracer) Trace(event ResolutionTraceEvent) {
	if event.Stage == "decision" {
		event.OfferedUnderWindowGate = true
	}
	if o.real != nil {
		o.real.Trace(event)
	}
}

func (d *discardableDecisionTracer) Trace(event ResolutionTraceEvent) {
	switch event.Stage {
	case "decision":
		d.captured = append(d.captured, event)
		return
	case "ranked_cut":
		// CHAOS-4234: a scoped pass's own ranked_cut batch is discarded
		// with its decision -- otherwise a reader keeping the LAST batch
		// would read a discarded pass's ranks as the final ones.
		d.capturedRankedCut = append(d.capturedRankedCut, event)
		return
	case "corroboration":
		// CHAOS-4417: see capturedCorroboration's own doc comment above.
		d.capturedCorroboration = append(d.capturedCorroboration, event)
		return
	}
	if d.real != nil {
		d.real.Trace(event)
	}
}

// keep forwards every held-back "decision" event (if any -- CHAOS-4096: one
// per committed subject on a multi-subject commit, not just one) to the
// real tracer -- call ONLY when the caller is retaining this call's
// resolution. corroboration events (CHAOS-4417) replay FIRST -- they
// describe candidates BEFORE the decision made over them, mirroring
// ranked_cut's own "before its decision" ordering.
func (d *discardableDecisionTracer) keep() {
	if d.real == nil {
		return
	}
	for _, event := range d.capturedCorroboration {
		d.real.Trace(event)
	}
	for _, event := range d.capturedRankedCut {
		d.real.Trace(event)
	}
	for _, event := range d.captured {
		d.real.Trace(event)
	}
}

// ResolutionTraceEvent is ONE stage event. Stage names which fields are
// populated; every other field stays at its zero value, which is why this
// is one struct rather than one type per stage -- adding a field here is
// additive and never breaks an existing Trace implementation.
type ResolutionTraceEvent struct {
	// RequestID identifies which resolution this event belongs to --
	// already on InvestigationRequest, zero new plumbing (per the ruling:
	// "request.RequestID exists").
	RequestID string
	// Stage is a closed vocabulary: "search", "search_question"
	// (CHAOS-4120), "confirmed_kind_rescue" (CHAOS-4132), "confirmed_kind_scope"
	// (CHAOS-4154), "alias_lookup", "corroboration", "decision",
	// "identity_gate", "identity_universe", "evidence_round", "evidence_probe"
	// (CHAOS-3899), "evidence_census_commit" (CHAOS-3896 Slice C),
	// "evidence_source_native", "evidence_source_native_probe" (CHAOS-3899
	// widening measurement, 2026-08-19), "slice_b_survivor_verdict"
	// (CHAOS-4088), "kind_offer" (CHAOS-4012 v20), "kind_hint_search",
	// "exact_name_search" (CHAOS-4348 -- see traceRetrievalSource,
	// chaos4348_reachability.go; both reuse TermHash/Subject only, no new
	// fields), "low_population_kind_scope" (CHAOS-4417),
	// "decision_summary" (see DecisionEventCount's own doc comment).
	Stage string
	// TermHash (search stage only): SHA-256 hex of the search term, never
	// the term itself -- lets a reader correlate repeat events for the
	// SAME term across a resolution without ever seeing what it was.
	TermHash string
	// SearchResultCount (search/search_question stages): the raw
	// CandidateNode count Search()/SearchQuestion() returned for this
	// call, before authorization/dedup.
	SearchResultCount int
	// Truncated (search/search_question stages, CHAOS-4120): THIS call's
	// own truncated return value, before it is folded into the
	// resolution-wide searchTruncated OR-accumulator (resolve.go). Before
	// this field, a per-term Search() truncation and the question-level
	// SearchQuestion() truncation were indistinguishable: both fed the
	// SAME resolution-wide flag, and only that pooled flag ever reached a
	// trace event (the decision-stage SearchTruncated above). A reader
	// could tell "some pass truncated" but never which one -- the exact
	// per-pass breakdown the CHAOS-4120 question-results decomposition
	// needed and could not get from the artifact. kind_coverage_floor's
	// own KindCoverageFloorTruncated below already carries this same
	// distinction for the coverage floor's SearchKind calls; this field
	// is the missing other two passes, read the identical way (per-event,
	// never resolution-wide).
	Truncated bool
	// AliasLookupComplete/AliasLookupMatchedClaimants (alias_lookup
	// stage): the completeness flag AliasLookup returned, and the TOTAL
	// claimant count across every term (claimantsByTerm's total length)
	// -- never broken down by term or alias content. THIS is the
	// reachability answer: an alias_lookup-stage event firing at all
	// proves AliasLookup was invoked (C1); AliasLookupMatchedClaimants>0
	// proves it found a match (C2).
	AliasLookupComplete         bool
	AliasLookupMatchedClaimants int
	// IdentityLookup (alias_lookup stage) is the IdentityLookupState token of
	// the keyed identity read: complete, incomplete, graph_lag or
	// not_run_time_axis.
	IdentityLookup string
	// AliasLookupTermCount/AliasLookupMatchedKinds: how many terms the lookup
	// was asked about and the distinct subject kinds of its claimants -- counts
	// and closed kinds only, never the terms themselves (they come from the
	// question text).
	AliasLookupTermCount    int
	AliasLookupMatchedKinds []string
	// Subject (corroboration/decision stages): kind+canonical_id, the
	// graph's own stable identifier -- never a label or matched term.
	Subject contextfabric.SubjectRef
	// BaseConfidence/FinalConfidence/DistinctMechanisms (corroboration
	// stage): the pre- and post-CorroboratedConfidence values and the
	// distinct mechanism count it computed from (mechanism.go:213 -- this
	// is exactly where a 0.5 base either does or does not become a
	// trusted 1.0).
	BaseConfidence     float64
	FinalConfidence    float64
	DistinctMechanisms int
	// CorroborationSummary/CorroborationCandidateCount/
	// CorroborationTopIDs/CorroborationMinConfidence/
	// CorroborationMaxConfidence (stage=="corroboration" ONLY):
	// the per-candidate BaseConfidence/FinalConfidence/DistinctMechanisms
	// event above stays at Debug (measured: 96 events in a 90-candidate
	// crowd fixture -- retrieval-pool-sized, the same volume class
	// RankedCutSummary's own per-candidate line already established).
	// This is a SECOND event, discriminated by CorroborationSummary,
	// emitted once per pass (ResolveFromMergedCandidatesWithGateAndBasis's
	// own corroboration loop, mirroring RankedCutSummary's per-pass shape
	// exactly since both fire from the SAME call): how many candidates
	// were corroborated (CorroborationCandidateCount, ALWAYS the true
	// count), the TOP candidates by FinalConfidence (CorroborationTopIDs,
	// capped at traceSummaryIDCap, computed AFTER this pass's own
	// confidence sort so "top" is a real rank, not encounter order), and
	// the confidence spread across the WHOLE pass (CorroborationMinConfidence/
	// CorroborationMaxConfidence, over every candidate, not just the
	// capped top set).
	CorroborationSummary        bool
	CorroborationCandidateCount int
	CorroborationTopIDs         []string
	CorroborationMinConfidence  float64
	CorroborationMaxConfidence  float64
	// Outcome/WinningMechanism (decision stage): "committed" / "ambiguous"
	// / "no_commit", or "displaced" (CHAOS-8408: a candidate pushed out at
	// the cap by the census-attested commit; not counted in the summary).
	// WinningMechanism is the strongest mechanism on the
	// committed/considered candidate (empty for a no-candidate outcome).
	Outcome          string
	WinningMechanism string
	// CommitGate (decision stage, Outcome=="committed" only; reviewer-3884
	// design review, 2026-08-17): a closed vocabulary naming WHICH commit
	// path actually fired -- "exact_index" | "identity_fast_path" |
	// "lone_floor" | "top_of_two" | "vector_margin_rescue" -- empty for any
	// non-committed outcome. WinningMechanism alone cannot answer "which
	// GATE committed this": a MatchAlias candidate can commit via
	// identity_fast_path OR lone_floor, both reporting the identical
	// mechanism string, and that is exactly the distinction that makes the
	// identityTrustUnproven-affected population (candidates the completeness
	// fix blocks at lone_floor/top_of_two -- see IdentityTrustGateBlocked)
	// countable from traces instead of merely inferred.
	CommitGate string
	// IdentityTrustGateBlocked (decision stage; codex xhigh review finding,
	// CHAOS-3891, 2026-08-17; reviewer-3884 design sign-off same day): true
	// when the top-ranked commit-eligible candidate was refused LoneFloor/
	// TopFloor specifically because identityTrustUnproven fired for it
	// (chaos3884_identity.go) -- an identity-trust bump this resolution's
	// own aliasIdentityComplete could not vouch for as proven, so the
	// ordinary strength gates deferred to ambiguous/clarify rather than
	// commit on an unproven uniqueness claim. AliasLookupComplete is ALSO
	// reused on this stage's event (same field, same meaning as on the
	// alias_lookup-stage event -- it is the single aliasIdentityComplete
	// value this whole resolution used) so a reader never has to
	// reconstruct it by correlating a separate alias_lookup event: a
	// truncation-driven non-commit is directly observable as one
	// decision-stage event with Outcome=="ambiguous",
	// AliasLookupComplete==false, IdentityTrustGateBlocked==true, rather
	// than an invisible, unexplained ambiguous outcome.
	//
	// Evaluated only against commitIndex[0] (resolution.go) -- correct
	// today because both the LoneFloor and TopFloor cases that consult
	// identityTrustUnproven can only ever commit commitIndex[0] (reviewer-3884,
	// 2026-08-17: worth flagging so a FUTURE gate that commits a different
	// index does not silently get a stale value here while its own inline
	// gate check stays correct -- that would read as a tracer bug, not a
	// scope bug).
	IdentityTrustGateBlocked bool
	// SearchTruncated (decision stage; CHAOS-3897, 2026-08-17): the SAME
	// resolution-wide searchTruncated signal the commit switch
	// (resolution.go) itself reads, populated onto every decision-stage
	// event this function emits -- not reconstructed downstream. The
	// commit switch's `case searchTruncated` sits BEFORE LoneFloor/
	// TopFloor and short-circuits straight to ambiguous, so without this
	// field an ambiguous decision event with CommitGate=="" cannot tell a
	// reader whether the confidence gates ran and blocked (e.g.
	// IdentityTrustGateBlocked==true, or an ordinary below-floor/below-gap
	// miss) or never ran at all because truncation preempted them first.
	// SearchTruncated==true on an ambiguous event with CommitGate=="" is
	// the truncation-preempted case; SearchTruncated==false there means
	// the gates themselves declined to commit.
	SearchTruncated bool
	// CommitBasis (decision stage, CHAOS-4085): the recorded
	// contextfabric.CommitBasis for the committed subject -- "caller_canonical_id"
	// | "authoritative_identity" | "statistical" -- empty for any
	// non-committed outcome.
	//
	// This is the field that makes a wrong commit ATTRIBUTABLE FROM TRACE
	// ALONE, which the CHAOS-4085 investigation could not do: establishing
	// what had actually happened required reconstructing the commit from
	// captured model-exchange transcripts, because nothing in the trace said
	// which class of proof the commit stood on. CommitGate names which BRANCH
	// fired; CommitBasis names what that branch's decision was WORTH, and the
	// two are not derivable from each other -- exact_index and
	// identity_fast_path both commit at Confidence 1 with an identity-shaped
	// mechanism, and only one of them is a proof (see
	// contextfabric.CommitBasis).
	//
	// Together with TiedStatisticalTop below, a decision-stage event now
	// carries the complete answer to "why did this commit, and how much
	// should we have trusted it": gate, basis, mechanism, tie, truncation.
	CommitBasis string
	// TiedStatisticalTop (decision stage, CHAOS-4085): true when the top two
	// commit-eligible candidates held the SAME sub-1.0 confidence -- the tie
	// half of tiedStatisticalTopUnderTruncation's conjunct, emitted
	// independently of whether the refusal actually fired.
	//
	// Emitted on EVERY decision-stage event, committed or not, and
	// deliberately NOT conflated with the refusal itself: paired with the
	// SearchTruncated field immediately above, a reader can separate the
	// three populations that matter -- a tie WITH truncation, a tie WITHOUT
	// truncation (still rescuable, and still committing today), and
	// truncation without a tie (untouched by CHAOS-4085). A single "refused"
	// boolean would collapse the second and third into the first's absence
	// and make the rule's real reach uncountable.
	//
	// NECESSARY, NOT SUFFICIENT (codex xhigh retroactive review, MEDIUM 2 --
	// an earlier version of this comment claimed the conjunction below
	// simply WAS the refusal, which over-counts). An ambiguous event with
	// TiedStatisticalTop && SearchTruncated && CommitGate=="" is a
	// NECESSARY condition for the tied-rescue refusal, not a sufficient
	// one: this flag reports the TIE alone, independently of whether the
	// rescue was ever ELIGIBLE. The rescue additionally requires
	// unscopedVisibility, a valid CommitGatePolicy, a positive
	// vectorMarginCommitThreshold, non-degraded retrieval, and an
	// effectiveSearchLimit inside [2, calibratedTopK] (see the rescue's own
	// guard, resolution.go). A scoped principal alone -- or an invalid
	// gate, degraded retrieval, an uncalibrated threshold, or a
	// out-of-envelope search limit -- produces the identical conjunction
	// with the rescue never available at all.
	//
	// So a reader counting the refusal from trace gets an UPPER BOUND from
	// this conjunction, and must exclude the ineligible population by other
	// means (the scoped/degraded/uncalibrated dimensions are knowable from
	// deployment configuration and the request's own scope, none of which
	// this event carries). Reporting it as an exact count would overstate
	// the rule's reach.
	TiedStatisticalTop bool
	// SearchCandidateLimit (decision stage, CHAOS-4117): the NOMINAL
	// request.Options.MaxSubjectCandidates this resolution ran with -- the
	// same value threaded into deps.Search/deps.SearchQuestion as their
	// row limit (resolve.go) and into ResolveFromMergedCandidatesWithGate's
	// own `max` parameter. CHAOS-4117 raised the calibrated default from
	// 10 to 20 (falkorgraph.RetrievalPolicy.CalibratedTopK's ceiling); a
	// caller can still request any value the contract allows (1-50), so
	// this field is what makes "which candidate-limit regime produced this
	// decision" answerable from a run's own trace artifacts alone, rather
	// than requiring a reader to cross-reference the request payload (which
	// telemetry never retains) or assume every resolution shared one
	// deployment-wide default. Paired with SearchTruncated: a truncated
	// decision at limit=20 and one at limit=10 are the SAME symptom but
	// different regimes, and only this field tells them apart.
	SearchCandidateLimit int
	// KindCoverageFloorFired/KindCoverageMissingKinds/
	// KindCoverageFloorTruncated (stage=="kind_coverage_floor" ONLY,
	// CHAOS-4086) describe CHAOS-4038's kind-coverage floor: how many floor
	// kinds had ZERO representation in the candidate pool when the pass
	// began, whether the pass actually put a candidate of such a kind into
	// the pool, and whether any of its own SearchKind queries hit their row
	// limit.
	//
	// They are carried on their OWN stage and are ALWAYS ZERO on a decision
	// event. That is deliberate and load-bearing: this floor's truncation
	// and degradation are explicitly excluded from the commit gate's inputs
	// (see the call site in resolve.go), so presenting them beside
	// CommitGate/SearchTruncated -- which ARE gate inputs -- would invite
	// exactly the causal reading the resolver is built to avoid.
	//
	// "Fired" means ADDED SOMETHING (len(added) > 0), not "ran": a floor
	// can run over three missing kinds and find nothing, which is a
	// different finding from one that never ran, and MissingKinds>0 with
	// Fired==false is precisely how a reader tells them apart.
	KindCoverageFloorFired     bool
	KindCoverageMissingKinds   int
	KindCoverageFloorTruncated bool
	// KindCoverageMissingKindsList (stage=="kind_coverage_floor" ONLY,
	// CHAOS-4183 phase 2, team-lead ruling 2026-08-23) is
	// KindCoverageMissingKinds' own kind-IDENTITY twin -- the closed-
	// vocabulary contextfabric.SubjectKind values (as strings) the floor
	// found missing at its own pre-search snapshot, same corpus-safe
	// "kind values only, never a canonical id" discipline
	// KindOfferBoundaryKinds (below) already uses. Added because
	// MissingKinds' bare COUNT could not disambiguate a real CHAOS-4012
	// re-smoke finding: whether the floor searched for the SAME kind a
	// later analysis cares about, or a different one entirely, once more
	// than one floor kind could be in play for a single call.
	KindCoverageMissingKindsList []string
	// ConfirmedKindRescueFired/ConfirmedKindRescueResultCount/
	// ConfirmedKindRescueTruncated (stage=="confirmed_kind_rescue" ONLY,
	// CHAOS-4132) describe applyConfirmedKindRescue's own outcome: a
	// receipt-confirmed kind whose ordinary-search-filtered pool came up
	// EMPTY (its only route into a prior turn's pool was the CHAOS-4038
	// coverage floor, which a confirmed-kind call skips by design) gets a
	// small, bounded, kind-scoped supplemental SearchKind pass before
	// conceding to a guaranteed no_match. This event exists at all ONLY
	// when that rescue was actually attempted (confirmedKind != nil, the
	// filtered pool was empty, and deps.SearchKind != nil) -- its absence
	// on a confirmed-kind call means the rescue was never needed, ordinary
	// search already had the confirmed kind's candidates. Fired means the
	// rescue actually found something (ResultCount > 0), the SAME "added
	// something, not merely ran" convention KindCoverageFloorFired already
	// uses.
	//
	// Truncated is NOT purely observational the way KindCoverageFloorTruncated
	// is: unlike the coverage floor (which only ever adds ONE candidate
	// among many other kinds' candidates already in the pool), this rescue
	// is, when it fires, the SOLE source of the candidates the commit gate
	// is about to decide over. resolve.go folds this value into
	// searchTruncated for exactly that reason -- see its own call site
	// comment.
	ConfirmedKindRescueFired       bool
	ConfirmedKindRescueResultCount int
	ConfirmedKindRescueTruncated   bool
	// KindScopedSemanticResultCount/KindScopedSemanticTruncated/
	// KindScopedSemanticAuthzDropped (stage=="kind_scoped_semantic" ONLY,
	// CHAOS-10941) describe applyKindScopedSemanticOffers' own outcome:
	// how many offer-only finds it returned (0 is a measured miss, not
	// absence), whether the hook cut its own result at the limit, and how
	// many finds authorization dropped. The event exists only when the arm
	// actually ran.
	KindScopedSemanticResultCount  int
	KindScopedSemanticTruncated    bool
	KindScopedSemanticAuthzDropped int
	// KindOfferExplicitHintCount/KindOfferDistinctKindCount/
	// KindOfferSuppressedByCardinality (stage=="kind_offer" ONLY,
	// CHAOS-4012 v20) describe kindOfferMaterial's own suppression check
	// (chaos3900_structure_offers.go): the number of valid, deduped,
	// caller-supplied ExpectedKinds hints; the number of distinct
	// structureOfferKinds-registered kinds actually collected (explicit
	// hints plus pool-derived, deduped) BEFORE the check runs; and whether
	// "explicitCount==0 && len(ranked)<2" fired, leaving KindOptions empty
	// for cardinality reasons rather than because no offerable kind was
	// present at all.
	//
	// Filed to resolve exactly the ambiguity CensusRan/EvidenceRoundEntered
	// (CHAOS-3899/CHAOS-4161) already resolve one layer over: an
	// expected_kind candidate can be genuinely IN the resolved pool
	// (including a CHAOS-4038 coverage-floor rescue, unioned in for offer
	// purposes at this call site) and still never reach KindOptions, because
	// a single-distinct-kind pool has, by kindOfferMaterial's own design,
	// "nothing to disambiguate." KindOfferDistinctKindCount is what tells a
	// reader "genuinely 0 offerable kinds" apart from "exactly 1 -- present,
	// still suppressed" (CHAOS-4012's own open question).
	//
	// UNLIKE KindCoverageFloorFired/ConfirmedKindRescueFired, this event is
	// UNCONDITIONAL: kindOfferMaterial runs on EVERY resolution (not gated
	// on a precondition the way the coverage floor and confirmed-kind
	// rescue are), so this stage fires every time deps.ResolutionTracer is
	// non-nil, corpus-wide, not only for the previously-flagged subset.
	KindOfferExplicitHintCount int
	// KindOfferDeclaredHintCount (CHAOS-4967 codex round 1, P2) mirrors
	// KindOfferExplicitHintCount for the SAME reason -- a reader tracing
	// why KindOfferDistinctKindCount came back N needs to know how many of
	// those N kinds are frame-declared (kindOfferDiagnostics.DeclaredHintCount,
	// chaos3900_structure_offers.go) versus pool-derived, exactly the way
	// ExplicitHintCount already separates caller-declared from pool-derived.
	// No BeforeRepair companion, matching ExplicitHintCount's own shape --
	// only DistinctKindCount/SuppressedByCardinality get before/after pairs.
	KindOfferDeclaredHintCount int
	// KindOfferDeclaredWithheldNotInPoolCount (CHAOS-5218, stage=="kind_offer"
	// ONLY) is kindOfferDiagnostics.DeclaredWithheldNotInPoolCount: how many
	// frame-declared kinds this offer WITHHELD because the full merged pool
	// held no candidate of that kind. A count only -- no kind name, no
	// candidate identity -- matching every other field on this stage except
	// boundary_kinds' own ruled exception. Non-zero is the decision basis for
	// a candidate-kind elimination, so it rides the SAME unconditional
	// kind_offer event rather than a gated one: a reader must be able to tell
	// "declared nothing" from "declared a kind the engine cannot serve"
	// without a harness.
	KindOfferDeclaredWithheldNotInPoolCount int
	// KindOfferDeclaredWithheldKinds (CHAOS-5218, stage=="kind_offer_withheld"
	// ONLY) names WHICH frame-declared kinds were withheld, as
	// closed-vocabulary subject-kind VALUES -- the same ruled exception to
	// this event's "no kind name" discipline that KindOfferBoundaryKinds
	// carries, for the same reason: an operator diagnosing a no_match needs to
	// know which axis went missing from the offer, and a bare count cannot say.
	// Never a canonical id, never candidate identity.
	KindOfferDeclaredWithheldKinds []string
	// KindOfferSuppressedByUnservableDeclaredKind (CHAOS-5218) is
	// kindOfferDiagnostics.SuppressedByUnservableDeclaredKind: the frame declared
	// at least one offerable kind, none of them could be offered, and no explicit
	// caller hint was present, so the expected_kind need was not raised at all.
	// Reported separately from KindOfferSuppressedByCardinality because the two
	// answer different operator questions -- "nothing to disambiguate" versus
	// "the kind this question is about cannot be served".
	KindOfferSuppressedByUnservableDeclaredKind bool
	KindOfferDistinctKindCount                  int
	KindOfferSuppressedByCardinality            bool
	// KindOfferCandidateOfferCount/KindOfferOfferKind (stage=="kind_offer"
	// ONLY, CHAOS-4012 v22) describe candidateOfferMaterial's own
	// independent axis (chaos3900_structure_offers.go): the ranked-
	// candidate-list offer chris ruled for (2026-08-23) fires whenever
	// nothing committed and the pool is non-empty, regardless of
	// KindOfferSuppressedByCardinality -- the two axes are independent, so
	// this pair rides the SAME unconditional "kind_offer" event the three
	// fields above already use, rather than a separate stage.
	// KindOfferCandidateOfferCount is len(CandidateOptions) this call
	// minted (0 when the axis did not fire). KindOfferOfferKind is the
	// closed vocabulary "kind" | "candidate" | "both" | "" summarizing
	// which axis (or both, or neither) fired THIS call, so a reader never
	// has to cross-reference KindOfferSuppressedByCardinality and
	// KindOfferCandidateOfferCount by hand to answer that one question.
	KindOfferCandidateOfferCount int
	KindOfferOfferKind           string
	// KindOfferCandidateOfferLabelsNormalizedCount (stage=="kind_offer"
	// ONLY, CHAOS-4210) is the number of THIS call's CandidateOptions whose
	// Label candidateOfferMaterial had to bound-to-fit the v1 wire contract
	// ([1,200] runes, ContextFabricCandidateOption.Validate()) -- 0 the
	// overwhelming common case (a real title already fits). A candidate's
	// Subject.Label is a real, legitimate title (queryWorkItems' own empty
	// fallback already keeps it non-empty; nothing upstream bounds its
	// length), so an ordinary long title reaching this axis is exactly the
	// decision branch ext65 corpus case index 6 exposed: without this
	// counter, a normalized label is indistinguishable from an unmodified
	// one anywhere in the run's own artifacts (ledger #253 / CHAOS-4210).
	KindOfferCandidateOfferLabelsNormalizedCount int
	// KindOfferBoundaryKinds (stage=="kind_offer" ONLY, CHAOS-4012 v22,
	// team-lead ruling 2026-08-23) is call-boundary-scoped, unlike the
	// existing trace-wide ExpectedInPool (poolContainsKind reads the
	// "corroboration" stage, emitted for the FULL merged pool before final
	// truncation) -- see distinctCandidateKinds' own doc comment
	// (chaos3900_structure_offers.go) for why a candidate can corroborate
	// early and still be gone by the time this stage fires, and why that
	// gap matters for telling "candidate-list can fix this" apart from
	// "upstream truncation already lost it."
	//
	// CHAOS-4183 phase 3 (sol design consult, team-lead ratified
	// 2026-08-23): this field's own MEANING shifted -- it is now the
	// UNFILTERED pre-phase-3 reading (distinctCandidateKinds(kindOfferCandidates),
	// byte-identical to this field's own pre-phase-3 computation) PLUS,
	// ONLY when a stalled resolution's kind-only repair genuinely admitted
	// something, the repaired kind identities appended at the end, in the
	// SAME fixed closed-vocab order projectKindOfferKinds' own `after`
	// return uses. Codex CHAOS-4183 phase-3 review round 1, finding 1
	// (MEDIUM): an earlier version of this field used
	// subjectKindStrings(after) directly -- `after` is
	// distinctOfferableKinds' own STRUCTUREOFFERKINDS-FILTERED value (the
	// value that safely feeds kindOfferMaterial, which filters internally
	// anyway), so a committed resolution whose pool held a non-offerable
	// kind (e.g. document) would have reported FEWER kinds than this field
	// ever did pre-phase-3 -- violating "committed resolutions get the
	// pre-repair boundary unchanged" even though nothing was actually
	// repaired. The corrected computation (call site, below) starts from
	// the unfiltered reading and appends only the genuinely-new repaired
	// tail, so a committed or nothing-absent resolution reduces to the
	// unfiltered list verbatim -- byte-identical to pre-phase-3.
	// KindOfferBoundaryKindsBeforeRepair below carries the SAME unfiltered
	// pre-repair-only reading (distinctCandidateKinds(kindOfferCandidates))
	// unconditionally, so a v25-vs-v26 reader can still ask the pre-repair
	// question this field used to answer alone, even on a row this field
	// itself repaired. See projectKindOfferKinds' own doc comment for the
	// full repair mechanism -- candidate-list (candidateOfferMaterial) is
	// completely UNTOUCHED by this: it still ranks the SAME
	// kindOfferCandidates this field's own unfiltered half still reflects
	// verbatim.
	KindOfferBoundaryKinds []string
	// KindOfferBoundaryKindsBeforeRepair/KindOfferDistinctKindCountBeforeRepair/
	// KindOfferSuppressedByCardinalityBeforeRepair (CHAOS-4183 phase 3,
	// schema v26) are the PRE-repair twins of KindOfferBoundaryKinds/
	// KindOfferDistinctKindCount/KindOfferSuppressedByCardinality --
	// exactly what those three fields computed before this phase's
	// post-decision kind-only boundary completion existed.
	// BoundaryKindsBeforeRepair is UNFILTERED (distinctCandidateKinds'
	// own discipline, matching this field's pre-phase-3 behavior
	// verbatim); DistinctKindCountBeforeRepair/
	// SuppressedByCardinalityBeforeRepair come from calling
	// kindOfferMaterial over the PRE-repair kind list (`before`,
	// projectKindOfferKinds' own return) -- the IDENTICAL cardinality-
	// check logic the post-repair fields use, over the un-repaired input,
	// so the two readings can never drift apart by hand-duplicating that
	// check. Together with the post-repair fields, these are what let a
	// reader measure the repair's own effect directly from one event,
	// rather than needing a v25 artifact to diff against.
	KindOfferBoundaryKindsBeforeRepair           []string
	KindOfferDistinctKindCountBeforeRepair       int
	KindOfferSuppressedByCardinalityBeforeRepair bool
	// HandleOfferCountBeforeGraphSource/HandleOfferGraphDerivedCount/
	// HandleOfferGraphDerivedRejectedCount (CHAOS-4119, schema v27) ride
	// the SAME unconditional "kind_offer" stage every other axis on this
	// event already uses -- handleOfferMaterial, like
	// kindOfferMaterial/candidateOfferMaterial, runs on every resolution.
	// See handleOfferDiagnostics' own doc comment
	// (chaos3900_structure_offers.go) for what each field measures; this is
	// its trace-visible twin, mirrored through SlogResolutionTracer exactly
	// like KindOfferBoundaryKinds/CandidateOfferCount above.
	HandleOfferCountBeforeGraphSource    int
	HandleOfferGraphDerivedCount         int
	HandleOfferGraphDerivedRejectedCount int
	// OfferFloor* (stage=="kind_offer" ONLY) make the offer floor decision
	// rebuildable from the line alone: the floor, every pre-decision
	// candidate (bounded) with its provenance and score, the decision and its
	// reason, and the offers that survived it.
	OfferFloorValue      float64
	OfferFloorPoolCount  int
	OfferFloorRefused    int
	OfferFloorCandidates []string
	OfferFloorDecision   string
	OfferFloorReason     string
	OfferFloorOffers     []string
	// OfferedUnderWindowGate (CHAOS-4234) is true when this resolution
	// ran in offers-only mode under the class-default window gate
	// (contextfabric.OffersOnlyResolution). Set on TWO stages, for two
	// different reasons -- both real events under offers-only mode, no
	// stage this resolution emits leaves it unset:
	//   - "kind_offer" (unconditional, every resolution): the trace-
	//     visible twin of the engine's RecordGatedOfferResolution
	//     telemetry, so a report row can tell "offers composed beside the
	//     window offer" apart from an ordinary decisive turn without
	//     cross-referencing the window canonicalization outcome by hand.
	//   - "decision" (offers-only mode ONLY, codex round-1 finding 3,
	//     offersOnlyDecisionTracer): a "decision" event's own
	//     Outcome=="committed" would otherwise read as a real commit --
	//     under this mode the engine discards resolution/commitBases/
	//     commitDigests unconditionally, so nothing this event describes
	//     ever reaches anywhere decisive. A reader of a "decision" event
	//     MUST check this field before trusting its CommitGate/Outcome.
	OfferedUnderWindowGate bool
	// Rank/Survived/CoverageBypass (stage=="ranked_cut" ONLY, CHAOS-4234)
	// describe ONE candidate's fate at ResolveFromMergedCandidatesWithGateAndBasis'
	// final MaxSubjectCandidates cut (resolution.go): Rank is its 1-based
	// position in the survivors-first ranked order the cut is taken over,
	// Survived is whether it stayed inside the cut (and so reached
	// resolution.Candidates and the offer builders' shared input). One
	// event per candidate, emitted in rank order, so Rank==1 marks the
	// start of a fresh batch -- a re-decision (census merge, scoped
	// commit) emits a fresh batch and a reader keeps the LAST one.
	// CoverageBypass is the companion emitted from resolve.go for a
	// CHAOS-4038 coverage-floor find that the cut dropped but
	// unionCandidatesForOffer still hands to the offer builders: Rank is 0
	// and Survived false on such an event, because the candidate reaches
	// the offer boundary WITHOUT surviving the cut. The harness's own
	// expected_subject_in_pool/expected_subject_rank/
	// expected_subject_at_offer_boundary row fields are derived from these
	// (Subject is the SAME graph canonical id the corroboration/decision
	// events already carry; the harness only ever writes booleans and
	// ranks to a report).
	Rank           int
	Survived       bool
	CoverageBypass bool
	// RankedCutSummary/RankedCutCandidateCount/RankedCutSurvivedCount/
	// RankedCutSurvivedIDs/RankedCutMax (stage=="ranked_cut" ONLY, a
	// rig-visibility fix): the per-candidate Rank/Survived/Subject event above stays
	// at Debug (measured: up to ~1 per pool candidate, unbounded by the
	// resolution's own retrieval size, not the cut budget -- an operator
	// tailing a rig log at the production default cannot afford that
	// volume). This is a SECOND event, emitted once per PASS through
	// ResolveFromMergedCandidatesWithGateAndBasis (RankedCutSummary=true
	// marks it, so a consumer can tell it apart from the per-candidate
	// events sharing the same Stage token), at Info, folding that pass's
	// whole cut into one line: how many candidates were ranked
	// (RankedCutCandidateCount) and how many survived (RankedCutSurvivedCount,
	// ALWAYS the true count, never truncated), plus a SAMPLE of which ones
	// (RankedCutSurvivedIDs, the first N survivors in rank order, capped
	// independently of the configured cut budget `max` so a large-crowd
	// resolution cannot make this one line unbounded), and the threshold
	// applied. No new Stage value -- same closed-vocabulary token, a richer
	// payload.
	//
	// One PASS, not one RESOLUTION -- and NOT a fixed count relative to
	// "decision" either. A resolution can run more than one pass (a
	// confirmed-kind scoped re-decision, an evidence-census re-decision --
	// see resolveSubjects), and each pass traces its own "decision"
	// event(s) unconditionally; this file's existing invariant for that
	// ("several decision events per resolution is normal; the LAST one
	// describes the returned resolution" -- discardableDecisionTracer's own
	// doc comment) is the one this stage shares -- NOT a literal 1:1 count
	// pairing with decision, which does not hold in general:
	//   - a pass whose candidate pool is EMPTY decides (typically a
	//     stalled/no-candidate outcome) but has nothing to cut, so it
	//     emits ZERO ranked_cut summaries for one decision event;
	//   - a pass that commits MULTIPLE subjects (CHAOS-4096: one "decision"
	//     event PER committed subject) still cuts its pool exactly once, so
	//     it emits exactly ONE ranked_cut summary for N decision events.
	// What IS guaranteed, and is the actual property a reader needs: a
	// DISCARDED pass (a scoped re-decision that is not kept) withholds its
	// summary and every decision event TOGETHER -- discardableDecisionTracer
	// buffers both under the same "ranked_cut"/"decision" cases and only
	// replays them via keep(), called only when that pass's resolution is
	// retained. So the LAST ranked_cut summary that reaches the tracer for
	// a given request_id always describes the pass whose resolution was
	// actually returned, exactly like the last decision event does -- even
	// though the two counts need not match.
	//
	// ERROR RETURNS are outside this "returned resolution" framing
	// entirely, and not a gap unique to this event: if resolveSubjects
	// returns an error (e.g. a confirmed-kind scoped-snapshot failure)
	// after the first pass already ran, that pass's summary -- like its
	// own "decision" event, measured to trace in the SAME call before the
	// error surfaces (resolution.go's emission site has the full measured
	// order) -- has already reached the tracer. A summary on a failed
	// request is a log line describing a pass that ran; the caller's own
	// error is the authoritative outcome, exactly as for a stalled decision.
	RankedCutSummary        bool
	RankedCutCandidateCount int
	RankedCutSurvivedCount  int
	RankedCutSurvivedIDs    []string
	RankedCutMax            int
	// Pass (CHAOS-5516, RankedCutSummary and AnchorSlotDisplaced only, for
	// now): which finalization of the owning resolution (resolveSubjects)
	// this event's own pass is, 1-based, in the order they ran -- the same
	// field, same meaning, as thread D's cover events (#496): one notion of
	// "pass" across producers. Lets certify's exactly_one_per_pass guard
	// key multiplicity on (request_id, pass) instead of the byte-identical-
	// except-time heuristic (PR1 RISK-NOTES' documented limit): two lines
	// sharing a pass number is always a defect; two lines with different
	// pass numbers are always legitimate, regardless of whether their other
	// fields happen to coincide.
	Pass int
	// Index/Total (CHAOS-5517): the self-carried bound a
	// MultiplicityBoundedManyPerPass event's own detail line carries --
	// Index is this line's 1-based position within its own scope (a
	// request, or a request+pass for an event that also declares Pass),
	// Total is that scope's own declared cardinality (the SAME value on
	// every line of the scope). certify.Certify (certifyBoundedMany)
	// asserts every line in a scope agrees on Total, that Index covers
	// exactly 1..Total with no gap or duplicate, and that the observed
	// line count equals Total -- the bound is carried on the lines
	// themselves, never asserted only from a spec's own prose (chris's
	// engineering ruling, 2026-09-11). Shared across every
	// BoundedManyPerPass stage the same way Pass is shared across every
	// pass-keyed one -- one notion of "which of how many" across
	// producers, not a second field per stage.
	Index int
	Total int
	// QueriedKind (stage=="kind_hint_search" ONLY; r1 finding, CHAOS-5517):
	// the SubjectKind applyKindHintedPoolSearch's own outer loop is
	// currently querying for -- distinct from Subject.Kind (the RESULT
	// node's own kind, typically but not necessarily the same value).
	// Needed because this stage runs once PER (kind, term) pair: two
	// different kinds queried for the SAME term each independently produce
	// their own index=1..N/total=N sequence, and without QueriedKind in
	// eventspec.KindHintSearch's own Attribution, certify's scoping
	// (request_id, term_hash) alone would wrongly merge the two kinds'
	// otherwise-identical index sequences into one scope and read them as
	// a duplicate.
	QueriedKind string
	// IdentityUniverseComplete (identity_universe stage; chris ruling,
	// 2026-08-17): the RAW devhealthsource.IdentityUniverse completeness
	// flag, BEFORE falkorgraph/reader.go folds it with graphMissing into
	// aliasIdentityComplete -- true unless fetchIdentityKind hit
	// identityUniverseRowBudget (20000) on at least one kind. This is the
	// "turn the silent truncation into a counted, visible event" signal:
	// an identity_universe-stage event firing at all proves the identity
	// reader was invoked for this resolution; IdentityUniverseComplete==false
	// is the source-table truncation itself, independent of whatever the
	// graph-existence check (graphMissing) separately does or does not find
	// -- the two are folded together downstream (aliasIdentityComplete) but
	// are genuinely different failure modes, and this field is the only
	// place the source-side one is visible on its own.
	IdentityUniverseComplete bool
	// FromKeyedIdentityLookup/EligibleKind/AliasMatched/ProviderMatched/
	// GateFired (identity_gate stage ONLY -- team-lead ruling, 2026-08-17,
	// guardrail 6): the ACTUAL confidence-gate INPUTS, emitted from WITHIN
	// NodeCandidate itself (candidate.go), where these are real locals --
	// never reconstructed downstream as a proxy. An earlier version of
	// this event collapsed these into one "IdentityTrusted" bool computed
	// in resolution.go from already-merged/corroborated values (base>=1 +
	// an identity-class mechanism present); that proxy was WRONG in
	// exactly the bug this ticket found live: pre-fix, FromKeyedIdentityLookup
	// could be true while the gate still never fired (aliasMatched false
	// against a stale graph attribute), and the proxy reported
	// IdentityTrusted=false -- hiding the exact bug it existed to expose.
	// Recording the real inputs instead makes the trace PROVE the fix:
	// pre-fix a case reads {FromKeyedIdentityLookup:true, AliasMatched:false,
	// GateFired:false, FinalConfidence:0.755}; post-fix
	// {FromKeyedIdentityLookup:true, GateFired:true, FinalConfidence:1}.
	// FinalConfidence (shared with the corroboration stage above) carries
	// this event's own resulting confidence -- NodeCandidate's PRE-merge
	// value, not corroboration's POST-merge one; the two stages are never
	// emitted for the same call, so there is no ambiguity reading a report
	// by Stage.
	FromKeyedIdentityLookup bool
	EligibleKind            bool
	AliasMatched            bool
	ProviderMatched         bool
	GateFired               bool
	// IdentityGateSummary/IdentityGateCandidateCount/IdentityGateFiredCount/
	// IdentityGateFiredIDs (stage=="identity_gate" ONLY): the
	// per-candidate GateFired/FromKeyedIdentityLookup/etc event above stays
	// at Debug (measured: 90 events on a 90-Repository-candidate crowd,
	// well past the per-operation Info ceiling, same volume class as
	// RankedCutSummary's own per-candidate line). This is a SECOND event,
	// discriminated the same way (a bool marking it apart from the
	// per-candidate events sharing this Stage token), folding the WHOLE
	// ResolveSubjectsWithCommitBasis call's identity-gate activity into one
	// Info line: how many alias-lookup-scoped candidates were checked
	// (IdentityGateCandidateCount) and how many the gate actually fired for
	// (IdentityGateFiredCount, ALWAYS the true count, never truncated),
	// plus a SAMPLE of which ones (IdentityGateFiredIDs, capped at
	// traceSummaryIDCap in the order encountered -- this stage has no
	// natural rank the way a cut does). Emitted once per call (see
	// identityGateSummaryBuffer, ResolveSubjectsWithCommitBasis), not once
	// per pass -- identity_gate fires during candidate merging, before any
	// pass/decision structure exists, so there is no per-pass ambiguity to
	// resolve the way ranked_cut's summary had to. Absent entirely when
	// IdentityGateCandidateCount would be 0 (no alias-lookup-scoped
	// candidate reached the gate this call) -- silence means never
	// reached, the same convention SurvivorVerdict's own doc comment uses.
	IdentityGateSummary        bool
	IdentityGateCandidateCount int
	IdentityGateFiredCount     int
	IdentityGateFiredIDs       []string
	// DecisionEventCount/DecisionCommittedCount/DecisionAmbiguousCount/
	// DecisionNoCommitCount/DecisionCommittedIDs/DecisionCommitGates/
	// DecisionCommitBases (stage=="decision_summary" ONLY): the per-subject
	// decision event above stays at Debug -- it fires once per COMMITTED
	// subject, so a resolution committing a large set produces an unbounded
	// number of them, the same volume class as identity_gate's own
	// per-candidate line. This is a SECOND event folding every decision
	// event of the WHOLE ResolveSubjectsWithCommitBasis call into one Info
	// line.
	//
	// It carries its OWN stage token rather than reusing "decision" with a
	// discriminator bool the way IdentityGateSummary/RankedCutSummary do,
	// because "decision" has an invariant those stages do not: the LAST
	// decision event describes the returned resolution (see
	// discardableDecisionTracer). A summary appended to that stage would
	// become the last one on every resolution, carrying no Subject and no
	// Outcome, and would silently break every reader of that invariant --
	// including this package's own tests, which counted the extra event and
	// caught it.
	//
	// Why this fold and not just the per-subject line at Info: every other
	// stage an operator reads at Info answers what the resolver LOOKED AT.
	// This is the only one that answers what it DECIDED, and a resolution
	// whose decision is invisible cannot be bisected from the log at all --
	// a wrong answer, a refusal and a hold are indistinguishable without it.
	//
	// Counts are per DECISION EVENT, which is the only relationship this
	// emission site can keep: a committing pass emits one event per
	// committed subject, while an ambiguous or empty-pool pass emits exactly
	// one, and a resolution may run more than one pass (see
	// discardableDecisionTracer). DecisionEventCount is therefore the true
	// number of decision events folded, never a pass count, and the three
	// outcome counts sum to it.
	//
	// Emitted on EVERY call, including when DecisionEventCount is 0 --
	// deliberately unlike IdentityGateSummary's absent-when-zero convention.
	// A decision is the one thing a resolution always reaches on any
	// non-erroring path, so a measured zero here means the resolver returned
	// without ever deciding (a bug worth seeing), while ABSENCE of the line
	// means the resolver was never entered at all. Collapsing those two into
	// silence is exactly the ambiguity this fold exists to remove.
	//
	// DecisionCommittedIDs samples the committed subjects' canonical ids,
	// capped at traceSummaryIDCap in the order encountered (this stage has
	// no natural rank the way a cut does); DecisionCommittedCount is ALWAYS
	// the true count, never truncated. DecisionCommitGates/
	// DecisionCommitBases carry the DISTINCT closed-vocabulary gate and
	// basis values seen, also capped -- an outcome alone cannot tell a
	// caller-hint commit from a statistical one, which is the distinction
	// the affirmation gate downstream acts on.
	DecisionEventCount     int
	DecisionCommittedCount int
	DecisionAmbiguousCount int
	DecisionNoCommitCount  int
	DecisionCommittedIDs   []string
	DecisionCommitGates    []string
	DecisionCommitBases    []string
	// DecisionOfferedUnderWindowGate (stage=="decision_summary" ONLY) is
	// true when AT LEAST ONE decision folded into this summary was produced
	// under the offers-only window gate -- a pass whose resolution the
	// engine discards unconditionally, keeping only the StructureOfferMaterial
	// (see offersOnlyDecisionTracer and contextfabric.OffersOnlyResolution).
	//
	// It exists because without it a discarded resolution and a served one
	// print the SAME summary: same committed_count, same committed_ids, same
	// gates. The per-subject decision line already carries this provenance,
	// and carries it because an earlier review found exactly that defect
	// there -- an "outcome=committed" line with no indication the resolution
	// behind it was thrown away. Omitting it from the fold reintroduced that
	// defect at the level an operator actually reads.
	//
	// Derived from the events this buffer already sees, which
	// offersOnlyDecisionTracer has tagged before they arrive -- never
	// re-read from the context, so there is ONE authority for the fact and a
	// summary can never disagree with the per-subject lines beneath it. The
	// claim is deliberately "at least one", not "this call was offers-only":
	// the fold sees per-event tags, and that is the only guarantee this
	// emission site can keep.
	DecisionOfferedUnderWindowGate bool
	// DecisionFrameGate / DecisionRefuseBasis (stage=="decision_summary"
	// ONLY) are the ORDERING VERDICT this resolution ran under: what the
	// frame gate decided at interpretation, and the refuse basis it decided
	// it on.
	//
	// THEY MAKE THE ORDER ITSELF READABLE. Every other key on the summary
	// says what resolution did; these two say what it was ALLOWED to do
	// before it started, which is the property this seam adds and the one a
	// regression in it would otherwise hide -- a gate silently reverted to
	// the shadow it replaced produces byte-identical counts, committed ids,
	// gates and bases on this line. Without them the only symptom at Info
	// would be a substituted subject that looks exactly like a correct one.
	//
	// ALWAYS SET, with explicit `not_proposed` / `none` tokens rather than
	// empty strings, so an absent key means "this build predates the seam"
	// and can never be read as "the gate passed".
	DecisionFrameGate   string
	DecisionRefuseBasis string
	// OfferPoolDisposition is shared by TWO stages, each with its OWN closed
	// vocabulary declared independently in eventspec (the wire key,
	// "disposition", and this Go field are shared; the two stages' Msgs, and
	// therefore certify's own scoping, are not):
	//   - stage=="offer_pool" (per-candidate, pass-scoped): what the
	//     phase-4 offer-pool exclusion did with one candidate --
	//     `vector_only_excluded` (never offered) or `vector_only_demoted` (a
	//     pre-committed arrival stripped back to Proposed so it can clarify
	//     but not commit).
	//   - stage=="anchor_kind_withheld" (per-candidate, request-scoped; r1
	//     class fix, CHAOS-5517): always `anchor_kind_withheld`
	//     (contestSetDisposition) -- resolve.go's own contest-admission
	//     boundary refused this candidate before retrieval ever saw it, an
	//     unrelated reason from the vector-only pair above and never folded
	//     into the same stage (see AnchorKindWithheld's own doc comment,
	//     eventspec/spec.go, for why these two used to collide).
	// No term, no confidence, either way.
	OfferPoolDisposition string
	// OfferPoolAnchorKindWithheld (CHAOS-5422) is how many DISTINCT subjects
	// this question's grouping/scope axis refused the contest, on the folded
	// summary and on the decision line. ALWAYS emitted, explicit zero included:
	// a question that refused nothing must not read like a build where the
	// refusal stopped happening.
	//
	// DISTINCT, and per CALL rather than per resolver pass. The confirmed-kind
	// re-decision resolves over a freshly built pool, so the passes can refuse
	// overlapping-but-different populations; summing double-counts a subject
	// refused twice and taking the last pass's value drops one refused only by
	// the first. The value comes from len() of a set keyed by subject, so
	// neither arithmetic error is expressible.
	//
	// A SEPARATE COUNTER from the vector pair, deliberately: the two act on the
	// same population for unrelated reasons and take unrelated fixes, and
	// folding them would leave an operator unable to tell a retrieval that
	// guessed from a question whose subject was never admissible at all.
	OfferPoolAnchorKindWithheld int
	// OfferPoolAnchorKindWithheldScope is the kind that refusal excluded, or
	// `none`; OfferPoolAnchorKindWithheldReason names what decided it, from
	// contestScope's own closed vocabulary, or `none`. A count alone cannot tell
	// an operator WHICH kind was refused nor on whose authority, and a count
	// with no reason beside it is the shape that makes a refusal look like a
	// retrieval failure. BOTH ALWAYS SET, with explicit `none` tokens.
	OfferPoolAnchorKindWithheldScope  string
	OfferPoolAnchorKindWithheldReason string
	// OfferPoolAnchorKindExempted (CHAOS-5422) is how many DISTINCT subjects of
	// the refused kind were admitted anyway because the CALLER named them by
	// canonical id. ALWAYS emitted, explicit zero included.
	//
	// It exists because an exemption that is silent is indistinguishable from a
	// boundary that was never applied. With this on the line, an operator
	// reading a resolution that committed a member-kind subject can tell "the
	// engine refused nothing here" from "the engine knew, and admitted it on the
	// caller's authority" -- which are the same outcome and completely different
	// facts.
	OfferPoolAnchorKindExempted int
	// CHAOS-5422 PR-C. WHICH subjects were refused, not merely how many.
	//
	// The counts alone leave one regression invisible at Info: a build that
	// refuses the WRONG subject while refusing the same NUMBER of them reads
	// identically on this line. The per-candidate dispositions carry the ids
	// but sit at Debug, which is off in production, so the fact an operator
	// needs to tell "the boundary refused the member" from "the boundary
	// refused the anchor" is not available where they are looking.
	//
	// CAPPED at traceSummaryIDCap while OfferPoolAnchorKindWithheld stays the
	// TRUE count, the same pairing RankedCutSurvivedIDs/Count already uses for
	// the same reason: a large crowd must not turn one Info line into an
	// unbounded array. ALWAYS non-nil, so "nothing was refused" and "this
	// build stopped reporting ids" cannot read alike.
	OfferPoolAnchorKindWithheldIDs []string
	// OfferPoolSummary marks the once-per-call folded offer_pool event, the
	// counterpart of DecisionSummary for this stage. Per-candidate
	// offer_pool lines are retrieval-pool-sized and stay Debug; the summary
	// is the Info-readable count.
	OfferPoolSummary bool
	// OfferPoolVectorOnlyExcluded / OfferPoolVectorOnlyDemoted are that
	// summary's counts, and they are also folded onto the decision summary
	// so ONE Info line answers "what did this resolution decide, and what
	// was it not allowed to consider". Explicit zeros: a resolution that
	// excluded nothing must not read like one where the exclusion never ran.
	OfferPoolVectorOnlyExcluded int
	OfferPoolVectorOnlyDemoted  int
	// OfferPoolBelowFloorExcluded / OfferPoolSimilarityFloor: the candidates
	// withheld for matching by similarity at or below the derived floor, and
	// the floor itself, on the same summary line.
	OfferPoolBelowFloorExcluded int
	OfferPoolSimilarityFloor    float64
	// OfferPoolEmptiedByExclusion reports that this resolution was
	// AMBIGUOUS and had every offerable candidate withheld by the exclusion
	// -- the state that must clarify rather than collapse to `no_match`.
	//
	// ALWAYS emitted, true or false. It is the discriminator between two
	// empties that look identical on every other key of the line ("the
	// graph had nothing" and "the graph had something I may not offer you"),
	// and a field present in only one of its two states cannot be told
	// apart from a build that does not emit it.
	OfferPoolEmptiedByExclusion bool
	// OfferPoolOfferedByKind counts the candidates this pass offered, by
	// subject kind (CHAOS-10033). ALWAYS a non-nil map; empty when none offered.
	OfferPoolOfferedByKind map[string]int
	// CHAOS-5388. What the kind-scoped rescue arm did for each kind THIS
	// QUESTION'S OWN FRAME OR RECEIPT declared, on the same once-per-pass
	// line. ALWAYS a list, never nil: a frame that declared nothing renders
	// an empty list, so "nothing was declared" and "this build stopped
	// reporting" cannot read alike. See declaredKindRescue's own doc comment
	// for why the three failure states take three different fixes.
	DeclaredKindRescue []declaredKindRescue
	// CHAOS-5434. The four keys the ranked-cut SUMMARY carries about the
	// decided scope anchor's reserved slot, populated on EVERY pass through
	// the cut -- including the passes that reserve nothing, which is the
	// point: a missing measurement and a measured zero must never read
	// alike, so `none`/0 are written rather than omitted.
	//
	// AnchorSlotReserved is the kind a slot was held for, or `none`. It
	// reports the DECISION, not whether the slot had to fire.
	// AnchorSlotSource is `receipt`, `confirmed_anchor` or `none`, carried
	// separately for the same reason DecisionAnchorPoolKindScopeSource is:
	// the two sources fail independently and render the same kind.
	// AnchorSlotDisplaced is the number of in-budget candidates the slot
	// evicted (0 or, today, at most 1) -- an int rather than a bool because
	// kindReserveSlotsPerKind is a bound the design may raise.
	// PoolTruncatedN is how many candidates this cut dropped, which is what
	// says whether a slot could have mattered on this pass at all.
	AnchorSlotReserved  string
	AnchorSlotSource    string
	AnchorSlotDisplaced int
	PoolTruncatedN      int
	// AnchorPoolSummary marks the once-per-call `anchor_pool` event
	// (CHAOS-5393) that reports which kind the SCOPE ANCHOR was allowed to
	// resolve under, and where that kind came from. Emitted from the same
	// statement that hands the value to the confirmed-kind filter, so the
	// line reports the value the pool actually obeyed rather than a second
	// derivation of it beside the pool.
	AnchorPoolSummary bool
	// DecisionAnchorPoolKindScope is the admitted anchor kind, or `none`.
	// DecisionAnchorPoolKindScopeSource is `receipt`, `confirmed_anchor` or
	// `none` -- carried separately because the two sources fail
	// independently: a model that stopped emitting scope_anchor_kind and a
	// caller that stopped redeeming anchor receipts produce the SAME
	// admitted kind on the line and need entirely different fixes.
	// DecisionMemberKindConfirmed is the confirmed MEMBER kind, or `none`;
	// the scope means nothing without the kind it widened.
	// DecisionAnchorPoolKindScopeNoneReason (CHAOS-5825) is `not_applicable`
	// when a scope WAS admitted, and otherwise names which of this
	// decision's own two inputs (a receipt-sourced kind, a confirmed
	// anchor+kind pair) was missing -- so a trace showing scope=none can
	// tell "the model never stated one and nothing was carried" apart from
	// "a confirmed anchor existed but the member kind was never confirmed"
	// without re-reading the code.
	//
	// ALL FOUR ALWAYS SET, with explicit `none`/`not_applicable` tokens: a
	// resolution that admitted no anchor kind must never read like a build
	// that stopped deciding one.
	DecisionAnchorPoolKindScope           string
	DecisionAnchorPoolKindScopeSource     string
	DecisionMemberKindConfirmed           string
	DecisionAnchorPoolKindScopeNoneReason string
	// DecisionReservedKinds and DecisionFilterKinds are the WIRING itself,
	// on the line. Without them a consumer silently reverting to the
	// receipt-only value -- the exact defect an adversarial round found
	// twice here -- is invisible at Info: the scope and its source would
	// still read correctly while retrieval, the reserve or the filter acted
	// on a different set. These say what those consumers were actually
	// given. Always a list, never null: an empty set and an absent field
	// must not read alike.
	DecisionReservedKinds []string
	DecisionFilterKinds   []string
	// DecisionSummaryFields (CHAOS-5516, "decision_summary" stage ONLY) is
	// this line's own typed, generated construction (eventspec/gen, off
	// spec.go's DecisionSummary declaration) -- decisionSummaryBuffer.flush()
	// is the one place that builds it (via eventspec.NewDecisionSummaryFields,
	// which requires every field as a parameter), and tracer.go's
	// "decision_summary" case emits it via its own generated SlogArgs()
	// instead of a second, independently hand-typed key list. The individual
	// Decision*/OfferPool* fields above stay exactly as they are for every
	// OTHER stage that already reads them directly (offer_pool's own summary
	// line, decision's own per-candidate line) -- this is an ADDITIONAL
	// field for the one stage migrating, not a replacement of theirs.
	DecisionSummaryFields eventspec.DecisionSummaryFields
	// ShadowOutcome/ShadowReason/ShadowDIdentityHash/ShadowPreconditionUnproven/
	// ShadowUnscopedVisibility/ShadowNonCensusedSurvivor/
	// ShadowHandleGrammarBound/ShadowAnchorUniqueClaimant/ShadowKindsCensused
	// (evidence_round stage ONLY -- CHAOS-3899, design brief v5 §5/§6 Slice
	// A): the shadow evidence round's own per-resolution outcome, SUPPRESSED
	// from ever reaching a real commit-path decision this slice --
	// RunShadowEvidenceRound's Attestation, corpus-safe by construction
	// (ShadowDIdentityHash is D's SHA-256, never handle/anchor text; every
	// other field is a count/enum/bool). One evidence_round event fires per
	// call that reaches past the axis/scope gates -- the non-vacuity proof
	// that the round actually ran (brief §6/§7).
	ShadowOutcome              string
	ShadowReason               string
	ShadowDIdentityHash        string
	ShadowPreconditionUnproven bool
	ShadowUnscopedVisibility   bool
	// ShadowGrantScoped is true when the census ran inside the caller's
	// repository grant (CHAOS-12452); ShadowUnscopedVisibility is then false.
	ShadowGrantScoped         bool
	ShadowNonCensusedSurvivor bool
	// ShadowSurvivorExcludedReason/ShadowTrigger: see
	// Attestation.SurvivorExcludedReason and ShadowEvidenceRoundInput.Trigger.
	ShadowSurvivorExcludedReason string
	ShadowTrigger                string
	ShadowCallerNarrowing        string
	ShadowNarrowedFrom           int
	ShadowNarrowedTo             int
	ShadowHandleGrammarBound     bool
	ShadowAnchorUniqueClaimant   bool
	// ShadowAnchorReceiptConfirmed (CHAOS-4042, sol-max ruling) mirrors
	// Attestation.AnchorReceiptConfirmed -- see that field's own doc
	// comment for why it is traced separately from
	// ShadowAnchorUniqueClaimant rather than folded into it.
	ShadowAnchorReceiptConfirmed bool
	ShadowKindsCensused          int
	// ShadowKindInsensitivityEvaluated/ShadowKindInsensitivityOutcome
	// (evidence_round stage ONLY, CHAOS-4039/sol-max ruling 2026-08-20,
	// adopted plan of record): whether the kind-insensitivity proof was
	// CONSULTED this round -- true only when the round reached a
	// would_commit/would_no_match outcome carrying an EXPLICIT
	// (non-receipt) kind hint -- and, when it was, its own
	// closed-vocabulary verdict ("commit_sound" | "no_match_sound" |
	// "kind_sensitive_outcome").
	//
	// HOW the verdict was obtained depends on the mode below, and the two
	// are NOT interchangeable (codex xhigh review round 3 follow-up --
	// this comment previously claimed kindInsensitivityProof itself always
	// ran, which stopped being true at CHAOS-4079):
	//   - "narrowed": kindInsensitivityProof (chaos3900_structure_offers.go)
	//     genuinely re-censused the PRE-narrowing kind set. Decision-bearing
	//     -- an unsound verdict demotes the round's own Outcome.
	//   - "observed_*": no narrowing was applied, so the pre-narrowing set
	//     IS the set already censused and the identical verdict is DERIVED
	//     arithmetically from this round's own KindAttestations
	//     (kindInsensitivityOutcomeFromRound) rather than re-read. Write-free
	//     and read-free: it issues no census call and demotes nothing.
	// Distinct from
	// ShadowOutcome==would_commit alone: that field cannot tell a reader
	// whether an inferred-tier commit was actually PROVEN kind-insensitive
	// (this proof ran and returned commit_sound) or merely reached that
	// outcome for an unrelated reason (the proof was never evaluated at
	// all, ShadowKindInsensitivityEvaluated==false) -- exactly the gap
	// CHAOS-4039's v4 measurement contract's kind_insensitivity_attested
	// classification needs a production-observed signal for, replacing
	// the prior generic-would_commit-is-good-enough proxy
	// (singleSatisfierVerified) sol-max's ruling found insufficient.
	ShadowKindInsensitivityEvaluated bool
	ShadowKindInsensitivityOutcome   string
	// ShadowKindInsensitivityMode (evidence_round stage ONLY, CHAOS-4079)
	// mirrors Attestation.KindInsensitivityMode: which explicit-kind
	// narrowing situation the two fields above were produced under, from
	// explicitKindNarrowingMode's closed vocabulary ("narrowed" |
	// "observed_no_overlap" | "observed_subsumed"), empty when the probe
	// was not evaluated.
	//
	// A consumer MUST read this alongside the two fields above rather than
	// treating "evaluated && commit_sound" as a uniform attestation. Only
	// "narrowed" means the verdict held across an actual change to the
	// census hypothesis set. An "observed_" mode means the census was
	// never narrowed, so the verdict shows the CENSUS was untouched by the
	// hint -- necessary but not sufficient for "the hint had no
	// influence", because request.ExpectedKinds still reaches explicit-
	// structure member stamping (contextfabric/structure.go) and kind-offer
	// ranking (kindOfferMaterial, this file), neither of which this proof
	// speaks for. The CHAOS-3742 two-turn harness gates its own
	// kind_insensitivity_attested classification on "narrowed" for exactly
	// that reason.
	ShadowKindInsensitivityMode string
	// ShadowHandleInsensitivityEvaluated/ShadowHandleInsensitivityOutcome
	// (evidence_round stage ONLY, CHAOS-4081, team-lead ruling path (a),
	// 2026-08-25) mirror Attestation.HandleInsensitivityEvaluated/
	// HandleInsensitivityOutcome: whether a CONFIRMED explicit
	// subject_handle hint (request.SubjectHandles, never a question-text
	// scan) was probed via kindInsensitivityProof scoped to its own kind
	// alone, and the verdict when it was -- "commit_sound" |
	// "no_match_sound" | "kind_sensitive_outcome", or "probe_error" if the
	// probe's own CensusFunc call panicked (confirmedHandleInsensitivityProbe's
	// probe-local recover, chaos3899_evidence_round.go) -- empty only when
	// truly unevaluated (Evaluated==false).
	//
	// UNLIKE ShadowKindInsensitivity* above, this is NEVER an attestation
	// about the round's own real decisive Outcome -- the round's decisive
	// `handle` discriminator is BindHandles(question) alone, entirely
	// independent of the confirmed hint this field describes (see
	// ShadowEvidenceRoundInput.ConfirmedHandle's own doc comment). A
	// consumer that reads Evaluated==true, Outcome=="commit_sound" as proof
	// the ACTUAL commit was insensitive to the hint is making exactly the
	// claim CHAOS-4081 says this instrument cannot yet make -- this field
	// exists so that gap is OBSERVABLE, not so it can be silently promoted
	// to an attestation.
	ShadowHandleInsensitivityEvaluated bool
	ShadowHandleInsensitivityOutcome   string
	// ShadowCallerHintShortCircuit (evidence_round AND evidence_probe
	// stages, CHAOS-4300, 2026-08-26) is true when this event came from the
	// resolveSubjects caller-hint short circuit's own observability-only
	// shadow-round call rather than the ordinary stalled-resolution call
	// site -- false (the zero value) for every event emitted before this
	// ticket. A commit reached through this short circuit is ALREADY FINAL
	// by the time this event fires (CommitBasisCallerCanonicalID/
	// CommitBasisStatistical, recorded on the sibling "decision" stage event
	// with CommitGate==CommitGateCallerHintShortCircuit) -- this field lets
	// a reader separate that population from the stalled-resolution
	// population without correlating against that separate decision event,
	// which is exactly what the ticket's own measurement pair ("how often
	// caller-sourced commits actually land here vs the census-bearing
	// path") needs to count directly.
	ShadowCallerHintShortCircuit bool
	// CensusKind/CensusComplete/CensusCount/CensusReadAtUnix/CensusProtocol/
	// CensusClosureMismatch/CensusStatementCount/CensusRowsRead/
	// CensusHandleApplied/CensusAnchorApplied (evidence_probe stage ONLY,
	// CHAOS-3899): ONE per-kind census receipt -- brief §1.3(3), "Per-kind,
	// never aggregated across kinds". CensusReadAtUnix is the aggregate
	// statement's own now64() receipt as a Unix epoch (never zero for a
	// successfully executed census); CensusProtocol is always
	// "aggregate_first" per the brief's pin.
	CensusKind            contextfabric.SubjectKind
	CensusComplete        bool
	CensusCount           int
	CensusReadAtUnix      int64
	CensusProtocol        string
	CensusClosureMismatch bool
	CensusStatementCount  int
	CensusRowsRead        int
	CensusHandleApplied   bool
	CensusAnchorApplied   bool
	// CensusRepositoryFilterApplied: the census applied the caller's repository
	// narrowing inside its own query, so CensusCount is already inside it.
	CensusRepositoryFilterApplied bool
	// GraphExistenceOK/CensusCommitReason (evidence_census_commit stage
	// ONLY, CHAOS-3896 Slice C, design brief v6 §1.4/§5): the keyed graph
	// existence read's own outcome for the ONE satisfier a decisive census
	// named -- Outcome (shared with corroboration/decision) is "merged"
	// (found, authorized, added to the candidate pool) or "refused"
	// (GraphExistenceOK=false: no node, graph_missing_satisfier;
	// GraphExistenceOK=true but still refused: found yet NodeCandidate
	// declined it -- unauthorized, invalid, or internal). CensusCommitReason
	// carries the closed-vocabulary DegradationReason (§4) ONLY for the
	// graph_missing_satisfier case; empty otherwise -- an authorization
	// decline has no dedicated reason token (brief §1.4: "unauthorized ->
	// no commit (and no oracle...)"), so leaving it empty is not a gap.
	// Whether the SUBSEQUENT re-decision call actually committed is a
	// SEPARATE, already-existing decision-stage event (CommitGate=="evidence_census")
	// -- this event only ever describes the graph read half.
	GraphExistenceOK   bool
	CensusCommitReason string
	// CensusCommitHandleExplicit is true when the evidence_census_commit
	// event came from a caller-explicit subject_handle rather than the
	// shadow round's attested satisfier.
	CensusCommitHandleExplicit bool
	// CensusListed, CensusListingReads, CensusListingRefused,
	// CensusListingElapsedMs, CensusListingOutcome and CensusListingReason
	// (evidence_census_listing stage only, CHAOS-12467): what listing a census's
	// satisfiers as candidates did. Counts and closed values, never an id: the
	// satisfier ids are not traced (slice B doc §4). CensusCount carries the count
	// the listing spoke for.
	CensusListed           int
	CensusListingReads     int
	CensusListingRefused   int
	CensusListingElapsedMs int64
	CensusListingOutcome   string
	CensusListingReason    string
	// ShadowSourceNativeMatchCount/ShadowSourceNativeAnyResolved
	// (evidence_source_native stage ONLY, CHAOS-3899 WIDENING measurement --
	// chris-ratified pre-registered shadow measurement, 2026-08-19): the
	// source-native identifier grammar registry's own aggregate result for
	// this resolution -- total syntactic matches across every
	// sourceNativeGrammarRegistry entry, and whether AT LEAST ONE of them
	// resolved to a unique identity-universe claimant (BindSourceNativeHandles'
	// own completeness+uniqueness read, chaos3899_source_native_grammar.go).
	// SHADOW-ONLY: this stage's own event, like evidence_round/evidence_probe,
	// is never consumed by anything but a tracer -- see
	// BindSourceNativeHandles' doc comment for the structural guarantee.
	// One evidence_source_native event fires per resolution that reaches
	// past the round's own axis/scope gates (mirrors evidence_round's own
	// non-vacuity proof), independent of whether the ORIGINAL 3-entry
	// handleGrammarRegistry itself bound anything.
	ShadowSourceNativeMatchCount  int
	ShadowSourceNativeAnyResolved bool
	// ShadowSourceNativeGrammar/ShadowSourceNativeResolved/ShadowSourceNativeKind
	// (evidence_source_native_probe stage ONLY, CHAOS-3899 WIDENING
	// measurement): ONE per-match receipt -- mirrors evidence_probe's own
	// "per-kind, never aggregated" discipline, applied one level down to
	// "per grammar match". ShadowSourceNativeGrammar is the registry
	// entry's own FIXED name (safe to trace, never derived from question
	// text -- identical discipline to BoundHandle.Grammar); the matched
	// LITERAL TEXT itself (SourceNativeBind.Term) is in-process provenance
	// ONLY and is never placed on this or any other event field.
	// ShadowSourceNativeKind is populated only when ShadowSourceNativeResolved
	// is true (the resolved claimant's own kind, a closed enum -- same
	// discipline as CensusKind above).
	ShadowSourceNativeGrammar  string
	ShadowSourceNativeResolved bool
	ShadowSourceNativeKind     contextfabric.SubjectKind
	// SurvivorVerdict (slice_b_survivor_verdict stage ONLY, CHAOS-4088):
	// "neutral" or "eliminated" -- SurvivorsFirstOrder's own
	// candidateSurvivorVerdict for Subject (chaos3896_slice_b_presentation.go),
	// traced for the FIRST time by this field. Before it existed, a
	// candidate's post-hoc position in a reordered list could not be
	// attributed: a candidate sitting after the survivors could be
	// positively census-eliminated OR simply have ranked lower on its own
	// raw signal, and nothing distinguished the two from outside the
	// process. One event per candidate SurvivorsFirstOrder actually
	// classified (verdictNeutral included, not only eliminated -- the
	// silence-vs-neutral ambiguity elsewhere on this file is exactly what
	// evidence_round's own always-fires convention avoids, and this
	// mirrors it): absence of ANY slice_b_survivor_verdict event for a
	// resolution therefore means SurvivorsFirstOrder was never reached at
	// all (ReasonBudgetExhausted's own short-circuit, or the outer
	// deps.CensusFunc/stalled gate in resolve.go never opened), never that
	// every candidate happened to classify as neutral. TRACE-ONLY, per
	// team-lead's ruling on this ticket: nothing here feeds back into
	// resolution.Status/Committed/Candidates order -- SurvivorsFirstOrder's
	// own return value, computed identically whether or not a tracer is
	// wired, is what actually decides that. Ephemeral (this log line is
	// the only place the verdict is recorded) until CHAOS-4087 makes
	// commit-basis-shaped traces durable, at which point this signal is a
	// candidate for that same treatment.
	SurvivorVerdict string
	// SurvivorVerdictSummary/SurvivorVerdictCandidateCount/
	// SurvivorVerdictNeutralCount/SurvivorVerdictEliminatedCount/
	// SurvivorVerdictEliminatedIDs (stage=="slice_b_survivor_verdict"
	// ONLY): the per-candidate SurvivorVerdict event above
	// stays at Debug (measured: bounded by the FINAL candidate list, which
	// the scale ruling treats as unbounded -- MaxSubjectCandidates carries
	// no ceiling of its own). This is a SECOND event, discriminated by
	// SurvivorVerdictSummary, emitted once per SurvivorsFirstOrder call:
	// the total classified (SurvivorVerdictCandidateCount, ALWAYS the true
	// count), the neutral/eliminated split (SurvivorVerdictNeutralCount/
	// SurvivorVerdictEliminatedCount), and which candidates were
	// eliminated (SurvivorVerdictEliminatedIDs, capped at
	// traceSummaryIDCap, in the order SurvivorsFirstOrder classified them
	// -- the eliminated set, not neutral, since an elimination is the
	// outcome-affecting fact an operator needs to see, exactly like
	// RankedCutSummary's own survived_ids names the KEPT set, the
	// consequential half of that cut). Same "absence means never reached"
	// convention as the per-candidate event above: absent entirely when
	// SurvivorVerdictCandidateCount would be 0.
	SurvivorVerdictSummary         bool
	SurvivorVerdictCandidateCount  int
	SurvivorVerdictNeutralCount    int
	SurvivorVerdictEliminatedCount int
	SurvivorVerdictEliminatedIDs   []string
	// PopulationBasis (decision stage ONLY, CHAOS-4154): closed vocabulary
	// naming WHICH candidate population a STATISTICAL commit (CommitBasis ==
	// "statistical") was actually decided over --
	// "resolution_wide_untruncated" (the ordinary, unscoped pool; this
	// resolution's own SearchTruncated, on this SAME event, was false),
	// "confirmed_kind_scoped_complete" (the isolated, exhaustively-proven-
	// complete confirmed-kind census chaos4154_confirmed_kind_scope.go
	// builds when the ordinary pool's own truncation would otherwise have
	// blocked an already-decisive confirmed-kind commit), or "none" (no
	// commit, a NON-statistical commit, OR the narrow CHAOS-3810
	// exact-label-survives-truncation carve-out -- that carve-out trusts
	// STRING EQUALITY, not any claim about population completeness, so it
	// deliberately makes no population-basis claim either). See
	// ResolveFromMergedCandidatesWithGateAndBasis's own populationBasis
	// local for the exact derivation. NEVER "resolution_wide_untruncated"
	// on an event whose own SearchTruncated is true -- see
	// TestResolveFromMergedCandidatesWithGateAndBasis_PopulationBasisInvariant's
	// "confirmed-kind-scoped commit" case.
	PopulationBasis string
	// ConfirmedKindScopeState/ConfirmedKindScopeCandidateCount (stage ==
	// "confirmed_kind_scope" ONLY, CHAOS-4154): describes
	// buildConfirmedKindScopedSnapshot's own outcome for this resolution --
	// see that function's doc comment (chaos4154_confirmed_kind_scope.go)
	// for the closed vocabulary ConfirmedKindScopeState carries
	// ("not_attempted" | "complete" | "truncated" | "failed" |
	// "plan_incomplete") and exactly what each means.
	// ConfirmedKindScopeCandidateCount is the isolated snapshot's own
	// candidate count (0 whenever State != "complete", since an incomplete
	// snapshot is never handed to the gate as a decision population).
	ConfirmedKindScopeState          string
	ConfirmedKindScopeCandidateCount int
	// LowPopulationKindScopeKind/LowPopulationKindScopeState/
	// LowPopulationKindScopeCandidateCount (stage ==
	// "low_population_kind_scope" ONLY, CHAOS-4417): the PRE-CONFIRMATION
	// analog of ConfirmedKindScope* above -- describes ONE
	// buildConfirmedKindScopedSnapshot attempt for ONE member of
	// chaos4417LowPopulationScopedKinds (chaos4417_low_population_kind_scope.go).
	// Unlike the confirmed-kind case, this mechanism has no single kind to
	// report on -- it tries up to three (repository/project/team), so
	// EVERY attempt fires its own event and LowPopulationKindScopeKind
	// (a closed-vocabulary contextfabric.SubjectKind value, never a term
	// or label -- permitted under this type's own corpus-safety rule
	// above, which allows ENUM values) disambiguates which one. State and
	// CandidateCount share ConfirmedKindScopeState/
	// ConfirmedKindScopeCandidateCount's exact vocabulary and meaning.
	LowPopulationKindScopeKind           string
	LowPopulationKindScopeState          string
	LowPopulationKindScopeCandidateCount int
	// LowPopulationKindScopeOutcome (stage == "low_population_kind_scope",
	// empty LowPopulationKindScopeKind ONLY -- the rescue's own summary
	// event, distinct from its per-kind events above): closed vocabulary,
	// see the lowPopulationKindScopeOutcome* consts
	// (chaos4417_low_population_kind_scope.go) for the full list and what
	// each means. Fired exactly once per applyLowPopulationKindScopedRescue
	// call, regardless of outcome -- codex R1 P2 (CHAOS-4417): a reader
	// must always be able to tell why this rescue declined without
	// reconstructing it from the (possibly discarded) union decision event.
	LowPopulationKindScopeOutcome string
	// AnchorOfferLabelsNormalizedCount (stage=="anchor_offer" ONLY,
	// CHAOS-4210) is the number of THIS call's AnchorOptions (either the V1
	// or V2 shape -- anchorOfferMaterial dispatches to exactly one) whose
	// Label anchorOfferLabel had to bound-to-fit the v1 wire contract
	// ([1,200] runes, ContextFabricAnchorOption.Validate()) -- 0 the
	// overwhelming common case. Mirrors
	// KindOfferCandidateOfferLabelsNormalizedCount's own doc comment (same
	// defect class, the anchor axis's own identity-universe Label instead
	// of the candidate axis's Subject.Label): a real display name has no
	// upstream length guard, so this is the SAME decision branch that must
	// be diagnosable from the run's own artifacts, not silently applied.
	// Rides its OWN "anchor_offer" stage (not "kind_offer") because
	// anchorOfferMaterial is called and traced independently in resolve.go,
	// not alongside kind/candidate/handle's shared call site.
	AnchorOfferLabelsNormalizedCount int
	// ConfirmedKindVectorScope* (stage == "confirmed_kind_scope" ONLY,
	// CHAOS-4155 Phase 1, SHADOW telemetry): describes
	// attemptConfirmedKindVectorCensus's own outcome -- see
	// chaos4155_confirmed_kind_vector_scope.go's doc comment for the closed
	// vocabulary ConfirmedKindVectorScopeState carries and why NONE of
	// these fields are ever consulted by any commit decision in this PR.
	// Populated only when ConfirmedKindScopeState=="plan_incomplete" (the
	// one case chaos4154_confirmed_kind_scope.go's own state machine
	// reaches this shadow arm from); every other stage-firing leaves these
	// at their zero value (State=="", read as "not attempted" by any
	// consumer, same convention as the CHAOS-4154 fields above).
	ConfirmedKindVectorScopeState              string
	ConfirmedKindVectorScopePopulationCount    int64
	ConfirmedKindVectorScopeEnumeratedCount    int64
	ConfirmedKindVectorScopeMalformedCount     int64
	ConfirmedKindVectorScopeQueryCount         int
	ConfirmedKindVectorScopeQueriesScored      int
	ConfirmedKindVectorScopeComparisonCount    int64
	ConfirmedKindVectorScopeRivalCountAboveTau int64
	ConfirmedKindVectorScopeSnapshotStable     bool
	ConfirmedKindVectorScopeDurationMS         int64
	// PageHint* (stage == "page_hint_lookup" ONLY, CHAOS-12230): how this
	// call's Ask Dev page-context subject hints resolved -- see
	// pageHintLookupTally (page_hint_lookup.go) for the one-outcome-per-hint
	// rule. Counts, one bool and subject-kind keys only: never the hint's id
	// or label.
	// WorkItemKey* (stage == "work_item_key_gate" ONLY, CHAOS-12463): counts, and
	// no token, of the ticket-key shapes in one question.
	WorkItemKeyTokens  int
	WorkItemKeysHeld   int
	WorkItemKeysUnread int
	// RepositoryReference* (stage == "repository_reference_row" ONLY,
	// CHAOS-12642): counts, and no reference, of what the stored rows showed
	// each owner/repo#N reference in one question to name.
	RepositoryReferences               int
	RepositoryReferencePullRequestRows int
	RepositoryReferenceWorkItemRows    int
	RepositoryReferencesNotFound       int
	RepositoryReferencesUnread         int
	PageHintCount                      int
	PageHintExactHit                   int
	PageHintLabelFallback              int
	PageHintUnresolved                 int
	PageHintSearchFallback             bool
	PageHintExactHitByKind             map[string]int
	PageHintLabelFallbackByKind        map[string]int
	PageHintUnresolvedByKind           map[string]int
	// PageHintOtherKindByKind counts the page hints dropped because the question
	// asks for another kind (CHAOS-12555), by the hint's own kind.
	PageHintOtherKind       int
	PageHintOtherKindByKind map[string]int
}

// traceTermHash is the ONE place a search term is ever hashed for
// ResolutionTraceEvent.TermHash -- SHA-256 hex, the identical discipline
// the corpus's own provenance hash (CorpusSHA256) already uses. Never
// called with anything else; never reversed or looked up anywhere.
func traceTermHash(term string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(term))))
	return hex.EncodeToString(sum[:])
}

// RawSignalObserver is the CHAOS-3858 measurement-only capture port -- see
// ResolveDeps.RawSignalObserver's doc comment for the "never before
// authorization, never a production consumer" scope this is held to.
//
// CHAOS-3890: ObserveCandidate takes ctx (it did not before) solely so a
// production implementation can correlate its own emission back to the
// request via observability.RequestIDFromContext(ctx) -- the same
// ambient, ctx-carried mechanism api/app.go's requestIDMiddleware already
// attaches to every hosted request, rather than threading a new RequestID
// parameter through this interface. This is additive to every existing
// implementation's BEHAVIOR (a measurement harness that ignores ctx is
// unaffected); only the signature changed.
type RawSignalObserver interface {
	// ObserveCandidate reports one accepted candidate's raw retrieval
	// signal. subjectKey is SubjectKey(candidate.Subject) -- the same
	// identity the trial harness's own committed_matches/
	// top_non_committed_match provenance already keys on -- and node is the
	// FULL CandidateNode NodeCandidate just accepted, so an observer can
	// read whichever raw field its mechanism populated (VectorSimilarity
	// for MatchVector, LexicalMatchedTerms/LexicalTermCount for
	// MatchLexical) without this interface needing to grow a new method
	// per mechanism.
	ObserveCandidate(ctx context.Context, subjectKey string, node CandidateNode)
}

// ResolveSubjects resolves the committed/candidate subjects for an
// investigation request: exact caller-supplied hints first (short-circuiting
// on any caller-explicit one that resolves), then hybrid search over the
// interpreted subject terms with observation-to-entity traversal, merged and
// ranked by ResolveFromMergedCandidates. Ported from
// zepgraph.(*Adapter).ResolveSubjects's body, deduplicated so every graph
// backend shares the exact same resolution/ranking/ambiguity behavior.
//
// CHAOS-3900 P1.C: also returns the structure-offer material this same
// resolution pass derives (expected_kind candidates from the SAME
// candidate pool -- see kindOfferMaterial, chaos3900_structure_offers.go).
// Every early-return error path returns a zero StructureOfferMaterial{};
// the exact-hint short-circuit below returns one too (a caller-supplied
// hint that resolved exactly is already decisive on subject identity, so
// there is nothing on this axis left to disambiguate).
// CHAOS-4085: the BASIS-DISCARDING wrapper. Kept at the original signature
// so this package's ~80 existing call sites are untouched; production goes
// through ResolveSubjectsWithCommitBasis. Discarding is safe by
// construction -- an absent basis reads back as CommitBasisUnknown, which
// IdentityProven reports false, which is the STRICT treatment.
func ResolveSubjects(ctx context.Context, principal storage.Principal, request contextfabric.InvestigationRequest, interpreted contextfabric.InterpretedQuestion, deps ResolveDeps, confirmedKind *contextfabric.ConfirmedExpectedKind, confirmedAnchor *contextfabric.ConfirmedAnchorSelection) (contextfabric.SubjectResolution, contextfabric.StructureOfferMaterial, error) {
	// SEAM 7 (CHAOS-4736): the wrapper passes NO FRAME. It is the
	// basis-discarding convenience form used by this package's own tests,
	// not the production path; production goes through
	// ResolveSubjectsWithCommitBasis, which the adapter calls with the
	// carried frame. A nil frame yields no kind hints, which is the same
	// fail-safe the deleted keyword matcher documented for a question whose
	// text gave no signal -- "no hint, no call", byte-identical pool.
	resolution, offerMaterial, _, _, err := ResolveSubjectsWithCommitBasis(ctx, principal, request, interpreted, deps, confirmedKind, confirmedAnchor, nil, "")
	return resolution, offerMaterial, err
}

// ResolveSubjectsWithCommitBasis is ResolveSubjects plus the CommitBasisSet
// describing WHICH CLASS OF PROOF stood behind each committed subject --
// the signal CHAOS-4085's post-synthesis affirmation gate needs and cannot
// reconstruct from the returned resolution alone (see
// contextfabric.CommitBasis for why the mechanism set and Confidence are
// not that signal).
//
// The set is threaded INTO the implementation as a map rather than returned
// up through it: a map is already a reference, so the body's existing
// eleven three-value returns stay exactly as they were and this change
// cannot silently alter any error path. Exactly three points write it, and
// each RESETS rather than merges -- see their call sites below.
//
// commitDigests (CHAOS-4087) is threaded identically, in lockstep with
// bases, at the SAME three write points -- see
// contextfabric.CommitDecisionDigest's own doc comment for why this is a
// wire-safe companion set rather than a widened CommitBasisSet.
func ResolveSubjectsWithCommitBasis(ctx context.Context, principal storage.Principal, request contextfabric.InvestigationRequest, interpreted contextfabric.InterpretedQuestion, deps ResolveDeps, confirmedKind *contextfabric.ConfirmedExpectedKind, confirmedAnchor *contextfabric.ConfirmedAnchorSelection, frame *contextfabric.QuestionFrame, scopeAnchorKind contextfabric.SubjectKind) (contextfabric.SubjectResolution, contextfabric.StructureOfferMaterial, contextfabric.CommitBasisSet, contextfabric.CommitDecisionDigestSet, error) {
	bases := make(contextfabric.CommitBasisSet)
	digests := make(contextfabric.CommitDecisionDigestSet)
	// identityGateFold: identity_gate fires once per
	// alias-lookup-scoped candidate NodeCandidate ever builds (candidate.go)
	// -- measured retrieval-pool-sized (90 events on a 90-Repository
	// crowd), so the per-candidate line stays Debug and this call gets ONE
	// folded Info summary instead, matching ranked_cut's own volume-gate
	// shape. Unlike ranked_cut, identity_gate has no existing multi-pass
	// "read the last one" convention to inherit -- NodeCandidate fires
	// during candidate MERGING (mergeSearchResults, resolveSubjects' own
	// per-term loop), before any pass/decision structure exists, so a
	// single aggregate summary covering every identity_gate event this
	// WHOLE call produces (across every pass, if more than one runs) is
	// the correct shape, not a per-pass one -- avoids re-litigating the
	// exact multiplicity trap CHAOS-5222 hit for ranked_cut.
	//
	// Wrapping HERE, not inside resolveSubjects, is deliberate: this
	// function is resolveSubjects' ONLY caller, so wrapping here covers
	// every per-term mergeSearchResults call resolveSubjects' body makes
	// without editing that body at all.
	// flush is deferred, not called plainly after resolveSubjects returns
	// (an adversarial review round reproduced this: a panic anywhere
	// inside resolveSubjects -- a genuinely reachable failure path, not a
	// hypothetical one -- skips a bare post-call statement entirely,
	// silently dropping the buffered summary even though the per-candidate
	// events it aggregates already reached the real tracer. A deferred
	// flush still runs during panic unwinding, before the panic
	// propagates further, closing that gap without changing behavior on
	// any non-panicking path).
	var idGateFold *identityGateSummaryBuffer
	if deps.ResolutionTracer != nil {
		idGateFold = &identityGateSummaryBuffer{real: deps.ResolutionTracer, requestID: request.RequestID}
		deps.ResolutionTracer = idGateFold
		defer idGateFold.flush()
	}
	// decisionFold: the decision fold sits OUTSIDE idGateFold, so its own
	// flushed summary passes through a wrapper that ignores every stage but
	// identity_gate, and idGateFold's flushed summary (emitted to its own
	// real tracer, not back through this one) can never be counted here.
	// deferred like idGateFold's, so it fires on every return path
	// including a panic -- silence must mean "never entered", never "left
	// through an exit the fold did not cover".
	if deps.ResolutionTracer != nil {
		gate, refuseBasis := frameGateObservable(frame)
		decisionFold := &decisionSummaryBuffer{
			real: deps.ResolutionTracer, requestID: request.RequestID,
			frameGate: gate, refuseBasis: refuseBasis,
			// Stamped at CONSTRUCTION, like frameGate above and for the
			// same reason: it is an input to the call, so every exit path
			// carries it -- including the ones that return before any
			// anchor_pool event is emitted.
			memberKindConfirmed: confirmedMemberKindToken(confirmedKind),
		}
		deps.ResolutionTracer = decisionFold
		defer decisionFold.flush()
	}
	// r2 class fix (CHAOS-5517): anchor_offer and kind_coverage_floor are
	// both declared MultiplicityExactlyOnePerRequest, but their own
	// producer call sites sit INSIDE resolveSubjects, downstream of its
	// caller-hint short circuit (and, for kind_coverage_floor, also gated
	// behind `confirmedKind == nil`) -- both used to go silently missing
	// on any exit that never reaches them. Wrapped HERE, outermost, the
	// same way idGateFold/decisionFold already are, so BOTH known exits
	// and any future one are covered by one mechanism instead of a
	// per-exit patch. See exactlyOnceRequestFold's own doc comment.
	if deps.ResolutionTracer != nil {
		anchorOfferFold := &exactlyOnceRequestFold{
			real: deps.ResolutionTracer, stage: "anchor_offer",
			fallback: func() ResolutionTraceEvent {
				return ResolutionTraceEvent{
					RequestID: request.RequestID, Stage: "anchor_offer",
					AnchorOfferLabelsNormalizedCount: 0,
				}
			},
		}
		deps.ResolutionTracer = anchorOfferFold
		defer anchorOfferFold.flush()

		kindCoverageFloorFold := &exactlyOnceRequestFold{
			real: deps.ResolutionTracer, stage: "kind_coverage_floor",
			fallback: func() ResolutionTraceEvent {
				return ResolutionTraceEvent{
					RequestID: request.RequestID, Stage: "kind_coverage_floor",
					KindCoverageFloorFired: false, KindCoverageMissingKinds: 0,
					KindCoverageFloorTruncated: false, KindCoverageMissingKindsList: []string{},
				}
			},
		}
		deps.ResolutionTracer = kindCoverageFloorFold
		defer kindCoverageFloorFold.flush()

		// CHAOS-5636 class fix: kind_offer is declared
		// MultiplicityExactlyOnePerRequest, the SAME class anchor_offer/
		// kind_coverage_floor immediately above already needed this fix
		// for -- kindOfferMaterial's own call site sits deep inside
		// resolveSubjects, downstream of several early returns (the
		// confirmed-kind scoped-snapshot error return chief among them)
		// that skip past it without ever reaching its emission site.
		// Wrapped here, same mechanism, same reasoning.
		//
		// confirmed_kind_scope is deliberately NOT folded the same way,
		// despite looking like the same class at a glance: it is
		// MultiplicityZeroOrOnePerRequest, not ExactlyOnePerRequest --
		// TestResolveSubjects_ConfirmedKindScope_NilConfirmedKindNeverTriggers
		// (chaos4154_confirmed_kind_scope_test.go) pins a CHAOS-4039
		// non-interference requirement that this mechanism stay
		// STRUCTURALLY UNREACHABLE for a confirmedKind==nil resolution --
		// a synthetic "never attempted" fallback line on every such
		// resolution would violate that guarantee by making the stage
		// fire unconditionally where the ticket that owns it requires
		// silence.
		kindOfferFold := &exactlyOnceRequestFold{
			real: deps.ResolutionTracer, stage: "kind_offer",
			fallback: func() ResolutionTraceEvent {
				return ResolutionTraceEvent{
					RequestID: request.RequestID, Stage: "kind_offer",
					KindOfferBoundaryKinds: []string{}, KindOfferBoundaryKindsBeforeRepair: []string{},
				}
			},
		}
		deps.ResolutionTracer = kindOfferFold
		defer kindOfferFold.flush()

		// AnchorPool and AnchorKindWithheldSummary are both declared
		// MultiplicityExactlyOnePerRequest, a property of EVERY exit path of
		// their producer, not only the happy one. AnchorPool's own emission
		// (inside resolveSubjects) sits after the two error returns at
		// resolveSubjects' own top; AnchorKindWithheldSummary's own emission
		// (in THIS function, after resolveSubjects returns) is gated on
		// `err == nil` -- so an error exit reached neither line. Wrapped
		// HERE, same as anchorOfferFold/kindCoverageFloorFold immediately
		// above, for the same reason: one mechanism covering every exit of
		// resolveSubjects AND of this function's own post-call err!=nil
		// return (see this PR's own exit-enumeration table), rather than a
		// matching emission call at each individual exit site -- a shape a
		// FUTURE early return could silently break again.
		anchorPoolFold := &exactlyOnceRequestFold{
			real: deps.ResolutionTracer, stage: "anchor_pool",
			fallback: func() ResolutionTraceEvent {
				return ResolutionTraceEvent{
					RequestID: request.RequestID, Stage: "anchor_pool", AnchorPoolSummary: true,
					// Explicit "none"/empty, not the Go zero value left bare:
					// a resolution that returned before the filter ever ran
					// decided no anchor kind, admitted no scope, and reserved
					// nothing -- the exact reading orNone/nonNil already give
					// decisionSummaryBuffer's own never-fired case below.
					// NoneReason is "not_evaluated", never
					// NoReceiptNoConfirmedAnchor: this fallback covers EVERY
					// early exit of resolveSubjects, including an
					// organization-validation error, a cancelled context, or
					// a caller-hint short circuit -- none of which prove the
					// receipt and confirmed anchor were actually empty, only
					// that the decision never ran to look.
					DecisionAnchorPoolKindScope:           anchorPoolKindScopeNone,
					DecisionAnchorPoolKindScopeSource:     anchorPoolKindScopeNone,
					DecisionAnchorPoolKindScopeNoneReason: anchorPoolKindScopeNoneReasonNotEvaluated,
					DecisionMemberKindConfirmed:           confirmedMemberKindToken(confirmedKind),
					DecisionReservedKinds:                 []string{},
					DecisionFilterKinds:                   []string{},
				}
			},
		}
		deps.ResolutionTracer = anchorPoolFold
		defer anchorPoolFold.flush()

		anchorKindWithheldSummaryFold := &exactlyOnceRequestFold{
			real: deps.ResolutionTracer, stage: "anchor_kind_withheld_summary",
			fallback: func() ResolutionTraceEvent {
				return ResolutionTraceEvent{
					RequestID: request.RequestID, Stage: "anchor_kind_withheld_summary",
					OfferPoolAnchorKindWithheld:       0,
					OfferPoolAnchorKindWithheldScope:  anchorPoolKindScopeNone,
					OfferPoolAnchorKindWithheldReason: anchorPoolKindScopeNone,
					OfferPoolAnchorKindWithheldIDs:    []string{},
					OfferPoolAnchorKindExempted:       0,
				}
			},
		}
		deps.ResolutionTracer = anchorKindWithheldSummaryFold
		defer anchorKindWithheldSummaryFold.flush()
	}
	// CHAOS-5422: the contest set's admission, decided ONCE for the whole call
	// — before any retrieval arm runs, before any identity claim is recorded,
	// and therefore before ranking, reservation and truncation can ever see a
	// candidate this question may not resolve over. Built HERE rather than
	// inside resolveSubjects so the disclosure below is emitted exactly once per
	// call, after every pass has finished, rather than once per pass.
	admission := newContestAdmission(decideContestScope(frame, confirmedKind,
		decideAnchorPoolKindScope(frame, scopeAnchorKind, confirmedAnchor, confirmedKind)))
	if strings.TrimSpace(principal.OrgID) != "" && ctx.Err() == nil {
		// One read per turn (CHAOS-12463), for resolveSubjects and for the handle a
		// turn names beside a committed repository (commitNamedHandle).
		deps.questionHandles, deps.questionHandlesBound = bindQuestionHandles(ctx, principal, request, deps), true
	}
	resolution, offerMaterial, err := resolveSubjects(ctx, principal, request, interpreted, deps, confirmedKind, confirmedAnchor, bases, digests, frame, scopeAnchorKind, admission)
	withoutProvenanceMarkers(resolution.Candidates)
	// THE DISCLOSURE, emitted on EVERY successful pass through this call,
	// explicit zero included, so a question that refused nothing and a build
	// where the refusal stopped happening can never read alike. Deliberately
	// AFTER resolveSubjects returns: the confirmed-kind re-decision resolves
	// over a freshly built pool, so a per-pass emission would describe one pass
	// rather than the call, and the two passes genuinely refuse different
	// populations. The count is len() of a set keyed by subject, so "distinct
	// across the call" is true by construction rather than by a counter someone
	// has to keep correct.
	//
	// r1 class finding (CHAOS-5517): this used to reuse Stage "offer_pool"
	// (both the detail line and its own "summary", via the shared
	// OfferPoolSummary bool flag) -- a construction site the original sweep
	// missed entirely, discovered only by an executed AST enumeration of
	// every ResolutionTraceEvent{...} site in this package. Two defects,
	// not one: (a) the detail line carried disposition=contestSetDisposition
	// ("anchor_kind_withheld"), outside OfferPool's own declared closed
	// vocabulary [vector_only_demoted, vector_only_excluded], with no
	// pass/index/total at all; (b) the "summary" line set OfferPoolSummary
	// true and populated ONLY the OfferPoolAnchorKindWithheld* fields, which
	// tracer.go's "offer_pool"+OfferPoolSummary case never reads (it reads
	// only the vector-only counts) -- so this line reached production logs
	// as a DECOY "offer pool summary" with pass=0 and every vector-only
	// field at its zero default, indistinguishable from a genuine "nothing
	// was ever excluded" pass. Both are also genuinely REQUEST-scoped, not
	// pass-scoped (this whole disclosure fires once per call, describing
	// the union across however many internal passes resolveSubjects ran --
	// tagging it with a fabricated pass number would misrepresent it as
	// belonging to one pass it does not describe). Fixed by giving this
	// disclosure its own two Stage strings, "anchor_kind_withheld" (detail)
	// and "anchor_kind_withheld_summary" (summary) -- never sharing
	// OfferPool's Msg/Stage again -- with the detail line self-carrying
	// index/total like Search/KindHintSearch/ExactNameSearch already do
	// (MultiplicityBoundedManyPerPass declaring no "pass" field, the same
	// per-event choice those three already make).
	if err == nil && deps.ResolutionTracer != nil {
		withheld := admission.withheldSubjects()
		for i, subject := range withheld {
			deps.ResolutionTracer.Trace(ResolutionTraceEvent{
				RequestID: request.RequestID, Stage: "anchor_kind_withheld", Subject: subject,
				OfferPoolDisposition: contestSetDisposition,
				Index:                i + 1, Total: len(withheld),
			})
		}
		withheldKind, withheldSource := admission.observable()
		deps.ResolutionTracer.Trace(ResolutionTraceEvent{
			RequestID: request.RequestID, Stage: "anchor_kind_withheld_summary",
			OfferPoolAnchorKindWithheld:       admission.withheldCount(),
			OfferPoolAnchorKindWithheldScope:  withheldKind,
			OfferPoolAnchorKindWithheldReason: withheldSource,
			OfferPoolAnchorKindWithheldIDs:    admission.withheldIDs(),
			OfferPoolAnchorKindExempted:       admission.exemptedCount(),
		})
	}
	if err != nil {
		// An error path commits nothing, so a basis (or digest) some
		// partial pass happened to record describes a resolution no
		// caller ever receives. Return empty sets rather than that debris.
		return resolution, offerMaterial, make(contextfabric.CommitBasisSet), make(contextfabric.CommitDecisionDigestSet), err
	}
	before := slices.Clone(resolution.Committed)
	resolution, absent := commitNamedHandle(ctx, principal, request, frame, deps, resolution, bases, digests)
	traceExplicitHandleDecisions(deps.ResolutionTracer, request.RequestID, before, resolution.Committed, bases)
	offerMaterial = withoutUndecidingHandle(offerMaterial, absent)
	return resolution, offerMaterial, bases, digests, nil
}

// exactlyOnceRequestFold is the r2 class ruling's own structural fix
// (CHAOS-5517, team-lead: "a declared multiplicity is a property of EVERY
// exit path of the producer, not of the happy path... emit from a single
// deferred/terminal point per request... so a new early return cannot
// skip it"): guarantees exactly one line of Stage `stage` reaches the real
// tracer for this call, regardless of which of resolveSubjects' own exit
// paths fires -- the ordinary path, the caller-hint short circuit, or any
// early return added after this fix. Every event still passes through to
// the real tracer immediately and unchanged (the SAME "forward first,
// bookkeep second" shape identityGateSummaryBuffer/decisionSummaryBuffer
// already use); only on flush, DEFERRED so it runs on every return
// including a panic, does it check whether `stage` ever fired at all and
// synthesize `fallback()`'s own line if it did not. This replaces adding a
// matching emission call at each individual exit site the review found
// (resolve.go's own confirmedKind!=nil branch, the caller-hint short
// circuit) -- that shape is exactly the fragile pattern this fix retires:
// a FUTURE early return would silently reintroduce the same gap, since
// nothing forces every new `return` to remember the call.
type exactlyOnceRequestFold struct {
	real     ResolutionTracer
	stage    string
	fired    bool
	fallback func() ResolutionTraceEvent
}

func (f *exactlyOnceRequestFold) Trace(event ResolutionTraceEvent) {
	f.real.Trace(event)
	if event.Stage == f.stage {
		f.fired = true
	}
}

func (f *exactlyOnceRequestFold) flush() {
	if f.fired {
		return
	}
	f.real.Trace(f.fallback())
}

// identityGateSummaryBuffer holds back EVERY "identity_gate" event traced
// during ONE ResolveSubjectsWithCommitBasis call -- both the per-candidate
// detail lines and its own folded summary -- and replays them all at flush,
// once that call returns: how many alias-lookup-scoped candidates were
// gate-checked, how many the gate actually fired for, and which of those
// (capped at traceSummaryIDCap, in the order encountered -- identity_gate
// has no natural "rank" the way ranked_cut's cut does).
//
// CHAOS-5636: unlike every other per-event fold in this file, the DETAIL
// lines are now held back too, not forwarded immediately. This event is
// MultiplicityBoundedManyPerPass and its own Index/Total bound (chris's
// engineering ruling, CHAOS-5517) must be self-carried on every line -- but
// NodeCandidate (candidate.go) fires this stage from TWO separate call
// sites in resolve.go, each its own loop with no shared upfront count, so
// the total gate-checked population is not known until the LAST one has
// run. Search/KindHintSearch/ExactNameSearch/etc. can stamp Index/Total at
// the moment they call Trace because their own bound (a term list's
// length, a fixed constant) is known before their single loop starts;
// identity_gate has no such single bound to read in advance. Buffering
// every detail line here and stamping Index/Total at flush -- immediately
// before replaying the existing summary -- is the one place this file
// departs from its usual "forward first, bookkeep second" shape, precisely
// because forwarding first is what makes the bound impossible to attach.
type identityGateSummaryBuffer struct {
	real       ResolutionTracer
	requestID  string
	events     []ResolutionTraceEvent
	firedCount int
	firedIDs   []string
}

func (b *identityGateSummaryBuffer) Trace(event ResolutionTraceEvent) {
	if event.Stage != "identity_gate" {
		b.real.Trace(event)
		return
	}
	b.events = append(b.events, event)
	if event.GateFired {
		b.firedCount++
		if len(b.firedIDs) < traceSummaryIDCap {
			b.firedIDs = append(b.firedIDs, event.Subject.CanonicalID)
		}
	}
}

func (b *identityGateSummaryBuffer) flush() {
	if len(b.events) == 0 {
		// No alias-lookup-scoped candidate reached the gate at all this
		// call -- an empty summary would be pure noise on every ordinary
		// resolution whose pool never touches Repository/Project/Team
		// kinds. Absence of the summary means absence of the gate, same
		// "silence means never reached" convention this file's other
		// stages already use (see SurvivorVerdict's own doc comment).
		return
	}
	total := len(b.events)
	for i, event := range b.events {
		event.Index = i + 1
		event.Total = total
		b.real.Trace(event)
	}
	b.real.Trace(ResolutionTraceEvent{
		RequestID: b.requestID, Stage: "identity_gate", IdentityGateSummary: true,
		IdentityGateCandidateCount: total, IdentityGateFiredCount: b.firedCount,
		IdentityGateFiredIDs: b.firedIDs,
	})
}

// decisionSummaryBuffer folds every decision-stage event of one
// ResolveSubjectsWithCommitBasis call into a single Info-level summary,
// exactly as identityGateSummaryBuffer does for identity_gate: each event
// still passes through to the real tracer immediately and unchanged, only
// the extra summary is new. See ResolutionTraceEvent.DecisionSummary's own
// doc comment for what the counts mean and why this one flushes even when
// it counted nothing.
type decisionSummaryBuffer struct {
	real                   ResolutionTracer
	requestID              string
	eventCount             int
	committedCount         int
	ambiguousCount         int
	noCommitCount          int
	committedIDs           []string
	commitGates            []string
	commitBases            []string
	offeredUnderWindowGate bool
	// frameGate / refuseBasis are the ordering verdict this resolution ran
	// under, stamped at CONSTRUCTION from the carried frame rather than
	// accumulated from events: the gate is an INPUT to the call, not
	// something the call decides, and reading it off the events would make
	// this buffer a second authority on a verdict interpretation already
	// reached.
	frameGate   string
	refuseBasis string
	// vectorOnlyExcluded / vectorOnlyDemoted accumulate from the
	// offer_pool summary event, the same "the fold sees the events" shape
	// the decision counts above use.
	vectorOnlyExcluded int
	vectorOnlyDemoted  int
	emptiedByExclusion bool
	// anchorKindWithheld/Scope/Reason (CHAOS-5422) come from the ONE offer_pool
	// summary this call emits after every pass has finished, so the folded line
	// restates a per-call fact rather than accumulating per-pass ones. Assigned,
	// not summed, for exactly that reason.
	anchorKindWithheld       int
	anchorKindWithheldScope  string
	anchorKindWithheldReason string
	// anchorKindWithheldIDs rides the same ONE event as the counts, for the
	// same reason: the folded line must not have to re-derive who was refused
	// from a source that could disagree with the number beside it.
	anchorKindWithheldIDs []string
	anchorKindExempted    int
	// anchorPoolKindScope / anchorPoolKindScopeSource / memberKindConfirmed
	// accumulate from the `anchor_pool` summary event rather than being
	// stamped at construction like frameGate above. The distinction is
	// deliberate: the gate is decided BEFORE this call and is an input to
	// it, while the anchor scope is decided INSIDE it, and folding the
	// emitted value is what makes the reported scope the same value the
	// filter obeyed instead of a second call to the same helper that a
	// regression could change on one side only.
	anchorPoolKindScope       string
	anchorPoolKindScopeSource string
	memberKindConfirmed       string
	reservedKinds             []string
	filterKinds               []string
}

// appendDistinctCapped adds value to seen when it is non-empty and not
// already present, up to traceSummaryIDCap entries. Distinct rather than
// per-event because these are closed vocabularies: repeating one gate token
// once per committed subject would spend the whole cap saying the same
// thing.
func appendDistinctCapped(seen []string, value string) []string {
	if value == "" || len(seen) >= traceSummaryIDCap {
		return seen
	}
	for _, existing := range seen {
		if existing == value {
			return seen
		}
	}
	return append(seen, value)
}

func (b *decisionSummaryBuffer) Trace(event ResolutionTraceEvent) {
	b.real.Trace(event)
	// The offer_pool SUMMARY is folded in, the per-candidate offer_pool
	// events are not: the summary is already this call's total, so adding
	// the per-candidate events would double-count exactly the quantity the
	// identity `excluded + demoted == the offer_pool summary's own pair`
	// exists to check.
	if event.Stage == "offer_pool" && event.OfferPoolSummary {
		b.vectorOnlyExcluded += event.OfferPoolVectorOnlyExcluded
		b.vectorOnlyDemoted += event.OfferPoolVectorOnlyDemoted
		// OR across the call for the same reason DecisionOfferedUnderWindowGate
		// is: the fold sees per-event facts, and "at least one pass of this
		// resolution was emptied by the exclusion" is the only claim this
		// emission site can keep.
		if event.OfferPoolEmptiedByExclusion {
			b.emptiedByExclusion = true
		}
		return
	}
	// r1 class fix (CHAOS-5517): this used to be folded from INSIDE the
	// "offer_pool"+OfferPoolSummary branch above, keyed on
	// OfferPoolAnchorKindWithheldScope != "" -- but that branch's own event
	// never carried this content on the SAME wire shape tracer.go's
	// "offer_pool" case actually reads (see resolve.go's own disclosure
	// comment above this Stage's producer). Now its own distinct Stage, so
	// no discriminating condition is needed: every "anchor_kind_withheld_
	// summary" line IS this call's one fold.
	if event.Stage == "anchor_kind_withheld_summary" {
		b.anchorKindWithheld = event.OfferPoolAnchorKindWithheld
		b.anchorKindWithheldScope = event.OfferPoolAnchorKindWithheldScope
		b.anchorKindWithheldReason = event.OfferPoolAnchorKindWithheldReason
		b.anchorKindWithheldIDs = event.OfferPoolAnchorKindWithheldIDs
		b.anchorKindExempted = event.OfferPoolAnchorKindExempted
		return
	}
	// The anchor-pool summary is decided once per call, so the LAST one
	// wins rather than accumulating -- unlike the offer_pool counters, this
	// is a single decision restated, not a quantity summed. A second event
	// would mean a second filter pass, and the value the last pass obeyed
	// is the one that produced the pool this line describes.
	if event.Stage == "anchor_pool" && event.AnchorPoolSummary {
		b.anchorPoolKindScope = event.DecisionAnchorPoolKindScope
		b.anchorPoolKindScopeSource = event.DecisionAnchorPoolKindScopeSource
		b.reservedKinds = event.DecisionReservedKinds
		b.filterKinds = event.DecisionFilterKinds
		// memberKindConfirmed is NOT taken from the event: both it and the
		// event read the same call parameter, so folding the event's copy
		// would make this buffer a second authority on a value it already
		// holds, and would silently reintroduce the event's reachability.
		return
	}
	if event.Stage != "decision" {
		return
	}
	// CHAOS-8408: a displaced line names a candidate that LEFT the pool; it is
	// not a decision about a subject, so it stays out of the outcome counts and
	// the total, which must remain the sum of its parts.
	if event.Outcome == "displaced" {
		return
	}
	b.eventCount++
	// OR across the call: see DecisionOfferedUnderWindowGate's own doc
	// comment for why "at least one" is the claim rather than a whole-call
	// mode.
	if event.OfferedUnderWindowGate {
		b.offeredUnderWindowGate = true
	}
	switch event.Outcome {
	case "committed":
		b.committedCount++
		if len(b.committedIDs) < traceSummaryIDCap {
			b.committedIDs = append(b.committedIDs, event.Subject.CanonicalID)
		}
		b.commitGates = appendDistinctCapped(b.commitGates, event.CommitGate)
		b.commitBases = appendDistinctCapped(b.commitBases, event.CommitBasis)
	case "ambiguous":
		b.ambiguousCount++
	case "no_commit":
		b.noCommitCount++
	}
}

func (b *decisionSummaryBuffer) flush() {
	// No early return on a zero count, unlike identityGateSummaryBuffer:
	// see DecisionSummary's own doc comment. Explicit zeros travel on the
	// line, and the slices are normalized to empty (never nil) so a reader
	// never has to tell a JSON null apart from a measured empty set.
	//
	// CHAOS-5516: built via the GENERATED constructor (eventspec/gen, off
	// spec.go's DecisionSummary declaration) -- every one of its fields is a
	// required parameter here, so this call site cannot silently drop one
	// the way an unkeyed or partially-keyed ResolutionTraceEvent composite
	// literal could. tracer.go's own emission derives its key/value pairs
	// from this SAME typed value's generated SlogArgs(), not a second,
	// independently hand-typed key list.
	fields := eventspec.NewDecisionSummaryFields(
		// contextfabric.SanitizeLogAttr (post-#497; was the local
		// sanitizeLogString, deleted when #497 routed every request_id/
		// stage/subject-id log attribute in this package through the
		// shared sanitizer): this line's own generated "stage" value is a
		// hardcoded Go string literal (SlogArgs()), never attacker-
		// influenced -- but request_id remains a caller-supplied value, and
		// this stage sanitized it before CHAOS-5516 same as every other
		// stage that logs it, so the migration keeps sanitizing it here
		// instead of silently dropping that protection.
		contextfabric.SanitizeLogAttr(b.requestID), b.eventCount, b.committedCount, b.ambiguousCount, b.noCommitCount,
		nonNil(b.committedIDs), nonNil(b.commitGates), nonNil(b.commitBases),
		b.offeredUnderWindowGate, b.frameGate, b.refuseBasis,
		b.vectorOnlyExcluded, b.vectorOnlyDemoted, b.emptiedByExclusion,
		b.anchorKindWithheld,
		// orNone so a buffer built before any offer_pool summary reached it
		// (this package's own unit callers) renders a word, never an empty
		// log value.
		orNone(b.anchorKindWithheldScope), orNone(b.anchorKindWithheldReason),
		// NEVER nil on the emitted line: an absent key and an empty list are
		// different facts, and only one of them means "this call refused
		// nothing".
		nonNil(b.anchorKindWithheldIDs), b.anchorKindExempted,
		// orNone keeps the contract that these three are never empty on a
		// line: a resolution that returned before the filter ran emits no
		// anchor_pool event at all, and `none` is the honest reading of
		// that -- no anchor kind was admitted, because no pool was built.
		orNone(b.anchorPoolKindScope), orNone(b.anchorPoolKindScopeSource), orNone(b.memberKindConfirmed),
		nonNil(b.reservedKinds), nonNil(b.filterKinds),
	)
	b.real.Trace(ResolutionTraceEvent{
		RequestID: b.requestID, Stage: "decision_summary",
		DecisionSummaryFields: fields,
	})
}

// confirmedMemberKindToken renders the CONFIRMED member kind for the
// observable. It reads the call's own parameter rather than any event,
// because the confirmed kind is an INPUT to this resolution -- something the
// caller already settled -- not something the resolution discovers. Anything
// that learns it from an emitted event inherits that event's reachability,
// and the exact-canonical-hint short-circuit returns before any such event
// fires: a build that learned it that way printed `none` on turns that had
// confirmed a kind, which is a confident wrong answer rather than a missing
// one.
func confirmedMemberKindToken(confirmedKind *contextfabric.ConfirmedExpectedKind) string {
	if confirmedKind == nil {
		return anchorPoolKindScopeNone
	}
	return string(confirmedKind.Kind)
}

// orNone renders an unset observable as the explicit `none` token. An empty
// string on one of these keys would be indistinguishable from a JSON null
// and from a build that stopped setting the field.
func orNone(value string) string {
	if value == "" {
		return anchorPoolKindScopeNone
	}
	return value
}

// frameGateObservable renders, for the decision summary, the ordering
// verdict this resolution is running under -- re-read from the CARRIED
// frame rather than taken on trust.
//
// IT IS A TRIPWIRE, NOT A SECOND DECISION. The engine refuses a rejected or
// refuse-basis frame above ResolveSubjects, so in a correct build the only
// values this can produce are `passed` and `not_proposed`. The other two
// arms exist precisely because they should be unreachable: if the engine's
// enforcement is ever weakened back toward the shadow it replaced, a
// resolution will run on a frame that should have refused, and this line
// will say `rejected:<invariant>` or `refused:<basis>` beside a
// committed_count that is not zero. Without them that regression is
// invisible at Info -- the counts, the committed ids, the gates and the
// bases of a laundered commit are byte-identical to a correct one.
//
// Reading the frame here is not a re-derivation of the gate's verdict in
// the "two authorities" sense law L6 refuses: the gate DECIDES and binds;
// this only reports what the frame in hand would have decided, so a
// disagreement between the two is exactly the alarm it exists to raise. A
// nil frame reports `not_proposed` because that is all this layer can
// honestly say -- by the time a frame is nil here, the engine has already
// separated "never proposed" from "refused" and let this call through.
func frameGateObservable(frame *contextfabric.QuestionFrame) (gate string, refuseBasis string) {
	if frame == nil {
		return "not_proposed", "none"
	}
	if failure, bad := contextfabric.ValidateFramePhaseA1(*frame); bad {
		return "rejected:" + string(failure.Invariant), "none"
	}
	if _, _, basis := cohortKindFromFrame(frame); basis == CohortKindMemberKindUnservable {
		return "refused:" + string(basis), string(basis)
	}
	return "passed", "none"
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// answerInactiveTeamHint reports whether a caller-named team hint names an
// inactive team the caller may read, as the hint's answer. Only a caller-named
// hint is answered; an engine-minted source keeps its search.
func answerInactiveTeamHint(ctx context.Context, deps ResolveDeps, attributes hintsource.Attributes, subject contextfabric.SubjectRef) (contractsv1.ContextFabricInactiveHint, bool, error) {
	if !attributes.ShortCircuitEligible.Eligible() || subject.Kind != contextfabric.SubjectTeam || deps.ExactHintInactive == nil {
		return contractsv1.ContextFabricInactiveHint{}, false, nil
	}
	twin, inactive, err := deps.ExactHintInactive(ctx, subject)
	if err != nil || !inactive {
		return contractsv1.ContextFabricInactiveHint{}, false, err
	}
	return contractsv1.ContextFabricInactiveHint{Subject: subject, Answer: contractsv1.TeamInactiveReason, ActiveCanonicalID: twin}, true, nil
}

// inactiveCallerTeamHints answers every caller-named team hint of the request
// that names an inactive team. It runs before a dispatch that resolves terms
// without the hint loop.
func inactiveCallerTeamHints(ctx context.Context, deps ResolveDeps, request contextfabric.InvestigationRequest) ([]contractsv1.ContextFabricInactiveHint, error) {
	var answered []contractsv1.ContextFabricInactiveHint
	for _, hint := range request.RequestedScope.SubjectHints {
		if strings.TrimSpace(hint.ID) == "" || hint.Kind == "" {
			continue
		}
		subject := contextfabric.SubjectRef{Kind: hint.Kind, CanonicalID: strings.TrimSpace(hint.ID), Label: strings.TrimSpace(hint.Label)}
		if subject.Label == "" {
			subject.Label = subject.CanonicalID
		}
		item, inactive, err := answerInactiveTeamHint(ctx, deps, hintsource.Lookup(hint.Source), subject)
		if err != nil {
			return nil, err
		}
		if inactive {
			answered = append(answered, item)
		}
	}
	return answered, nil
}

func resolveSubjects(ctx context.Context, principal storage.Principal, request contextfabric.InvestigationRequest, interpreted contextfabric.InterpretedQuestion, deps ResolveDeps, confirmedKind *contextfabric.ConfirmedExpectedKind, confirmedAnchor *contextfabric.ConfirmedAnchorSelection, commitBases contextfabric.CommitBasisSet, commitDigests contextfabric.CommitDecisionDigestSet, frame *contextfabric.QuestionFrame, scopeAnchorKind contextfabric.SubjectKind, admission *contestAdmission) (contextfabric.SubjectResolution, contextfabric.StructureOfferMaterial, error) {
	if strings.TrimSpace(principal.OrgID) == "" {
		return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, errors.New("authenticated organization is required")
	}
	if err := ctx.Err(); err != nil {
		return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, err
	}
	deps.outsideRequested = map[string]struct{}{}
	// COMPARISON DISPATCH -- BEFORE SubjectTerms FLATTENS THE QUESTION.
	//
	// This position is what binds each operand. One line below, SubjectTerms reduces the
	// question to a flat, deduped term bag, and at that moment which operand
	// each term belonged to is gone: the resolver can only resolve "a" subject
	// from a pool, so two well-posed operands become one ambiguity. Dispatching
	// here is what lets each operand keep its own terms.
	//
	// ONLY THE ADMITTED PAIR AND THE SCOPED HOLD ARE TAKEN. Every other shape
	// -- not a comparison at all, an operand count outside the cut, an operand
	// whose kind the question did not state -- falls through to exactly the
	// behaviour it has today. The cut is narrow deliberately, and "narrow"
	// means the shapes outside it are untouched, not that they are refused.
	//
	// offersOnly is excluded: that pass exists to build StructureOfferMaterial,
	// which this path does not produce, and the engine discards its resolution
	// unconditionally (chaos4234_offers_only.go). Running a comparison for a
	// resolution nobody keeps would be waste at best and a second, divergent
	// decision path at worst.
	if !contextfabric.OffersOnlyResolution(ctx) {
		comparison := contextfabric.ClassifyComparisonOperands(frame)
		basis := ComparisonKindBasisStated
		if comparison.Admission == contextfabric.ComparisonHeldScopedOperand {
			basis = ComparisonKindBasisNone
		}
		// CHAOS-12600: a bare-name pair whose sides each match exactly one
		// subject by its full label, all of one kind, resolves under that kind.
		// A refusal keeps today's path (the kind question), and its reason is
		// on the policy line, which fires for the pair either way.
		// One exact-name read serves this check and the comparison it
		// enables: the same once-per-comparison wrapper the comparison uses.
		deps = withSharedExactNameCandidates(deps)
		resolved, exactMatched, refusal, ok, exactErr := exactLabelPairKind(ctx, deps, comparison)
		if exactErr != nil {
			// The refusal line is written before the error returns, so a
			// failed census is diagnosable from its own artifacts.
			recordComparisonPolicy(ctx, principal, request, deps, comparison, ComparisonKindBasisNone, refusal)
			return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, exactErr
		}
		if ok {
			comparison, basis = resolved, ComparisonKindBasisExactLabel
		} else if refusal != "" {
			recordComparisonPolicy(ctx, principal, request, deps, comparison, ComparisonKindBasisNone, refusal)
		}
		switch comparison.Admission {
		case contextfabric.ComparisonAdmittedNamedPair, contextfabric.ComparisonHeldScopedOperand:
			request := comparisonRequest(ctx, comparison, request)
			if inactive, inactiveErr := inactiveCallerTeamHints(ctx, deps, request); inactiveErr != nil || len(inactive) > 0 {
				// Codex r3: a pair whose kind the exact-label rule resolved
				// writes its policy line on these exits too, so the decision
				// is in the run's own log.
				if basis == ComparisonKindBasisExactLabel {
					recordComparisonPolicy(ctx, principal, request, deps, comparison, basis, "")
				}
				if inactiveErr != nil {
					return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, inactiveErr
				}
				return contextfabric.SubjectResolution{Candidates: []contextfabric.SubjectCandidate{}, Committed: []contextfabric.SubjectRef{}, InactiveHints: inactive}, contextfabric.StructureOfferMaterial{}, nil
			}
			resolution, bases, digests, err := resolveNamedComparisonWithBasis(ctx, principal, request, deps, comparison, admission, basis)
			if err != nil {
				return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, err
			}
			if basis == ComparisonKindBasisExactLabel && committedEvery(resolution.Committed, exactMatched) {
				// Disclosed only when each side committed the subject its name
				// matched: a side that still asks is a question, not a
				// reading. Both sides may name one subject, which commits once.
				resolution.ExactLabelKind = comparison.Slots[0].Kind
			}
			commitBases.ResetTo(bases)
			commitDigests.ResetTo(digests)
			return resolution, contextfabric.StructureOfferMaterial{}, nil
		}
	}
	if !deps.questionHandlesBound {
		deps.questionHandles, deps.questionHandlesBound = bindQuestionHandles(ctx, principal, request, deps), true
	}
	request, hintsOfAnotherKind := withoutHintsOfAnotherKind(ctx, request, deps.questionHandles, frame, confirmedKind)
	terms := SubjectTerms(request, interpreted)
	if len(terms) == 0 && len(hintsOfAnotherKind) > 0 {
		// CHAOS-12555: a dropped hint may have been all the turn had to search
		// with (a supplied interpretation takes no frame terms beside a hint).
		// The frame's own terms say what the question names.
		terms = boundedFrameTerms(frame)
	}
	// CHAOS-12663: every spelling behind terms, which keeps one per name.
	typedTerms := append(subjectTermInputs(request, interpreted), terms...)
	// offersOnly (CHAOS-4234): the class-default window gate's offers-only
	// mode -- every commit MECHANISM below that only exists to reach a
	// commit (shadow evidence round/census, confirmed-kind truncation
	// scoping, survivors-first reordering) is skipped, because the engine
	// discards this call's resolution unconditionally and keeps only the
	// StructureOfferMaterial. Retrieval, ranking, the first-pass decision
	// (whose trace the harness reads) and every offer builder run exactly
	// as on a decisive turn. See contextfabric/chaos4234_offers_only.go.
	offersOnly := contextfabric.OffersOnlyResolution(ctx)
	// CHAOS-5393: decided ONCE, HERE, above retrieval -- because three
	// separate consumers need the same answer and they run at three
	// different depths: kind-hinted RETRIEVAL decides what is ever searched
	// for, phase-4 RESERVATION decides what survives the flat top-K, and the
	// confirmed-kind FILTER decides what is admitted. An anchor kind known
	// only to the filter is worthless: it cannot admit a candidate nothing
	// retrieved, and it cannot save one truncation has already evicted.
	// Deciding it late and threading it to the filter alone is exactly the
	// defect an adversarial round found here, twice.
	anchorScope := decideAnchorPoolKindScope(frame, scopeAnchorKind, confirmedAnchor, confirmedKind)
	if deps.ResolutionTracer != nil {
		scope, source, noneReason := anchorScope.observable()
		deps.ResolutionTracer.Trace(ResolutionTraceEvent{
			RequestID: request.RequestID, Stage: "anchor_pool", AnchorPoolSummary: true,
			DecisionAnchorPoolKindScope:           scope,
			DecisionAnchorPoolKindScopeSource:     source,
			DecisionAnchorPoolKindScopeNoneReason: noneReason,
			DecisionMemberKindConfirmed:           confirmedMemberKindToken(confirmedKind),
			// Read off the SAME values the consumers are handed below, in
			// the same statement, so the line reports the wiring rather
			// than a second opinion about it.
			DecisionReservedKinds: kindTokens(frameReservedKinds(frame, anchorScope.Kind)),
			DecisionFilterKinds:   filterKindTokens(confirmedKind, anchorScope),
		})
	}
	candidatesBySubject := make(map[string]contextfabric.SubjectCandidate)
	// callerSourced marks which resolved subjects came from a
	// caller-explicit hint -- any SubjectHint.Source other than
	// "prior_subject_receipt". A caller-explicit hint is an authoritative,
	// direct ask and keeps the short-circuit/truncation-priority behavior
	// below; a receipt-derived hint is not -- it is Engine's best guess at
	// what a conversational reference bound to previously, and the current
	// question may name a different subject entirely.
	callerSourced := make(map[string]bool)
	// subjectCandidatesAuthzDropped (CHAOS-3888) aggregates every candidate
	// node this call found -- via an explicit SubjectHint below, or via
	// mergeSearchResults' per-term/question passes further down -- and
	// excluded specifically because AuthorizedAttributes denied it. Checked
	// independently of NodeCandidate's own !ok result (which also fires for
	// an invalid or internal-bookkeeping node, neither of which is an
	// authorization event) so this count never over-reports.
	subjectCandidatesAuthzDropped := 0
	var inactiveHints []contractsv1.ContextFabricInactiveHint
	// CHAOS-12230: the page_hint_lookup line, built here at the hint loop and
	// emitted by ONE deferred call, so every return below -- the inactive-team
	// answer, the caller-hint short circuit, the identity-question exit, every
	// error and the ordinary end -- writes it, and none can skip it. The
	// returns above this point (organization, context, the comparison
	// dispatch) never reach the loop and write none. The tracer is read now:
	// the deferred call reports to the tracer this call was given.
	// CHAOS-4451: a decisive resolution after the class-default gate's
	// offers-only one answered carries the engine's mark; that first
	// resolution wrote the request's line.
	pageHints := newPageHintLookupTally(request, hintsOfAnotherKind)
	if !contextfabric.PageHintLookupReported(ctx) {
		defer pageHints.emit(deps.ResolutionTracer)
	}
	for hintIndex, hint := range request.RequestedScope.SubjectHints {
		if strings.TrimSpace(hint.ID) == "" || hint.Kind == "" {
			continue
		}
		subject := contextfabric.SubjectRef{Kind: hint.Kind, CanonicalID: strings.TrimSpace(hint.ID), Label: strings.TrimSpace(hint.Label)}
		if subject.Label == "" {
			subject.Label = subject.CanonicalID
		}
		// CHAOS-5422: the hint's source is classified ONCE, by the closed
		// enumeration the producers themselves write through, and the two
		// decisions that follow read DIFFERENT ATTRIBUTES of that one answer.
		//
		// They are different questions and they have different answers. This
		// one asks whether the hint may reach the caller-hint SHORT CIRCUIT
		// below -- the exact-resolution exit that also stamps
		// CommitBasisCallerCanonicalID. The contest boundary at the insert
		// asks whether the hint is exempt from a kind refusal. The
		// answer-reuse recheck is the case that separates them in practice:
		// it is engine-minted, and it must still short-circuit, because that
		// exit is where its subjects commit. Deriving both from one boolean
		// either misnames its authorship or moves the reuse path onto hybrid
		// search, which was measured before this split was written.
		hintAttributes := hintsource.Lookup(hint.Source)
		hintSource := hintCandidateSource(hint.Source)
		if hintAttributes.ShortCircuitEligible.Eligible() {
			callerSourced[SubjectKey(subject)] = true
		}
		node, ok, err := deps.ExactHint(ctx, subject)
		if err != nil {
			return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, err
		}
		if !ok {
			// A caller-named team that is inactive is answered as that team:
			// the miss is terminal for this hint, so the hybrid search below
			// never reaches a same-named active team in its place.
			answered, inactive, inactiveErr := answerInactiveTeamHint(ctx, deps, hintAttributes, subject)
			if inactiveErr != nil {
				return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, inactiveErr
			}
			if inactive {
				inactiveHints = append(inactiveHints, answered)
			}
			continue
		}
		// The exact lookup found the node: the outcome is decided here, before
		// authorization, because the line measures the id, not the grant.
		pageHints.exactHit(hintIndex)
		// allowExactMatch=true: subject.Label here is the caller's own
		// explicit hint label, legitimately eligible to exact-match --
		// unlike CHAOS-3838's question-provenance marker below, this is
		// genuine caller-supplied identity, and this whole branch already
		// forces Confidence/MatchExact explicitly regardless.
		// CHAOS-3888: checked before NodeCandidate, not derived from its
		// !ok result, so an invalid/internal-bookkeeping node (a different,
		// unrelated exclusion reason) never inflates this count.
		// CHAOS-12706: a work item under a requested repository scope is
		// tested through its link, never through its own repository.
		linkAdmission := admitHint(ctx, principal, request, deps, subject.Kind, hint.Source, subject.Label, node)
		candidate := linkAdmission.candidate
		if !linkAdmission.admitted {
			if !linkAdmission.authorized {
				subjectCandidatesAuthzDropped++
			}
			continue
		}
		candidate.Confidence = 1
		candidate.State = contextfabric.ResolutionCommitted
		candidate.MatchReasons = []string{"Exact canonical subject hint matched the organization graph."}
		// An exact canonical hint IS the exact mechanism, whatever the
		// ExactHint implementation did or did not declare on the node.
		candidate.MatchMechanisms = MergeMechanisms(
			candidate.MatchMechanisms,
			[]contextfabric.MatchMechanism{contextfabric.MatchExact},
		)
		// CHAOS-5422, DOOR 1 of 4. A hint is inserted here directly, so it
		// never reached the boundary and a member-kind hint committed on a
		// scope-anchored frame with nothing recorded about it.
		//
		// It is routed through the SAME function, WITH ITS SOURCE, and what
		// that function decides depends on who authored the hint:
		//
		//   - A caller who named a subject by canonical id has not been offered
		//     anything, so this is not a substitution, and refusing it would
		//     break "name the subject you mean" -- decided truth, pinned by
		//     TestACallerExplicitHintOfTheMemberKindStillCommits. Admitted, and
		//     RECORDED as an exemption rather than passed silently.
		//   - A receipt this engine minted on an earlier turn is this engine's
		//     own prior output read back. Refused, and counted in the refused
		//     set, because otherwise a member kind withheld on turn N walks
		//     back into the contest on turn N+1 through its own receipt.
		if !admission.admits(candidate.Subject, hintSource) {
			admission.refuse(candidate.Subject)
			continue
		}
		recordHintLink(ctx, linkAdmission)
		candidatesBySubject[SubjectKey(candidate.Subject)] = candidate
	}
	// A caller-explicit hint that resolved is authoritative and
	// short-circuits here. A receipt-only resolution (candidatesBySubject
	// may be non-empty, but nothing in it came from a caller-explicit hint)
	// must NOT short-circuit -- it falls through to hybrid search below,
	// which merges into the same map, so a conversational follow-up naming
	// a different subject than the one a prior receipt bound can still be
	// found and compete on its own terms.
	if len(inactiveHints) > 0 && !AnyCallerSourced(candidatesBySubject, callerSourced) {
		return contextfabric.SubjectResolution{Candidates: []contextfabric.SubjectCandidate{}, Committed: []contextfabric.SubjectRef{}, InactiveHints: inactiveHints}, contextfabric.StructureOfferMaterial{}, nil
	}
	if AnyCallerSourced(candidatesBySubject, callerSourced) {
		// CHAOS-4085 commit-basis write site 1 of 3: the caller-hint short
		// circuit. Everything this exit commits was named by canonical id,
		// re-read from the graph by keyed lookup and re-authorized in the
		// hint loop above -- CommitBasisCallerCanonicalID for all of it.
		exactResolution, exactBases, exactDigests := FinalizeExactResolutionWithBasis(candidatesBySubject, callerSourced, request.Options.MaxSubjectCandidates)
		exactResolution.InactiveHints = inactiveHints
		commitBases.ResetTo(exactBases)
		commitDigests.ResetTo(exactDigests)
		// CHAOS-4096: this short circuit never reaches
		// ResolveFromMergedCandidatesWithGateAndBasis -- the ONLY other
		// place a "decision" event fires -- so without this it committed
		// entirely invisibly to the trace, however many subjects it
		// resolved. One event per committed subject, same field shape and
		// same Stage/Outcome vocabulary that path uses; CommitGate names
		// THIS gate specifically (CommitGateCallerHintShortCircuit, the
		// SAME literal FinalizeExactResolutionWithBasis already stamped
		// onto the CommitDecisionDigest above). WinningMechanism is read
		// off the SAME candidatesBySubject entry the hint loop built (every
		// entry there carries MatchExact, caller-sourced or receipt-derived
		// alike -- see that loop's own comment). SearchTruncated/
		// AliasLookupComplete/TiedStatisticalTop stay their honest zero
		// value: no search ran and no identity trust gate fired on this
		// path, exactly as FinalizeExactResolutionWithBasis's own comment
		// already documents for the digest it stamps. SearchCandidateLimit
		// mirrors ResolveFromMergedCandidatesWithGateAndBasis's own decision
		// event (that field's own doc comment): the candidate-count bound
		// this call actually applied, Options.MaxSubjectCandidates, the SAME
		// value FinalizeExactResolutionWithBasis was called with two lines
		// up. PopulationBasis is "none": this exit never ranks or truncates
		// a searched candidate pool at all (FinalizeExactResolutionWithBasis
		// only reorders/truncates the ALREADY-KNOWN exact-hint set by class)
		// -- there is no ranked population for a statistical commit here to
		// name, the same "no claim to make" reasoning ResolutionTraceEvent.
		// PopulationBasis's own doc comment gives for a non-statistical
		// commit or no commit at all.
		//
		// CHAOS-4234 (codex R1 finding, confirmed): OfferedUnderWindowGate
		// mirrors offersOnlyDecisionTracer's own tag (this file, above) --
		// this short circuit bypasses that wrapper entirely (it emits
		// straight to deps.ResolutionTracer, never through firstPassTracer),
		// so under the offers-only pass (contextfabric.OffersOnlyResolution)
		// this event would otherwise read as an untagged real commit to any
		// consumer that has not also cross-referenced which mode produced
		// it -- exactly the hazard that wrapper exists to prevent on the
		// ordinary path. The engine's own discard of this call's resolution
		// under the gate (chaos4234_offers_only.go's own "layer 1") stays
		// the load-bearing safety property regardless; this tag is the
		// trace-side twin of it.
		if deps.ResolutionTracer != nil {
			for callerHintIndex, subject := range exactResolution.Committed {
				winningMechanism := ""
				if candidate, ok := candidatesBySubject[SubjectKey(subject)]; ok && len(candidate.MatchMechanisms) > 0 {
					winningMechanism = string(candidate.MatchMechanisms[0])
				}
				deps.ResolutionTracer.Trace(ResolutionTraceEvent{
					RequestID: request.RequestID, Stage: "decision", Subject: subject,
					Outcome: "committed", WinningMechanism: winningMechanism,
					CommitGate:             CommitGateCallerHintShortCircuit,
					CommitBasis:            string(exactBases.For(subject)),
					SearchCandidateLimit:   request.Options.MaxSubjectCandidates,
					PopulationBasis:        "none",
					OfferedUnderWindowGate: offersOnly,
					// CHAOS-5517 (r1 finding): this short circuit returns
					// BEFORE `pass := 1` is ever declared further down in
					// this same function -- reaching here means no other
					// pass will ever run for this call (the short circuit's
					// own commit is already final, per the comment below),
					// so this IS the resolution's first and only
					// finalization, same as the ordinary path's own pass 1.
					Pass: 1, Index: callerHintIndex + 1, Total: len(exactResolution.Committed),
				})
			}
		}
		// r2 class finding (CHAOS-5517): this short circuit returns BEFORE
		// EVERY other unconditional (ExactlyOnePerRequest) event this
		// function emits later on the ordinary path -- anchor_offer and
		// kind_coverage_floor both live structurally downstream of this
		// return, so both used to go silently missing on every caller-hint
		// commit, the same class of gap the decision fix above already
		// closed for "decision". Fixed at the STRUCTURAL level instead of
		// here: ResolveSubjectsWithCommitBasis's own exactlyOnceRequestFold
		// wrappers (see that type's own doc comment) guarantee both fire
		// exactly once regardless of this or any future early return, so
		// there is nothing to emit at this specific exit any more.
		// CHAOS-4300: this short circuit's own commit is already final
		// (FinalizeExactResolutionWithBasis/commitBases.ResetTo above) --
		// runShadowEvidenceRoundForResolution is called exactly once
		// elsewhere in this file, strictly DOWNSTREAM of this return, so a
		// commit made through this short circuit structurally never reached
		// it before this ticket: CHAOS-3896 Slice C's live evidence-census
		// consumption and CHAOS-4081's ConfirmedHandle probe were both
		// unreachable for it, regardless of the caller-hint's own shape (the
		// ticket's own framing -- an observability gap, never a wrong
		// basis). This call closes that gap, OBSERVATION ONLY:
		//   1. offersOnly: mirrors the stalled-resolution call site's own
		//      `!offersOnly` guard below -- the offers-only pass discards
		//      this call's resolution unconditionally
		//      (chaos4234_offers_only.go), so running the round for a
		//      resolution nobody keeps would be pure waste.
		//   2. deps.CensusFunc == nil: the same zero-cost-when-unconfigured
		//      convention every other CensusFunc-gated mechanism in this
		//      file already follows.
		//   3. The returned attestation is discarded here -- never merged
		//      into exactResolution, never reordering
		//      exactResolution.Candidates (no SurvivorsFirstOrder call),
		//      never reaching mergeCensusAttestedSatisfier (that call exists
		//      exactly once, at the stalled-resolution call site below, and
		//      stays there). RunShadowEvidenceRound
		//      (chaos3899_evidence_round.go) traces the evidence_round/
		//      evidence_probe events itself as a side effect of computing
		//      it -- that trace emission is this call's entire purpose, and
		//      it is what makes CHAOS-3896/CHAOS-4081 OBSERVABLE for this
		//      path without letting either widen what this short circuit
		//      already decided.
		//
		// Cost/deadline: reuses runShadowEvidenceRoundForResolution's own
		// evidenceRoundDeadline context + panic recovery unchanged -- no new
		// budget. RunShadowEvidenceRound's own early-return structure means
		// a caller hint with neither a confirmed anchor receipt nor a
		// confirmed/text-bound handle costs nothing beyond the call itself
		// (ReasonNoDiscriminators, zero CensusFunc invocations) -- the same
		// "no discriminators, no read" shape the stalled-resolution path
		// already has. aliasClaimantsByTerm/aliasIdentityComplete are
		// honestly empty/false here: no AliasLookup has run yet at this
		// point in resolveSubjects (it happens later, in the hybrid-search
		// path this short circuit never reaches) -- ConfirmedAnchor/
		// ConfirmedHandle (this path's own real discriminator sources) are
		// independent of AliasLookup entirely, so this costs the round
		// nothing it actually needs. unscopedVisibility is computed via the
		// SAME unscopedVisibilityFor the main resolution below uses, so it
		// can never drift from what authorization actually enforces.
		if !offersOnly && deps.CensusFunc != nil {
			// CHAOS-8407: an exact hint for a scope anchor (a repository)
			// beside a handle the question names must not shadow that
			// handle either. The hint IS the anchor, so it is handed to the
			// round as one (the alias claimants that give the ordinary path
			// its anchor have not run here), and the attestation is
			// consumed exactly as the ordinary path consumes it: same
			// predicate, same census, same commit.
			shadowsHandle := len(request.SubjectHandles) == 0 && committedScopeAnchorShadowsHandle(request, deps.questionHandles, exactResolution.Committed, frame)
			// The hinted anchor reaches the round as the sole claimant of its
			// own label, the same shape the alias lookup gives the ordinary
			// path, so the trace reports a unique claimant and never a
			// redeemed receipt. A real receipt still takes priority.
			var hintClaimants map[string][]CandidateNode
			if shadowsHandle && confirmedAnchor == nil && len(exactResolution.Committed) == 1 {
				anchorSubject := exactResolution.Committed[0]
				hintClaimants = map[string][]CandidateNode{anchorSubject.Label: {{
					Name:       anchorSubject.Label,
					Attributes: map[string]interface{}{"subject_kind": string(anchorSubject.Kind), "canonical_id": anchorSubject.CanonicalID, "label": anchorSubject.Label},
				}}}
			}
			attestation := runShadowEvidenceRoundForResolution(ctx, principal, request, interpreted, exactResolution, hintClaimants, hintClaimants != nil,
				unscopedVisibilityFor(principal, request) || repositoryNarrowedByUnrestrictedPrincipal(principal, request) || teamNarrowedByUnrestrictedPrincipal(principal, request, deps) || grantScopedRequest(principal, request, deps), deps, confirmedKind, confirmedAnchor, true)
			hintGate := deps.CommitGatePolicy
			if hintGate == (CommitGatePolicy{}) {
				hintGate = DefaultCommitGatePolicy()
			}
			if shadowsHandle && hintGate.Validate() == nil {
				if attestedKey, merged := mergeCensusAttestedSatisfier(ctx, principal, request, deps, attestation, candidatesBySubject, make(map[string]string), make(map[string]bool), identityClaimants{}, identityMatchTerms{}, admission); merged {
					commitCensusAttestedBesideScopeAnchor(&exactResolution, candidatesBySubject[attestedKey], request, deps, commitBases, commitDigests, false, "", request.Options.MaxSubjectCandidates, 2)
				}
			}
		}
		return exactResolution, contextfabric.StructureOfferMaterial{}, nil
	}
	// AN IDENTITY QUESTION THAT RESOLVED NOTHING ENDS HERE, empty, and never
	// widens into search.
	//
	// Every hint in this set came from a source whose policy forbids the
	// fallback: the engine asking whether ids it already holds are visible to
	// this principal (the grouped path's group authorization, the answer-reuse
	// recheck). Nothing resolved, so nothing reached the short circuit above.
	// Hybrid search cannot change that answer -- an id the keyed lookup could
	// not find or could not authorize is not admitted by a search either, and
	// both callers keep only the ids they asked about -- so it could only spend
	// the turn's time. Measured on the trial venue: 18-20 s per 50 unresolvable
	// group ids, embeddings included, for an empty answer.
	//
	// A set that mixes in any source permitting the fallback (a caller's own
	// hint, a conversational receipt) still falls through: those are questions
	// a search can answer.
	if hintsForbidSearchFallback(request.RequestedScope.SubjectHints) {
		return contextfabric.SubjectResolution{Candidates: []contextfabric.SubjectCandidate{}, Committed: []contextfabric.SubjectRef{}},
			contextfabric.StructureOfferMaterial{}, nil
	}
	// observationParentKey maps an observation (document/episode) subject
	// key to its found canonical parent's subject key -- only set when
	// traversal actually found one. observationBlocked marks an observation
	// subject key as NOT auto-commit-eligible, which is true both when a
	// parent was found (the parent should get to compete instead) and when
	// traversal errored (an unresolved traversal must fail toward
	// ambiguity, never toward treating the observation as if it were
	// confirmed parentless). traversalDegraded counts errored outcomes for
	// the optional telemetry report below.
	observationParentKey := make(map[string]string)
	observationBlocked := make(map[string]bool)
	traversalDegraded := 0
	// searchTruncated is true if ANY of this invocation's Search() calls
	// (one per entry in terms) reported truncation -- a subject found by an
	// UNtruncated call for one term can still merge over/replace a
	// truncated call's own (deliberately floor-capped, see falkorgraph's
	// fulltextSearchNodes) entry for the same subject a few lines below,
	// silently erasing the fact that truncation happened at all. Tracking
	// it here, independently of any one candidate's own data, is what lets
	// ResolveFromMergedCandidates treat truncation as a property of the
	// WHOLE resolution (Codex round 3 review of the D11/AC-3778-0 fix).
	searchTruncated := false
	// retrievalDegraded is true if ANY of this invocation's Search() calls
	// reported that a retrieval mechanism was unavailable (codex round-1 F4).
	// Like searchTruncated it is a property of the WHOLE resolution, not of
	// any one candidate -- a mechanism that failed for one term leaves the
	// resolution as a whole narrower than it should have been.
	retrievalDegraded := false
	// vectorArmSimilarity is CHAOS-3829's commit-path carve-out input: a
	// SEPARATE, SIDE map of subject key -> the HIGHEST raw vector-arm
	// similarity any per-TERM Search result proposed for that subject,
	// across every term in this resolution. Built here, alongside the main
	// merge, by mergeSearchResults; consumed only by
	// ResolveFromMergedCandidates' carve-out. See mergeSearchResults' own
	// doc comment for why this is populated BEFORE NodeCandidate's
	// acceptance decision (codex r1 F0) and independently of
	// candidatesBySubject's own MergeCandidates merge.
	//
	// RESIDUAL (codex r1 F3, accepted exclusion arm; RE-RAISED and
	// PREMISE-REJECTED at codex r7 M2 -- second raise, sharpened, no new
	// evidence): the question-level SearchQuestion pass below is passed nil
	// for this parameter, not this map -- the CHAOS-3829 calibration oracle
	// never measured question-pass-sourced similarities, so this carve-out's
	// reach is scoped to per-term-Search-sourced vector evidence only. A
	// subject found ONLY via the question-level pass can still win the
	// EXISTING lone/top-of-two/exact-label gates; it simply cannot
	// participate in (or be blocked by) this specific carve-out. This is a
	// documented reach limitation, not a follow-up to build.
	//
	// r7 M2's sharpened scenario: subject A is found by a per-term Search
	// call and corroborated (Vector+Lexical) there -- A is TOP-eligible for
	// the carve-out. Subject B is found ONLY by the question-level pass,
	// with a raw similarity that WOULD have out-ranked A's had it been in
	// this side-map. Because F3 excludes the question pass entirely, B
	// never enters vectorArmSimilarity, so it can never become COMPETITOR
	// (or TOP) here -- A's margin is computed against whatever the
	// PER-TERM competitors were, and if that margin clears M, A commits.
	// M2 asked whether this needs a VETO: does the carve-out need to check
	// "is there an unvetted question-pass rival with higher confidence"
	// before committing A. PREMISE REJECTED: this is not new evidence, it
	// is the SAME F3 exclusion re-raised under a sharper framing -- and the
	// re-gate benchmark (TestAmbiguityBenchmarkMeasuresTheHybridLift) is
	// direct evidence against the premise, not merely an absence of
	// counter-evidence: it exercises the REAL resolution path, question
	// pass included, over all 50 scored cases + 20 controls, and reports
	// wrong commits = 0. That is resolution-level enforcement over EXACTLY
	// the mixed population (term-corroborated winner, question-pass-only
	// rival possibly present) M2's veto would additionally gate -- a veto
	// would trade zero observed wrong commits in this class for a real,
	// measured cost: any question-pass-only rival with a superficially
	// higher (but never independently corroborated -- CHAOS-3838's
	// question pass has no lexical-arm counterpart to corroborate against)
	// confidence would suppress a genuinely correct A, killing most of this
	// carve-out's reach to guard against a class with zero measured
	// instances. Safety for this specific class is enforced at the
	// RESOLUTION level (the benchmark's own zero-wrong-commits gate), not
	// at MARGIN CALIBRATION -- the same division of responsibility
	// CHAOS-3778's AC-3778-3/AC-3778-4 acceptance criteria already draw
	// between "does the whole resolution ever commit wrong" (measured,
	// gated) and "does any one signal source individually need its own
	// veto" (not required by the ratified geometry). Revisit ONLY if a
	// future measurement run surfaces an ACTUAL wrong commit attributable
	// to this specific class -- not a third raise of the same unmeasured
	// premise.
	//
	// r8 N1 (THIRD raise -- F3 -> M2 -> N1 -- cited per the declared
	// discipline, not re-litigated; its ONE novel claim is separately
	// REFUTED, empirically, below): N1 asked whether the re-gate
	// benchmark's own evidence (M2's rebuttal) was ever real -- specifically,
	// whether the benchmark's provider default ("ambiguity-benchmark" when
	// ACR_TEST_EMBED_PROVIDER is unset, benchmarkLookup) could have silently
	// left M=0 for every re-gate run cited above, making "wrong commits=0"
	// vacuous (nothing ever armed) rather than a real zero. Refuted on three
	// independent grounds, each checkable against the actual re-gate runs
	// this ticket performed:
	//   1. every re-gate run in this ticket's history used the documented
	//      recipe's MANDATORY ACR_TEST_EMBED_PROVIDER=openai against LIVE
	//      OpenAI embeddings -- not the stub/local provider path this
	//      premise's default would reach. The recipe's own history includes
	//      a live 401-then-fixed credential incident and hybrid results that
	//      moved with real corpus content across rounds; neither is
	//      producible by a keyless stub provider returning synthetic
	//      vectors.
	//   2. arithmetically, M=0 disables the carve-out ENTIRELY (see
	//      ResolveFromMergedCandidates' own vectorMarginCommitThreshold > 0
	//      gate) -- with the rescue never firing, hybrid could only ever
	//      match the PRE-3829 gates alone, which this same corpus measures
	//      at 1/50 (the lexical-only baseline's own number, logged every
	//      run). The re-gate's own observed hybrid=4/50 is strictly GREATER
	//      than what M=0 could ever produce -- so a positive M was
	//      necessarily active for those specific 3 additional commits,
	//      independent of any other evidence.
	//   3. defense in depth: a non-"openai" identity would not merely leave
	//      M at zero -- EmbedRetrievalIdentityFromEnv/LookupRetrievalPolicy's
	//      own fail-closed identity fence (CHAOS-3827/round-1 F2's
	//      ensureVectorReadable check) disables the VECTOR ARM ENTIRELY for
	//      an unrecognized identity, which would show up as a lexical-only
	//      hybrid result (matching the baseline exactly) -- a symptom this
	//      ticket's re-gate history never once observed.
	// codex r8's ACCEPTED hardening kernel from this same finding --
	// assertCommitPathCarveOutArmed (ambiguity_benchmark_live_test.go) --
	// now makes point 2 above a RUNTIME assertion rather than a post-hoc
	// argument: a future re-gate run that somehow reaches this
	// misconfiguration fails loud, before scoring, instead of producing a
	// number that needs this paragraph's reasoning to validate after the
	// fact.
	vectorArmSimilarity := make(map[string]float64)
	// identity/identityTerms (CHAOS-3884): the collision-detection side
	// channel, built during EVERY merge below (per-term Search, AliasLookup,
	// but NOT the question pass -- see that call site's own comment) so
	// HIGH-5's counting reaches any isAliasLookupScopedKind candidate
	// regardless of which path found it. Always initialized, even for a
	// backend with no AliasLookup: counting still happens over ordinary
	// Search() results (harmless -- aliasIdentityComplete stays false in
	// that case, so nothing new can commit on the strength of it alone).
	identity := identityClaimants{}
	identityTerms := identityMatchTerms{}
	// EXTRACTED, NOT REWRITTEN (the two-operand comparison work): the per-term
	// retrieval pass moved verbatim into retrieveCandidatesForTerms so a
	// per-operand invocation can reuse it instead of carrying a second copy of
	// its authorization, collision, traversal and truncation handling. The
	// accumulation below is the same OR/`+=` this loop always did -- every flag
	// here starts false and every counter zero before this point, so folding
	// the helper's outcome in is byte-identical to setting them inline.
	termRetrieval, err := retrieveCandidatesForTerms(ctx, principal, request, deps, terms,
		candidatesBySubject, observationParentKey, observationBlocked, vectorArmSimilarity, identity, identityTerms, admission,
		// This is the request's only `search` pass, so its bound is its own
		// terms list length and its numbering starts at the first line.
		0, len(terms))
	if err != nil {
		return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, err
	}
	// The term pass searched every term, every hint label among them
	// (SubjectTerms): a page hint the exact lookup missed was searched by its
	// label (CHAOS-12230). Marked only here, after the pass returned without
	// error, because the pass stops at its first failing term and the labels
	// come after the interpreted terms.
	pageHints.searchFallbackRan()
	if termRetrieval.searchTruncated {
		searchTruncated = true
	}
	if termRetrieval.retrievalDegraded {
		retrievalDegraded = true
	}
	traversalDegraded += termRetrieval.traversalDegraded
	subjectCandidatesAuthzDropped += termRetrieval.authzDropped
	// aliasIdentityComplete (CHAOS-3884): built here, between the per-term
	// Search loop and the question pass -- LOW-12: placing the merge BEFORE
	// the question pass means capMatchedTermsAfterMerge (below, called with
	// questionProvenanceMarker) sees and correctly caps whatever
	// MatchedTerms this merge ADDED, in the SAME single pass it already
	// runs, rather than needing a second capping call. deps.AliasLookup nil
	// means "this backend does not implement it" -- aliasIdentityComplete
	// stays false, byte-identical
	// to every pre-CHAOS-3884 backend.
	aliasIdentityComplete := false
	identityLookup := IdentityLookupNotWired
	// aliasClaimantsByTerm (CHAOS-3899, shadow-only) is deps.AliasLookup's
	// own claimantsByTerm, retained past the block below so the shadow
	// evidence round's anchor binding (BindAnchor) can reuse it rather than
	// re-querying -- see the shadow-round call near this function's return.
	// nil for a backend with no AliasLookup, the same "not implemented"
	// convention aliasIdentityComplete=false already carries.
	var aliasClaimantsByTerm map[string][]CandidateNode
	if deps.AliasLookup != nil {
		claimantsByTerm, complete, err := deps.AliasLookup(ctx, principal.OrgID, terms)
		identityLookup, err = identityLookupStateOf(complete, err)
		if err != nil {
			return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, err
		}
		aliasIdentityComplete = identityLookup == IdentityLookupComplete
		aliasClaimantsByTerm = claimantsByTerm
		traceAliasLookup(deps, request.RequestID, identityLookup, len(terms), claimantsByTerm)
		for term, nodes := range claimantsByTerm {
			// allowExactMatch=true: these are the SAME genuine
			// caller-derived terms the per-term Search loop above already
			// used, never a synthetic marker. vectorArmSimilarity=nil:
			// CHAOS-3829's carve-out is scoped to per-term Search-sourced
			// vector evidence only (F3), the same exclusion the question
			// pass already documents -- a keyed identity read is not a
			// vector search and has nothing to contribute there.
			claimantTraversalDegraded, claimantAuthzDropped := mergeSearchResults(ctx, principal, request, deps, term, nodes, candidatesBySubject, observationParentKey, observationBlocked, true, nil, identity, identityTerms, admission)
			traversalDegraded += claimantTraversalDegraded
			subjectCandidatesAuthzDropped += claimantAuthzDropped
		}
	}
	// CHAOS-4348: two repository/project/team-only reachability passes,
	// AFTER the per-term Search loop and AliasLookup above, BEFORE the
	// question-level pass below (both are deliberate, high-confidence
	// signals; the question-level vector pass stays the broadest, lowest-
	// precedence source, unchanged). applyKindHintedPoolSearch runs
	// UNCONDITIONALLY for every hinted kind (codex review, HIGH, confirmed:
	// an earlier version skipped a kind already represented anywhere in the
	// pool via poolHasKind, which suppressed the search for the genuinely
	// hinted target whenever an UNRELATED same-kind candidate got there
	// first -- removed; see that function's own doc comment,
	// chaos4348_reachability.go). See chaos4348_reachability.go's own doc
	// comment for the full root-cause account and why these are two
	// SEPARATE mechanisms rather than one. Fixed order (kind-hinted THEN
	// exact-name) matters for retrievalSourceFor's own event-order read
	// (chaos4234_regime_a_harness_test.go) -- see that function's doc
	// comment for the precedence this ordering establishes.
	kindRescue := newKindRescueLedger(frameReservedKinds(frame, anchorScope.Kind))
	if hinted := hintedPoolKinds(request, confirmedKind, frame, anchorScope.Kind); len(hinted) > 0 {
		hintedTraversalDegraded, hintedAuthzDropped, hintedTruncated, hintedDegraded, hintedErr := applyKindHintedPoolSearch(ctx, principal, request, deps, terms, candidatesBySubject, observationParentKey, observationBlocked, identity, identityTerms, hinted, admission, kindRescue)
		if hintedErr != nil {
			return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, hintedErr
		}
		traversalDegraded += hintedTraversalDegraded
		subjectCandidatesAuthzDropped += hintedAuthzDropped
		if hintedTruncated {
			searchTruncated = true
		}
		if hintedDegraded {
			retrievalDegraded = true
		}
	}
	exactNameTraversalDegraded, exactNameAuthzDropped, exactNameTruncated, exactNameErr := applyExactNameArm(ctx, principal, request, deps, terms, candidatesBySubject, observationParentKey, observationBlocked, identity, identityTerms, admission)
	if exactNameErr != nil {
		return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, exactNameErr
	}
	traversalDegraded += exactNameTraversalDegraded
	subjectCandidatesAuthzDropped += exactNameAuthzDropped
	if exactNameTruncated {
		searchTruncated = true
	}
	// CHAOS-3838 (spec L11): the question-level pass runs AT MOST ONCE,
	// AFTER every per-term pass above, never interleaved with it. Ordering
	// matters for determinism, not just budget: MergeCandidates' winner/
	// loser choice is order-sensitive on an exact confidence TIE (the
	// earlier-processed candidate wins ties), so running this after the
	// term loop means every per-term-only resolution keeps byte-identical
	// output to before this ticket, and the question pass can only ever
	// ADD subjects or lose a tie to one a term already found -- never
	// silently reorder which of two tied term-level finds "wins".
	if deps.SearchQuestion != nil {
		question := strings.TrimSpace(request.Question)
		if question != "" {
			results, truncated, degraded, err := deps.SearchQuestion(ctx, question, request.Options.MaxSubjectCandidates)
			if err != nil {
				return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, err
			}
			if truncated {
				searchTruncated = true
			}
			if degraded {
				retrievalDegraded = true
			}
			// search_question (CHAOS-4120): a SEPARATE stage from "search"
			// above -- before this, the question-level pass traced NOTHING
			// of its own; its truncated/degraded outcome only ever reached
			// the pooled resolution-wide flags folded in just above, making
			// it indistinguishable from a per-term Search() truncation on
			// any trace a reader could inspect. This runs AT MOST ONCE per
			// resolution (deps.SearchQuestion != nil and a non-empty
			// question, this block's own guard), so one event suffices --
			// no per-term fan-out to worry about, unlike "search".
			if deps.ResolutionTracer != nil {
				deps.ResolutionTracer.Trace(ResolutionTraceEvent{
					RequestID: request.RequestID, Stage: "search_question",
					SearchResultCount: len(results), Truncated: truncated,
				})
			}
			// codex round-1 P1 (fix A): mergeSearchResults' term parameter
			// becomes MatchedTerms/ReceiptID provenance (NodeCandidate) --
			// the raw QUESTION, unlike an extracted subject term, is
			// caller-supplied free text with no length bound, and
			// contractsv1's SubjectCandidate.Validate() rejects any
			// MatchedTerms entry over 512 chars. Passing the raw question
			// here made a >512-char question produce an INVALID resolution
			// (a 500 downstream). questionProvenanceMarker is the bounded,
			// contract-safe substitute -- see its own doc comment.
			//
			// allowExactMatch=false (codex round-2 P1): questionProvenanceMarker
			// is a SYNTHETIC provenance literal, not caller-typed text -- a
			// subject that happened to be labeled the same literal string
			// must never win an exact-match promotion (confidence 1.0,
			// MatchExact) from it. Every question-path candidate's
			// confidence and mechanism come ONLY from the vector similarity
			// band (node.Relevance/node.Mechanism), by construction --
			// see NodeCandidate's doc comment.
			// CHAOS-3829 F3: nil, deliberately -- the question-level pass
			// never contributes to (or competes for) the commit-path
			// carve-out's margin. See mergeSearchResults' own doc comment.
			// CHAOS-3884: identity/identityTerms also nil here -- moot in
			// practice (allowExactMatch=false means NodeCandidate can never
			// produce an identity mechanism from this call regardless), but
			// nil mirrors vectorArmSimilarity's own "the question pass
			// never contributes" convention rather than relying on that
			// downstream guarantee alone.
			questionTraversalDegraded, questionAuthzDropped := mergeSearchResults(ctx, principal, request, deps, questionProvenanceMarker, results, candidatesBySubject, observationParentKey, observationBlocked, false, nil, nil, nil, admission)
			traversalDegraded += questionTraversalDegraded
			subjectCandidatesAuthzDropped += questionAuthzDropped
			// codex round-1 P1, second half: a candidate already at the
			// 32-entry MatchedTerms cap from real per-term finds would
			// overflow to 33 once the marker above unioned in. The marker
			// -- synthetic provenance, not something a caller typed -- is
			// exactly the one entry that must give way; every real,
			// user-meaningful extracted term survives.
			capMatchedTermsAfterMerge(candidatesBySubject, questionProvenanceMarker)
		}
	}
	// CHAOS-4038: the kind-coverage floor runs LAST, strictly after every
	// ordinary retrieval pass above -- same ordering discipline the question
	// pass itself follows (a per-term or AliasLookup find always wins an
	// exact-confidence tie against a later pass's find of the SAME subject,
	// MergeCandidates' documented rule), and only when confirmedKind is nil:
	// a request that already confirmed a kind (CHAOS-3900 P1.D) has nothing
	// left to disambiguate on this axis, so spending extra kind-scoped calls
	// here would be pure waste -- filterCandidatesByConfirmedKind below would
	// discard their results regardless.
	//
	// coverageCandidates (codex CHAOS-4038 review round 1, finding 1) is
	// retained past this block so the kindOfferMaterial call site below can
	// union it into the offer's own input -- a coverage-floor find can
	// still be dropped from resolution.Candidates by
	// ResolveFromMergedCandidatesWithGate's final ranked-set truncation (a
	// small MaxSubjectCandidates plus a pool already full of
	// higher-confidence OTHER-kind candidates), which would otherwise
	// silently defeat this whole pass for exactly the resolutions it exists
	// to help. See applyKindCoverageFloor's own doc comment
	// (chaos4038_kind_coverage.go).
	//
	// coverageFloorDegraded is DELIBERATELY a separate variable from
	// retrievalDegraded, never merged into it before the commit-gate calls
	// below (codex CHAOS-4038 review round 2, finding 1): searchTruncated
	// and retrievalDegraded are gate INPUTS -- ResolveFromMergedCandidatesWithGate
	// reads them to decide whether an otherwise-decisive candidate is safe
	// to auto-commit. This coverage floor searches a kind that had ZERO
	// candidates in the pool; its own truncation/degradation says something
	// about THAT kind's own visibility, never about whether an
	// ALREADY-decisive candidate of a DIFFERENT kind remains safe to commit.
	// Folding it into the gate's inputs made an unrelated, previously-clean
	// commit fall to ambiguous purely because a missing-kind coverage query
	// happened to find more than kindCoverageQueryLimit rows -- directly
	// contradicting this pass's own "a coverage floor, never a competing
	// top-K" design intent (repro: TestResolveSubjects_SearchKindCoverageTruncationNeverBlocksAnUnrelatedCommit).
	// coverageFloorDegraded is instead OR'd into resolution.RetrievalDegraded
	// AFTER each gate call below, informationally -- it still reaches the
	// caller-visible signal, it just never influences the decision.
	// coverageFloorTruncated has no equivalent wire-facing field
	// (searchTruncated is gate-input only, see resolution.go), so it is
	// computed and then deliberately left unused beyond that.
	var coverageCandidates []contextfabric.SubjectCandidate
	var coverageFloorDegraded bool
	// offerSearchTruncated is read only by wholeCandidates: an offer-only
	// search that was cut may have missed a subject of the kind it looked for.
	var offerSearchTruncated bool
	if confirmedKind == nil {
		// CHAOS-4271: this call used to pass an aliasLookupTrustworthy flag
		// (deps.AliasLookup != nil && aliasIdentityComplete) that excluded
		// repository/project/team from the floor's own kind set whenever
		// AliasLookup's identity-universe READ was complete -- conflating
		// "the read was exhaustive" with "this resolution's terms matched a
		// row in it". AliasLookup's claimants are already merged into pool
		// above (this function's own AliasLookup block, before this floor
		// runs), so applyKindCoverageFloor's pool-presence check
		// (missingCoverageKinds) already detects a real match for free --
		// the separate flag only ever EXCLUDED a genuinely-missing kind from
		// rescue. See kindCoverageFloorKinds' own doc comment
		// (chaos4038_kind_coverage.go) for the full accounting.
		//
		// candidatesBySubject (passed as `pool` below) is UNCHANGED by a
		// repository/project/team find (codex round 1, finding 1, HIGH,
		// BLOCK): applyKindCoverageFloor's own doc comment explains why those
		// three merge into a private offerOnlyPool instead, so they can never
		// reach resolution.Candidates or resolution.Committed via this call
		// -- only `added` (unioned into the offer below) sees them. The four
		// census kinds are untouched: they still merge straight into
		// candidatesBySubject, exactly as before this ticket.
		added, coverageTraversalDegraded, coverageAuthzDropped, coverageTruncated, coverageDegraded, coverageMissingKinds, coverageMissingKindsList, coverageErr := applyKindCoverageFloor(ctx, principal, request, deps, terms, candidatesBySubject, observationParentKey, observationBlocked, identity, identityTerms, admission)
		if coverageErr != nil {
			return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, coverageErr
		}
		coverageCandidates = added
		coverageFloorDegraded = coverageDegraded
		offerSearchTruncated = coverageTruncated
		traversalDegraded += coverageTraversalDegraded
		subjectCandidatesAuthzDropped += coverageAuthzDropped
		// CHAOS-4086: the floor's own OBSERVATION event, emitted on its own
		// stage rather than folded onto the decision event below.
		//
		// A SEPARATE STAGE IS THE POINT, not a convenience. The paragraph
		// above establishes that this pass's truncation and degradation say
		// something about a MISSING KIND's visibility and never about
		// whether an already-decisive candidate of a different kind is safe
		// to commit -- which is why coverageFloorDegraded is kept out of the
		// gate's inputs and coverageFloorTruncated was left unread
		// entirely. Attaching these three values to the decision event
		// would put them exactly where a reader infers gate inputs from,
		// re-creating by presentation the coupling the code is careful not
		// to have. On their own stage they are what they are: what the
		// floor went looking for, and what it found.
		//
		// This makes CHAOS-4038's floor effect readable from a run's own
		// artifacts for the first time -- before this, the pass could widen
		// or fail to widen a candidate pool and nothing downstream could
		// tell which had happened. Counts and booleans only: no kind name,
		// no term, no candidate identity.
		if deps.ResolutionTracer != nil {
			deps.ResolutionTracer.Trace(ResolutionTraceEvent{
				RequestID: request.RequestID, Stage: "kind_coverage_floor",
				KindCoverageFloorFired:       len(added) > 0,
				KindCoverageMissingKinds:     coverageMissingKinds,
				KindCoverageFloorTruncated:   coverageTruncated,
				KindCoverageMissingKindsList: coverageMissingKindsList,
			})
		}
		// r2 class finding (CHAOS-5517): when confirmedKind != nil, the
		// floor mechanism above never runs at all -- applyKindCoverageFloor
		// is never called -- so the "exactly one line per request" contract
		// used to silently break on every confirmed-kind resolution. Fixed
		// at the STRUCTURAL level: ResolveSubjectsWithCommitBasis's own
		// exactlyOnceRequestFold for "kind_coverage_floor" (see that type's
		// own doc comment) emits the explicit not-applicable line on flush
		// if this branch never ran, so there is nothing to emit in an
		// `else` here any more.
	}
	if traversalDegraded > 0 && deps.TraversalDegraded != nil {
		deps.TraversalDegraded(ctx, principal.OrgID, traversalDegraded)
	}
	// CHAOS-3888: same aggregate-report convention as TraversalDegraded
	// immediately above.
	if subjectCandidatesAuthzDropped > 0 && deps.SubjectCandidatesAuthzDropped != nil {
		deps.SubjectCandidatesAuthzDropped(ctx, principal.OrgID, subjectCandidatesAuthzDropped)
	}
	// effectiveSearchLimit is CHAOS-3829 codex r5 K2's (accepted) fix: the
	// REAL per-call returned-row bound every Search()/SearchQuestion() call
	// this resolution just made was actually clamped to, mirroring
	// falkorgraph's own "if limit<=0 || limit>cap { limit=cap }" idiom
	// (fulltextSearchNodesForResolution, vectorSearchNodesWithOverFetch) --
	// deps.MaxResultsCap<=0 means "no known cap" and leaves the nominal
	// request value untouched, matching a backend with no such cap. See
	// ResolveFromMergedCandidates' own doc comment (codex r5 K1/K2) for why
	// this, together with deps.CalibratedTopK, replaces the narrower
	// max>=2 test the carve-out used before this round.
	effectiveSearchLimit := request.Options.MaxSubjectCandidates
	if deps.MaxResultsCap > 0 && (effectiveSearchLimit <= 0 || effectiveSearchLimit > deps.MaxResultsCap) {
		effectiveSearchLimit = deps.MaxResultsCap
	}
	// unscopedVisibility is CHAOS-3829 codex r7 M1's (accepted, security
	// class) rescue conjunct: true only when NEITHER the principal NOR the
	// request narrows visibility at all -- the SAME four independent checks
	// AuthorizedAttributes itself reads (authorize.go), read here directly
	// off the SAME principal/request.RequestedScope values, so this can
	// never drift from what authorization actually enforces. See
	// ResolveFromMergedCandidates' own doc comment (codex r7 M1) for the
	// full scope-existence-oracle hazard this closes and the trilemma of
	// rejected alternative fixes.
	//
	// codex r8 O1 (CRITICAL, accepted -- PRODUCTION REACHABILITY): the
	// ORIGINAL check above (len(principal.RepositoryScopes) == 0) was
	// UNREACHABLE for every real authenticated credential --
	// auth.NormalizeRepositoryScopes and web_assertion_binding.go's
	// validWebRepositories both REQUIRE at least one repository scope
	// (ErrInvalidCredential / rejection otherwise); a real org-wide
	// credential is issued with RepositoryScopes=["*"], never []. The
	// rescue's own re-gate benchmark only ever exercised a harness-shaped
	// EMPTY-scope principal, which no production credential can present --
	// the +6.0pp lift measured through r8 had NEVER been reachable in
	// production. scopesUnrestricted below fixes this: the wildcard "*"
	// means UNRESTRICTED per ScopeMatch's own definition (scope.go: "*"
	// matches any authorization_repositories value unconditionally,
	// checked first, before consulting the node's own attribute at all) --
	// so a wildcard-scoped principal can see every node in the
	// organization regardless of its authorization_repositories value,
	// which is EXACTLY the same visibility an empty-scope principal would
	// have had. Wildcard visibility == org-wide visibility == the
	// calibrated population the oracle measured; the M1 existence-oracle
	// hazard only exists when something is ACTUALLY hidden from the
	// caller, which is never true for either shape. An owner-scoped
	// partial wildcard ("acme/*") does NOT qualify -- ScopeMatch resolves
	// that against a SPECIFIC owner, so nodes under a DIFFERENT owner are
	// still hidden, and the oracle hazard still applies; only the GLOBAL
	// "*" is unconditional.
	//
	// CHAOS-4300: extracted into unscopedVisibilityFor so the caller-hint
	// short circuit above (which needs the identical value for its own
	// observability-only shadow round) computes it via the SAME function
	// rather than a second, driftable copy of this formula.
	unscopedVisibility := unscopedVisibilityFor(principal, request)
	// CHAOS-3857: deps.CommitGatePolicy's zero value means "not
	// overridden" (see ResolveDeps' own doc comment on the field) -- fall
	// back to the calibrated production thresholds explicitly here,
	// rather than passing a zero-valued policy straight through, so an
	// unconfigured backend can never accidentally run with a
	// zero-threshold (auto-commit-everything) gate.
	gate := deps.CommitGatePolicy
	if gate == (CommitGatePolicy{}) {
		gate = DefaultCommitGatePolicy()
	}
	// gateValid (CHAOS-3896 Slice C): computed here too, mirroring
	// ResolveFromMergedCandidatesWithGate's OWN internal gateValid --
	// resolve.go needs its own copy to decide whether the census's graph
	// read (real I/O, real cost) is even worth attempting, since an invalid
	// gate disables evidence_census inside that function regardless (see
	// this function's second call site below). gate.Validate() is a cheap,
	// pure check; computing it twice is simpler and safer than threading
	// resolution.go's private copy back out through a return value.
	gateValid := gate.Validate() == nil
	// CHAOS-3900 P1.D: narrows the hypothesis set to a CONFIRMED kind,
	// when the request's own receipts confirmed one -- design brief
	// §2.1's "the confirmed kind becomes the census scope." A nil
	// confirmedKind (every request that confirmed no kind -- the
	// overwhelming common case) makes this call a no-op returning
	// candidatesBySubject UNCHANGED, so pool composition below is
	// byte-identical to the pre-P1.D code path. See
	// ConfirmedExpectedKind's own doc comment (ports.go) for why
	// non-confirmed narrowing cannot reach this same call.
	candidatesBySubject = filterCandidatesByConfirmedKind(candidatesBySubject, confirmedKind, anchorScope)
	// CHAOS-4132: filterCandidatesByConfirmedKind can legitimately empty the
	// pool -- see applyConfirmedKindRescue's own doc comment for exactly
	// when and why (a confirmed kind whose only route into a PRIOR turn's
	// pool was the coverage floor, which THIS call skips by design just
	// above). A small, bounded, kind-scoped supplemental retrieval pass
	// rescues that case before conceding to a guaranteed no_match. Gated on
	// the pool being empty AFTER filtering (not merely "confirmedKind !=
	// nil") so the overwhelmingly common case -- ordinary search already
	// found the confirmed kind's candidates -- issues ZERO extra calls,
	// preserving CHAOS-3900 P1.D's own "nothing left to disambiguate"
	// optimization intact; see
	// TestResolveSubjects_ConfirmedKindRescueSkippedWhenPoolAlreadySatisfied.
	var confirmedKindRescueAttempted bool
	var confirmedKindRescueAdded []contextfabric.SubjectCandidate
	var confirmedKindRescueTruncated bool
	if confirmedKind != nil && len(candidatesBySubject) == 0 && deps.SearchKind != nil {
		confirmedKindRescueAttempted = true
		rescued, rescueTraversalDegraded, rescueAuthzDropped, rescueTruncated, rescueDegraded, rescueErr := applyConfirmedKindRescue(ctx, principal, request, deps, terms, candidatesBySubject, observationParentKey, observationBlocked, identity, identityTerms, confirmedKind.Kind, admission)
		if rescueErr != nil {
			return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, rescueErr
		}
		confirmedKindRescueAdded = rescued
		confirmedKindRescueTruncated = rescueTruncated
		traversalDegraded += rescueTraversalDegraded
		subjectCandidatesAuthzDropped += rescueAuthzDropped
		// codex review round 1 (MEDIUM, confirmed): UNLIKE the coverage
		// floor's own coverageTruncated/coverageFloorDegraded -- which
		// describe a pass that only ever adds ONE candidate among many
		// OTHER kinds' candidates already in the pool, so an unrelated
		// commit must never see it -- this rescue is, when it fires, the
		// SOLE source of every candidate the gate is about to decide over
		// (candidatesBySubject was empty before it ran). Its own
		// truncated/degraded state is therefore NOT unrelated noise: a
		// truncated rescue call may have cut off a genuine rival candidate
		// of the SAME confirmed kind, exactly the risk searchTruncated
		// exists to gate on for ordinary search. Folding it in here (rather
		// than leaving it a purely observational, gate-blind signal) is
		// what keeps a same-shape non-exact commit from reading as
		// falsely confident; TestResolveSubjects_ConfirmedKindRescueTruncationBlocksALoneCandidateCommit
		// pins this, and
		// TestResolveSubjects_ConfirmedKindRescueExactMatchSurvivesItsOwnTruncation
		// pins that this does NOT reach the exact-label/identity-fast-path
		// tiers, which sit ahead of the searchTruncated check for every
		// caller (resolution.go) and are unaffected either way.
		searchTruncated = searchTruncated || rescueTruncated
		retrievalDegraded = retrievalDegraded || rescueDegraded
	}
	if confirmedKindRescueAttempted && deps.ResolutionTracer != nil {
		// CHAOS-4132: this event's own PRESENCE already tells a reader the
		// rescue was attempted (see ConfirmedKindRescueFired's own doc
		// comment); Truncated is carried here too so an operator can see
		// WHY a rescue that found something still deferred to ambiguous
		// rather than committing.
		deps.ResolutionTracer.Trace(ResolutionTraceEvent{
			RequestID: request.RequestID, Stage: "confirmed_kind_rescue",
			ConfirmedKindRescueFired:       len(confirmedKindRescueAdded) > 0,
			ConfirmedKindRescueResultCount: len(confirmedKindRescueAdded),
			ConfirmedKindRescueTruncated:   confirmedKindRescueTruncated,
		})
	}
	// CHAOS-4085 commit-basis write site 2 of 3: the ordinary commit
	// decision. ResetTo, not merge -- this is the first decision, and it
	// defines the whole basis set for it.
	//
	// CHAOS-4234 (codex round-1 finding 3, confirmed): firstPassTracer
	// tags this call's OWN "decision" stage event with OfferedUnderWindowGate
	// under offers-only mode -- the engine discards resolution/
	// commitBases/commitDigests for this SAME call unconditionally
	// (chaos4234_offers_only.go's gatedOfferMaterial), so an
	// "Outcome=committed" reading here never reaches anywhere decisive.
	// Without the tag a reader of the two-turn harness's own
	// finalDecisionEvents() (Turn1CommitGate/Outcome) cannot tell this
	// pass's own would-be commit apart from a real one. ranked_cut events
	// from this SAME call are left untouched -- they drive the offer
	// builders' own input under offers-only mode too, so they stay
	// accurate regardless of which mode produced them. See
	// offersOnlyDecisionTracer's own doc comment.
	firstPassTracer := deps.ResolutionTracer
	if offersOnly && firstPassTracer != nil {
		firstPassTracer = offersOnlyDecisionTracer{real: firstPassTracer}
	}
	// CHAOS-5434: the anchor scope decided once above is handed to the cut
	// as well as to retrieval and the filter, so the slot the design
	// promises the anchor is held by the SAME decision the other two
	// consumers obeyed -- not a second derivation beside them.
	// CHAOS-5516: pass is a real running counter over THIS call's own
	// finalizations, not a fixed literal per call site -- the scoped
	// re-decision below and the evidence-census re-decision further down
	// are each reached only under their own, independent conditions, so
	// "this resolution's Nth finalization" depends on which of them
	// actually ran, never on textual position alone.
	pass := 1
	// exactRefusal is the exact-label refusal of this resolution, carried into
	// every later decision over a new pool (exact_label_proof.go).
	var exactRefusal exactLabelRefusal
	resolution, firstPassBases, firstPassDigests := resolveFromMergedCandidatesWithAnchorSlot(candidatesBySubject, observationParentKey, observationBlocked, request.Options.MaxSubjectCandidates, request.Options.AllowClarification, searchTruncated, vectorArmSimilarity, deps.VectorMarginCommitThreshold, retrievalDegraded, effectiveSearchLimit, deps.CalibratedTopK, unscopedVisibility, gate, identity, identityTerms, identityLookup, firstPassTracer, request.RequestID, "", false, false, frameReservedKinds(frame, anchorScope.Kind), typedTerms, anchorReservedSlot{Kind: anchorScope.Kind, Source: anchorScope.Source}, &exactRefusal, kindRescue, pass)
	commitBases.ResetTo(firstPassBases)
	commitDigests.ResetTo(firstPassDigests)
	// coverageFloorDegraded (CHAOS-4038, codex review round 2 finding 1) is
	// OR'd in HERE, informationally, AFTER the gate already decided using
	// the un-widened retrievalDegraded -- see its own declaration above for
	// why it must never reach the gate call itself.
	// CHAOS-12451 (lead ruling): a failed observation traversal, a cut read or a
	// backend failure alike, lost a parent the answer may need. As with the
	// coverage floor, it reaches the answer here and never the gate, which has
	// already decided: the blocked observation is the gate's own answer to it.
	resolution.RetrievalDegraded = retrievalDegraded || coverageFloorDegraded || traversalDegraded > 0
	// CHAOS-12346 (lead ruling (i)/(ii)): under a requested team narrowing, a
	// first decision that committed nothing and offers a candidate inside the
	// requested teams is decided again over the pool without the candidates
	// outside them, as a repository narrowing's candidate admission decides:
	// one left commits, several stay ambiguous among those. With no in-team
	// offer, today's offers stand (no dead end); a commit stands (the subject
	// is what the question names).
	teamPool, teamOffers := teamNarrowedPool(ctx, request, deps, resolution, candidatesBySubject)
	if teamOffers != nil {
		pass++
		candidatesBySubject = teamPool
		resolution, firstPassBases, firstPassDigests = resolveFromMergedCandidatesWithAnchorSlot(candidatesBySubject, observationParentKey, observationBlocked, request.Options.MaxSubjectCandidates, request.Options.AllowClarification, searchTruncated, vectorArmSimilarity, deps.VectorMarginCommitThreshold, retrievalDegraded, effectiveSearchLimit, deps.CalibratedTopK, unscopedVisibility, gate, identity, identityTerms, identityLookup, firstPassTracer, request.RequestID, "", false, false, frameReservedKinds(frame, anchorScope.Kind), typedTerms, anchorReservedSlot{Kind: anchorScope.Kind, Source: anchorScope.Source}, &exactRefusal, kindRescue, pass)
		commitBases.ResetTo(firstPassBases)
		commitDigests.ResetTo(firstPassDigests)
		resolution.RetrievalDegraded = retrievalDegraded || coverageFloorDegraded || traversalDegraded > 0
	}
	// CHAOS-4154: confirmed-kind truncation scoping. Reachable ONLY when
	// this resolution confirmed a kind, the resolution-wide searchTruncated
	// bit is true, and the ordinary (unscoped) decision above committed
	// nothing -- which, given resolution.go's switch ordering (searchTruncated
	// sits BEFORE LoneFloor/TopFloor, first-match wins), is EXACTLY the
	// population case 57 (see chaos4154_confirmed_kind_scope.go) names: the
	// truncation-preempt branch fired, so LoneFloor/TopFloor never even ran.
	// exact_index/identity_fast_path already had first refusal in the call
	// above -- if either had fired, resolution.Committed would be non-empty
	// and this block would not run.
	if !offersOnly && confirmedKind != nil && searchTruncated && len(resolution.Committed) == 0 {
		scopedPool, scopedObservationParentKey, scopedObservationBlocked, scopedIdentity, scopedIdentityTerms, scopeState, scopeTraversalDegraded, scopeAuthzDropped, scopeVectorCensus, scopeErr := buildConfirmedKindScopedSnapshot(ctx, principal, request, deps, terms, aliasClaimantsByTerm, aliasIdentityComplete, confirmedKind.Kind, effectiveSearchLimit,
			// CHAOS-5422: the SAME admission the first pass ran under. This
			// re-decision builds a FRESH pool over an isolated population, so
			// without it the refused kind would walk straight back in through a
			// second retrieval — and, because the withheld set is keyed by
			// subject, passing it here is also what makes the disclosed count
			// "distinct across the call" rather than per pass.
			admission)
		if scopeErr != nil {
			return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, scopeErr
		}
		if scopeTraversalDegraded > 0 && deps.TraversalDegraded != nil {
			deps.TraversalDegraded(ctx, principal.OrgID, scopeTraversalDegraded)
		}
		// codex R2 (Medium, confirmed): call ONLY deps.SubjectCandidatesAuthzDropped,
		// exactly like the pre-existing unscoped call site above (~line 1460)
		// -- a production SubjectCandidatesAuthzDropped implementation
		// (falkorgraph/reader.go) already forwards to
		// contextfabric.RecordSubjectCandidatesAuthzDropped itself; an
		// earlier version of this branch ALSO called it directly here,
		// double-counting every scoped-pass authz drop into the ctx-attached
		// recorder.
		if scopeAuthzDropped > 0 && deps.SubjectCandidatesAuthzDropped != nil {
			deps.SubjectCandidatesAuthzDropped(ctx, principal.OrgID, scopeAuthzDropped)
		}
		if deps.ResolutionTracer != nil {
			// ConfirmedKindScopeCandidateCount (codex review finding, LOW/
			// HIGH confidence, confirmed): 0 whenever scopeState !=
			// confirmedKindScopeComplete -- see that field's own doc
			// comment. buildConfirmedKindScopedSnapshot can return a
			// non-empty (but discarded) pool on a truncated/failed/
			// plan_incomplete outcome (a partial read still merges what it
			// found before the disqualifying signal arrives), and reporting
			// that count would both contradict the documented contract and
			// leak a size signal from a population the gate never sees.
			candidateCount := 0
			if scopeState == confirmedKindScopeComplete {
				candidateCount = len(scopedPool)
			}
			// CHAOS-4155 Phase 1: ConfirmedKindVectorScope* fields are the
			// shadow census's own outcome, carried on this SAME event --
			// see ConfirmedKindVectorCensusOutcome's own doc comment. Zero
			// value (State=="") on every scopeState other than
			// confirmedKindScopePlanIncomplete, which is exactly when
			// buildConfirmedKindScopedSnapshot's own switch invokes the
			// shadow arm at all.
			deps.ResolutionTracer.Trace(ResolutionTraceEvent{
				RequestID: request.RequestID, Stage: "confirmed_kind_scope",
				ConfirmedKindScopeState:                    scopeState,
				ConfirmedKindScopeCandidateCount:           candidateCount,
				ConfirmedKindVectorScopeState:              scopeVectorCensus.State,
				ConfirmedKindVectorScopePopulationCount:    scopeVectorCensus.PopulationCount,
				ConfirmedKindVectorScopeEnumeratedCount:    scopeVectorCensus.EnumeratedCount,
				ConfirmedKindVectorScopeMalformedCount:     scopeVectorCensus.MalformedCount,
				ConfirmedKindVectorScopeQueryCount:         scopeVectorCensus.QueryCount,
				ConfirmedKindVectorScopeQueriesScored:      scopeVectorCensus.QueriesScored,
				ConfirmedKindVectorScopeComparisonCount:    scopeVectorCensus.ComparisonCount,
				ConfirmedKindVectorScopeRivalCountAboveTau: scopeVectorCensus.RivalCountAboveTau,
				ConfirmedKindVectorScopeSnapshotStable:     scopeVectorCensus.SnapshotStable,
				ConfirmedKindVectorScopeDurationMS:         scopeVectorCensus.DurationMS,
			})
		}
		// gateValid: the SAME conjunct every other commit path in this
		// resolution requires -- an invalid gate must disable this one too,
		// not just leave it to fire because the ordinary gates individually
		// declined (mirrors the evidence-census call site's own identical
		// guard below).
		if scopeState == confirmedKindScopeComplete && gateValid {
			// CHAOS-4085 commit-basis write site: the confirmed-kind-scoped
			// re-decision. ResetTo only when it actually commits (below) --
			// an ambiguous scoped re-decision must never discard the first
			// pass's own (unscoped) candidates/clarification prompt, which
			// is the caller-visible fallback sol's routing keeps: "evaluate
			// lone_floor and top_of_two from the scoped snapshot... [when
			// complete]; otherwise: fail closed as today." In practice the
			// FULL switch runs unmodified over the scoped population
			// (resolution.go), so exact_index/identity_fast_path can also
			// fire here, not only lone_floor/top_of_two -- deliberately: an
			// exact-label or genuinely-proven-unique identity match within
			// an isolated, proven-complete population is a STRONGER
			// commit-worthiness signal than a floor/gap comparison, never a
			// weaker one, so widening beyond sol's own two named tiers adds
			// no new risk (do-not-build's "do not change... veto semantics"
			// is honored: no gate's OWN threshold or check changes, only
			// which population it evaluates).
			//
			// searchTruncated=false: this call's own population is the
			// isolated, exhaustively-proven-complete census -- see
			// confirmedKindScopedBasis's own doc comment (resolution.go) for
			// why that, not this literal parameter, is what the decision
			// trace records.
			//
			// vectorArmSimilarity=nil, vectorMarginCommitThreshold=0,
			// calibratedTopK=0: SearchKind is lexical-only (nothing to feed
			// the CHAOS-3829 carve-out) and the carve-out is deliberately
			// disabled outright for this call -- sol's ratified routing
			// names only "evaluate lone_floor and top_of_two from the
			// scoped snapshot", not a NEW, unreviewed interaction between
			// two novel-population mechanisms.
			//
			// scopedIdentity/scopedIdentityTerms: buildConfirmedKindScopedSnapshot's
			// OWN fresh, scoped-only collision-detection maps (codex review
			// finding, Medium, confirmed) -- NEVER the caller's
			// whole-resolution identity/identityTerms here. See that
			// function's own doc comment for why reusing the shared maps
			// was wrong (an unrelated, possibly cross-kind unscoped
			// claimant could veto a scoped candidate, and mutation residue
			// leaked into the later evidence-census re-decision) and why a
			// genuine same-kind collision is still caught regardless (this
			// pass's own exhaustiveness finds it too).
			//
			// aliasIdentityComplete: the REAL value this resolution's own
			// AliasLookup call proved (not hardcoded) -- it is an honest,
			// independently-true fact about this org's identity universe,
			// unrelated to which population the gate is currently deciding
			// over. For confirmedKind.Kind outside isAliasLookupScopedKind
			// (work_item) identity_fast_path is structurally unreachable
			// regardless, so this can only ever let a genuinely-proven
			// unique identity claimant commit through the STRONGEST tier
			// rather than falling to lone_floor/top_of_two -- never the
			// reverse.
			// scopedDecisionTracer (codex R2, Medium, confirmed): every OTHER
			// decision-stage event producer in this file traces
			// unconditionally because the resolution it decides is always
			// the one returned (see the CHAOS-3896 evidence-census
			// re-decision just below, which unconditionally keeps whatever
			// it decides). This call is different -- it is DISCARDED
			// (resolution stays the first pass's) whenever
			// scopedResolution.Committed is empty -- so tracing its
			// "decision" event unconditionally could leave that event as
			// the LAST one a reader sees while the actual returned
			// resolution is the discarded call's sibling, not itself:
			// exactly the "last decision event describes the returned
			// resolution" invariant every consumer of this trace (including
			// this ticket's own lastDecisionEvent test helper) relies on,
			// broken. scopedDecisionTracer holds the ONE "decision" event
			// this call produces back from the real tracer until keep() is
			// called below, which happens only when this resolution is
			// actually retained; every other stage (corroboration, etc.)
			// still passes through immediately, unaffected. The
			// "confirmed_kind_scope" stage event traced above already
			// records this attempt's own completeness/candidate-count
			// regardless of outcome, so nothing about the attempt itself
			// becomes undiagnosable by holding back just the decision event.
			scopedDecisionTracer := &discardableDecisionTracer{real: deps.ResolutionTracer}
			// r1 P1: the RESERVE stays off for this pass (nil reservedKinds,
			// unchanged), but the rescue ledger is carried so its summary
			// reports the same declared-kind truth the first pass did.
			// Without it this pass emitted an empty list, and the LAST
			// summary is the one an operator reads.
			// CHAOS-5516: increments the running counter -- this resolution's
			// next finalization, reached only when the scoped re-decision
			// actually fires.
			pass++
			scopedResolution, scopedBases, scopedDigests := resolveFromMergedCandidatesWithAnchorSlot(
				scopedPool, scopedObservationParentKey, scopedObservationBlocked, request.Options.MaxSubjectCandidates,
				request.Options.AllowClarification, false, nil, 0, false, effectiveSearchLimit, 0,
				unscopedVisibility, gate, scopedIdentity, scopedIdentityTerms, identityLookup,
				scopedDecisionTracer, request.RequestID, "", true, false, nil, typedTerms, anchorReservedSlot{}, &exactRefusal, kindRescue, pass,
			)
			if len(scopedResolution.Committed) > 0 {
				resolution = scopedResolution
				// ResetTo, not merge -- same CHAOS-4085/4087 discipline every
				// other re-decision call site in this function follows: this
				// call returns a WHOLLY FRESH resolution over an isolated
				// population, so the basis/digest sets must be replaced, not
				// merged with the first pass's.
				commitBases.ResetTo(scopedBases)
				commitDigests.ResetTo(scopedDigests)
				resolution.RetrievalDegraded = retrievalDegraded || coverageFloorDegraded || traversalDegraded > 0
				scopedDecisionTracer.keep()
			}
		}
	}
	// CHAOS-4417 (team-lead ruling, offer-only shape -- see
	// chaos4417_low_population_kind_scope.go's own doc comment): the
	// PRE-CONFIRMATION analog of the confirmedKind block just above, but
	// this rescue NEVER commits -- it only produces OFFER candidates
	// (unioned into kindOfferCandidates below, exactly like the CHAOS-4038
	// coverage floor's own coverageCandidates). Committing a
	// pre-confirmation, low-population-kind candidate requires
	// kind-scoped candidate-pool narrowing, which request.ExpectedKinds is
	// deliberately walled off from today without the CHAOS-3972
	// kindInsensitivityProof precondition (ports.go) -- out of this
	// ticket's scope; see the CHAOS-4417 follow-up ticket. Reached when NO
	// receipt has confirmed a kind (confirmedKind == nil) and the
	// resolution-wide search truncated with nothing committed -- exactly
	// turn 1's shape for a repository/project/team question. The kind-scoped
	// semantic arm below also runs on a confirmed turn, but only for the
	// confirmed kind and only when the confirmed-kind-filtered pool is empty.
	//
	// Deliberately NOT guarded by `!offersOnly` (codex R4, confirmed):
	// unlike the confirmedKind commit block above -- which the offers-only
	// window-gate call already skips because that call's whole resolution
	// is discarded, so reaching a commit nobody keeps would be pure waste
	// -- this rescue never commits at all; its entire output is offer
	// material (unioned into kindOfferCandidates below). offersOnly mode
	// (chaos4234_offers_only.go) exists specifically to compute
	// StructureOfferMaterial while discarding the rest of the resolution,
	// which is exactly the artifact this rescue produces. Skipping it
	// under offersOnly would silently withhold the low-population-kind
	// offer from the one call whose entire purpose is building offers.
	var kindScopedSemanticCandidates []contextfabric.SubjectCandidate
	var semanticHinted []contextfabric.SubjectKind
	switch {
	case confirmedKind == nil:
		semanticHinted = hintedPoolKinds(request, confirmedKind, frame, anchorScope.Kind)
	case len(candidatesBySubject) == 0 && isAliasLookupScopedKind(contextfabric.SubjectKind(confirmedKind.Kind)):
		// A confirmed turn whose filtered pool is empty searches only the
		// confirmed kind: the other frame kinds were not what the caller picked.
		semanticHinted = []contextfabric.SubjectKind{contextfabric.SubjectKind(confirmedKind.Kind)}
	}
	if len(resolution.Committed) == 0 {
		if hinted := semanticHinted; len(hinted) > 0 {
			semantic, semanticErr := applyKindScopedSemanticOffers(ctx, principal, request, deps, terms, hinted, admission)
			if semanticErr != nil {
				return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, semanticErr
			}
			if semantic.ran {
				kindScopedSemanticCandidates = semantic.candidates
				offerSearchTruncated = offerSearchTruncated || semantic.truncated
				resolution.RetrievalDegraded = resolution.RetrievalDegraded || semantic.degraded || semantic.traversalDegraded > 0
				if semantic.traversalDegraded > 0 && deps.TraversalDegraded != nil {
					deps.TraversalDegraded(ctx, principal.OrgID, semantic.traversalDegraded)
				}
				if semantic.authzDropped > 0 && deps.SubjectCandidatesAuthzDropped != nil {
					deps.SubjectCandidatesAuthzDropped(ctx, principal.OrgID, semantic.authzDropped)
				}
				if deps.ResolutionTracer != nil {
					deps.ResolutionTracer.Trace(ResolutionTraceEvent{
						RequestID: request.RequestID, Stage: "kind_scoped_semantic",
						KindScopedSemanticResultCount:  len(semantic.candidates),
						KindScopedSemanticTruncated:    semantic.truncated,
						KindScopedSemanticAuthzDropped: semantic.authzDropped,
					})
				}
			}
		}
	}
	var lowPopulationOfferCandidates []contextfabric.SubjectCandidate
	if confirmedKind == nil && searchTruncated && len(resolution.Committed) == 0 {
		offered, offerErr := applyLowPopulationKindOffers(ctx, principal, request, deps, terms, aliasClaimantsByTerm, aliasIdentityComplete, effectiveSearchLimit)
		if offerErr != nil {
			return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, offerErr
		}
		lowPopulationOfferCandidates = offered
	}
	// CHAOS-3899 (design brief v5 §6 Slice A) runs the full evidence round
	// for measurement, strictly AFTER resolution's own COMMIT-GATE decision
	// is already final -- CHAOS-3896 Slice B (below) may reorder
	// resolution.Candidates and rebuild resolution.ClarificationPrompt from
	// the round's own Attestation, but resolution.Status/Committed and
	// which candidates are IN the list are exactly as
	// ResolveFromMergedCandidatesWithGate decided, never touched by
	// anything past this point (TestResolveSubjects_ShadowEvidenceRoundNeverChangesResolutionDecision
	// pins the decision half; TestResolveSubjects_SurvivorsFirstReorderNeverChangesMembership
	// pins the Slice B half). Gated on deps.CensusFunc != nil (nil is the
	// default -- zero cost, zero effect for every existing caller, the same
	// convention every other optional ResolveDeps dependency uses) AND
	// "stalled" (§0's own definition: nothing committed and searchTruncated)
	// -- the brief's own cost note ("per stalled resolution... committed
	// resolutions pay nothing").
	//
	// CHAOS-12456 ruling 1: searchTruncated is set before authorization, so
	// rows a restricted caller cannot see fill the page and would decide
	// whether its round runs. With a bound handle the round runs either way.
	// CHAOS-12467 ruling 1: the same for every caller but project-only. An
	// unrestricted caller was told "found no candidate" with no census asked.
	stalledForCensus := len(resolution.Committed) == 0 && (searchTruncated || handleBoundRound(principal, deps.questionHandles))
	var handleRound workItemHandleRound
	var undecidingHandle *BoundHandle
	if !offersOnly && deps.CensusFunc != nil && (stalledForCensus || committedScopeAnchorShadowsHandle(request, deps.questionHandles, resolution.Committed, frame)) {
		// CHAOS-4300: false -- this is the pre-existing stalled-resolution
		// call site, not the caller-hint short circuit's own new call above.
		censusVisibility := unscopedVisibility || repositoryNarrowedByUnrestrictedPrincipal(principal, request) || teamNarrowedByUnrestrictedPrincipal(principal, request, deps) || grantScopedRequest(principal, request, deps)
		attestation := runShadowEvidenceRoundForResolution(ctx, principal, request, interpreted, resolution, aliasClaimantsByTerm, aliasIdentityComplete, censusVisibility, deps, confirmedKind, confirmedAnchor, false)
		handleRound = workItemHandleRoundOf(deps.questionHandles, attestation)
		// CHAOS-3896 Slice C (design brief v6 §1.4): the round's Attestation
		// is now CONSUMED in the commit decision, not merely traced. When it
		// named exactly one satisfier (attestedSatisfier), prove that
		// satisfier exists as a keyed GRAPH node (fail-closed on absence --
		// graph_missing_satisfier) and merge it into the SAME candidate pool
		// ordinary search already built (mergeCensusAttestedSatisfier), then
		// re-run the commit decision with that evidence available to the
		// evidence_census rescue (resolution.go). gateValid gates this
		// exactly like every other commit path -- an invalid gate must
		// disable evidence_census too, and skipping the (real I/O, real
		// cost) graph read entirely when the gate is invalid is strictly
		// better than paying for a read whose result the gate would refuse
		// to use regardless.
		if gateValid {
			if attestedKey, merged := mergeCensusAttestedSatisfier(ctx, principal, request, deps, attestation, candidatesBySubject, observationParentKey, observationBlocked, identity, identityTerms, admission); merged {
				// CHAOS-4085 commit-basis write site 3 of 3: the
				// evidence-census RE-DECISION. This call re-runs the entire
				// commit decision and returns a wholly fresh resolution, so
				// the basis set must be REPLACED, never merged: a merge
				// would leave a basis recorded for a subject the first pass
				// committed and this pass does not, and a stale proven
				// basis attached to a subject nothing committed is exactly
				// the failure mode this vocabulary exists to prevent.
				var censusBases contextfabric.CommitBasisSet
				var censusDigests contextfabric.CommitDecisionDigestSet
				// CHAOS-5516: increments the running counter -- this
				// resolution's next finalization, reached only when the
				// evidence-census re-decision actually fires (independent of
				// whether the scoped re-decision above did).
				if !stalledForCensus {
					pass++
					commitCensusAttestedBesideScopeAnchor(&resolution, candidatesBySubject[attestedKey], request, deps, commitBases, commitDigests, searchTruncated, identityLookup, effectiveSearchLimit, pass)
				} else {
					pass++
					resolution, censusBases, censusDigests = resolveFromMergedCandidatesWithAnchorSlot(candidatesBySubject, observationParentKey, observationBlocked, request.Options.MaxSubjectCandidates, request.Options.AllowClarification, searchTruncated, vectorArmSimilarity, deps.VectorMarginCommitThreshold, retrievalDegraded, effectiveSearchLimit, deps.CalibratedTopK, unscopedVisibility, gate, identity, identityTerms, identityLookup, deps.ResolutionTracer, request.RequestID, attestedKey, false, false, nil, typedTerms, anchorReservedSlot{}, &exactRefusal, kindRescue, pass)
					commitBases.ResetTo(censusBases)
					commitDigests.ResetTo(censusDigests)
					resolution.RetrievalDegraded = retrievalDegraded || coverageFloorDegraded || traversalDegraded > 0
				}
			}
		}
		// CHAOS-12467: a census that counted a subject the turn did not commit
		// lists it. After the commit decision, so it cannot change that decision.
		if stalledForCensus {
			resolution, undecidingHandle = listCensusSatisfiers(ctx, principal, request, deps, attestation, resolution)
		}
		// CHAOS-3896 Slice B: presentation only -- SurvivorsFirstOrder's own
		// doc comment is the contract (same membership, same length, order
		// only). Rebuilding ClarificationPrompt from the SAME (now
		// reordered) candidates preserves the existing "prompt built from
		// the retained candidate set" invariant (codex round-4 finding 1,
		// resolution.go) -- the prompt and resolution.Candidates never
		// diverge, only their SHARED order changes. Runs regardless of
		// whether Slice C just committed: SurvivorsFirstOrder never touches
		// resolution.Committed/Status (its own doc comment), so reordering
		// the candidate list around an already-committed subject is
		// harmless and keeps this call site's shape unconditional.
		if stalledForCensus {
			resolution.Candidates = SurvivorsFirstOrder(resolution.Candidates, attestation, deps.ResolutionTracer, request.RequestID)
		}
		// len>0 guard: the emptied-by-exclusion prompt travels on a
		// resolution with ZERO candidates, and rebuilding from an empty
		// list would destroy the one signal that separates a withheld pool
		// from an absent one, and with it the clarification terminal that
		// signal exists to produce.
		//
		// 🛑 REPORTED LIMIT, not a claimed one: NO FIXTURE IN THIS REPO
		// REACHES THIS LINE WITH AN EMPTY CANDIDATE LIST. Getting here at
		// all needs a truncated search, no commit, a census round that
		// attests exactly one satisfier, and a re-decision that then leaves
		// the pool empty. A mutation removing this conjunct SURVIVES the
		// suite, and that is recorded rather than papered over. The guard
		// is kept because the state is reachable in principle and the cost
		// of the conjunct is one comparison; what it is NOT is proven, and
		// ClarificationPrompt returning "" on an empty list (resolution.go)
		// is the second line of defence that IS pinned.
		if resolution.ClarificationPrompt != "" && len(resolution.Candidates) > 0 {
			resolution.ClarificationPrompt = ClarificationPrompt(resolution.Candidates)
		}
	}
	// CHAOS-3900 P1.C/P1.C': kindOfferMaterial is derived from the SAME
	// final candidate pool the resolution above committed to, after Slice
	// B's reordering (order does not affect its own distinct-kind
	// computation, but using the SAME resolution.Candidates the caller
	// sees keeps this call visibly tied to what was actually resolved, not
	// an earlier intermediate pool). anchorOfferMaterial/handleOfferMaterial
	// (P1.C', team-lead ruling) instead use aliasClaimantsByTerm/
	// aliasIdentityComplete/request.Question -- data computed UNCONDITIONALLY
	// above, before the gated shadow-evidence-round check, so a stall that
	// skips that round still gets a real StructureNeeds block (see this
	// file's own package doc comment, chaos3900_structure_offers.go).
	// CHAOS-3972 P3: kindOfferMaterial/handleOfferMaterial additionally take
	// request.ExpectedKinds/SubjectHandles -- the caller's own explicit
	// structure fields -- so a grammar/registry-valid explicit value
	// becomes a top-ranked, receipt-bound offer on THIS SAME response
	// (design brief §2.3's deterministic one-turn upgrade), merged with
	// whatever the pool/question text itself would have offered.
	// anchorOfferMaterial builds CALLER-VISIBLE offer material: every
	// candidate/option it computes must see only what principal is
	// authorized to see (CHAOS-4042 auth-gap closure), never the raw
	// aliasClaimantsByTerm truth BindAnchor and the shadow evidence round
	// above already consumed unfiltered. The raw map is ALSO passed
	// through (never used for option content) so anchorOfferMaterial can
	// detect and suppress a mixed-visibility ambiguous term -- see its own
	// doc comment.
	// CHAOS-4038 (codex review finding 1) / CHAOS-4012 (codex xhigh R2
	// review, 2026-08-23): kindOfferMaterial/candidateOfferMaterial's shared
	// input is resolution.Candidates UNIONED with coverageCandidates, never
	// resolution.Candidates alone -- a coverage-floor find that
	// ResolveFromMergedCandidatesWithGate's own final ranked-set truncation
	// dropped must still reach the offer, or this whole pass is silently
	// defeated for exactly the resolutions it exists to help. See
	// unionCandidatesForOffer's own doc comment (chaos3900_structure_
	// offers.go) for why this union must dedupe by subject, not merely
	// concatenate.
	//
	// CHAOS-4417: lowPopulationOfferCandidates (the pre-confirmation
	// low-population-kind rescue's own exhaustively-proven-complete finds)
	// join coverageCandidates here -- same bucket, same union, same
	// "additive, offer-only, never touched candidatesBySubject/pool"
	// contract CHAOS-4038's own coverage-floor finds already carry. Simple
	// append, not a dedup-aware merge -- correction (codex R4): an
	// earlier version of this comment claimed CHAOS-4038's own
	// kindCoverageFloorKinds is disjoint from chaos4417LowPopulationScopedKinds;
	// it is NOT (chaos4038_kind_coverage.go's own doc comment: floor kinds
	// "include isAliasLookupScopedKind kinds (repository/project/team)"
	// -- the SAME three kinds this rescue targets), so the SAME subject
	// CAN legitimately appear in both this rescue's contribution and
	// CHAOS-4038's own coverage-floor contribution within the same
	// coverageCandidates slice. That is harmless for the OFFER contract
	// itself: unionCandidatesForOffer below already dedupes coverageCandidates
	// by SubjectKey (its own doc comment), so kindOfferCandidates never
	// carries a duplicate regardless of append order. The ranked_cut
	// trace loop immediately below is the one place that DID need its own
	// dedup guard for this (fixed there, not here).
	// CHAOS-12346 review r1: a pool settled toward a requested team narrows
	// these offer-only finds by the same rule before they reach the offers.
	teamOffers.narrow(ctx, request, deps, &coverageCandidates, &lowPopulationOfferCandidates, &kindScopedSemanticCandidates)
	coverageCandidates = append(coverageCandidates, lowPopulationOfferCandidates...)
	semanticStart := len(coverageCandidates)
	coverageCandidates = append(coverageCandidates, kindScopedSemanticCandidates...)
	// The coverage-floor and low-population finds reach the offer
	// builders outside resolution.Candidates, so the offer floor applies to
	// them here through the SAME classifier the resolution seam uses. The
	// committed subjects are never withheld.
	offerFloorCommitted := make(map[string]bool, len(resolution.Committed))
	for _, subject := range resolution.Committed {
		offerFloorCommitted[SubjectKey(subject)] = true
	}
	var offerFloorRows []OfferFloorRow
	coverageAdmitted := make([]contextfabric.SubjectCandidate, 0, len(coverageCandidates))
	var semanticAdmitted []contextfabric.SubjectCandidate
	for index, candidate := range coverageCandidates {
		admission := offerAdmissionOf(candidate, offerFloorCommitted)
		isSemantic := index >= semanticStart
		if isSemantic && admission == OfferRefusedVectorOnly {
			admission = OfferAdmittedKindScopedSemantic
		}
		offerFloorRows = append(offerFloorRows, offerFloorRow(candidate, admission))
		if !admission.Admitted() {
			continue
		}
		if isSemantic {
			semanticAdmitted = append(semanticAdmitted, candidate)
			continue
		}
		coverageAdmitted = append(coverageAdmitted, candidate)
	}
	// The semantic arm's admitted finds reach ONLY the candidate offer: they
	// are held out of kindOfferCandidates, which also feeds the expected_kind
	// offer, the handle offer, the pool-held input and the boundary telemetry,
	// so the override cannot widen any of them. The one deliberate exception is
	// poolHeld below, which also reads these finds so a declared kind they
	// evidence is not withheld.
	kindOfferCandidates := unionCandidatesForOffer(resolution.Candidates, coverageAdmitted)
	candidateOfferInput := kindOfferCandidates
	if len(semanticAdmitted) > 0 {
		// Never outrank a non-vector candidate: non-vector candidates, then
		// this arm's finds (strongest first), then any other vector-only
		// candidate. The finds lead only when nothing else is offerable.
		var nonVector, vectorOnly []contextfabric.SubjectCandidate
		for _, candidate := range kindOfferCandidates {
			if isVectorOnlyCandidate(candidate.MatchMechanisms) {
				vectorOnly = append(vectorOnly, candidate)
			} else {
				nonVector = append(nonVector, candidate)
			}
		}
		candidateOfferInput = unionCandidatesForOffer(unionCandidatesForOffer(nonVector, semanticAdmitted), vectorOnly)
	}
	// offerFullPool is the untruncated merged pool the kind offers read for
	// "which kinds does the pool hold", held to the same floor.
	offerFullPool := make(map[string]contextfabric.SubjectCandidate, len(candidatesBySubject))
	for key, candidate := range candidatesBySubject {
		admission := offerAdmissionOf(candidate, offerFloorCommitted)
		offerFloorRows = append(offerFloorRows, offerFloorRow(candidate, admission))
		if admission.Admitted() {
			offerFullPool[key] = candidate
			continue
		}
	}
	// CHAOS-4234: a coverage-floor find the final cut dropped still reaches
	// the offer builders through the union above -- emit its own
	// "ranked_cut" companion (CoverageBypass=true, Rank 0) so a reader of
	// resolution.go's per-candidate ranked_cut batch can compute "at the
	// offer boundary" as Survived||CoverageBypass without re-deriving
	// this union. See ResolutionTraceEvent.CoverageBypass' doc comment.
	if deps.ResolutionTracer != nil && len(coverageCandidates) > 0 {
		visible := make(map[string]bool, len(resolution.Candidates))
		for _, candidate := range resolution.Candidates {
			visible[SubjectKey(candidate.Subject)] = true
		}
		// alreadyTraced (codex R4, confirmed): CHAOS-4038's own
		// coverage-floor contribution and CHAOS-4417's low-population-
		// kind rescue contribution can both legitimately name the SAME
		// subject in coverageCandidates (see the append site's own
		// comment above -- their kind sets are NOT disjoint). Without
		// this guard, that subject would emit two identical "ranked_cut"
		// CoverageBypass=true events for one request_id, which reads as
		// two distinct dropped candidates to anything counting these
		// events -- exactly the corpus-safe telemetry AGENTS.md requires
		// this package not to get wrong.
		alreadyTraced := make(map[string]bool, len(coverageCandidates))
		for _, candidate := range coverageCandidates {
			key := SubjectKey(candidate.Subject)
			if visible[key] || alreadyTraced[key] {
				continue
			}
			alreadyTraced[key] = true
			deps.ResolutionTracer.Trace(ResolutionTraceEvent{RequestID: request.RequestID, Stage: "ranked_cut", Subject: candidate.Subject, CoverageBypass: true})
		}
	}
	// CHAOS-4183 phase 3 (sol design consult, team-lead ratified
	// 2026-08-23): projectKindOfferKinds' own POST-DECISION, KIND-ONLY
	// boundary completion for Shape A -- see its own doc comment for the
	// full mechanism and what it deliberately does NOT do.
	// candidatesBySubject is the FULL, pre-truncation merged pool (this
	// SAME function's own local map, built up throughout Search/
	// SearchQuestion/AliasLookup/the coverage floor above) -- a kind can
	// have real representation there and still never reach
	// kindOfferCandidates once ResolveFromMergedCandidatesWithGateAndBasis's
	// own MaxSubjectCandidates ranking/truncation has run.
	beforeKinds, afterKinds := projectKindOfferKinds(kindOfferCandidates, offerFullPool, len(resolution.Committed))
	// CHAOS-4967: the frame's own declared member/group kind(s) -- the SAME
	// closed-vocabulary field hintedPoolKinds/frameKindHints already reads
	// for RETRIEVAL (chaos4348_reachability.go, this file's own call at
	// hintedPoolKinds() above) -- now also reach the OFFER composer. Before
	// this, a children_of_scope/discovered_kind/grouped_members question
	// whose kind-hinted lexical search found nothing (no named entity to
	// match) offered whatever kind an ordinary text search happened to
	// surface and never the kind the frame itself already declared. See
	// kindOfferMaterial's own doc comment for why this is a THIRD,
	// distinctly-behaved input, never folded into explicitKinds. Read once
	// and reused for both calls below, mirroring beforeKinds/afterKinds'
	// own "computed once, read twice" shape.
	declaredKinds := frameKindHints(frame)
	// CHAOS-5218: which offerable kinds the offer boundary can actually serve.
	// BOTH sources: candidatesBySubject (the untruncated map projectKindOfferKinds
	// already reads as fullPool) AND kindOfferCandidates (which carries the
	// coverage-floor and low-population-rescue finds that CHAOS-4038/CHAOS-4417
	// keep OUT of candidatesBySubject by design). Never beforeKinds/afterKinds --
	// see poolHeldKindsOf' own doc comment for why the truncated visible set is
	// the wrong authority and why the offer-only finds must be included.
	// Computed once and reused for both calls below, mirroring declaredKinds'
	// own "read once, read twice" shape.
	poolHeld := poolHeldKindsOf(offerFullPool, append(slices.Clone(kindOfferCandidates), semanticAdmitted...))
	// beforeOffer is discarded -- only beforeDiag's counts are kept, as the
	// PRE-repair telemetry twin below. Calling kindOfferMaterial twice
	// (once per kind list) keeps both diagnostics computed by the
	// IDENTICAL cardinality-check logic, rather than duplicating that
	// check by hand and risking the two readings drifting apart.
	_, beforeDiag := kindOfferMaterial(beforeKinds, request.ExpectedKinds, declaredKinds, poolHeld)
	kindOffer, kindOfferDiag := kindOfferMaterial(afterKinds, request.ExpectedKinds, declaredKinds, poolHeld)
	kindOffer = withoutVetoedKinds(kindOffer, request.ExpectedKinds)
	// CHAOS-4012: the SAME union kindOfferMaterial read (pre-repair) above
	// is also the read-only pool candidateOfferMaterial ranks over -- one
	// candidate pool, two independent offer axes, never two different
	// views of it. Deliberately kindOfferCandidates, NOT afterKinds/
	// projectKindOfferKinds' own output: phase 3 is a kind-identity-only
	// projection for the expected_kind axis alone -- the candidate-list
	// axis's own top-five ranking is completely untouched by this phase
	// (sol design consult's own explicit scope boundary).
	candidateOffer, candidateOfferDiag := candidateOfferMaterial(candidateOfferInput, len(resolution.Committed))
	// CHAOS-4119: handleOfferMaterial now ALSO reads kindOfferCandidates --
	// the SAME final pool kindOfferMaterial/candidateOfferMaterial already
	// read (design brief precedent: "derived from the SAME final candidate
	// pool the resolution above committed to") -- so a ticket key/PR#/
	// CI-run# the resolution already found can be offered even when it was
	// never literally typed in the question. Computed here, before the
	// tracer block below, so its own diagnostics can ride the SAME
	// unconditional kind_offer event candidateOfferDiag already does.
	handleOffer, handleOfferDiag := handleOfferMaterial(deps.questionHandles, request.SubjectHandles, deps.HandleGrammarChecker, kindOfferCandidates)
	handleOffer = redeemableHandleOffer(principal, handleOffer, handleRound, kindOfferCandidates)
	handleOffer = withoutUndecidingHandle(handleOffer, undecidingHandle)
	handleOffer = withoutVetoedHandles(handleOffer, request.SubjectHandles)
	// CHAOS-4012 v22: offerKind/candidateOfferCount ride the SAME
	// unconditional "kind_offer" stage kind_offer's own fields already use
	// (team-lead ruling: same-change telemetry) -- offerKind is "kind",
	// "candidate", "both", or "" (closed vocabulary), so a reader can tell
	// which axis (or both, or neither) actually fired without cross-
	// referencing KindOfferSuppressedByCardinality and
	// CandidateOfferCount by hand.
	//
	// CHAOS-5218 (review round 2, P2): this switch used to ask
	// "!SuppressedByCardinality", i.e. it enumerated the ONE reason the kind
	// axis might not have fired. Adding a second suppression reason silently
	// broke it -- a fully suppressed offer reported offer_kind="kind", telling
	// an operator the kind axis fired when it had been withdrawn. A deny-list
	// over reasons admits the next reason by default, exactly like a
	// classification deny-list admits the next enum member. So the question is
	// asked of the OUTCOME instead: the kind axis fired iff it actually
	// produced options. That is correct for both current suppressions and for
	// any future one, and it cannot drift out of step with them.
	offerFloorPoolRows, offerFloorPoolRefused := dedupOfferFloorRows(offerFloorRows)
	offerFloorDecision, offerFloorReason := offerFloorOutcome(len(offerFloorPoolRows), offerFloorPoolRefused, kindOffer, candidateOffer, handleOffer)
	kindOfferFired := len(kindOffer.KindOptions) > 0
	offerKind := ""
	switch {
	case kindOfferFired && candidateOfferDiag.OfferKind == "candidate":
		offerKind = "both"
	case kindOfferFired:
		offerKind = "kind"
	case candidateOfferDiag.OfferKind == "candidate":
		offerKind = "candidate"
	}
	// UNCONDITIONAL, unlike kind_coverage_floor/confirmed_kind_rescue above
	// -- kindOfferMaterial/candidateOfferMaterial both run on EVERY
	// resolution, not gated behind a "still missing" precondition, so this
	// stage fires every time a tracer is wired, corpus-wide. See
	// ResolutionTraceEvent's own "kind_offer" field doc comment.
	if deps.ResolutionTracer != nil {
		// boundaryKindsPostRepair (CHAOS-4183 phase 3): see
		// KindOfferBoundaryKinds' own doc comment for the full mechanism.
		// codex CHAOS-4183 phase-3 review round 2, finding 1 (LOW): an
		// earlier version unconditionally seeded this with append([]string{},
		// ...), so an empty pre-repair reading (distinctCandidateKinds
		// returns nil for an empty kindOfferCandidates) became a non-nil
		// []string{} whenever nothing was repaired -- observable as JSON
		// `[]` where the pre-phase-3 field always serialized `null`. Fixed:
		// only allocate/append when the repaired tail is genuinely
		// non-empty; otherwise this is distinctCandidateKinds' own return
		// value verbatim, nil included.
		boundaryKindsPostRepair := distinctCandidateKinds(kindOfferCandidates)
		if repairedTail := subjectKindStrings(afterKinds[len(beforeKinds):]); len(repairedTail) > 0 {
			boundaryKindsPostRepair = append(append([]string{}, boundaryKindsPostRepair...), repairedTail...)
		}
		deps.ResolutionTracer.Trace(ResolutionTraceEvent{
			RequestID: request.RequestID, Stage: "kind_offer",
			KindOfferExplicitHintCount:                   kindOfferDiag.ExplicitHintCount,
			KindOfferDeclaredHintCount:                   kindOfferDiag.DeclaredHintCount,
			KindOfferDeclaredWithheldNotInPoolCount:      kindOfferDiag.DeclaredWithheldNotInPoolCount,
			KindOfferSuppressedByUnservableDeclaredKind:  kindOfferDiag.SuppressedByUnservableDeclaredKind,
			KindOfferDistinctKindCount:                   kindOfferDiag.DistinctKindCount,
			KindOfferSuppressedByCardinality:             kindOfferDiag.SuppressedByCardinality,
			KindOfferCandidateOfferCount:                 candidateOfferDiag.CandidateOfferCount,
			KindOfferOfferKind:                           offerKind,
			KindOfferCandidateOfferLabelsNormalizedCount: candidateOfferDiag.LabelsNormalizedCount,
			OfferedUnderWindowGate:                       offersOnly,
			// CHAOS-4012 v22 (team-lead ruling, re-smoke follow-up): computed
			// only when a tracer is actually wired -- this is telemetry-only,
			// never consulted by kindOfferMaterial/candidateOfferMaterial
			// themselves, so it must not cost anything on the hot path when
			// no one is listening. See KindOfferBoundaryKinds' own doc
			// comment for what this distinguishes.
			//
			// CHAOS-4183 phase 3: KindOfferBoundaryKinds is now POST-repair --
			// BoundaryKindsBeforeRepair keeps the field's own pre-phase-3
			// computation verbatim (distinctCandidateKinds(kindOfferCandidates),
			// UNFILTERED). DistinctKindCountBeforeRepair/
			// SuppressedByCardinalityBeforeRepair come from beforeDiag above --
			// the SAME cardinality check kindOfferDiag itself uses, run over
			// the un-repaired input.
			//
			// codex CHAOS-4183 phase-3 review round 1, finding 1 (MEDIUM):
			// subjectKindStrings(afterKinds) alone is WRONG here -- afterKinds
			// is projectKindOfferKinds' own kindOfferMaterial-feed value,
			// filtered to structureOfferKinds (distinctOfferableKinds' own
			// contract), so a committed/no-repair-needed resolution would
			// report FEWER kinds than the pre-phase-3 field ever did (e.g. a
			// "document" kind silently dropped), breaking "committed
			// resolutions get the pre-repair boundary unchanged." The fix:
			// start from the SAME unfiltered distinctCandidateKinds reading
			// BoundaryKindsBeforeRepair uses, and append ONLY the tail
			// projectKindOfferKinds genuinely added beyond beforeKinds --
			// afterKinds always starts with beforeKinds verbatim (see that
			// function's own "after = append(after, before...)"), so the tail
			// is exactly the repaired kind identities, always disjoint from
			// the unfiltered list (a repaired kind is, by construction, absent
			// from beforeKinds' offerable subset, and beforeKinds' offerable
			// subset is exactly the offerable portion of the unfiltered
			// list). Committed or nothing-absent: this reduces to the
			// unfiltered list verbatim, byte-identical to pre-phase-3.
			KindOfferBoundaryKinds:                       boundaryKindsPostRepair,
			KindOfferBoundaryKindsBeforeRepair:           distinctCandidateKinds(kindOfferCandidates),
			KindOfferDistinctKindCountBeforeRepair:       beforeDiag.DistinctKindCount,
			KindOfferSuppressedByCardinalityBeforeRepair: beforeDiag.SuppressedByCardinality,
			HandleOfferCountBeforeGraphSource:            handleOfferDiag.CountBeforeGraphSource,
			HandleOfferGraphDerivedCount:                 handleOfferDiag.GraphDerivedCount,
			HandleOfferGraphDerivedRejectedCount:         handleOfferDiag.GraphDerivedRejectedCount,
			OfferFloorValue:                              OfferSimilarityFloor,
			OfferFloorPoolCount:                          len(offerFloorPoolRows),
			OfferFloorRefused:                            offerFloorPoolRefused,
			OfferFloorCandidates:                         offerFloorCandidateLines(offerFloorPoolRows),
			OfferFloorDecision:                           offerFloorDecision,
			OfferFloorReason:                             offerFloorReason,
			OfferFloorOffers:                             offerFloorOfferLines(kindOffer, candidateOffer, handleOffer),
		})
	}
	// CHAOS-5218: the operator-visible half of the declared-kind withholding
	// decision, emitted ONLY when the decision actually eliminated something.
	// Gated on the count (not merely on a tracer being wired) because this is
	// the elimination's own decision-basis record, not per-resolution
	// bookkeeping: an unconditional Info line on every resolution would bury
	// it. The Debug "kind_offer" line above still carries the count
	// unconditionally, so a 0 reading remains observable at Debug. See the
	// sink's own "kind_offer_withheld" case (tracer.go) for why this one stage
	// logs at Info where every other stage logs at Debug.
	if deps.ResolutionTracer != nil && kindOfferDiag.DeclaredWithheldNotInPoolCount > 0 {
		deps.ResolutionTracer.Trace(ResolutionTraceEvent{
			RequestID: request.RequestID, Stage: "kind_offer_withheld",
			KindOfferDeclaredWithheldNotInPoolCount:     kindOfferDiag.DeclaredWithheldNotInPoolCount,
			KindOfferSuppressedByUnservableDeclaredKind: kindOfferDiag.SuppressedByUnservableDeclaredKind,
			KindOfferDeclaredWithheldKinds:              subjectKindStrings(kindOfferDiag.DeclaredWithheldNotInPoolKinds),
			KindOfferDeclaredHintCount:                  kindOfferDiag.DeclaredHintCount,
			KindOfferDistinctKindCount:                  kindOfferDiag.DistinctKindCount,
			KindOfferSuppressedByCardinality:            kindOfferDiag.SuppressedByCardinality,
		})
	}
	anchorOffer, anchorOfferDiag := anchorOfferMaterial(claimantsFromCandidateNodes(aliasClaimantsByTerm), claimantsFromCandidateNodes(authorizedClaimantNodes(principal, request.RequestedScope, aliasClaimantsByTerm)), aliasIdentityComplete, deps.AnchorMembershipOffersEnabled)
	// CHAOS-4210: unconditional, mirroring kind_offer's own "fires every
	// time a tracer is wired" discipline -- anchorOfferMaterial runs on
	// every resolution, not gated behind a "still missing" precondition.
	if deps.ResolutionTracer != nil {
		deps.ResolutionTracer.Trace(ResolutionTraceEvent{
			RequestID: request.RequestID, Stage: "anchor_offer",
			AnchorOfferLabelsNormalizedCount: anchorOfferDiag.LabelsNormalizedCount,
		})
	}
	offerMaterial := combineStructureOfferMaterial(
		kindOffer,
		candidateOffer,
		anchorOffer,
		handleOffer,
	)
	offerMaterial.SubjectFloor = subjectFloorOutcome(offerFloorPoolRows, resolution, offerMaterial)
	// A subject this resolution committed is not outside it: ordinary search
	// refuses a work item by its own repository, and the census can commit it
	// through its link to a pull request in the scope.
	for _, subject := range resolution.Committed {
		delete(deps.outsideRequested, SubjectKey(subject))
	}
	resolution.OutsideRequestedRepositories = len(deps.outsideRequested)
	resolution.WorkItemLinkLimitation = workItemLinkLimitation(principal, request, deps, handleRound, resolution)
	resolution.WorkItemLinkScopeUnread = handleRound.linkScopeUnread && !committedWorkItem(resolution)
	resolution.WholeCandidates = wholeCandidates(resolution, searchTruncated || offerSearchTruncated || stalledForCensus, coverageCandidates)
	return resolution, offerMaterial, nil
}

// wholeCandidates is the resolution's proof that its candidates are every
// subject its searches found for the caller (CHAOS-14389), or nil. The last
// ranking pass must have cut nothing (CandidatesUncut), and nothing after it
// may have changed the membership. A truncated search anywhere, a census round,
// a failed retrieval way, a limitation sentence, or an offer-only find the list
// does not hold each void it: the list may then miss the subject the caller
// means. Only resolveSubjects' final return sets it, so every early return
// stays unproven.
func wholeCandidates(resolution contextfabric.SubjectResolution, cut bool, offerOnly []contextfabric.SubjectCandidate) []contextfabric.SubjectRef {
	if cut || resolution.RetrievalDegraded || resolution.GraphNotProjected ||
		resolution.OutsideRequestedRepositories != 0 || resolution.WorkItemLinkLimitation != "" || resolution.WorkItemLinkScopeUnread ||
		resolution.CensusLimitation != "" || resolution.NamedRepositoryLinkLimitation != "" || len(resolution.CaseTwinReadingLimitations) != 0 ||
		resolution.UnansweredHandlesLimitation != "" || resolution.ExactLabelKind != "" {
		return nil
	}
	proof := resolution
	proof.WholeCandidates = resolution.CandidatesUncut
	if !proof.CandidateSetProvenWhole() {
		return nil
	}
	listed := make(map[string]bool, len(resolution.Candidates))
	for _, candidate := range resolution.Candidates {
		listed[SubjectKey(candidate.Subject)] = true
	}
	for _, candidate := range offerOnly {
		if !listed[SubjectKey(candidate.Subject)] {
			return nil
		}
	}
	return resolution.CandidatesUncut
}

// committedScopeAnchorShadowsHandle is true when the question binds exactly
// one handle of a census-registered kind, something is committed, and every
// committed subject is a scope anchor that handle's kind is keyed under while
// none is of the handle's own kind. A committed scope anchor must not shadow
// a handle the question names: the census runs for that handle regardless.
//
// Only a named-subject (or absent) frame qualifies, and a turn that states a
// kind must state the handle's kind: in a cohort, grouped or count question, or
// one about the repository itself, a handle is an example or an operand, and
// committing it would change what the answer is about. The stated kind is
// statedKind's: the frame's expected kind, or else a lone expected_kinds
// (CHAOS-12631).
func committedScopeAnchorShadowsHandle(request contextfabric.InvestigationRequest, bound []BoundHandle, committed []contextfabric.SubjectRef, frame *contextfabric.QuestionFrame) bool {
	if len(committed) == 0 {
		return false
	}
	if len(bound) != 1 || !IsCensusKindRegistered(bound[0].Kind) {
		return false
	}
	if frame != nil && frame.SubjectExpression.Kind != contextfabric.SubjectExpressionNamed {
		return false
	}
	if turnStatesAnotherKind(request, frame, bound[0].Kind) {
		return false
	}
	for _, subject := range committed {
		if subject.Kind == bound[0].Kind || !KindHasAnchorFK(bound[0].Kind, subject.Kind) {
			return false
		}
	}
	return true
}

// mergeCensusAttestedSatisfier implements design brief v6 §1.4's commit
// precondition: "censusComplete && |satisfiers| == 1 names one source row
// S. Committing requires S as a GRAPH node (payload, authorization)." ok is
// true only when a keyed, single-node graph read found S and NodeCandidate
// accepted it (authorized, valid, non-internal) -- the returned key is then
// SubjectKey(S) and candidatesBySubject already contains it, merged through
// the SAME mergeSearchResults path every ordinary search result uses (so a
// satisfier the search ALSO already found gets its mechanisms unioned via
// MergeCandidates rather than overwritten; one the search never returned at
// all is added fresh -- brief: "A satisfier the truncated search never
// returned is merged as an ordinary candidate from its graph node
// (NodeCandidate -> MergeCandidates) -- the round still RECOVERS
// truncated-away referents").
//
// censusCommitErrorReason (CHAOS-3896 Slice C, codex xhigh review finding,
// confirmed) is mergeCensusAttestedSatisfier's OWN CensusCommitReason value
// for a genuine deps.ExactHint backend fault -- deliberately DISTINCT from
// ReasonGraphMissingSatisfier (design brief §4's closed vocabulary, which
// names a CONFIRMED absence: "census named one satisfier, keyed graph read
// found no node"). A transient backend error proves nothing about whether
// the node exists; conflating the two made a production graph outage or
// deadline operationally indistinguishable, in the trace, from a genuine
// missing satisfier -- an operator triaging a spike in refused commits
// could not tell "the source of record disagrees with the census" from
// "the graph was unreachable". This is scoped to THIS trace field only
// (not added to graphrank.DegradationReason, the round's own §4 vocabulary
// RunShadowEvidenceRound produces -- that enum describes why the CENSUS
// ROUND itself degraded, not this separate, Slice-C-only commit-attempt
// event). The fail-closed BEHAVIOR is unchanged either way -- see this
// function's own doc comment for why a backend error still never commits.
const censusCommitErrorReason = "census_commit_error"

// ok is false, fail-closed, for every other outcome -- each traced as a
// dedicated evidence_census_commit event (never silent):
//   - the round did not name exactly one bridged satisfier (attestedSatisfier
//     itself untraced here -- it is a pure read of data RunShadowEvidenceRound
//     already traced via its own evidence_round/evidence_probe events);
//   - the keyed graph read (deps.ExactHint) found no node -- projection lag
//     or a tombstone, the CHAOS-3884 graphMissing precedent (R2: "the
//     phantom-commit scenario... is unconstructible: no graph census
//     exists, and the one graph read fails closed on absence"), reason
//     graph_missing_satisfier;
//   - deps.ExactHint itself errored -- reason censusCommitErrorReason
//     (above), NOT graph_missing_satisfier: this is "could not confirm",
//     not "confirmed absent";
//   - the node exists but is not authorized/valid/non-internal for this
//     principal+scope -- "unauthorized -> no commit (and no oracle:
//     unscopedVisibility already holds on this path)", brief §1.4. No
//     dedicated reason token exists for this case (§4's vocabulary has
//     none), so CensusCommitReason stays empty; GraphExistenceOK=true
//     alone distinguishes it from the two absence/error cases above.
//
// emitEvidenceCensusCommit is mergeCensusAttestedSatisfier's ONE emission
// point for its own "evidence_census_commit" stage (CHAOS-5636 fold): all
// four of that function's own mutually exclusive outcomes -- graph-missing-
// satisfier refusal, unauthorized/invalid-node refusal, contest-admission
// refusal, and a genuine merge -- route through this one call instead of
// four independent ResolutionTraceEvent{...} literals scattered through the
// function body. A future AST-based enumeration (or a human reviewer) then
// has exactly one site to check against this event's own declared closed
// vocabulary, never four to keep in sync by hand: a closed-vocab
// exhaustiveness walk that only matches string LITERALS misses a site
// that instead assigns a named const (contestSetDisposition) to its
// Outcome value, exactly the shape one of this stage's own four raw call
// sites used to have. This event is MultiplicityZeroOrOnePerRequest; folding the SITE
// count from four to one does not change that -- mergeCensusAttestedSatisfier
// still has exactly one, unlooped call site (resolveSubjects), so at most
// one of these four outcomes can still fire per request.
func emitEvidenceCensusCommit(tracer ResolutionTracer, requestID string, subject contextfabric.SubjectRef, outcome string, graphExistenceOK bool, reason string, handleExplicit bool) {
	if tracer == nil {
		return
	}
	tracer.Trace(ResolutionTraceEvent{
		RequestID: requestID, Stage: "evidence_census_commit",
		Subject: subject, Outcome: outcome, GraphExistenceOK: graphExistenceOK,
		CensusCommitReason: reason, CensusCommitHandleExplicit: handleExplicit,
	})
}

func mergeCensusAttestedSatisfier(ctx context.Context, principal storage.Principal, request contextfabric.InvestigationRequest, deps ResolveDeps, attestation Attestation, candidatesBySubject map[string]contextfabric.SubjectCandidate, observationParentKey map[string]string, observationBlocked map[string]bool, identity identityClaimants, identityTerms identityMatchTerms, admission *contestAdmission) (string, bool) {
	kind, canonicalID, found := attestedSatisfier(attestation)
	if !found {
		return "", false
	}
	subject := contextfabric.SubjectRef{Kind: kind, CanonicalID: canonicalID}
	// graphReadCtx (codex xhigh review finding, confirmed): the keyed
	// graph existence read gets its OWN bound from the SAME
	// evidenceRoundDeadline the census round itself already uses
	// (runShadowEvidenceRoundForResolution) -- design brief D4's round
	// budget ("...+ 3s wall") otherwise covered only the census read, not
	// this SECOND piece of I/O the round's own outcome now triggers. A
	// slow/hanging ExactHint can therefore still not extend a real
	// request's latency past this function's own bounded window, mirroring
	// evidenceRoundDeadline's own doc comment exactly.
	graphReadCtx, cancel := context.WithTimeout(ctx, evidenceRoundDeadline)
	defer cancel()
	// A genuine backend fault (err != nil) is deliberately folded into the
	// SAME fail-closed "refuse to commit" outcome as a confirmed absence
	// (exists == false), not propagated as a hard ResolveSubjects error:
	// this whole call is an ADDITIVE rescue attempt for a resolution the
	// ordinary gates already left merely ambiguous -- a transient hiccup on
	// the rescue's OWN extra I/O must not turn a legitimate "ambiguous,
	// please clarify" outcome into a 500-class failure. This mirrors
	// runShadowEvidenceRoundForResolution's own recover()-and-fall-back
	// discipline immediately above this call site, extended to the
	// synchronous error return this function (unlike a panic) can observe
	// directly. Every top-of-ResolveSubjects ExactHint call remains
	// unchanged and still propagates its own error hard -- that path serves
	// a caller-EXPLICIT hint, where silently discarding a real backend fault
	// would hide it from the very request that asked for it; this path
	// serves an INTERNAL rescue the caller never asked for by name. The
	// trace reason still distinguishes the two cases (censusCommitErrorReason
	// above), even though the fail-closed commit behavior does not.
	node, exists, err := deps.ExactHint(graphReadCtx, subject)
	if err != nil || !exists {
		reason := string(ReasonGraphMissingSatisfier)
		if err != nil {
			reason = censusCommitErrorReason
		}
		emitEvidenceCensusCommit(deps.ResolutionTracer, request.RequestID, subject, "refused", false, reason, false)
		return "", false
	}
	// accepted (codex xhigh review finding, confirmed): mirrors
	// NodeCandidate's own gating conditions (candidate.go) EXACTLY, so this
	// function knows -- BEFORE calling mergeSearchResults -- whether the
	// census-derived node itself will actually be accepted, rather than
	// inferring success from candidatesBySubject[key]'s mere presence
	// afterward. That inference was wrong whenever the subject was ALREADY
	// in the pool from ordinary search (the common case: census usually
	// names an already-pooled, merely-ambiguous candidate) -- the key would
	// stay present even if THIS node's own authorization/validity check
	// failed, silently reporting "merged" for a graph read that brief §1.4
	// requires to refuse ("unauthorized -> no commit"). Duplicated here
	// rather than threading a new return value through mergeSearchResults
	// (shared by three other call sites with a different, established
	// contract) -- see NodeCandidate's own doc comment for the exact
	// conditions being mirrored.
	// A work item the round scoped by the link walk is in the requested
	// repository scope through its link: it is tested, and merged, with the
	// issue side of that rule (AuthorizedThroughLink), never by its own
	// repository.
	mergeRequest := request
	accepted := AuthorizedAttributes(principal, request.RequestedScope, node.Attributes)
	if linkScopedSatisfier(attestation, kind) {
		mergeRequest.RequestedScope = issueScopeOfLink(request.RequestedScope)
		accepted = AuthorizedThroughLink(principal, request.RequestedScope, node.Attributes)
	}
	if accepted {
		if nodeSubject, ok := NodeSubject(node); !ok || deps.IsInternal(nodeSubject) {
			accepted = false
		}
	}
	if !accepted {
		emitEvidenceCensusCommit(deps.ResolutionTracer, request.RequestID, subject, "refused", true, "", false)
		return "", false
	}
	// censusProvenanceMarker: a synthetic, non-caller-typed provenance
	// label -- allowExactMatch=false for the SAME reason
	// questionProvenanceMarker's own call site documents (must never win an
	// exact-match promotion just because some subject happens to share the
	// literal string). vectorArmSimilarity=nil: a census witness is not a
	// vector search and has nothing to contribute to the CHAOS-3829
	// carve-out's margin, the SAME exclusion the AliasLookup merge above
	// already documents. The accepted check above GUARANTEES NodeCandidate
	// (called again, internally, by mergeSearchResults) reaches the exact
	// same accept decision on the SAME node/principal/scope inputs, so this
	// call is never a second, independent authorization gate -- merely
	// where the actual merge/insert into candidatesBySubject happens.
	mergeSearchResults(ctx, principal, mergeRequest, deps, censusProvenanceMarker, []CandidateNode{node}, candidatesBySubject, observationParentKey, observationBlocked, false, nil, identity, identityTerms, admission)
	// codex xhigh review finding (HIGH, confirmed and fixed): a candidate
	// already sitting at exactly matchedTermsCap real terms overflows to
	// matchedTermsCap+1 once censusProvenanceMarker unions in above --
	// without this call, contractsv1.SubjectCandidate.Validate() rejected
	// the WHOLE investigation result at engine.go's result.Validate() call,
	// converting a valid census recovery into a hard validation failure.
	// See capMatchedTermsAfterMerge's own doc comment for the full account.
	capMatchedTermsAfterMerge(candidatesBySubject, censusProvenanceMarker)
	key := SubjectKey(subject)
	// CHAOS-5422: mergeSearchResults is the admission boundary, so it may have
	// REFUSED this candidate -- and this function's whole contract is to report
	// whether the census witness actually committed. Read the boundary's own
	// record of that decision (not the pool's contents, which the `accepted`
	// comment above already explains cannot answer this question), and report
	// the refusal rather than a merge that did not happen. Without this the
	// caller is handed a key naming a subject the pool does not contain.
	if admission.refused(subject) {
		emitEvidenceCensusCommit(deps.ResolutionTracer, request.RequestID, subject, contestSetDisposition, true, "", false)
		return "", false
	}
	emitEvidenceCensusCommit(deps.ResolutionTracer, request.RequestID, subject, "merged", true, "", false)
	return key, true
}

// evidenceRoundDeadline is design brief v5 D4's own round budget ("...+ 3s
// wall"). runShadowEvidenceRoundForResolution derives its own
// context.WithTimeout from it (adversarial review finding: the round had
// no deadline of its own and could run un-bounded on the caller's
// context), so a slow/hanging CensusFunc can extend a real request's
// latency by at most this much, never indefinitely.
const evidenceRoundDeadline = 3 * time.Second

// runShadowEvidenceRoundForResolution assembles ShadowEvidenceRoundInput
// from values ResolveSubjects already computed (CHAOS-3899) and runs the
// shadow round. RunShadowEvidenceRound's own emit closure is still the ONLY
// place the round's content reaches anything OBSERVABLE
// (deps.ResolutionTracer), and a nil tracer makes even that a no-op --
// unchanged from Slice A. CHAOS-3896 Slice B changes what happens to the
// RETURN value: previously discarded ("shadow" -- traced, never consumed),
// now returned to the caller for SurvivorsFirstOrder's own presentation-only
// reorder. This function's own recover()'s fallback (a panic here yields the
// zero Attestation, empty Kinds) is deliberately still SAFE for that new
// consumer: SurvivorsFirstOrder treats a kind with no KindAttestation entry
// as verdictNeutral, so a recovered panic can only ever suppress reordering,
// never cause a wrong one.
//
// TWO hardening properties (adversarial review findings), both required
// for "zero production behavior change" to be STRUCTURAL rather than
// merely "true while deps.CensusFunc happens to be nil":
//  1. A bounded sub-context (evidenceRoundDeadline) so a slow/hanging
//     CensusFunc cannot extend the caller's own request past the brief's
//     own 3s round budget.
//  2. A deferred recover(): a panic inside a caller-supplied CensusFunc
//     (or anywhere in this purely-observational path) must never escape
//     into a real production request. Recovered silently into a
//     probe_error trace event when a tracer is wired, rather than
//     re-panicking or logging through a new dependency this ticket would
//     otherwise have to add.
//
// interpreted.TimeContext.Axis (not request.TimeContext.Axis -- adversarial
// review finding) is the axis the ENGINE treats as authoritative for what
// an answer speaks for (engine.go's own clamp runs against the
// interpretation, temporal.go's effectiveTimeContext reads
// interpretation.TimeContext) -- reading the raw, pre-clamp request value
// here would let a historical question submitted with the request's own
// (possibly current) context skip D7's historical-axis-skip refusal and
// run a current-state census against a historical question, silently on
// the wrong axis.
// callerHintShortCircuit (CHAOS-4300) is true ONLY for the caller-hint short
// circuit's own observability-only call (resolveSubjects, above the main
// resolution) and false for every pre-existing call site -- byte-identical
// ShadowEvidenceRoundInput.CallerHintShortCircuit for every caller before
// this ticket. See that field's own doc comment (chaos3899_evidence_round.go)
// for what it tags and why.
func runShadowEvidenceRoundForResolution(ctx context.Context, principal storage.Principal, request contextfabric.InvestigationRequest, interpreted contextfabric.InterpretedQuestion, resolution contextfabric.SubjectResolution, aliasClaimantsByTerm map[string][]CandidateNode, aliasIdentityComplete bool, unscopedVisibility bool, deps ResolveDeps, confirmedKind *contextfabric.ConfirmedExpectedKind, confirmedAnchor *contextfabric.ConfirmedAnchorSelection, callerHintShortCircuit bool) (attestation Attestation) {
	defer func() {
		if r := recover(); r != nil {
			if deps.ResolutionTracer != nil {
				deps.ResolutionTracer.Trace(ResolutionTraceEvent{
					RequestID: request.RequestID, Stage: "evidence_round",
					ShadowOutcome: string(ShadowWouldClarify), ShadowReason: string(ReasonProbeError),
					// CHAOS-4300 (codex R1, Medium, confirmed): this
					// recovery path builds its own event rather than going
					// through RunShadowEvidenceRound's emit() closure, so it
					// must tag the SAME provenance a normal-path event would
					// have carried -- omitting it defaulted to false
					// (indistinguishable from the stalled-resolution path)
					// for a panic on the caller-hint short circuit's own
					// call.
					ShadowCallerHintShortCircuit: callerHintShortCircuit,
					// CHAOS-8409: same trigger tag a normal-path event carries.
					ShadowTrigger: evidenceRoundTrigger(resolution, callerHintShortCircuit),
				})
			}
			// attestation stays its zero value -- see this function's own
			// doc comment on why that is a safe fallback for
			// SurvivorsFirstOrder specifically.
			attestation = Attestation{}
		}
	}()
	// CHAOS-12452: set once, here. Every census of the round reads this
	// context: the main loop, the kind proof and the handle probe.
	roundCtx, cancel := context.WithTimeout(contextfabric.ScopeCensusToCaller(ctx, principal), evidenceRoundDeadline)
	defer cancel()
	pooledKinds := make([]CensusKind, 0, len(resolution.Candidates))
	pooledSubjects := make([]contextfabric.SubjectRef, 0, len(resolution.Candidates))
	for _, candidate := range resolution.Candidates {
		pooledKinds = append(pooledKinds, candidate.Subject.Kind)
		pooledSubjects = append(pooledSubjects, candidate.Subject)
	}
	// CHAOS-3972 P3 (design brief §2.0/§2.3, the P1.D hard precondition):
	// an EXPLICIT (non-receipt) request.ExpectedKinds narrows the census's
	// own pooled hypothesis set -- never candidatesBySubject/pooledKinds'
	// own SOURCE (that stays receipt-only, ConfirmedExpectedKind's own
	// tripwire). confirmedKind != nil means a kindr_ receipt ALREADY
	// narrowed candidatesBySubject upstream (filterCandidatesByConfirmedKind)
	// -- caller authority, no insensitivity proof needed, so explicit
	// narrowing is skipped entirely in that case (it would be redundant at
	// best; resolveExplicitStructure's own conflict check already proved
	// agreement when both are present).
	//
	// CHAOS-4079: the SAME classification additionally reports WHICH of
	// the no-narrowing cases a hint-carrying request landed in, so the
	// shadow kind-insensitivity probe can be OBSERVED (write-free) for a
	// hint that applied no narrowing -- previously indistinguishable from
	// "no hint at all", which made the probe unreachable by construction
	// for exactly the deliberately-wrong hint the trial's inferred-tier
	// arm injects. The narrowing behavior itself is UNCHANGED: only an
	// explicitKindNarrowingApplied mode alters censusKinds or populates
	// preNarrowingExplicitKinds, exactly as before.
	censusKinds := pooledKinds
	var preNarrowingExplicitKinds []CensusKind
	var narrowingMode explicitKindNarrowingMode
	if confirmedKind == nil {
		var narrowed []CensusKind
		narrowed, narrowingMode = classifyExplicitKindNarrowing(pooledKinds, request.ExpectedKinds)
		if narrowed != nil {
			preNarrowingExplicitKinds = pooledKinds
			censusKinds = narrowed
		}
	}
	// CHAOS-4042 (sol-max ruling): confirmedAnchor threads a redeemed ancr_
	// receipt's own resolved claimant into the round -- see
	// ShadowEvidenceRoundInput.ConfirmedAnchor's own doc comment for why
	// it takes priority over BindAnchor's own question-derived scan.
	var confirmedAnchorInput *AnchorBinding
	if confirmedAnchor != nil {
		confirmedAnchorInput = &AnchorBinding{Kind: confirmedAnchor.Kind, CanonicalID: confirmedAnchor.CanonicalID}
	}
	// CHAOS-4081 (team-lead ruling, path (a)): request.SubjectHandles is the
	// caller's own EXPLICIT (non-receipt) subject_handle hint -- validated
	// the SAME way handleOfferMaterial validates it
	// (deps.HandleGrammarChecker, chaos3900_structure_offers.go), and
	// threaded in for ATTESTATION/TRACE ONLY -- see
	// ShadowEvidenceRoundInput.ConfirmedHandle's own doc comment for why
	// this can NEVER widen the round's own decisive `handle` discriminator
	// (BindHandles(request.Question) alone, computed independently of this
	// value). nil (no HandleGrammarChecker wired, or no valid entry) is the
	// safe default -- byte-identical to every caller before this ticket.
	// The first grammar-valid entry only, mirroring the round's own
	// single-discriminator-D shape (`handle *BoundHandle`, never a slice).
	var confirmedHandleInput *BoundHandle
	if deps.HandleGrammarChecker != nil {
		for _, h := range request.SubjectHandles {
			if _, ok := deps.HandleGrammarChecker(h.Kind, h.PatternID, h.Value); ok {
				bound := BoundHandle{Kind: h.Kind, Grammar: h.PatternID, Value: h.Value}
				confirmedHandleInput = &bound
				break
			}
		}
	}
	// One keyed link read per round and satisfier: the work-item census under a
	// requested repository scope and its cross-check share what it decided.
	var workItemScope *linkScope
	if callerNarrowingApplies(principal, request, deps) {
		workItemScope = newLinkScope(deps, request.RequestedScope)
	}
	attestation = RunShadowEvidenceRound(roundCtx, ShadowEvidenceRoundInput{
		RequestID: request.RequestID, Question: request.Question, QuestionHandles: deps.questionHandles, QuestionHandlesBound: true, OrgID: principal.OrgID,
		PooledKinds: censusKinds, PooledSubjects: pooledSubjects, Trigger: evidenceRoundTrigger(resolution, callerHintShortCircuit), CurrentAxis: interpreted.TimeContext.Axis == contextfabric.TemporalCurrent,
		UnscopedVisibility: unscopedVisibility, GrantScoped: grantScopedCensus(principal), AliasClaimants: claimantsFromCandidateNodes(aliasClaimantsByTerm),
		AliasLookupComplete: aliasIdentityComplete, CensusFunc: grantEnforced(deps.CensusFunc),
		NarrowSatisfiers:          censusSatisfierNarrower(principal, request, deps, workItemScope),
		CensusRepositories:        callerCensusRepositories(principal, request, deps),
		workItemScope:             workItemScope,
		PreNarrowingExplicitKinds: preNarrowingExplicitKinds,
		ConfirmedAnchor:           confirmedAnchorInput,
		ConfirmedHandle:           confirmedHandleInput,
		// Mutually exclusive with a non-empty PreNarrowingExplicitKinds:
		// classifyExplicitKindNarrowing returns a non-nil narrowed set
		// ONLY for explicitKindNarrowingApplied, and these two modes are
		// its other, nil-returning hint-present cases.
		ObservedExplicitKindHint:     narrowingMode == explicitKindNarrowingNoOverlap || narrowingMode == explicitKindNarrowingSubsumed,
		ObservedExplicitKindSubsumed: narrowingMode == explicitKindNarrowingSubsumed,
		// CHAOS-4300: threaded straight through from this function's own
		// parameter -- see that parameter's doc comment for who sets true.
		CallerHintShortCircuit: callerHintShortCircuit,
	}, deps.ResolutionTracer)
	return attestation
}

// scopesUnrestricted is CHAOS-3829 codex r8 O1's (accepted, CRITICAL
// production-reachability fix) authority for "does this repository-scope
// list actually hide anything" -- true for an empty list (no scope on
// record at all; kept for defense in depth even though no authenticated
// production credential can present it, per auth.NormalizeRepositoryScopes/
// web_assertion_binding.go's validWebRepositories, both of which REQUIRE at
// least one scope) OR a list containing the GLOBAL wildcard "*" anywhere in
// it -- mirrors ScopeMatch's own definition exactly (scope.go: value=="*"
// returns true unconditionally, checked BEFORE consulting the node's own
// authorization attribute at all), so a "*"-scoped principal is
// authorization-equivalent to an unscoped one: every node in the
// organization is visible regardless of its own authorization_repositories
// value. An owner-scoped partial wildcard ("acme/*") does NOT qualify --
// ScopeMatch resolves that against one SPECIFIC owner, so a node under a
// DIFFERENT owner stays hidden, and unscopedVisibility's own
// existence-oracle hazard still applies to it.
func scopesUnrestricted(scopes []string) bool {
	if len(scopes) == 0 {
		return true
	}
	return slices.Contains(scopes, "*")
}

// unscopedVisibilityFor is the CHAOS-3829 codex r7 M1 rescue conjunct
// (resolveSubjects' own inline call site carries the full derivation
// rationale) extracted to a named function so every call site -- the main
// resolution below AND the caller-hint short circuit's own CHAOS-4300
// shadow-round observability call, which needs the identical value before
// any search has run -- reads it off the SAME computation rather than a
// second copy that could silently drift from what authorization actually
// enforces.
func unscopedVisibilityFor(principal storage.Principal, request contextfabric.InvestigationRequest) bool {
	// A project-only caller is never unscoped, whatever its repository list
	// holds (CHAOS-12299 r3): an organization-wide census must not decide
	// its answer.
	return auth.ClassifyGrant(principal) != auth.GrantProjectOnly &&
		scopesUnrestricted(principal.RepositoryScopes) &&
		len(request.RequestedScope.RepositorySlugs) == 0 &&
		len(request.RequestedScope.ProjectIDs) == 0 &&
		len(request.RequestedScope.TeamIDs) == 0
}

// mergeSearchResults is the ONE per-node ingestion path shared by
// ResolveSubjects' per-term Search loop and its single question-level
// SearchQuestion call (CHAOS-3838): convert each result node to a
// SubjectCandidate, merge it into candidatesBySubject (CHAOS-3778's
// mechanism-preserving MergeCandidates, never a plain confidence
// comparison), and -- for an observation node (document/episode) -- walk
// traversal back to whichever canonical entity it is attached to and merge
// that too. Extracted verbatim from ResolveSubjects' original per-term loop
// body so the term path and the question path CANNOT independently drift on
// how a found node becomes a candidate; the only difference between the two
// callers is which term/results pair they hand in.
//
// term is the provenance label recorded on every SubjectCandidate this call
// produces (NodeCandidate's ReceiptID derivation, MatchedTerms, and its own
// "does this equal the node's own name/label" exact-match check) -- the
// per-term loop passes the extracted subject term; the question-level call
// passes the full question text, which will essentially never equal a
// node's own name, so it correctly never claims the MatchExact bump on its
// own.
//
// Returns the count of ObservationTraversalErrored outcomes this call
// produced, for the caller to fold into ResolveSubjects' own running total
// (TraversalDegraded's single aggregate report covers both passes).
// allowExactMatch is threaded straight through to every NodeCandidate/
// Traverse call this function makes (codex round-2 P1) -- see
// NodeCandidate's doc comment for what it gates. Both this function's
// callers in ResolveSubjects document why they pass the value they do.
//
// vectorArmSimilarity is CHAOS-3829's side channel (see ResolveSubjects'
// own doc comment on the map it builds and hands in here): every result
// node whose Mechanism is MatchVector and whose VectorSimilarity is set
// updates this map, keyed by the NODE's own subject identity (NodeSubject --
// see below), keeping the HIGHEST observed value.
//
// codex r1 F0 (team-lead's own confirmed finding): recorded BEFORE
// NodeCandidate runs, and keyed via NodeSubject(node) directly rather than
// candidate.Subject -- NOT gated on NodeCandidate's own acceptance (which
// can reject for authorization, an internal-bookkeeping filter, or any
// other reason NodeSubject itself does not check). A node NodeCandidate
// rejects is still real evidence that a close competitor exists in the
// corpus; omitting it from this map would let vectorMarginCommit compute a
// margin against a narrower, filtered population than what the ANN call
// actually returned -- inflating the margin exactly on the cases where a
// genuinely close (but filtered) competitor exists. This also matches how
// the CHAOS-3829 calibration oracle itself keys this map (directly off each
// ANN candidate's raw kind/canonical_id attributes, with no authorization
// filter at all), so the runtime side map and the calibration side map are
// built the same way.
//
// F3 (accepted, exclusion arm): vectorArmSimilarity may be nil -- the
// question-level SearchQuestion pass (CHAOS-3838 L11) passes nil
// deliberately, because the CHAOS-3829 calibration oracle never measured
// question-pass-sourced vector similarities (only the per-term Search
// loop). A question-pass candidate can still WIN the top-of-two/lone gates
// above the carve-out exactly as before; it just never contributes to (or
// competes for) this specific carve-out's margin. See ResolveSubjects' own
// call site for the residual-reach doc note this implies.
//
// Independent of candidatesBySubject's own MergeCandidates merge (which
// keeps only the WINNING mechanism's Confidence and discards the loser's)
// for the same underlying reason F0 requires bypassing NodeCandidate: once
// two mechanisms have merged into one SubjectCandidate, the vector arm's
// own raw contribution is unrecoverable from it if a different mechanism
// happened to win.
// identity/identityTerms (CHAOS-3884) are the collision-detection side
// channel -- see identityClaimants/identityMatchTerms' own doc comments
// (chaos3884_identity.go) and recordIdentityClaim, which this function
// calls on the FRESH, pre-MergeCandidates-union `candidate` value, exactly
// mirroring vectorArmSimilarity's own "recorded from the per-call result,
// independent of the eventual union" precedent -- but POST-authorization
// (recordIdentityClaim only ever sees a candidate NodeCandidate already
// accepted), the opposite side of vectorArmSimilarity's deliberately
// pre-authorization placement (see recordIdentityClaim's own doc comment
// for why: a hidden claimant must not be able to SUPPRESS a commit the
// caller is authorized to see, the mirror-image hazard from
// vectorArmSimilarity's own INFLATE-a-margin concern). Both nil is a valid,
// common call shape (the question-pass call site) -- recordIdentityClaim
// no-ops on nil, same convention as vectorArmSimilarity==nil above.
//
// Returns (traversalErrored, authzDropped): authzDropped (CHAOS-3888) is the
// count of results this call excluded specifically because
// AuthorizedAttributes denied them -- checked independently of
// NodeCandidate's own !ok result, which also fires for an invalid or
// internal-bookkeeping node, neither an authorization event. Folds into
// ResolveSubjects' own subjectCandidatesAuthzDropped aggregate exactly like
// traversalErrored folds into its traversalDegraded aggregate.
func mergeSearchResults(ctx context.Context, principal storage.Principal, request contextfabric.InvestigationRequest, deps ResolveDeps, term string, results []CandidateNode, candidatesBySubject map[string]contextfabric.SubjectCandidate, observationParentKey map[string]string, observationBlocked map[string]bool, allowExactMatch bool, vectorArmSimilarity map[string]float64, identity identityClaimants, identityTerms identityMatchTerms, admission *contestAdmission) (int, int) {
	traversalErrored := 0
	authzDropped := 0
	for _, node := range results {
		// CHAOS-5422, DOOR 3 of 4. The vector side map is written BEFORE the
		// candidate is built, and vectorMarginCommit takes its COMPETITOR from
		// the FULL side map rather than from commitIndex -- its own comment says
		// so. A refused candidate whose similarity was recorded therefore still
		// changes the rescue's arithmetic even though it can never commit:
		// measured as commit=true without it and commit=false with it, on
		// identical pools. Filtering the pool alone cannot fix that.
		//
		// THE GUARD IS ON THE WRITE, NOT ON THE ITERATION, and the difference is
		// load-bearing. A first version skipped the whole node here, which
		// silently reclassified an UNAUTHORIZED member-kind node from
		// authz-dropped to scope-refused: NodeCandidate is what performs the
		// authorization check, and skipping ahead of it took a
		// security-relevant count away from its own counter. The refusal for the
		// pool itself therefore stays below, after NodeCandidate, where it
		// always was -- both readings come from the same NodeSubject, so nothing
		// can be admitted here and refused there.
		if vectorArmSimilarity != nil && node.Mechanism == contextfabric.MatchVector && node.VectorSimilarity != nil {
			if subject, ok := NodeSubject(node); ok && admission.admits(subject, sourceRetrieval) {
				key := SubjectKey(subject)
				if existing, exists := vectorArmSimilarity[key]; !exists || *node.VectorSimilarity > existing {
					vectorArmSimilarity[key] = *node.VectorSimilarity
				}
			}
		}
		nodeAuthorized := AuthorizedAttributes(principal, request.RequestedScope, node.Attributes)
		candidate, ok := NodeCandidate(principal, request.RequestedScope, term, node, deps.IsInternal, allowExactMatch, deps.ResolutionTracer, request.RequestID)
		if !ok {
			if !nodeAuthorized {
				authzDropped++
				recordOutsideRequestedRepository(principal, request, deps, term, node, allowExactMatch, admission)
			}
			continue
		}
		// CHAOS-5422, THE CANDIDATE-SET BOUNDARY. This is the one place a
		// retrieved candidate becomes part of this question's contest, and it
		// is therefore the one place the scope axis can refuse it ONCE and have
		// that refusal be true everywhere afterwards.
		//
		// BEFORE recordIdentityClaim, which is the half a per-gate rule could
		// not reach: a refused candidate that still recorded an identity claim
		// went on vetoing an anchor through identityCrossClassRivalClaimant
		// while the commit index it had been removed from read as correct. And
		// before the candidate enters candidatesBySubject at all, which is what
		// stops it consuming an offer slot ahead of an admissible anchor --
		// removal after ranking and truncation could displace the very subject
		// the question was asking about, and then tell the caller retrieval had
		// matched only member-kind subjects, which was not true.
		//
		// A nil admission admits everything: this package's own unit callers,
		// and the arms that only ever run with no confirmed kind, have no scope
		// to apply and must read as "nothing was decided", never as
		// "everything was refused".
		if !admission.admits(candidate.Subject, sourceRetrieval) {
			admission.refuse(candidate.Subject)
			continue
		}
		recordIdentityClaim(candidate, identity, identityTerms)
		key := SubjectKey(candidate.Subject)
		if deps.RawSignalObserver != nil {
			deps.RawSignalObserver.ObserveCandidate(ctx, key, node)
		}
		// CHAOS-3778: MergeCandidates replaces a plain "keep the higher
		// confidence" here. The higher-confidence finding still supplies
		// the spine and the base confidence, so nothing about a
		// single-mechanism candidate changes; what is new is that the
		// loser's MECHANISMS survive instead of being discarded, which is
		// the whole signal the corroborated band reads (see
		// MergeCandidates and CorroboratedConfidence).
		if current, exists := candidatesBySubject[key]; exists {
			candidatesBySubject[key] = MergeCandidates(current, candidate)
		} else {
			candidatesBySubject[key] = candidate
		}
		// Observation-to-entity traversal: a hybrid match on a document or
		// episode node means the term appeared in text *about* some
		// canonical entity, not necessarily that the caller is asking about
		// the document/episode itself. Walk back to whichever entity that
		// observation is attached to and propose it as an additional
		// candidate (never a replacement -- a caller may genuinely mean the
		// document or episode).
		if IsObservationSubjectKind(candidate.Subject.Kind) {
			traversed, outcome := deps.Traverse(ctx, term, node, allowExactMatch)
			switch outcome {
			case ObservationParentFound:
				observationBlocked[key] = true
				traversedKey := SubjectKey(traversed.Subject)
				observationParentKey[key] = traversedKey
				// CHAOS-3884: a traversal-found parent's own 0.85 one-hop
				// discount (TraverseObservationToSubject) means its
				// Confidence can never equal 1, so it can never itself be
				// identityIndex-eligible -- but it is still recorded here
				// so a DIRECTLY-found candidate colliding with it on the
				// same term is correctly flagged (identityCollision does
				// not care HOW the second claimant was found).
				// CHAOS-5422, DOOR 2 of 4. A traversal proposes a parent this
				// function never saw as a `results` node, so the check above
				// cannot have covered it -- and it is inserted directly below.
				// A member-kind parent reached the pool and COMMITTED through
				// here while the boundary read as complete.
				if !admission.admits(traversed.Subject, sourceRetrieval) {
					admission.refuse(traversed.Subject)
					break
				}
				recordIdentityClaim(traversed, identity, identityTerms)
				// Same merge rule as the direct-hit path above: a parent
				// that BOTH a direct search and a traversal proposed must
				// keep both mechanisms, because that pairing is exactly
				// what the corroborated band is meant to reward.
				if current, exists := candidatesBySubject[traversedKey]; exists {
					candidatesBySubject[traversedKey] = MergeCandidates(current, traversed)
				} else {
					candidatesBySubject[traversedKey] = traversed
				}
			case ObservationTraversalErrored:
				observationBlocked[key] = true
				traversalErrored++
			case ObservationNoParent:
				// Confirmed: no parent. Leave eligible.
			}
		}
	}
	return traversalErrored, authzDropped
}

// hintsForbidSearchFallback reports whether a hint set is an identity question
// whose every hint forbids the hybrid-search fallback. An empty set forbids
// nothing: a resolution with no hints is a search by definition.
func hintsForbidSearchFallback(hints []contextfabric.SubjectHint) bool {
	if len(hints) == 0 {
		return false
	}
	for _, hint := range hints {
		if hintsource.Lookup(hint.Source).SearchFallback.Permitted() {
			return false
		}
	}
	return true
}

// termRetrievalOutcome is what ONE retrieval pass accumulated across its terms.
//
// Grouped into a struct rather than returned as four bare values because the
// caller folds them into resolution-wide state and a positional mix-up between
// two bools and two ints would be silent -- `searchTruncated` and
// `retrievalDegraded` mean very different things and neither reads wrong at a
// call site.
type termRetrievalOutcome struct {
	// searchTruncated: at least one term's Search reported truncation. A
	// property of the WHOLE pass, not of any one candidate -- a subject found
	// by an untruncated call for one term can merge over a truncated call's
	// entry for the same subject, which is exactly how the fact that
	// truncation happened gets erased if it is not tracked separately.
	searchTruncated bool
	// retrievalDegraded: at least one term's Search reported a mechanism
	// unavailable. Also a property of the whole pass: a mechanism that failed
	// for one term leaves the pass narrower than it should have been.
	retrievalDegraded bool
	// traversalDegraded counts errored observation-to-entity traversals.
	traversalDegraded int
	// authzDropped counts candidate nodes excluded specifically because
	// authorization denied them -- never an invalid or bookkeeping node, so
	// this can never over-report.
	authzDropped int
}

// retrieveCandidatesForTerms runs the per-term retrieval pass: one Search per
// term, its own trace event, and a merge into the caller's candidate state.
//
// THIS IS AN EXTRACTION, NOT NEW BEHAVIOUR. resolveSubjects calls it with its
// own terms and maps, so the ordinary single-subject path runs the same pass,
// term for term and event for event, that a comparison runs once per operand.
//
// WHY IT EXISTS. A two-named-operand comparison resolves each operand from ITS
// OWN terms, and each operand's pass needs the same authorization, collision,
// traversal and truncation handling this loop already does correctly. Writing
// that a second time for operands is how the two copies drift, and drift here
// means one operand authorizing differently from the other inside a single
// answer. There is one implementation; comparison resolution calls it once per
// slot with that slot's own terms and its own fresh maps.
//
// THE MAPS ARE THE CALLER'S, DELIBERATELY. This function accumulates into what
// it is given and owns none of it. That is what lets a comparison give each
// slot a SEPARATE set -- the isolation that keeps one operand's candidates,
// identity claims and vector similarities out of the other's pool. A version
// that allocated its own and returned them would make sharing the default and
// isolation the special case, which is the wrong way round for this defect.
func retrieveCandidatesForTerms(
	ctx context.Context,
	principal storage.Principal,
	request contextfabric.InvestigationRequest,
	deps ResolveDeps,
	terms []string,
	candidatesBySubject map[string]contextfabric.SubjectCandidate,
	observationParentKey map[string]string,
	observationBlocked map[string]bool,
	vectorArmSimilarity map[string]float64,
	identity identityClaimants,
	identityTerms identityMatchTerms,
	admission *contestAdmission,
	// traceIndexBase is how many `search` lines this REQUEST has already
	// emitted before this pass, and traceTotal the bound every one of them
	// declares. Both are the caller's because graphrank.search carries no
	// `pass` field: certify groups its lines by request_id alone and requires
	// index 1..total to be unique and exhaustive ACROSS the request, so a pass
	// that numbered its own terms from 1 would collide with the pass before it
	// the moment a comparison ran two of them.
	traceIndexBase int,
	traceTotal int,
) (termRetrievalOutcome, error) {
	var outcome termRetrievalOutcome
	for termOffset, term := range terms {
		results, truncated, degraded, err := deps.Search(ctx, term, request.Options.MaxSubjectCandidates)
		if err != nil {
			return termRetrievalOutcome{}, err
		}
		if truncated {
			outcome.searchTruncated = true
		}
		if degraded {
			outcome.retrievalDegraded = true
		}
		if deps.ResolutionTracer != nil {
			deps.ResolutionTracer.Trace(ResolutionTraceEvent{
				RequestID: request.RequestID, Stage: "search",
				TermHash: traceTermHash(term), SearchResultCount: len(results),
				// Truncated (CHAOS-4120): THIS term's own Search() truncation,
				// before the fold into the pass-wide searchTruncated flag just
				// below -- see Truncated's own doc comment.
				Truncated: truncated,
				// Index/Total (CHAOS-5517): the request-wide self-carried
				// bound certify's bounded-many check asserts against -- this
				// line's own 1-based position among every search line the
				// request emits, and that count.
				Index: traceIndexBase + termOffset + 1, Total: traceTotal,
			})
		}
		// allowExactMatch=true: term here is genuine caller-derived search
		// input (an interpreted subject term, a requested-scope hint label --
		// see SubjectTerms -- or, for a comparison, ONE OPERAND'S OWN terms
		// off the validated frame), legitimately eligible to exact-match a
		// subject's own label. It is never the whole question and never a
		// synthetic marker; those take the question pass, which passes false.
		termTraversalDegraded, termAuthzDropped := mergeSearchResults(ctx, principal, request, deps, term, results, candidatesBySubject, observationParentKey, observationBlocked, true, vectorArmSimilarity, identity, identityTerms, admission)
		outcome.traversalDegraded += termTraversalDegraded
		outcome.authzDropped += termAuthzDropped
	}
	return outcome, nil
}

// traceAliasLookup emits the alias_lookup stage for one keyed identity read.
// The event firing at all shows the read was invoked; a positive
// matched-claimant count shows it found a match.
func traceAliasLookup(deps ResolveDeps, requestID string, lookup IdentityLookupState, termCount int, claimantsByTerm map[string][]CandidateNode) {
	if deps.ResolutionTracer == nil {
		return
	}
	matched := 0
	kindSet := map[string]struct{}{}
	for _, nodes := range claimantsByTerm {
		matched += len(nodes)
		for _, node := range nodes {
			if subject, ok := NodeSubject(node); ok {
				kindSet[string(subject.Kind)] = struct{}{}
			}
		}
	}
	kinds := make([]string, 0, len(kindSet))
	for kind := range kindSet {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	deps.ResolutionTracer.Trace(ResolutionTraceEvent{
		RequestID: requestID, Stage: "alias_lookup",
		AliasLookupComplete: lookup == IdentityLookupComplete, IdentityLookup: string(lookup), AliasLookupMatchedClaimants: matched,
		AliasLookupTermCount: termCount, AliasLookupMatchedKinds: kinds,
	})
}

func evidenceRoundTrigger(resolution contextfabric.SubjectResolution, callerHint bool) string {
	switch {
	case callerHint:
		return "caller_hint"
	case len(resolution.Committed) > 0:
		return "committed_scope_anchor"
	default:
		return "stalled"
	}
}

// commitCensusAttestedBesideScopeAnchor appends the census-attested satisfier
// to a resolution that already committed only scope anchors, and records the
// outcome as a decision event: "committed" when appended, "no_commit" when the
// candidate cap or a duplicate refuses it.
func commitCensusAttestedBesideScopeAnchor(resolution *contextfabric.SubjectResolution, candidate contextfabric.SubjectCandidate, request contextfabric.InvestigationRequest, deps ResolveDeps, bases contextfabric.CommitBasisSet, digests contextfabric.CommitDecisionDigestSet, searchTruncated bool, identityLookup IdentityLookupState, searchCandidateLimit, pass int) bool {
	appended, displaced := appendCensusAttestedCommit(resolution, candidate, request.Options.MaxSubjectCandidates, bases, digests, searchTruncated, identityLookup)
	if deps.ResolutionTracer == nil {
		return appended
	}
	if !appended {
		deps.ResolutionTracer.Trace(ResolutionTraceEvent{
			RequestID: request.RequestID, Stage: "decision", Subject: candidate.Subject,
			Outcome: "no_commit", CommitGate: contractsv1.CommitGateEvidenceCensus, SearchTruncated: searchTruncated,
			SearchCandidateLimit: searchCandidateLimit, PopulationBasis: "none",
			Pass: pass, Index: 1, Total: 1,
		})
		return false
	}
	// CHAOS-8408: the appended subject took the last uncommitted slot at the
	// candidate cap; record who left. A displaced line shares the pass, so the
	// pair is index 1/2 "displaced" then 2/2 "committed".
	committedIndex, committedTotal := 1, 1
	if displaced.CanonicalID != "" {
		committedIndex, committedTotal = 2, 2
		deps.ResolutionTracer.Trace(ResolutionTraceEvent{
			RequestID: request.RequestID, Stage: "decision", Subject: displaced,
			Outcome: "displaced", CommitGate: contractsv1.CommitGateEvidenceCensus, SearchTruncated: searchTruncated,
			SearchCandidateLimit: searchCandidateLimit, PopulationBasis: "none",
			Pass: pass, Index: 1, Total: 2,
		})
	}
	winningMechanism := ""
	if len(candidate.MatchMechanisms) > 0 {
		winningMechanism = string(candidate.MatchMechanisms[0])
	}
	deps.ResolutionTracer.Trace(ResolutionTraceEvent{
		RequestID: request.RequestID, Stage: "decision", Subject: candidate.Subject,
		Outcome: "committed", WinningMechanism: winningMechanism, CommitGate: contractsv1.CommitGateEvidenceCensus,
		CommitBasis: string(bases.For(candidate.Subject)), SearchTruncated: searchTruncated,
		SearchCandidateLimit: searchCandidateLimit, PopulationBasis: "none",
		Pass: pass, Index: committedIndex, Total: committedTotal,
	})
	return true
}

// appendCensusAttestedCommit commits the census-attested satisfier beside the
// already-committed scope anchor. The basis is statistical, exactly like the
// stalled evidence_census path, so the commit-affirmation gate still has to
// see the answer stand on that subject.
func appendCensusAttestedCommit(resolution *contextfabric.SubjectResolution, candidate contextfabric.SubjectCandidate, maxCandidates int, bases contextfabric.CommitBasisSet, digests contextfabric.CommitDecisionDigestSet, searchTruncated bool, identityLookup IdentityLookupState) (appended bool, displaced contextfabric.SubjectRef) {
	if candidate.Subject.CanonicalID == "" {
		return false, contextfabric.SubjectRef{}
	}
	for _, committed := range resolution.Committed {
		if committed == candidate.Subject {
			return false, contextfabric.SubjectRef{}
		}
	}
	candidate.State = contextfabric.ResolutionCommitted
	found := false
	for i := range resolution.Candidates {
		if resolution.Candidates[i].Subject == candidate.Subject {
			resolution.Candidates[i].State = contextfabric.ResolutionCommitted
			found = true
		}
	}
	if !found {
		if maxCandidates > 0 && len(resolution.Candidates) >= maxCandidates {
			drop := -1
			for i := len(resolution.Candidates) - 1; i >= 0; i-- {
				if resolution.Candidates[i].State != contextfabric.ResolutionCommitted {
					drop = i
					break
				}
			}
			if drop < 0 {
				return false, contextfabric.SubjectRef{}
			}
			displaced = resolution.Candidates[drop].Subject
			resolution.Candidates = append(resolution.Candidates[:drop:drop], resolution.Candidates[drop+1:]...)
		}
		resolution.Candidates = append(resolution.Candidates, candidate)
	}
	resolution.Committed = append(resolution.Committed, candidate.Subject)
	bases.Record(candidate.Subject, contextfabric.CommitBasisStatistical)
	digests.Record(candidate.Subject, contextfabric.CommitDecisionDigest{
		CommitGate: contractsv1.CommitGateEvidenceCensus, IdentityProven: contextfabric.CommitBasisStatistical.IdentityProven(),
		SearchTruncated: searchTruncated, AliasLookupComplete: identityLookup == IdentityLookupComplete,
		IdentityLookup: string(identityLookup),
	})
	return true, displaced
}

// repositoryNarrowedByUnrestrictedPrincipal is true when the only thing
// restricting visibility is the caller's own repository narrowing of an
// otherwise unrestricted principal. Such a narrowing cannot hide anything the
// principal could not already see, so it does not make the census an
// existence oracle; the attested satisfier is still authorized against the
// requested scope when it is merged.
func repositoryNarrowedByUnrestrictedPrincipal(principal storage.Principal, request contextfabric.InvestigationRequest) bool {
	// A project-only caller is never an unrestricted principal (CHAOS-12299 r3).
	return auth.ClassifyGrant(principal) != auth.GrantProjectOnly &&
		scopesUnrestricted(principal.RepositoryScopes) &&
		len(request.RequestedScope.RepositorySlugs) > 0 &&
		len(request.RequestedScope.ProjectIDs) == 0 &&
		len(request.RequestedScope.TeamIDs) == 0
}

// grantScopedCensus is the one widening of who gets a census (CHAOS-12452): a
// restricted caller's census runs inside its grant, so a row outside the grant
// cannot be counted, named or offered and the census is no existence oracle.
// A project-only caller is not restricted by class, and stays refused.
func grantScopedCensus(principal storage.Principal) bool {
	return auth.ClassifyGrant(principal) == auth.GrantRestricted
}

// handleBoundRound reports a question whose handle runs the census round whatever
// the search says. A restricted caller's round does not depend on the search page
// (CHAOS-12456). Neither does an unrestricted caller's with one handle
// (CHAOS-12467): for it two handles stay a truncated search's question. A
// project-only caller holds neither shape of grant, so it never does.
func handleBoundRound(principal storage.Principal, bound []BoundHandle) bool {
	handles := len(bound)
	if grantScopedCensus(principal) {
		return handles > 0
	}
	return handles == 1 && scopesUnrestricted(principal.RepositoryScopes)
}

// repositoryNarrowedInsideGrant is a restricted caller's repository narrowing.
// grantScopedRequest has already refused a request that also narrows otherwise.
func repositoryNarrowedInsideGrant(principal storage.Principal, request contextfabric.InvestigationRequest) bool {
	return grantScopedCensus(principal) && len(request.RequestedScope.RepositorySlugs) > 0
}

// grantScopedRequest is true when a restricted caller's request is one the
// census can honour: no narrowing, a repository narrowing, or a team narrowing
// with its reader wired. Any other narrowing gets no census, as it does for an
// unrestricted principal: a satisfier outside the request must not decide.
func grantScopedRequest(principal storage.Principal, request contextfabric.InvestigationRequest, deps ResolveDeps) bool {
	scope := request.RequestedScope
	if !grantScopedCensus(principal) || len(scope.ProjectIDs) > 0 {
		return false
	}
	if len(scope.TeamIDs) == 0 {
		return true
	}
	return len(scope.RepositorySlugs) == 0 && teamNarrowedInsideGrant(principal, request, deps)
}

// callerNarrowingApplies is the one predicate for "the caller's own repository
// narrowing": the satisfier narrowing and the in-query census filter both use
// it, for an unrestricted principal and, inside its grant, a restricted one.
func callerNarrowingApplies(principal storage.Principal, request contextfabric.InvestigationRequest, deps ResolveDeps) bool {
	return (repositoryNarrowedByUnrestrictedPrincipal(principal, request) || repositoryNarrowedInsideGrant(principal, request)) && deps.ExactHint != nil
}

// censusSatisfierNarrower is the census's satisfier narrowing: the caller's
// repository narrowing, or else its team narrowing (CHAOS-12346 (ii); the two
// never both apply). A team narrowing has no in-query census filter
// (callerCensusRepositories stays nil), so a single satisfier outside the team
// still commits: the subject is what the question names (Anchor B).
func censusSatisfierNarrower(principal storage.Principal, request contextfabric.InvestigationRequest, deps ResolveDeps, workItemScope *linkScope) SatisfierNarrower {
	if narrow := callerNarrowingSatisfierFilter(principal, request, deps, workItemScope); narrow != nil {
		return narrow
	}
	return teamNarrowingSatisfierFilter(principal, request, deps)
}

// callerCensusRepositories is the caller's own requested repository slugs when
// callerNarrowingApplies, nil otherwise. The filter is what the caller asked
// for inside what it may see: a restricted caller's census carries the grant
// as well, as its own filter (CHAOS-12452).
func callerCensusRepositories(principal storage.Principal, request contextfabric.InvestigationRequest, deps ResolveDeps) []string {
	if !callerNarrowingApplies(principal, request, deps) {
		return nil
	}
	return append([]string(nil), request.RequestedScope.RepositorySlugs...)
}

// callerNarrowingSatisfierFilter returns the satisfier narrowing for a call
// that narrows by repository (callerNarrowingApplies), and nil otherwise.
// AuthorizedAttributes reads both the principal's grant and the request.
//
// A work item is inside the narrowing when the scope's keyed link read admits
// it and its node passes AuthorizedThroughLink; every other kind when its node
// passes AuthorizedAttributes. A work item with no read is undecided.
func callerNarrowingSatisfierFilter(principal storage.Principal, request contextfabric.InvestigationRequest, deps ResolveDeps, workItemScope *linkScope) SatisfierNarrower {
	if !callerNarrowingApplies(principal, request, deps) {
		return nil
	}
	return func(ctx context.Context, kind CensusKind, canonicalIDs []string) ([]string, bool) {
		var linked map[string]string
		if kind == contextfabric.SubjectWorkItem {
			members, err := workItemScope.linked(ctx, canonicalIDs)
			if err != nil {
				return nil, false
			}
			linked = members
		}
		kept := make([]string, 0, len(canonicalIDs))
		for _, id := range canonicalIDs {
			node, exists, err := deps.ExactHint(ctx, contextfabric.SubjectRef{Kind: kind, CanonicalID: id})
			if err != nil {
				return nil, false
			}
			if !exists {
				return nil, false
			}
			admitted := AuthorizedAttributes(principal, request.RequestedScope, node.Attributes)
			if kind == contextfabric.SubjectWorkItem {
				_, walked := linked[id]
				admitted = walked && AuthorizedThroughLink(principal, request.RequestedScope, node.Attributes)
			}
			if admitted {
				kept = append(kept, id)
			}
		}
		return kept, true
	}
}
