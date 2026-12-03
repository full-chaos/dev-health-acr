package contextfabric

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// SynthesisInputBoundOutcome is the closed vocabulary of how bounding the
// facts handed to answer synthesis ended.
type SynthesisInputBoundOutcome string

const (
	// SynthesisInputBoundFitted: the model input fit after the facts were
	// bounded, and the model call was placed with the bounded set.
	SynthesisInputBoundFitted SynthesisInputBoundOutcome = "fitted"
	// SynthesisInputBoundExhausted: the model input still exceeded the bound
	// when no further fact could be removed or the pass limit was reached.
	// The investigation ends with ErrModelInputTooLarge.
	SynthesisInputBoundExhausted SynthesisInputBoundOutcome = "exhausted"
	// SynthesisInputBoundShareExceeded: the smallest input is above its
	// preferred share of the caller's budget and was served whole because the
	// input, its envelope and the answer floor fit the budget.
	SynthesisInputBoundShareExceeded SynthesisInputBoundOutcome = "share_exceeded"
	// SynthesisInputBoundWithin: the model input fit the bound whole. The
	// event carries the input's size and the bound, so growth shows before
	// the cap is reached.
	SynthesisInputBoundWithin SynthesisInputBoundOutcome = "within"
)

// SynthesisInputBoundEvent reports one bounding decision. Counts and a closed
// outcome only.
type SynthesisInputBoundEvent struct {
	Outcome SynthesisInputBoundOutcome
	// Passes is how many times the fact set was reduced.
	Passes int
	// InputBytes is the encoded size of the unbounded input; MaxInputBytes is
	// the runtime's bound.
	InputBytes    int
	MaxInputBytes int
	FactsRead     int
	FactsGiven    int
	KindsRead     int
	KindsGiven    int
	KindsBounded  int
	// Selection is "relevance" when, on any pass, the ranking kept a fact a
	// read-order cut would not have, and "position" otherwise.
	Selection SynthesisInputSelection
}

const (
	// maxSynthesisInputBoundPasses bounds the reduce-and-measure loop. A pass
	// costs one encode and no model call.
	maxSynthesisInputBoundPasses = 6
	// synthesisInputFillPercent is the share of the bound a reduction aims
	// for, so a pass that lands near the bound does not need a second one.
	synthesisInputFillPercent = 90
)

// boundSynthesisFacts reduces a fact set that made the model input overflow.
//
// Every kind keeps the same share of its facts, the share the overflow calls
// for, and at least one: no kind is removed. Within a kind the facts that
// stay are the most relevant to the question (see factRelevance); facts the
// ranking cannot tell apart keep their read order, so an input with nothing
// to rank on is bounded exactly as it was by position. A fact about a
// committed subject always stays.
//
// The second result is false when nothing could be removed. The third names
// how the facts that stayed were chosen.
func boundSynthesisFacts(facts []CanonicalFact, ranking factRanking, overflow *ModelInputOverflow) ([]CanonicalFact, bool, SynthesisInputSelection) {
	if overflow == nil || overflow.Bytes <= 0 || overflow.MaxBytes <= 0 {
		return facts, false, SynthesisInputSelectionPosition
	}
	type subjectKey struct {
		kind SubjectKind
		id   string
	}
	protected := make(map[subjectKey]struct{}, len(ranking.committed))
	for _, subject := range ranking.committed {
		protected[subjectKey{subject.Kind, subject.CanonicalID}] = struct{}{}
	}
	quota := factCountsByKind(facts)
	for kind, count := range quota {
		keep := int(int64(count) * int64(overflow.MaxBytes) * synthesisInputFillPercent / (int64(overflow.Bytes) * 100))
		if keep < 1 {
			keep = 1
		}
		quota[kind] = keep
	}
	for _, fact := range facts {
		if _, ok := protected[subjectKey{fact.Subject.Kind, fact.Subject.CanonicalID}]; ok {
			quota[fact.Kind]--
		}
	}
	scores := make([]factRelevance, len(facts))
	byKind := make(map[FactKind][]int)
	for index, fact := range facts {
		scores[index] = ranking.score(fact)
		if _, ok := protected[subjectKey{fact.Subject.Kind, fact.Subject.CanonicalID}]; !ok {
			byKind[fact.Kind] = append(byKind[fact.Kind], index)
		}
	}
	selection := SynthesisInputSelectionPosition
	keep := make([]bool, len(facts))
	for index, fact := range facts {
		if _, ok := protected[subjectKey{fact.Subject.Kind, fact.Subject.CanonicalID}]; ok {
			keep[index] = true
		}
	}
	for kind, indexes := range byKind {
		ordered := append([]int(nil), indexes...)
		sort.SliceStable(ordered, func(i, j int) bool { return scores[ordered[i]].before(scores[ordered[j]]) })
		limit := quota[kind]
		if limit > len(indexes) {
			limit = len(indexes)
		}
		if limit < 0 {
			limit = 0
		}
		positional := make(map[int]struct{}, limit)
		for _, index := range indexes[:limit] {
			positional[index] = struct{}{}
		}
		for _, index := range ordered[:limit] {
			keep[index] = true
			if _, ok := positional[index]; !ok {
				selection = SynthesisInputSelectionRelevance
			}
		}
	}
	bounded := make([]CanonicalFact, 0, len(facts))
	for index, fact := range facts {
		if keep[index] {
			bounded = append(bounded, fact)
		}
	}
	return bounded, len(bounded) < len(facts), selection
}

// SynthesisInputSelection names how the facts that stayed in a bounded input
// were chosen.
type SynthesisInputSelection string

const (
	// SynthesisInputSelectionRelevance: the ranking changed the order inside
	// at least one kind, so the cut kept facts a read-order cut would not have.
	SynthesisInputSelectionRelevance SynthesisInputSelection = "relevance"
	// SynthesisInputSelectionPosition: the ranking left every kind in read
	// order, so the cut kept the first facts read.
	SynthesisInputSelectionPosition SynthesisInputSelection = "position"
)

// factRanking carries what the question says about which facts matter.
type factRanking struct {
	committed    []SubjectRef
	requirements []FactRequirement
	// windowStart and windowEnd bound the question window; both nil means the
	// question has no window to rank against.
	windowStart, windowEnd *time.Time
}

func newFactRanking(input SynthesisInput) factRanking {
	ranking := factRanking{committed: input.Graph.Resolution.Committed, requirements: input.Interpretation.FactRequirements}
	start, end := input.Interpretation.TimeContext.Start, input.Interpretation.TimeContext.End
	if window := input.EvidenceWindow; window != nil && window.Start != nil && window.End != nil {
		start, end = window.Start, window.End
	}
	if start != nil && end != nil && !end.Before(*start) {
		ranking.windowStart, ranking.windowEnd = start, end
	}
	return ranking
}

// factRelevance is a fact's rank, compared field by field in the order the
// fields are declared.
type factRelevance struct {
	committed bool
	required  bool
	// overlap: 3 inside the window, 2 partly inside or of unknown period, 0 outside.
	overlap  int
	observed time.Time
}

func (a factRelevance) before(b factRelevance) bool {
	if a.committed != b.committed {
		return a.committed
	}
	if a.required != b.required {
		return a.required
	}
	if a.overlap != b.overlap {
		return a.overlap > b.overlap
	}
	return a.observed.After(b.observed)
}

func (r factRanking) score(fact CanonicalFact) factRelevance {
	var score factRelevance
	for _, subject := range r.committed {
		if sameSubject(subject, fact.Subject) {
			score.committed = true
			break
		}
	}
	for _, requirement := range r.requirements {
		if requirement.Kind != fact.Kind {
			continue
		}
		if len(requirement.Subjects) == 0 {
			score.required = true
			break
		}
		for _, subject := range requirement.Subjects {
			if sameSubject(subject, fact.Subject) {
				score.required = true
			}
		}
	}
	score.overlap = r.overlap(fact)
	if fact.ObservedAt != nil {
		score.observed = *fact.ObservedAt
	}
	return score
}

// Window-overlap ranks, highest first. A fact with no period (a snapshot) is
// neither inside nor outside the window, so overlapUnknown is pinned equal to
// overlapPartial: demoting it would change which facts survive the bound for
// "now" questions and needs an owner ruling.
const (
	overlapOutside = 0
	overlapPartial = 2
	overlapUnknown = overlapPartial
	overlapWithin  = 3
)

// overlap places the fact's own period against the question window.
func (r factRanking) overlap(fact CanonicalFact) int {
	if r.windowStart == nil {
		return overlapOutside
	}
	from, to, ok := factPeriod(fact)
	if !ok {
		return overlapUnknown
	}
	switch {
	case to.Before(*r.windowStart) || from.After(*r.windowEnd):
		return overlapOutside
	case !from.Before(*r.windowStart) && !to.After(*r.windowEnd):
		return overlapWithin
	default:
		return overlapPartial
	}
}

func sameSubject(a, b SubjectRef) bool {
	return a.Kind == b.Kind && a.CanonicalID == b.CanonicalID
}

// factPeriod reads a fact's own time, in order: its window_start/window_end
// pair, its event time, the span of the days in its time_series tables, then
// completed_at. A fact with none of these (a point-in-time snapshot, an
// entity listing, a membership or identity fact) has no period and ranks
// overlapUnknown.
func factPeriod(fact CanonicalFact) (time.Time, time.Time, bool) {
	start, end := factTimeField(fact, "window_start"), factTimeField(fact, "window_end")
	if start != nil && end != nil {
		return *start, *end, true
	}
	if fact.EventAt != nil {
		return *fact.EventAt, *fact.EventAt, true
	}
	if from, to, ok := timeSeriesSpan(fact); ok {
		return from, to, true
	}
	if at := factTimeField(fact, "completed_at"); at != nil {
		return *at, *at, true
	}
	return time.Time{}, time.Time{}, false
}

func timeSeriesSpan(fact CanonicalFact) (time.Time, time.Time, bool) {
	var from, to time.Time
	found := false
	for _, value := range fact.Fields {
		if value.Table == nil || value.Table.Shape != FactTableTimeSeries || len(value.Table.Key) != 1 {
			continue
		}
		for _, row := range value.Rows {
			cell := row.Fields[value.Table.Key[0]]
			if cell.String == nil {
				continue
			}
			at, ok := parseFactInstant(*cell.String)
			if !ok {
				continue
			}
			if !found || at.Before(from) {
				from = at
			}
			if !found || at.After(to) {
				to = at
			}
			found = true
		}
	}
	return from, to, found
}

func parseFactInstant(value string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func factTimeField(fact CanonicalFact, name string) *time.Time {
	value, ok := fact.Fields[name]
	if !ok || value.String == nil {
		return nil
	}
	if parsed, ok := parseFactInstant(*value.String); ok {
		return &parsed
	}
	return nil
}

func factCountsByKind(facts []CanonicalFact) map[FactKind]int {
	counts := make(map[FactKind]int)
	for _, fact := range facts {
		counts[fact.Kind]++
	}
	return counts
}

// synthesisInputBoundSource is the coverage source a bounded-input detail is
// filed under: the synthesis step, not a read.
const synthesisInputBoundSource = "context-fabric:synthesis"

// synthesisInputBound is the disclosure of one bounded synthesis input: the
// structured per-kind form of "given N of M facts read". It is nil when the
// input was not bounded. newSynthesisInputBound is its one producer.
type synthesisInputBound struct {
	Details []CoverageDetail
}

// newSynthesisInputBound builds one detail per fact kind read: Declared is the
// facts read of the kind, Served the facts of the kind synthesis was given.
// Kinds come in sorted order, so the details are deterministic.
func newSynthesisInputBound(read, given []CanonicalFact) *synthesisInputBound {
	readCounts, givenCounts := factCountsByKind(read), factCountsByKind(given)
	kinds := make([]string, 0, len(readCounts))
	for kind := range readCounts {
		kinds = append(kinds, string(kind))
	}
	sort.Strings(kinds)
	details := make([]CoverageDetail, 0, len(kinds))
	for _, name := range kinds {
		kind := FactKind(name)
		declared, served := readCounts[kind], givenCounts[kind]
		detail := CoverageDetail{
			Source: synthesisInputBoundSource, Code: contractsv1.ContextFabricCoverageDetailSynthesisInputBounded,
			FactKind: kind, Declared: &declared, Served: &served,
			Raw: string(contractsv1.ContextFabricCoverageDetailSynthesisInputBounded) + ":" + name,
		}
		detail.Label = contractsv1.ComposeCoverageDetailLabel(detail)
		details = append(details, detail)
	}
	return &synthesisInputBound{Details: details}
}

// appendServerCoverageDetails files the server-authored synthesis details
// (bounded input, model failure) after the coverage the model was shown, so no id the model saw moves and the model can
// neither phrase a row it never saw nor count it in the phrasing totals. It
// files nothing when the details already carried do not pair with
// degraded_reasons (a fail-open drop): a write would be refused. It reports
// whether the details were filed.
func appendServerCoverageDetails(result *InvestigationResult, added []CoverageDetail, orgID string) bool {
	if len(added) == 0 {
		return true
	}
	degrading := 0
	for _, detail := range result.Coverage.Details {
		if detail.Degrading {
			degrading++
		}
	}
	if degrading != len(result.Coverage.DegradedReasons) {
		slog.Default().Warn("context_fabric: synthesis coverage details not filed, coverage details do not pair with degraded_reasons",
			"org_id", SanitizeLogAttr(orgID), "degrading_details", degrading, "degraded_reasons", len(result.Coverage.DegradedReasons))
		return false
	}
	details := slices.Clone(result.Coverage.Details)
	for _, detail := range added {
		detail.DetailID = fmt.Sprintf("cov-%02d", len(details)+1)
		details = append(details, detail)
	}
	result.Coverage.Details = details
	return true
}

// synthesisInputBoundOf recovers the disclosure from an answer that already
// carries it, for a degraded answer composed after the call that bounded.
func synthesisInputBoundOf(result InvestigationResult) *synthesisInputBound {
	if !slices.Contains(result.Limitations, contractsv1.ContextFabricSynthesisInputBoundedLimitation) {
		return nil
	}
	bound := &synthesisInputBound{}
	for _, detail := range result.Coverage.Details {
		if detail.Code == contractsv1.ContextFabricCoverageDetailSynthesisInputBounded {
			bound.Details = append(bound.Details, detail)
		}
	}
	return bound
}

// synthesizeWithinInputBound places the synthesis call and, when the runtime
// answers that its input does not fit, reduces the facts and places it again.
// It returns the input the model was given and whether that input was bounded.
func (r RuntimeAnswerSynthesizer) synthesizeWithinInputBound(ctx context.Context, principal storage.Principal, input SynthesisInput) (SynthesisInput, SynthesisDraft, ModelExecutionReceipt, *synthesisInputBound, error) {
	given := input
	var event SynthesisInputBoundEvent
	ranking := newFactRanking(input)
	for {
		draft, receipt, err := r.Runtime.SynthesizeAnswer(ctx, principal, given)
		var overflow *ModelInputOverflow
		if !errors.As(err, &overflow) {
			if event.Passes > 0 {
				event.Outcome = SynthesisInputBoundFitted
				r.recordSynthesisInputBound(ctx, principal, event, input, given)
			}
			if event.Passes > 0 {
				return given, draft, receipt, newSynthesisInputBound(input.Facts.Facts, given.Facts.Facts), err
			}
			if err == nil && receipt.SynthesisInputMaxBytes > 0 {
				event.Outcome = SynthesisInputBoundWithin
				event.InputBytes, event.MaxInputBytes = receipt.SynthesisInputBytes, receipt.SynthesisInputMaxBytes
				r.recordSynthesisInputBound(ctx, principal, event, input, given)
			}
			return given, draft, receipt, nil, err
		}
		if event.Passes == 0 {
			event.InputBytes, event.MaxInputBytes = overflow.Bytes, overflow.MaxBytes
		}
		bounded, reduced, selection := boundSynthesisFacts(given.Facts.Facts, ranking, overflow)
		if selection == SynthesisInputSelectionRelevance || event.Selection == "" {
			event.Selection = selection
		}
		if !reduced || event.Passes == maxSynthesisInputBoundPasses {
			event.Outcome = SynthesisInputBoundExhausted
			r.recordSynthesisInputBound(ctx, principal, event, input, given)
			return given, draft, receipt, nil, err
		}
		event.Passes++
		given.Facts.Facts = bounded
	}
}

func (r RuntimeAnswerSynthesizer) recordSynthesisInputBound(ctx context.Context, principal storage.Principal, event SynthesisInputBoundEvent, read, given SynthesisInput) {
	if r.Telemetry == nil {
		return
	}
	readCounts, givenCounts := factCountsByKind(read.Facts.Facts), factCountsByKind(given.Facts.Facts)
	event.FactsRead, event.FactsGiven = len(read.Facts.Facts), len(given.Facts.Facts)
	event.KindsRead, event.KindsGiven = len(readCounts), len(givenCounts)
	for kind, count := range readCounts {
		if givenCounts[kind] < count {
			event.KindsBounded++
		}
	}
	r.Telemetry.RecordSynthesisInputBound(ctx, principal, event)
}
