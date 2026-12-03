// Package memoryinvestigation is the in-memory test/dev twin of
// contextfabric.InvestigationResultStore (mirrors internal/storage's
// memory-vs-postgres split, internal/storage/AGENTS.md). It enforces the
// same org-scoping and immutability semantics as
// internal/contextfabric/pginvestigation.Store so behavior cannot silently
// drift between the two implementations.
package memoryinvestigation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// ErrNotFound identifies a Get that found no row for the requested
// (org_id, result_id). It fires identically whether result_id is genuinely
// unknown or belongs to a different organization, matching
// pginvestigation.ErrNotFound's non-enumerating-404 behavior.
//
// It wraps contextfabric.ErrInvestigationResultNotFound (CHAOS-3746) for
// the same reason pginvestigation.ErrNotFound does: a caller holding the
// interface classifies not-found through the port, not through an
// adapter. errors.Is against either sentinel still matches.
var ErrNotFound = fmt.Errorf("memoryinvestigation: investigation result not found: %w", contextfabric.ErrInvestigationResultNotFound)

// entry holds an immutable, already-serialized snapshot. Storing the JSON
// form (rather than the Go struct) keeps Save's idempotent-replay
// comparison and Get's defensive copy on the same simple code path: encode
// once, decode fresh on every read.
type entry struct {
	orgID   string
	payload []byte
	// parentResultID mirrors pginvestigation's own parent_result_id column
	// (migration 0037). This store implements no answer reuse and therefore
	// drops every reuse dimension, but ancestry is NOT a reuse dimension --
	// it is what makes a conversation walkable backwards, and the carry
	// resolvers read it through Get on whichever store is configured. A
	// store that dropped it would silently support only receipt-linked
	// chains, which is the exact gap the chain-identity field exists to
	// close.
	parentResultID string
	// grantDigest mirrors pginvestigation's grant_digest column (CHAOS-7145).
	grantDigest string
	// semanticState is the snapshot's CANONICAL ENCODING, nil for an absence
	// -- separate bytes, never an aliased pointer, so a caller that mutates
	// the snapshot it saved or received cannot reach into this store. Get
	// decodes it fresh, through the same codec PostgreSQL rows are read with.
	semanticState []byte
	// owner mirrors pginvestigation's submission_owner_* columns
	// (CHAOS-11912): set when this Save completed a submission.
	owner *contextfabric.SubmissionOwner
	// commitGateVersion mirrors pginvestigation's commit_gate_version column
	// (CHAOS-4090): the gate version wired at save time, "" when none.
	commitGateVersion string
}

// structureSupersessionClaimKey is the in-memory twin of
// pginvestigation's own (org_id, prior_result_id, member) primary key --
// see structureSupersessionClaims' doc comment for which
// ContextFabricConfirmedStructureEntry rows mint one.
type structureSupersessionClaimKey struct {
	orgID         string
	priorResultID string
	member        contractsv1.ContextFabricStructureNeedKind
}

// Store is a mutex-protected, map-backed contextfabric.InvestigationResultStore.
type Store struct {
	mu      sync.Mutex
	results map[string]entry
	// claims mirrors pginvestigation's acr.context_fabric_structure_
	// supersession_claims table (CHAOS-3927 P4): Save writes an entry here,
	// under the SAME mu.Lock() critical section as the result insert, for
	// every redeemed ConfirmedStructure member -- the mutex is this store's
	// entire transaction mechanism, so a claim and its owning result are
	// exactly as atomic here as they are in Postgres's own single
	// transaction.
	claims map[structureSupersessionClaimKey]string // -> claimed_by_result_id
	// submissions mirrors acr.context_fabric_investigation_submissions
	// (CHAOS-11912), and reserved its (org_id, reserved_result_id) unique
	// index. Both are guarded by mu, the store's transaction: a Save that
	// completes a submission writes the result and the record together.
	submissions map[contextfabric.SubmissionKey]contextfabric.SubmissionRecord
	reserved    map[reservedResultKey]contextfabric.SubmissionKey
	// usage mirrors acr.context_fabric_usage_monthly (CHAOS-11914): written
	// under mu with the record it admits; nothing removes an entry.
	usage map[usageKey]int64
	// threads mirrors acr.context_fabric_threads (CHAOS-11948): written
	// under mu by AdmitSubmission with the turn it admits, and by
	// CloseThread.
	threads map[threadRowKey]contextfabric.ThreadRecord
	// runEvents mirrors acr.context_fabric_investigation_run_events
	// (CHAOS-11949), rows in seq order, guarded by mu. A run's rows go with
	// its submission record.
	runEvents map[contextfabric.RunKey][]contextfabric.RunEvent
	// feedback mirrors acr.context_fabric_result_feedback (CHAOS-11950):
	// one entry per result id, written under mu by SetResultFeedback.
	feedback map[string]contextfabric.ResultFeedback
	// now stamps the updated_at a Save's completion writes; the submission
	// methods take the caller's clock.
	now func() time.Time
	// unthreadedRetention is CHAOS-11952's read rule for a record with no
	// thread (WithUnthreadedRecordRetention); off by default.
	unthreadedRetention bool
}

// reservedResultKey is the (org_id, reserved_result_id) unique index.
type reservedResultKey struct {
	orgID    string
	resultID string
}

// NewStore returns an empty Store.
func NewStore() *Store {
	return &Store{
		results: make(map[string]entry), claims: make(map[structureSupersessionClaimKey]string),
		submissions: make(map[contextfabric.SubmissionKey]contextfabric.SubmissionRecord),
		reserved:    make(map[reservedResultKey]contextfabric.SubmissionKey),
		usage:       make(map[usageKey]int64),
		threads:     make(map[threadRowKey]contextfabric.ThreadRecord),
		runEvents:   make(map[contextfabric.RunKey][]contextfabric.RunEvent),
		feedback:    make(map[string]contextfabric.ResultFeedback),
		now:         time.Now,
	}
}

// WithUnthreadedRecordRetention turns on CHAOS-11952's read rule for a
// record with no thread (the pginvestigation option of the same name) and
// returns the store.
func (s *Store) WithUnthreadedRecordRetention(enabled bool) *Store {
	s.unthreadedRetention = enabled
	return s
}

// NewStoreWithClock is NewStore whose Save stamps completions with now.
func NewStoreWithClock(now func() time.Time) *Store {
	store := NewStore()
	if now != nil {
		store.now = now
	}
	return store
}

// Save persists an immutable InvestigationResult snapshot. It never
// overwrites an existing entry: an identical replay under the same
// result_id succeeds idempotently, a divergent one errors.
//
// reuseSnapshot, reuseEpoch, the CHAOS-3833 retrieval identity, the
// CHAOS-3862 prompt versions, the CHAOS-3862 round-2 version authorities,
// and the CHAOS-3898 graph epoch are accepted to satisfy
// contextfabric.InvestigationResultStore but otherwise ignored: this
// test/dev store does not implement CHAOS-3782 answer reuse
// (contextfabric.AnswerReuseGate), so there is no reuse-key bookkeeping to
// populate; Get correspondingly always returns a nil GraphEpoch on its
// StoredInvestigationResult carrier.
func (s *Store) Save(ctx context.Context, principal storage.Principal, result contextfabric.InvestigationResult, reuseSnapshot contextfabric.SourceWatermarkSnapshot, reuseEpoch contextfabric.RebuildEpoch, timeAxisKey string, _ contextfabric.ReuseRetrievalIdentity, _ contextfabric.ReusePromptVersions, versionAuthorities contextfabric.ReuseVersionAuthorities, _ int64, parentResultID string, semantic contextfabric.SemanticStateWrite) error {
	if s == nil {
		return errors.New("memoryinvestigation: store is not configured")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := strings.TrimSpace(principal.OrgID)
	resultID := strings.TrimSpace(result.ResultID)
	if orgID == "" || resultID == "" {
		return errors.New("memoryinvestigation: organization and result id are required")
	}
	// M2 (Codex adversarial review, CHAOS-3755): reject a semantically
	// invalid result before it is ever persisted -- an immutable row that
	// fails the same contract the public API enforces on every returned
	// result can never be corrected later.
	// The SAME rule PostgreSQL enforces via CHECK constraints, applied here so
	// the two adapters cannot disagree. This store used to accept a
	// self-parent and any length, so an id that failed only in production
	// round-tripped cleanly in tests and dev.
	if err := contextfabric.ValidateStoredParentResultID(resultID, parentResultID); err != nil {
		return fmt.Errorf("memoryinvestigation: %w", err)
	}
	if err := contextfabric.ValidateResult(result); err != nil {
		return fmt.Errorf("memoryinvestigation: invalid investigation result: %w", err)
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("memoryinvestigation: marshal investigation result: %w", err)
	}
	// The SAME codec, bounds and refusal PostgreSQL's adapter applies.
	semanticColumn, err := semantic.EncodedColumn()
	if err != nil {
		return fmt.Errorf("memoryinvestigation: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, found := s.results[resultID]; found {
		// P2 (Codex delta review, CHAOS-3755): the EXISTING stored row may
		// have reached storage some other way (see the matching comment
		// in Get) and could carry an explicit null where the schema only
		// ever allows an omitted or real-array value. Reject that before
		// trusting it as a valid idempotent-replay target.
		if err := rejectExplicitNullDegradedReasons(existing.payload); err != nil {
			return fmt.Errorf("memoryinvestigation: stored investigation result %q is invalid: %w", resultID, err)
		}
		// M1 (Codex adversarial review, CHAOS-3755): the conflict check
		// is org-scoped FIRST, independent of content equality.
		// InvestigationResult carries no organization discriminator of
		// its own, so a byte-identical replay from a DIFFERENT org would
		// otherwise pass the content-equality check below and be treated
		// as a successful idempotent replay, while the row still belongs
		// to whichever org wrote it first.
		if existing.orgID != orgID {
			return fmt.Errorf("memoryinvestigation: investigation result %q already exists under a different organization", resultID)
		}
		if !bytes.Equal(existing.payload, payload) {
			return fmt.Errorf("memoryinvestigation: investigation result %q already exists with different content", resultID)
		}
		// AND THE SEMANTIC SNAPSHOT, presence included -- the rule
		// PostgreSQL's replay applies, through the same decode-and-compare.
		storedState, status := contextfabric.DecodeSemanticState(existing.semanticState)
		switch {
		case status != contextfabric.SemanticStateReadAvailable && status != contextfabric.SemanticStateReadAbsent:
			return fmt.Errorf("memoryinvestigation: investigation result %q: %w: stored semantic state is %s", resultID, contextfabric.ErrSemanticStateReplayConflict, status)
		case !contextfabric.SemanticStatesEqual(storedState, semantic.State):
			return fmt.Errorf("memoryinvestigation: investigation result %q: %w: identical payload, different semantic state (stored %s, incoming present=%v)", resultID, contextfabric.ErrSemanticStateReplayConflict, status, semantic.State != nil)
		}
		// CHAOS-3927 P4: a genuine idempotent replay of an ALREADY stored
		// result. Its claims (if any) were already recorded by the original
		// Save call inside this SAME critical section (a losing Save never
		// reaches this far -- see the fresh-insert branch below), so there is
		// nothing left to claim.
		return nil
	}

	// CHAOS-11952 (design §6 T2): a reserved save whose record is gone (the
	// retention job removed it) is refused before anything is written, the
	// rule pginvestigation's insert holds in its own statement.
	if contextfabric.IsReservedSave(ctx, resultID) && !s.reservationHeldLocked(principal, orgID, resultID) {
		return contextfabric.ErrReservationGone
	}

	// CHAOS-3927 P4 (design brief §2.1): every ConfirmedStructure entry
	// that redeemed a receipt (Disposition=applied, Source=receipt) must
	// win its own (org, prior_result_id, member) claim before this result
	// is considered saved -- ATOMICALLY with the result insert below, which
	// this store's single mu.Lock() critical section already guarantees
	// (mirrors pginvestigation.Store.Save's own transaction). A claim
	// already held by an EARLIER result (this store never lets a claim
	// outlive its owning result, since both are written together) means a
	// newer result already superseded this one's redemption -- report the
	// SAME typed conflict pginvestigation reports, and write NEITHER the
	// result NOR any of this call's own claims (no partial application).
	claims := structureSupersessionClaims(result)
	var conflicted []contractsv1.ContextFabricStructureNeedKind
	for _, claim := range claims {
		key := structureSupersessionClaimKey{orgID: orgID, priorResultID: claim.priorResultID, member: claim.member}
		if _, held := s.claims[key]; held {
			conflicted = append(conflicted, claim.member)
		}
	}
	if len(conflicted) > 0 {
		return &contextfabric.ErrStructureOfferSuperseded{Members: conflicted}
	}
	for _, claim := range claims {
		key := structureSupersessionClaimKey{orgID: orgID, priorResultID: claim.priorResultID, member: claim.member}
		s.claims[key] = resultID
	}
	// CHAOS-11912: the atomic completion pginvestigation's Save transaction
	// makes, under the same lock as the result insert.
	owner := s.completeSubmissionLocked(principal, orgID, resultID)
	s.results[resultID] = entry{orgID: orgID, payload: payload, parentResultID: strings.TrimSpace(parentResultID), grantDigest: contextfabric.StoredResultGrantDigest(principal), semanticState: semanticColumn, owner: owner, commitGateVersion: versionAuthorities.CommitGateVersion}
	return nil
}

// structureSupersessionClaim is the in-memory twin of pginvestigation's
// own claim row shape -- see that package's structureSupersessionClaims
// for the identical extraction rule this mirrors (kept as a SEPARATE
// implementation per package, matching every other Save-time rule this
// store already duplicates rather than shares, so the two stores' behavior
// is proved equal by the paritytest table rather than by construction).
type structureSupersessionClaim struct {
	priorResultID string
	member        contractsv1.ContextFabricStructureNeedKind
}

func structureSupersessionClaims(result contextfabric.InvestigationResult) []structureSupersessionClaim {
	if !contextfabric.RedeemsStructureOffers(result) {
		return nil
	}
	var claims []structureSupersessionClaim
	for _, e := range result.ConfirmedStructure {
		if e.Disposition != contractsv1.ContextFabricStructureDispositionApplied {
			continue
		}
		if e.Source != contractsv1.ContextFabricStructureSourceReceipt {
			continue
		}
		priorResultID := strings.TrimSpace(e.PriorResultID)
		if priorResultID == "" {
			continue
		}
		claims = append(claims, structureSupersessionClaim{priorResultID: priorResultID, member: e.Member})
	}
	return claims
}

// IsStructureSuperseded implements contextfabric.StructureSupersessionChecker,
// mirroring pginvestigation.Store's own implementation: true the moment a
// claim exists for (orgID, priorResultID, member), regardless of which
// result holds it -- see that method's own doc comment for why mere
// existence is sufficient proof.
func (s *Store) IsStructureSuperseded(_ context.Context, orgID, priorResultID string, member contractsv1.ContextFabricStructureNeedKind) (bool, error) {
	if s == nil {
		return false, errors.New("memoryinvestigation: store is not configured")
	}
	orgID = strings.TrimSpace(orgID)
	priorResultID = strings.TrimSpace(priorResultID)
	if orgID == "" || priorResultID == "" {
		return false, errors.New("memoryinvestigation: organization and prior result id are required")
	}
	s.mu.Lock()
	_, held := s.claims[structureSupersessionClaimKey{orgID: orgID, priorResultID: priorResultID, member: member}]
	s.mu.Unlock()
	return held, nil
}

// Get returns the InvestigationResult for resultID, scoped to
// principal.OrgID. A result stored under a different organization is
// reported identically to an unknown result_id (ErrNotFound); this
// package never allows result_id alone to satisfy a lookup.
func (s *Store) Get(ctx context.Context, principal storage.Principal, resultID string) (contextfabric.StoredInvestigationResult, error) {
	if s == nil {
		return contextfabric.StoredInvestigationResult{}, errors.New("memoryinvestigation: store is not configured")
	}
	if err := ctx.Err(); err != nil {
		return contextfabric.StoredInvestigationResult{}, err
	}
	orgID := strings.TrimSpace(principal.OrgID)
	resultID = strings.TrimSpace(resultID)
	if orgID == "" || resultID == "" {
		return contextfabric.StoredInvestigationResult{}, ErrNotFound
	}

	s.mu.Lock()
	stored, found := s.results[resultID]
	// CHAOS-11948 (design §6 T6): a result only closed threads' turns name
	// is not served on any read.
	hidden := found && stored.orgID == orgID && s.hiddenByClosedThreadLocked(orgID, resultID, s.now())
	s.mu.Unlock()
	if !found || stored.orgID != orgID || hidden {
		return contextfabric.StoredInvestigationResult{}, ErrNotFound
	}

	// P2 (Codex delta review, CHAOS-3755): an explicit `"degraded_reasons":
	// null` collapses to the identical Go nil slice an OMITTED field would
	// decode to, so Validate()'s relaxed nil-check (correct for the
	// omitted case) cannot tell them apart after decoding into the
	// struct. The JSON Schema only allows degraded_reasons to be an array
	// WHEN PRESENT -- never null -- so this must be caught on the raw
	// bytes, before or independent of the struct decode.
	if err := rejectExplicitNullDegradedReasons(stored.payload); err != nil {
		return contextfabric.StoredInvestigationResult{}, fmt.Errorf("memoryinvestigation: stored investigation result is invalid: %w", err)
	}
	var result contextfabric.InvestigationResult
	if err := json.Unmarshal(stored.payload, &result); err != nil {
		return contextfabric.StoredInvestigationResult{}, fmt.Errorf("memoryinvestigation: decode investigation result: %w", err)
	}
	// M2 (Codex adversarial review, CHAOS-3755): validate on read too, not
	// just on write. Save already rejects an invalid result before it is
	// stored, but Get defends independently against any row that reached
	// storage some other way (e.g. written directly, or by a future/older
	// binary with different validation) -- a caller must never receive a
	// result this package cannot vouch for.
	if err := contextfabric.ValidateStoredResult(result); err != nil {
		return contextfabric.StoredInvestigationResult{}, fmt.Errorf("memoryinvestigation: stored investigation result is invalid: %w", err)
	}
	// CHAOS-3898 §2.4: this store never persists a graph epoch (it does not
	// implement answer reuse at all), so GraphEpoch is always nil -- every
	// consumer (starting with the §2.2 ingress taint gate) must already
	// treat that as "cannot prove", never a silent pass.
	semanticState, semanticStatus := contextfabric.DecodeSemanticState(stored.semanticState)
	var owner *contextfabric.SubmissionOwner
	if stored.owner != nil {
		copied := *stored.owner
		owner = &copied
	}
	return contextfabric.StoredInvestigationResult{Result: result, ParentResultID: stored.parentResultID, GrantDigest: stored.grantDigest, SubmissionOwner: owner, SemanticState: semanticState, SemanticStateRead: semanticStatus, CommitGateVersion: stored.commitGateVersion}, nil
}

// ResultIDsCitingEvidence implements contextfabric.CitedEvidenceLookup: the
// ids of the organization's stored results whose evidence-ref closure holds
// evidenceRefID, newest generated_at first (result_id breaks ties).
func (s *Store) ResultIDsCitingEvidence(ctx context.Context, principal storage.Principal, evidenceRefID string, offset, limit int) ([]string, error) {
	if s == nil {
		return nil, errors.New("memoryinvestigation: store is not configured")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	orgID := strings.TrimSpace(principal.OrgID)
	if orgID == "" || evidenceRefID == "" || limit <= 0 || offset < 0 {
		return nil, nil
	}
	type citing struct {
		id        string
		generated time.Time
	}
	var found []citing
	s.mu.Lock()
	for id, stored := range s.results {
		if stored.orgID != orgID {
			continue
		}
		var result contextfabric.InvestigationResult
		if err := json.Unmarshal(stored.payload, &result); err != nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("memoryinvestigation: decode investigation result: %w", err)
		}
		if _, ok := contractsv1.ContextFabricEvidenceRefClosure(result)[evidenceRefID]; ok {
			found = append(found, citing{id: id, generated: result.GeneratedAt})
		}
	}
	s.mu.Unlock()
	sort.Slice(found, func(i, j int) bool {
		if !found[i].generated.Equal(found[j].generated) {
			return found[i].generated.After(found[j].generated)
		}
		return found[i].id > found[j].id
	})
	if offset >= len(found) {
		return nil, nil
	}
	found = found[offset:]
	if len(found) > limit {
		found = found[:limit]
	}
	ids := make([]string, len(found))
	for i, c := range found {
		ids[i] = c.id
	}
	return ids, nil
}

// rejectExplicitNullDegradedReasons reports whether payload contains a
// literal `"coverage":{"degraded_reasons":null,...}` (P2, Codex delta
// review, CHAOS-3755). coverage.degraded_reasons is `omitempty` in Go and
// not in the Coverage schema's required set, so "absent" is the only
// schema-conformant way to skip it -- explicit null is not a valid array
// and violates the schema even though, once decoded into
// ContextFabricCoverage.DegradedReasons ([]string), it is indistinguishable
// from the omitted case (both become a nil slice). This check runs on the
// raw bytes specifically because that distinction stops existing the
// moment json.Unmarshal returns.
func rejectExplicitNullDegradedReasons(payload []byte) error {
	var probe struct {
		Coverage struct {
			DegradedReasons json.RawMessage `json:"degraded_reasons"`
		} `json:"coverage"`
	}
	if err := json.Unmarshal(payload, &probe); err != nil {
		return fmt.Errorf("decode for explicit-null check: %w", err)
	}
	if bytes.Equal(bytes.TrimSpace(probe.Coverage.DegradedReasons), []byte("null")) {
		return errors.New("coverage.degraded_reasons must be omitted or an array, not explicit null")
	}
	return nil
}
