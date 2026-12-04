package v1

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// This file proves the CLOSURE property behind the CHAOS-3746 answer
// surface: Project(any valid canonical result) must always produce a
// projection that validates.
//
// Codex round 2 found three separate breaches of it. They were not related
// as code, only as property: each was a place where the projection was
// stricter than the canonical contract it copies from, so a legitimate
// result became an invalid projection -- an internal error on the MCP path
// and a schema-violating body on the API path.
//
// Fixing the instances would have left the next one. These tests fix the
// property instead: every copied bound is compared against its canonical
// source, and every narrowing must be deliberate and declared.

// copiedBound names a projection field that copies its value from a
// canonical field, and the canonical field it copies from. Paths are
// "<schema file>#<$defs path>" style, resolved by schemaBoundAt below.
type copiedBound struct {
	projection string
	canonical  string
	// narrowedBy names the projection_budget counter that declares the
	// omission when the projection deliberately holds a TIGHTER bound than
	// canonical. Empty means the projection must be at least as permissive
	// as canonical.
	//
	// A tighter bound without a narrowing step silently turns a valid
	// result into an invalid projection, which is exactly the class this
	// test closes -- so an entry here is a claim that Project actually
	// truncates the field and records the drop.
	narrowedBy string
	// why documents a deliberate narrowing. Required whenever narrowedBy
	// is set: an unexplained narrowing is indistinguishable from the bug.
	why string
}

// copiedBounds enumerates every projection field whose content is copied
// from the canonical contract. Adding a copied field without registering it
// here is caught by TestEveryProjectionStringFieldIsClassified, which
// requires every string-bearing path to be accounted for.
var copiedBounds = []copiedBound{
	{projection: "answer#properties.question", canonical: "result#properties.question"},
	{projection: "answer#properties.direct_judgment", canonical: "result#properties.direct_judgment"},
	{projection: "answer#properties.current_state", canonical: "result#properties.current_state"},
	{projection: "answer#properties.deterministic_answer", canonical: "result#properties.deterministic_answer"},
	{projection: "answer#properties.strongest_pressures", canonical: "result#properties.strongest_pressures"},
	{projection: "answer#properties.evidence_ref_ids", canonical: "result#properties.evidence_ref_ids"},
	{
		projection: "answer#properties.limitations", canonical: "result#properties.limitations",
		narrowedBy: "limitations_omitted",
		why:        "a bounded consumer reads a shortened caveat list; the drop is declared so it cannot read as a more confident answer",
	},
	{
		projection: "answer#properties.warnings", canonical: "result#properties.warnings",
		narrowedBy: "warnings_omitted",
		why:        "same as limitations",
	},
	{
		projection: "answer#properties.coverage_summary", canonical: "common#$defs.Coverage.properties.sources",
		narrowedBy: "coverage_omitted",
		why:        "coverage is an at-a-glance summary for a bounded consumer; the drop is declared",
	},
	{projection: "answer#$defs.ProjectedCohort.properties.rationale", canonical: "common#$defs.Cohort.properties.rationale"},
	{projection: "answer#$defs.ProjectedCohortMember.properties.inclusion_reasons", canonical: "common#$defs.CohortMember.properties.inclusion_reasons"},
	{projection: "answer#$defs.ProjectedCohortMember.properties.evidence_ref_ids", canonical: "common#$defs.CohortMember.properties.evidence_ref_ids"},
	{projection: "answer#$defs.ProjectedDriver.properties.title", canonical: "common#$defs.DriverJudgment.properties.title"},
	{projection: "answer#$defs.ProjectedDriver.properties.summary", canonical: "common#$defs.DriverJudgment.properties.summary"},
	{projection: "answer#$defs.ProjectedDriver.properties.qualification", canonical: "common#$defs.DriverJudgment.properties.qualification"},
	{projection: "answer#$defs.ProjectedDriver.properties.source_state_note", canonical: "common#$defs.DriverJudgment.properties.source_state_note"},
	{projection: "answer#$defs.ProjectedDriver.properties.evidence_ref_ids", canonical: "common#$defs.DriverJudgment.properties.evidence_ref_ids"},
	{projection: "answer#$defs.ProjectedDriver.properties.claimed_fact_ids", canonical: "common#$defs.DriverJudgment.properties.claimed_fact_ids"},
	{projection: "answer#$defs.ProjectedFact.properties.field", canonical: "common#$defs.ClaimedFact.properties.field"},
	// CHAOS-4347: Rows is copied through project.go unchanged, same as
	// Field/Value -- proves the two schemas' maxItems (64) stay in
	// lockstep the same way field.maxLength already does.
	{projection: "answer#$defs.ProjectedFact.properties.rows", canonical: "common#$defs.ClaimedFact.properties.rows"},
	{projection: "answer#$defs.ProjectedCoverage.properties.source", canonical: "common#$defs.SourceObservation.properties.source"},
	{projection: "answer#$defs.ProjectedCoverage.properties.reason", canonical: "common#$defs.SourceObservation.properties.reason"},
	{projection: "answer#$defs.ProjectedCandidate.properties.receipt_id", canonical: "common#$defs.SubjectCandidate.properties.receipt_id"},
	{projection: "answer#$defs.ProjectedCandidate.properties.match_reasons", canonical: "common#$defs.SubjectCandidate.properties.match_reasons"},
	{projection: "answer#$defs.ProjectedCandidate.properties.provider", canonical: "common#$defs.SubjectCandidate.properties.provider"},
	{
		projection: "answer#$defs.ProjectedClarification.properties.candidates", canonical: "common#$defs.SubjectResolution.properties.candidates",
		narrowedBy: "candidates_omitted",
		why:        "an agent chooses between a handful of options, not fifty; the drop is declared",
	},
	{projection: "answer#$defs.ProjectedClarification.properties.prompt", canonical: "common#$defs.SubjectResolution.properties.clarification_prompt"},
	{projection: "answer#properties.committed_subjects", canonical: "common#$defs.SubjectResolution.properties.committed"},
	{
		projection: "answer#properties.principal_drivers", canonical: "result#properties.drivers",
		narrowedBy: "drivers_omitted",
		why:        "the caller's budget selects the drivers that survive; every drop is declared",
	},
	{
		projection: "answer#properties.key_facts", canonical: "result#properties.claimed_facts",
		narrowedBy: "facts_omitted",
		why:        "facts follow the drivers that cite them; every drop is declared",
	},
	{
		projection: "answer#$defs.ProjectedCohort.properties.members", canonical: "common#$defs.Cohort.properties.members",
		narrowedBy: "cohort_members_omitted",
		why:        "the caller's budget bounds the cohort; every drop is declared",
	},
}

func schemaDocuments(t *testing.T) map[string]map[string]any {
	t.Helper()
	return map[string]map[string]any{
		"answer": loadSchemaDocument(t, "context_fabric_answer_projection.v1.schema.json"),
		"result": loadSchemaDocument(t, "context_fabric_investigation_result.v1.schema.json"),
		"common": loadSchemaDocument(t, "context_fabric_common.v1.schema.json"),
	}
}

// schemaNodeAt resolves a "<document>#<dotted path>" reference.
func schemaNodeAt(t *testing.T, documents map[string]map[string]any, reference string) map[string]any {
	t.Helper()
	parts := strings.SplitN(reference, "#", 2)
	document, ok := documents[parts[0]]
	if !ok {
		t.Fatalf("unknown schema document %q", parts[0])
	}
	var node any = document
	for _, key := range strings.Split(parts[1], ".") {
		object, ok := node.(map[string]any)
		if !ok {
			t.Fatalf("%s: %q is not an object", reference, key)
		}
		next, ok := object[key]
		if !ok {
			t.Fatalf("%s: %q is missing", reference, key)
		}
		node = next
	}
	object, ok := node.(map[string]any)
	if !ok {
		t.Fatalf("%s does not resolve to a schema object", reference)
	}
	return object
}

func schemaLimit(node map[string]any, keyword string) (float64, bool) {
	value, ok := node[keyword].(float64)
	return value, ok
}

// TestCopiedProjectionBoundsAreNotTighterThanCanonical is the closure
// property test for copied bounds (codex round-2 F2).
//
// For every field the projection copies from the canonical contract, the
// projection's bound must be at least as permissive -- otherwise a
// legitimate canonical value produces an invalid projection. The only
// exception is a bound the projection deliberately narrows, which must name
// the projection_budget counter that declares the omission and say why.
func TestCopiedProjectionBoundsAreNotTighterThanCanonical(t *testing.T) {
	documents := schemaDocuments(t)
	budgetProperties, ok := schemaNodeAt(t, documents, "answer#$defs.ProjectionBudget.properties")["truncated"]
	if !ok || budgetProperties == nil {
		t.Fatal("projection budget has no truncated flag")
	}
	declared := schemaNodeAt(t, documents, "answer#$defs.ProjectionBudget.properties")

	checked := 0
	for _, bound := range copiedBounds {
		t.Run(bound.projection, func(t *testing.T) {
			projection := schemaNodeAt(t, documents, bound.projection)
			canonical := schemaNodeAt(t, documents, bound.canonical)

			if bound.narrowedBy != "" {
				if strings.TrimSpace(bound.why) == "" {
					t.Fatalf("deliberate narrowing must state why")
				}
				if _, exists := declared[bound.narrowedBy]; !exists {
					t.Fatalf("narrowing claims counter %q, absent from projection_budget", bound.narrowedBy)
				}
				return
			}
			for _, keyword := range []string{"maxLength", "maxItems"} {
				canonicalLimit, hasCanonical := schemaLimit(canonical, keyword)
				if !hasCanonical {
					continue
				}
				projectionLimit, hasProjection := schemaLimit(projection, keyword)
				if !hasProjection {
					continue // unbounded is never tighter
				}
				checked++
				if projectionLimit < canonicalLimit {
					t.Errorf("projection %s = %v is TIGHTER than canonical %s = %v, with no declared narrowing: a valid canonical result would produce an invalid projection",
						keyword, projectionLimit, keyword, canonicalLimit)
				}
			}
		})
	}
	t.Logf("compared %d copied paths (%d bound comparisons)", len(copiedBounds), checked)
}

// TestEveryProjectionStringFieldIsClassified is the closure property test
// for the untrusted enumeration (codex round-2 F3).
//
// Every string-bearing path in a structured payload is either untrusted
// (model- or source-derived text) or trusted BECAUSE it is a closed
// vocabulary, an opaque identifier, or a service-issued constant. Nothing
// may be trusted by omission: the previous enumeration missed seven paths
// simply because nobody thought of them.
func TestEveryProjectionStringFieldIsClassified(t *testing.T) {
	documents := schemaDocuments(t)

	for _, surface := range []struct {
		name          string
		root          string
		prefix        string
		untrusted     []string
		expectedPaths int
	}{
		// CHAOS-3972 P3+W2: 73 -> 131 -- the projection gained
		// effective_evidence_window/window_clarification/structure_needs/
		// confirmed_structure (design brief §2.3/§4), each contributing
		// their own new string leaves.
		// CHAOS-4012: 131 -> 139 -- CandidateOption contributed eight new
		// string leaves (receipt_id, option_id, label, kind, canonical_id,
		// offer_source, prior_version_id, prior_entry_id).
		// CHAOS-4171 PR2: 139 -> 143 -- the new optional Phrasing field on
		// KindOption/AnchorOption/HandleOption/CandidateOption contributed
		// four new string leaves.
		// CHAOS-3478/CHAOS-3813: 143 -> 146 -- PriorSubjectReceiptDispositionEntry
		// contributed three new string leaves (prior_result_id, receipt_id,
		// disposition), added to the projection per codex round-1 finding
		// (the default answer surface was silently dropping the disclosure).
		// CHAOS-4314: 146 -> 153 -- WindowExpandOption contributed seven new
		// string leaves (receipt_id, option_id, label, relative_id,
		// window_class, candidate_label, candidate_kind).
		// CHAOS-4347: 153 -> 154 -- ProjectedFact.Rows contributed one new
		// string leaf (rows[].fields{}.string), the map-value collapse
		// stringPathsIn already uses for a dynamic-key map (see
		// FactRequirement.parameters' own additionalProperties leaf).
		// CHAOS-4398 PR1: unchanged -- ProjectedCohortMember (the answer
		// surface's own narrower shape) does not yet carry Score/
		// RankingBasis/DataCompleteness. Widening the projection is PR3's
		// job (cohort-answer-plan.md item 8: needs an ask-dev pin bump,
		// tracked as a PR1 follow-up), not this PR's.
		// CHAOS-4398 PR3 (WIP): 154 -> 160 -- ProjectedCohortMember gained
		// the mirrored per-member driver fields (signal, window,
		// threshold_labels[], concentration_method), six new string
		// leaves, the same reasoning as the CHAOS-4347 Rows bump above.
		// CHAOS-4398 PR3: 160 -> 162 -- ProjectedCohortMember gained
		// outcome/missing_signals[], the same two new leaves already
		// bumped into the investigation_result surface below (246 ->
		// 248) -- this surface's pin was missed in the same commit. Both
		// leaves are already allowlisted in trustedBecauseClosed
		// ("outcome" and "missing_signals" cases), so no new
		// classification is needed here, only the pin.
		// CHAOS-4415: 162 -> 178 -- render_shapes contributed sixteen new
		// string leaves (shape_id, kind, presentation, selected_by, title,
		// axis_kind, axis_label, value_label, series[].key, series[].label,
		// points[].label, and the point source's kind/subject_canonical_id/
		// signal/claim_id/field). The canonical result surface gains the
		// SAME sixteen (249 -> 265): the projection carries the shape
		// verbatim rather than a narrowed copy.
		// CHAOS-4413: 178 -> 180 -- completeness contributed two new string
		// leaves (terminal_status, terminal_reason). The canonical result
		// surface gains the SAME two (265 -> 267): the projection carries
		// the field verbatim rather than a narrowed copy.
		// CHAOS-4636: 180 -> 184 -- the projected group axis contributed four
		// string leaves (the group subject's kind/canonical_id/label plus
		// member_canonical_ids[]). The projection carries the group verbatim
		// rather than a narrowed copy, exactly as it does the render shape.
		// Unlike the canonical result surface, this one gains NO plan
		// leaves: the projection does not carry the answer plan.
		// CHAOS-4637: 184 -> 189 -- ClaimedFactTable's five new string
		// leaves (field, shape, key[], measures[], order_by). `shape` is a
		// closed vocabulary and is trusted by trustedBecauseClosed; the
		// other four are producer-issued COLUMN NAMES and are classified
		// conservatively untrusted, exactly as this list already treats
		// render_shapes[].series[].key. The declaration reaches BOTH
		// surfaces this time -- unlike CHAOS-4636's plan, which the
		// projection does not carry -- because a declaration separated
		// from the rows it describes leaves the consumer half of
		// CHAOS-4627 exactly where it was.
		// CHAOS-4680: 206 -> 207 -- FactTable's third declared role
		// contributed one new string leaf (table.observations[]),
		// classified conservatively untrusted exactly like key[]/
		// measures[] just above.
		// CHAOS-4682: 207 -> 214 -- the additive time_series_rows/
		// time_series_table pair (§5.1 P2) contributed the SAME seven
		// leaves table/rows already contributes (field, key[], measures[],
		// observations[], order_by, shape, and rows[].fields{}.string),
		// classified identically and for the identical reason: a dual-table
		// fact's second table is producer-issued content, exactly as
		// untrusted as its first.
		// CHAOS-4809: 214 -> 215 -- the projection budget's
		// cohort_member_selection_basis contributed one string leaf,
		// trusted-because-closed for the same reason the plan's "basis"
		// leaf is (the identical ContextFabricNarrowingBasis vocabulary,
		// selected by deterministic code). The investigation_result
		// surface below gains NOTHING: the canonical result carries no
		// projection budget, since the budget describes what a PROJECTION
		// dropped and the canonical result is what it was projected from.
		// Round-1 fix: 226 -> 228. The refinement gained `overrun` and then
		// `coverage`, mirroring the enclosing row's full cause model -- two
		// more string leaves per document. The second was not optional
		// polish: a sweep of every reducing site found the reuse degrade
		// names a coverage code and NOTHING else, so a refinement without it
		// could not represent that site at all.
		// Plan-requirement layer: 224 -> 226. The projection embeds the
		// outcome row, which gained a refinement chain, and a refinement
		// carries exactly two STRING leaves -- stage and basis. before and
		// after are integers and are not walked here. The projection has no
		// answer plan, so it gains none of the requirement-row leaves.
		// S7c: 215 -> 224 -- completeness.state plus the eight string
		// leaves of a requirement outcome row.
		// CHAOS-5442: 228 -> 229 -- completeness.refusal_basis, the closed
		// vocabulary naming why the server refused to act on a frame.
		// Trusted-because-closed for the same reason the plan's "basis" leaf
		// is: the value is selected by deterministic server code from a
		// closed vocabulary, never authored by a model. ONE new leaf, not
		// two: the projection copies the completeness block and carries no
		// top-level refusal_basis of its own, mirroring its Go type.
		// CHAOS-5405 D-d: 229 -> 235 and 341 -> 347, +6 on BOTH surfaces and
		// the same six leaves each time -- fact_scope_census[] carries
		// requirement_kind, origin_kind, policy, basis, axis and outcome.
		// Equal on the two surfaces because the projection copies the census
		// verbatim rather than narrowing it. All six are SERVER-DERIVED
		// closed tokens the resolver mints from its own vocabularies; none is
		// model-authorable, so none joins the untrusted set.
		// semantic_reading: 235 -> 237 and 347 -> 349, +2 on BOTH surfaces --
		// semantic_reading.status and semantic_reading.reason, two closed
		// vocabularies a read sets from the stored reading's read status,
		// never model prose. Equal on the two surfaces because the
		// projection copies the disclosure verbatim.
		// CHAOS-5732 (D47): 237 -> 238 -- the new kind_census_truncated
		// coverage detail's own "kind" string leaf (declared/served are
		// integers and are not walked here). Already trusted-because-closed
		// by the existing bare-leaf "kind" case above (ContextFabricSubjectKind,
		// the same enum origin_kind/supported_kinds/skipped_kinds draw from).
		// CHAOS-5774: 238 -> 239 -- ProjectedCohort's new score_meaning
		// string leaf (mirrors the canonical Cohort field verbatim).
		// judgment_mismatch is a bool and is not walked here.
		// Trusted-because-closed: a fixed, server-minted enum, never model
		// prose.
		// deterministic_answer: 242 -> 243 -- the projection now serves the
		// server-composed answer text; untrusted like direct_judgment because
		// it names subjects by their graph labels.
		// 254 -> 255 and 375 -> 376 -- the driver's source_state, a closed
		// SourceState enum: trusted-because-closed, never model prose.
		// 255 -> 256 and 376 -> 377 -- the driver's source_state_note, a
		// server-minted sentence from a fixed table.
		// CHAOS-11601: 256 -> 257 -- effective_evidence_window.as_of, a
		// server-minted instant: trusted, never model prose.
		// CHAOS-12160: 257 -> 259 -- key_facts[].investment_mix.investment_mix_source
		// (a closed vocabulary) and .rollup_basis (a provider constant); both
		// server-set from the grounding fact, never model-authored.
		// CHAOS-12415: 259 -> 260 -- vocabulary_labels{}, classified like
		// evidence_ref_labels{}.
		// CHAOS-11984: 261 -> 265 -- measure_units[].measure (untrusted like
		// measures[]) and measure_units[].unit (a closed vocabulary) on both
		// table and time_series_table.
		// CHAOS-11985: 265 -> 267 -- table.cadence and time_series_table.cadence,
		// a closed vocabulary.
		// CHAOS-12608: 267 -> 273 -- claimed_facts[].completion_forecast's six
		// strings, as on the result. CHAOS-12639: 273 -> 277 --
		// column_vocabularies{} (a closed vocabulary) and word_columns{}
		// (untrusted like key[]), on both table and time_series_table.
		// CHAOS-4090: 278 -> 279 -- versions.commit_gate_version.
		{name: "answer_projection", root: "answer", prefix: "structured", untrusted: MCPInvestigateQuestionUntrustedFields, expectedPaths: 279},
		// CHAOS-4087: 213 -> 217 -- CommitDecisionDigest contributed four
		// new string leaves (commit_gate, subject.kind, subject.canonical_id,
		// subject.label).
		// CHAOS-4012: 217 -> 225 -- CandidateOption's own eight new string
		// leaves, same reasoning as the answer_projection surface above.
		// CHAOS-4171 PR2: 225 -> 229 -- the same four new Phrasing leaves
		// as the answer_projection surface above (AnchorOptionV2 shares
		// the wire path with v1 AnchorOption, so it adds no new path).
		// CHAOS-3478/CHAOS-3813: 229 -> 232 -- SubjectResolution.PriorSubjectReceiptDispositions'
		// own three new string leaves (prior_result_id, receipt_id, disposition).
		// CHAOS-4314: 232 -> 239 -- WindowExpandOption's own seven new string
		// leaves, same reasoning as the answer_projection surface above.
		// CHAOS-4347: 239 -> 240 -- ClaimedFact.Rows' own new string leaf,
		// same reasoning as the answer_projection surface above.
		// CHAOS-4398: 240 -> 242 -- same two new string leaves as the
		// answer_projection surface above (ContextFabricCohortMember is
		// shared by both surfaces).
		// CHAOS-4398 PR3: 246 -> 248 -- ContextFabricCohortMember's new
		// outcome/missing_signals[] leaves.
		// CHAOS-4398 PR3b: 248 -> 249 -- ContextFabricCohortMemberDriver's
		// new source_claimed_fact_ids[] leaf (provenance citations RankCohort
		// mints, not model prose) -- answer_projection is unaffected, since
		// ProjectedCohortMember has no projected Drivers field to mirror it
		// onto.
		// CHAOS-4636: 267 -> 283 -- sixteen new string leaves, none of them
		// model prose. Twelve come from AnswerPlan (family, family_source,
		// family_version, group_kind, member_kind, render_kinds[],
		// fact_kinds[], axes[], budget.narrowing_basis, and a narrowing
		// step's stage/basis/overrun) and four from Cohort.Groups (the
		// group subject's kind/canonical_id/label plus
		// member_canonical_ids[]). Every one is either a member of a closed
		// vocabulary or a graph-minted identifier -- the plan is composed by
		// a deterministic stage, never by a model -- so all sixteen are
		// trusted-because-closed rather than untrusted. answer_projection is
		// unaffected: the projection carries neither the plan nor the group
		// axis yet.
		// CHAOS-4637: 283 -> 288 -- the same five ClaimedFactTable leaves
		// as the answer_projection surface above.
		// CHAOS-4680: 305 -> 306 -- the same new table.observations[] leaf
		// as the answer_projection surface above.
		// CHAOS-4682: 306 -> 313 -- the same seven new time_series_rows/
		// time_series_table leaves as the answer_projection surface above.
		// Round-1 fix: 337 -> 339, the refinement's `overrun` and `coverage`
		// causes -- the same two leaves the projection gains above.
		// Plan-requirement layer: 322 -> 337, and the +15 accounts exactly.
		// TWO come from the refinement chain on the outcome row (stage,
		// basis), the same two the projection gains above. THIRTEEN come from
		// answer_plan.requirements[], which the projection does not carry:
		// requirement, obligation, role, subject, kind, fact_kinds[], step,
		// step_execution, input_class, input_fact_kinds[], scope, quantifier,
		// unavailable. Every one is SERVER-DERIVED -- none is model-authorable
		// and none belongs in the untrusted set.
		// S7c: 313 -> 322 -- the same nine new completeness leaves as the
		// answer_projection surface above.
		// CHAOS-5442: 339 -> 341 -- refusal_basis on BOTH surfaces of the
		// canonical result: the top-level field and its mirror inside the
		// completeness block. TWO here against the projection's one, and the
		// difference is the point: the projection copies only the block, so
		// a basis that lived solely at the result root would never reach a
		// bounded consumer. Both leaves are trusted-because-closed.
		// CHAOS-5732 (D47): 349 -> 350 -- the same new "kind" leaf, reached
		// through the canonical result's $ref to CoverageDetail.
		// 350 -> 351 -- Cohort's new score_meaning string leaf, same
		// reasoning as the answer_projection surface above.
		// 351 -> 352 -- InterpretedQuestion's new requested_judgment_kind
		// string leaf. answer_projection is unaffected: the projection
		// carries no Interpretation at all.
		// 360 -> 361 -- CommitDecisionDigest's identity_lookup, a closed
		// enum validated by the digest's own Validate.
		// 361 -> 363 -- the synthesis_model_failed detail's failure_class and
		// retry_hint, closed enums minted by the service.
		// status_correction: 250 -> 254 and 363 -> 371. Four closed leaves
		// (replaced_status, direction, deciding_requirement, deciding_outcome):
		// once on the projection (completeness mirror) and twice on the
		// canonical result (top-level field and mirror).
		// 371 -> 372 -- claimed_facts[].fact_id, the optional id of the cited
		// canonical fact; classified untrusted like claimed_facts[].field.
		// 372 -> 375 -- claimed_facts[].derived_from[].fact_id and .field
		// (untrusted like fact_id/field) and claimed_facts[].operation (a
		// closed arithmetic vocabulary).
		// CHAOS-11601: 377 -> 378 -- effective_evidence_window.as_of (see
		// answer_projection above).
		// CHAOS-12160: 378 -> 380 -- claimed_facts[].investment_mix.investment_mix_source
		// and .rollup_basis, the same two leaves as the projection.
		// CHAOS-12415: 380 -> 381 -- vocabulary_labels{}, as on the projection.
		// CHAOS-11984: 382 -> 386 -- the same four measure_units leaves as the
		// projection.
		// CHAOS-11985: 386 -> 388 -- the same two cadence leaves as the
		// projection.
		// CHAOS-12608: 388 -> 394 -- claimed_facts[].completion_forecast's six
		// strings (work_scope_id, state, computed_at, three dates), as on the
		// projection (267 -> 273). CHAOS-12639: 394 -> 398 -- the same four
		// column word leaves as the projection. CHAOS-13002: 398 -> 401 --
		// answer_plan.fallback's reason, planned_kinds[] and outcome; the
		// projection carries no plan.
		// 401 -> 402 -- the synthesis_model_failed detail's rejection_class,
		// and 277 -> 278 on the projection.
		// CHAOS-4090: 402 -> 403 -- versions.commit_gate_version.
		{name: "investigation_result", root: "result", prefix: "structured", untrusted: MCPInvestigationResultUntrustedFields, expectedPaths: 403},
	} {
		t.Run(surface.name, func(t *testing.T) {
			paths := stringPathsIn(t, documents, surface.root, surface.prefix)
			// The discovered path COUNT is pinned (codex round-3 P2-3).
			// A non-empty check is not enough: this walker has twice
			// under-reported while looking healthy, and a shrinking path
			// set is exactly what that failure looks like from outside.
			// Pinning makes shrinkage fail as loudly as growth, and both
			// force a deliberate update.
			if len(paths) != surface.expectedPaths {
				t.Fatalf("discovered %d string paths, pinned %d.\nA smaller number means the walker stopped reaching fields; a larger one means the contract grew.\nPaths:\n  %s",
					len(paths), surface.expectedPaths, strings.Join(paths, "\n  "))
			}
			untrusted := make(map[string]bool, len(surface.untrusted))
			for _, field := range surface.untrusted {
				untrusted[field] = true
			}
			unclassified := make([]string, 0, len(paths))
			for _, path := range paths {
				if untrusted[path] || trustedBecauseClosed(path) {
					continue
				}
				unclassified = append(unclassified, path)
			}
			sort.Strings(unclassified)
			if len(unclassified) > 0 {
				t.Errorf("%d string paths are neither declared untrusted nor allowlisted as closed:\n  %s",
					len(unclassified), strings.Join(unclassified, "\n  "))
			}
			t.Logf("classified %d string paths (%d untrusted, %d trusted-because-closed)",
				len(paths), countMatching(paths, func(p string) bool { return untrusted[p] }),
				countMatching(paths, trustedBecauseClosed))
		})
	}
}

func countMatching(values []string, predicate func(string) bool) int {
	total := 0
	for _, value := range values {
		if predicate(value) {
			total++
		}
	}
	return total
}

// trustedBecauseClosed allowlists string paths that cannot carry
// model-authored prose: closed enumerations, opaque identifiers, timestamps,
// service-issued version tokens, and digests. Each pattern is a positive
// claim that the value's shape is constrained by the contract itself.
func trustedBecauseClosed(path string) bool {
	// semantic_reading.reason is ContextFabricSemanticReadingReason,
	// a two-member closed vocabulary set by the result-by-id read from the
	// stored reading's read status. Matched on its full suffix rather than on
	// the bare leaf "reason", which other shapes in this contract use for
	// free text: allowlisting the leaf would trust them too.
	if strings.HasSuffix(path, ".semantic_reading.reason") {
		return true
	}
	// answer_plan.fallback (CHAOS-13002): reason is
	// ContextFabricReadFallbackReason and planned_kinds the closed fact-kind
	// enum, each rejected by ContextFabricAnswerPlan.Validate before a result
	// is stored. The model picks the kinds, but only from the vocabulary.
	// Matched on full suffixes, never the bare leaf "reason".
	if strings.HasSuffix(path, ".answer_plan.fallback.reason") || strings.HasSuffix(path, ".answer_plan.fallback.planned_kinds[]") {
		return true
	}
	// investment_mix (CHAOS-12160) is set by the server from the claim's
	// grounding fact: investment_mix_source is a closed vocabulary and
	// rollup_basis a provider constant. Neither is model-authored.
	if strings.HasSuffix(path, ".investment_mix.investment_mix_source") || strings.HasSuffix(path, ".investment_mix.rollup_basis") {
		return true
	}
	// completion_forecast (CHAOS-12608) is set by the server from the claim's
	// grounding fact: its computed_at and percentile dates are the stored
	// forecast row's own time values. Its work_scope_id is a provider
	// identifier and is declared untrusted instead.
	for _, leaf := range []string{".completion_forecast.computed_at", ".completion_forecast.forecast_p50_date", ".completion_forecast.forecast_p85_date", ".completion_forecast.forecast_p95_date"} {
		if strings.HasSuffix(path, leaf) {
			return true
		}
	}
	// claimed_facts[].operation is ContextFabricDerivationOperation (sum,
	// difference, ratio), validated before a result is stored. Matched on
	// its full suffix, not the bare leaf "operation".
	if strings.HasSuffix(path, ".claimed_facts[].operation") {
		return true
	}
	// measure_units[].unit is ContextFabricMeasureUnit (CHAOS-11984), a closed
	// vocabulary the server copies from the producer's declaration. Matched on
	// its full suffix, not the bare leaf "unit".
	if strings.HasSuffix(path, ".measure_units[].unit") {
		return true
	}
	// column_vocabularies{} values are a closed column vocabulary the server
	// copies from the producer's declaration (CHAOS-12639).
	if strings.HasSuffix(path, ".column_vocabularies{}") {
		return true
	}
	// table.cadence and time_series_table.cadence are
	// ContextFabricFactTableCadence (CHAOS-11985), a closed vocabulary the
	// server states from the producer's declaration.
	if strings.HasSuffix(path, "table.cadence") {
		return true
	}
	leaf := path[strings.LastIndex(path, ".")+1:]
	leaf = strings.TrimSuffix(leaf, "[]")
	switch leaf {
	// Closed vocabularies.
	case "kind", "state", "status", "standing", "category", "shape", "role",
		"axis", "derivation", "epistemic_status", "type", "availability",
		"provenance", "outcome", "source_state",
		// source_state_note is minted by the service from a fixed two-entry
		// table, never model prose.
		"source_state_note",
		// CHAOS-3900 W1: window_class/window_confidence/confidence are all
		// closed-vocabulary strings (ContextFabricWindowClass,
		// ContextFabricWindowConfidence) validated against their own
		// registries before a result is stored -- never model prose. Note
		// "confidence" here is a STRING leaf (ContextFabricEffectiveEvidenceWindow.Confidence);
		// every OTHER "confidence" field in this contract (SubjectCandidate,
		// DriverJudgment) is a float64 and never reaches this string walker.
		"window_class", "window_confidence", "confidence",
		// "requested_judgment_kind" (ContextFabricRequestedJudgmentKind) is
		// validated against its own closed registry
		// (ValidContextFabricRequestedJudgmentKind) before a result is
		// stored -- the model's closed enum PICK, never the free-text
		// requested_judgment it classifies (that field stays untrusted; see
		// MCPInvestigationResultUntrustedFields).
		"requested_judgment_kind",
		// CHAOS-3781: "grain" is ContextFabricTemporalGrain (instant,
		// day, none) and "match_mechanisms" is the closed set of ways a
		// candidate was matched. Both are validated against their own
		// closed vocabulary before a result is stored, so neither can
		// carry model prose -- see validContextFabricTemporalGrain and
		// validMatchMechanisms.
		"grain", "match_mechanisms",
		// CHAOS-3900 P1: "member" (ContextFabricStructureNeedKind),
		// "offer_source" (ContextFabricStructureOfferSource), and
		// "disposition" (ContextFabricStructureDisposition) are all
		// closed-vocabulary strings, validated against their own
		// registries (ValidContextFabricStructureNeedKind/
		// ValidContextFabricStructureOfferSource/
		// ValidContextFabricStructureDisposition) before a result is
		// stored -- never model prose. "missing" is an ARRAY of the same
		// StructureNeedKind enum (StructureNeeds.Validate rejects any
		// non-member entry).
		"member", "offer_source", "disposition", "missing",
		// CHAOS-4314: "candidate_kind" (ContextFabricWindowExpandOption.CandidateKind)
		// is the SAME closed ContextFabricSubjectKind enum every other "kind"
		// leaf above already is -- named differently only to disambiguate it
		// from a hypothetical member-level "kind" this type does not carry,
		// never a different (freer) shape.
		"candidate_kind",
		// S7c: every leaf of a requirement outcome row is validated
		// against a closed vocabulary by
		// ValidateContextFabricPlanRequirementOutcomeRow before a result is
		// stored -- "impact", "stage" and the three cause fields directly,
		// "obligation" against the mirrored answer-obligation vocabulary,
		// and "requirement" structurally: exactly three "/"-separated
		// segments whose first must equal the row's own obligation. None
		// can carry model prose; the whole block is engine-stamped and no
		// model-output DTO is schema-inferred from it.
		// ("stage" is already listed below, for the plan's own narrowing
		// steps; the outcome row's leaf is the SAME closed
		// ContextFabricPlanNarrowingStage vocabulary.)
		"impact", "cause_overrun", "cause_coverage",
		"cause_narrowing", "obligation", "requirement",
		// Plan-requirement layer: every remaining leaf of a derived
		// requirement row. Each is validated against a MIRRORED closed
		// vocabulary by ContextFabricPlanRequirement.Validate before a result
		// is stored -- "subject" against the subject-kind enum, "scope",
		// "quantifier", "step", "step_execution", "input_class" and
		// "unavailable" against their own mirrors, and "input_fact_kinds"
		// element-wise against the fact-kind vocabulary. ("role", "kind" and
		// "fact_kinds" are covered by leaves already listed above, which is
		// why they are absent here rather than forgotten.)
		//
		// None is model-authorable, and that is a property of the producer
		// rather than a hope: these rows are projected by the SERVER from
		// DeriveRequirements, which reads the frame and the registry's own
		// capability declarations and consults no model output. No
		// model-output DTO is schema-inferred from this block.
		"subject", "scope", "quantifier", "step", "step_execution",
		"input_class", "input_fact_kinds", "unavailable",
		// The refinement's own cause leaves. "basis" and "overrun" are
		// already covered by the row's cause fields above under their
		// cause_-prefixed names; "coverage" is the third, and every one is
		// validated against the same closed vocabulary the row uses.
		"coverage",
		// CHAOS-4087: "commit_gate" (ContextFabricCommitDecisionDigest) is a
		// closed-vocabulary string validated against its own registry
		// (validCommitGate) before a result is stored -- never model prose,
		// the same standing as member/offer_source/disposition above.
		"commit_gate",
		// identity_lookup (ContextFabricCommitDecisionDigest) is a closed enum
		// checked by the digest's own Validate, same standing as commit_gate.
		"identity_lookup",
		// CHAOS-4398: "data_completeness" (ContextFabricCohortDataCompleteness)
		// is validated against its own closed registry
		// (validContextFabricCohortDataCompleteness) before a result is
		// stored. "ranking_basis" is an ARRAY of closed-vocabulary signal
		// names RankCohort selects from a fixed formula-term registry --
		// never free-form model prose, the same standing "missing" above
		// has for its own closed-enum array.
		"data_completeness", "ranking_basis",
		// "score_meaning" (ContextFabricCohortScoreMeaning) is
		// validated against its own closed registry
		// (validContextFabricCohortScoreMeaning) before a result is stored --
		// minted by RankCohort from a fixed formula-derived registry, the
		// same standing as data_completeness/ranking_basis just above.
		"score_meaning",
		// CHAOS-4398 PR2: "signal" (ContextFabricCohortMemberDriver.Signal,
		// the 5-value RankingSignal* vocabulary) and "window" ("current"/
		// "current_vs_prior") are both closed-vocabulary strings validated
		// against their own registries before a result is stored.
		// "threshold_labels" is an ARRAY drawn from the SAME closed
		// registry ranking_basis above already trusts -- never free-form
		// model prose; see ContextFabricCohortMemberDriver.validate.
		"signal", "window", "threshold_labels",
		// CHAOS-4398 PR3: "concentration_method" is
		// ContextFabricCohortMemberDriver.ConcentrationMethod, a closed
		// vocabulary ("max_share" today, "hhi" once CHAOS-4414 lands)
		// validated against its own registry before a result is stored --
		// never free-form model prose; see
		// validContextFabricCohortMemberDriverConcentrationMethod.
		// "missing_signals" is an ARRAY drawn from the same closed
		// family-name registry ranking_basis/threshold_labels already
		// trust (contextFabricCohortMemberDriverWeights) -- never
		// free-form model prose; see validContextFabricCohortMemberOutcome.
		"concentration_method", "missing_signals",
		// CHAOS-4415: a render shape's non-display leaves.
		// "presentation" (ContextFabricRenderPresentation),
		// "selected_by" (ContextFabricRenderShapeRule) and "axis_kind"
		// (ContextFabricRenderAxisKind) are closed vocabularies
		// validated against their own registries before a result is
		// stored -- never model prose; the shape's "kind" and its point
		// sources' "kind" are already covered by the "kind" case at the
		// top of this list, and "signal" by the CHAOS-4398 PR2 case
		// above. The shape's DISPLAY text (title/axis_label/value_label/
		// series[].label/points[].label) is deliberately NOT here: it
		// carries canonical subject labels and is declared untrusted.
		// CHAOS-4610: "value_unit" (ContextFabricRenderValueUnit) is a closed
		// vocabulary of its own, validated the same way.
		"presentation", "selected_by", "axis_kind", "value_unit",
		// CHAOS-4413: "terminal_status" mirrors the sibling "status" leaf
		// verbatim (ContextFabricInvestigationStatus, already trusted
		// above) and "terminal_reason" (ContextFabricTerminalReason) is
		// its own five-value closed vocabulary -- both validated against
		// their own registries before a result is stored, never model
		// prose.
		"terminal_status", "terminal_reason",
		// CHAOS-5442: "refusal_basis" is ContextFabricRefusalBasis, a
		// three-value closed vocabulary produced by deterministic server
		// code (FrameGate.RefusalBasis) and rejected by the result
		// validator when it is not a member -- never model prose. It
		// appears on two paths of the canonical result (the top-level
		// field and its completeness mirror) and one of the projection,
		// and the single leaf name covers all three.
		"refusal_basis",
		// status_correction: "replaced_status" is the closed investigation
		// status vocabulary, "direction" one of four closed pairs, and
		// "deciding_requirement"/"deciding_outcome" name an outcome row the
		// validator requires the completeness block to carry. All four are
		// minted by the completeness authority from its own derivation,
		// never model prose, on two paths of the canonical result and one of
		// the projection.
		"replaced_status", "direction", "deciding_requirement", "deciding_outcome",
		// CHAOS-4636: every string the answer plan carries is either a
		// closed vocabulary or a service-issued token, because the PLAN IS
		// COMPOSED BY A DETERMINISTIC STAGE, NEVER BY A MODEL -- that is
		// the whole point of putting a planning step between interpretation
		// and discovery. "family" (ContextFabricQuestionFamily) and
		// "family_source" (ContextFabricQuestionFamilySource) are the two
		// vocabularies CHAOS-4632 measured before this slice promoted them
		// to the wire. "group_kind"/"member_kind" are the SAME closed
		// ContextFabricSubjectKind enum the "kind" case at the top of this
		// list already trusts, named apart only to say which axis they
		// name. "render_kinds"/"fact_kinds"/"axes" are ARRAYS of closed
		// enums (ContextFabricRenderKind / ContextFabricFactKind /
		// ContextFabricStructureNeedKind), the same standing "missing"
		// above has. "stage" (ContextFabricPlanNarrowingStage), "basis" and
		// "narrowing_basis" (ContextFabricNarrowingBasis) and "overrun"
		// (ContextFabricBudgetOverrun) are the narrowing disclosure's own
		// three closed vocabularies. Each is rejected by
		// ContextFabricAnswerPlan.Validate before a result is stored.
		"family", "family_source", "group_kind", "member_kind",
		"render_kinds", "fact_kinds", "axes",
		"stage", "basis", "narrowing_basis", "overrun",
		// CHAOS-4690: a coverage detail's non-display leaves are closed
		// vocabularies or closed-enum arrays, validated by
		// ContextFabricCoverageDetail.Validate before a result is stored:
		// "code" (ContextFabricCoverageDetailCode), "fact_kind"
		// (ContextFabricFactKind), "scope_outcome"/"policy" (the mirrored
		// fact-scope vocabularies; "basis" is already trusted above),
		// "origin_kind" (ContextFabricSubjectKind) and
		// "supported_kinds"/"skipped_kinds" (arrays of the same enum).
		// The detail's DISPLAY text (label/phrasing/raw) is deliberately
		// NOT here — declared untrusted in both lists.
		"code", "fact_kind", "scope_outcome", "policy", "origin_kind",
		"supported_kinds", "skipped_kinds",
		// "failure_class" and "retry_hint" (closed enums on the synthesis_model_failed
		// detail, minted by the service from its own failure class).
		"failure_class", "retry_hint",
		// "rejection_class": the closed coarse class of the rule that rejected
		// the last draft, validated by ContextFabricCoverageDetail.Validate.
		"rejection_class",
		// CHAOS-5405 D-d: the fact-scope census row's own leaves. Five of
		// its six -- origin_kind, policy, basis, axis, outcome -- are
		// ALREADY trusted above, drawn from the very same closed
		// vocabularies the coverage detail draws from; only
		// "requirement_kind" needed naming, and it is the SAME
		// ContextFabricFactKind enum as "fact_kind" one line up.
		//
		// The two names are not a drift: a coverage detail is keyed by the
		// FACT it describes, a census row by the REQUIREMENT the resolver
		// decided for. Same vocabulary, different question, so the census
		// keeps the name its own record was ratified with rather than
		// borrowing one that would read as a different thing.
		"requirement_kind",
		// CHAOS-4809: "cohort_member_selection_basis" is
		// ContextFabricProjectionBudget's disclosure of the order the
		// group-aware clamp chose surviving members by. It is the SAME
		// closed ContextFabricNarrowingBasis vocabulary the "basis" and
		// "narrowing_basis" cases above already trust, named apart only
		// because it is the PROJECTION's own selection rather than the
		// plan's. It is chosen by contractsv1.SelectGroupCoverMembers --
		// deterministic code, never a model -- and rejected by
		// ContextFabricProjectionBudget.Validate when it is not a
		// vocabulary member, so it cannot carry prose.
		"cohort_member_selection_basis":
		return true
	// Opaque identifiers and digests: frozen handles, never prose.
	case "detail_id", // CHAOS-4690: engine-minted ordinal coverage-detail handle.
		"result_id", "request_id", "receipt_id", "driver_id", "claim_id",
		"finding_id", "path_id", "canonical_id", "turn_id", "schema_version",
		"evidence_ref_ids", "claimed_fact_ids", "path_ids", "content_digest",
		"snapshot_hash", "watermark",
		// CHAOS-4398 PR3b: source_claimed_fact_ids is
		// ContextFabricCohortMemberDriver's own provenance citation array --
		// opaque ClaimIDs RankCohort mints/resolves at ranking time, same
		// standing as claimed_fact_ids/evidence_ref_ids above, never
		// free-form model prose.
		"source_claimed_fact_ids",
		// CHAOS-4415: "shape_id" is a service-minted opaque handle for one
		// render shape within one answer, and "subject_canonical_id" is
		// the SAME opaque canonical id "canonical_id" above already
		// trusts -- named differently only because a render point source
		// addresses a subject rather than carrying one.
		"shape_id", "subject_canonical_id",
		// CHAOS-3900 P1.E: matched_term_hash is a SHA-256 digest of a
		// normalized term (ContextFabricAnchorOption's own doc comment) --
		// a fixed-length, service-minted hash, never model or source prose.
		"matched_term_hash":
		return true
	// Service-issued identifier vocabularies: ACR chooses these, not a
	// model and not a retrieved document. "source" names a configured
	// Dev Health source; "field" names a canonical fact-provider field.
	case "source":
		return true
	// Service-issued version tokens.
	case // CHAOS-4636: family_version is QuestionFamilyTableVersion, a
		// literal the family registry declares and bumps by hand whenever a
		// row in the family or precedence table changes in a way that could
		// change an answer -- exactly the same standing as every other
		// version token here.
		"family_version",
		"service_version", "contract_version", "backend", "backend_version",
		"projection_version", "query_version", "interpretation_version",
		"synthesis_version", "canonical_service_version", "source_version",
		"model_identity",
		// interpretation_source is a closed two-value vocabulary, and
		// interpretation_model_identity is service-built from the provider
		// and model names or a client model name held to [A-Za-z0-9._:/-].
		"interpretation_source", "interpretation_model_identity",
		// synthesis_source is a closed two-value vocabulary.
		"synthesis_source",
		// commit_gate_version is the CommitGateVersion literal the service
		// declares and bumps by hand.
		"commit_gate_version":
		return true
	// Timestamps.
	case "generated_at", "observed_at", "created_at", "as_of", "start", "end",
		"valid_from", "valid_to", "resolved_at", "event_at":
		return true
	}
	// Caller-supplied scope identifiers echo back what the caller sent.
	if strings.HasSuffix(leaf, "_id") || strings.HasSuffix(leaf, "_ids") {
		return true
	}
	return false
}

// stringPathsIn walks a schema document and returns every path that
// resolves to a string-typed leaf, in the dotted "[]"-suffixed notation the
// untrusted enumeration uses.
//
// It FAILS on any dead end rather than returning what it managed to reach.
// That rule exists because this walker has now silently under-reported
// twice: once when a cross-file $ref lost its document context, and once
// when a depth cap truncated deep paths. Both times it reported a clean
// result while skipping real fields, which is the worst possible behavior
// for a completeness check -- a guard that under-reports is indistinguishable
// from a guard that passes. Every node it cannot traverse is now a test
// failure demanding a deliberate decision.
func stringPathsIn(t *testing.T, documents map[string]map[string]any, root, prefix string) []string {
	t.Helper()
	seen := map[string]bool{}
	var paths []string

	var walk func(document string, node any, path string, depth int)
	walk = func(document string, node any, path string, depth int) {
		if depth > 64 {
			t.Fatalf("%s: walk exceeded the depth guard; the schema is cyclic or the walker is looping", path)
		}
		object, ok := node.(map[string]any)
		if !ok {
			t.Fatalf("%s: node is not a schema object (%T); classification would silently skip it", path, node)
		}
		if reference, ok := object["$ref"].(string); ok {
			nextDocument, resolved := resolveSchemaRef(t, documents, document, reference)
			if resolved == nil {
				t.Fatalf("%s: $ref %q did not resolve; classification would silently skip it", path, reference)
			}
			walk(nextDocument, resolved, path, depth+1)
			return
		}
		// Combinator branches are traversed, not skipped: a string field
		// reachable only through oneOf/anyOf/allOf is still a string field
		// a consumer receives.
		combinators := 0
		// if/then/else are conditional SHAPE, not just presence: a field
		// reachable only through a "then" branch is still a field a
		// consumer receives. The stricter walker found these untraversed
		// at the result root.
		for _, keyword := range []string{"then", "else"} {
			branch, ok := object[keyword].(map[string]any)
			if !ok || onlyPresenceConstraint(branch) {
				continue
			}
			combinators++
			walk(document, branch, path, depth+1)
		}
		for _, keyword := range []string{"oneOf", "anyOf", "allOf"} {
			branches, ok := object[keyword].([]any)
			if !ok {
				continue
			}
			for _, branch := range branches {
				// A bare {"required": [...]} branch constrains presence
				// rather than shape and carries no reachable field.
				if constraint, ok := branch.(map[string]any); ok && onlyPresenceConstraint(constraint) {
					continue
				}
				combinators++
				walk(document, branch, path, depth+1)
			}
		}
		// `type` may be a single name OR a UNION (["integer", "null"]), which
		// is how a nullable scalar is spelled. Both forms are read here.
		//
		// The union arm was added because a nullable integer -- the first one
		// on either document -- read as unclassifiable: the assertion to
		// string failed, the node fell through to the properties check, and
		// the guard reported a field it simply could not see. Widening the
		// READER is the fix rather than re-spelling the schema as a
		// combinator to suit it: the combinator would satisfy this walker for
		// one field and leave the NEXT type union silently skipped, which is
		// the failure this guard exists to prevent. A union carrying a string
		// member is still recorded as a string leaf.
		var kinds []string
		switch declared := object["type"].(type) {
		case string:
			kinds = []string{declared}
		case []any:
			for _, member := range declared {
				name, ok := member.(string)
				if !ok {
					t.Fatalf("%s: type union carries a non-string member %v", path, member)
				}
				kinds = append(kinds, name)
			}
			if len(kinds) == 0 {
				t.Fatalf("%s: type union is empty; classification would silently skip it", path)
			}
		}
		if len(kinds) > 0 {
			fallThroughToProperties := false
			for _, kind := range kinds {
				switch kind {
				case "string":
					if !seen[path] {
						seen[path] = true
						paths = append(paths, path)
					}
				case "array":
					items, ok := object["items"]
					if !ok {
						t.Fatalf("%s: array has no items schema; classification would silently skip its members", path)
					}
					walk(document, items, path+"[]", depth+1)
				case "object":
					// A map-shaped object carries its value schema in
					// additionalProperties. Its VALUES are as much a string
					// field as any named property, and the strict walker
					// caught them going unclassified.
					if valueSchema, ok := object["additionalProperties"].(map[string]any); ok {
						walk(document, valueSchema, path+"{}", depth+1)
						if _, named := object["properties"]; !named {
							continue
						}
					}
					fallThroughToProperties = true
				default:
					// number, integer, boolean, null: no string leaf.
				}
			}
			if !fallThroughToProperties {
				return
			}
		}
		properties, ok := object["properties"].(map[string]any)
		if !ok {
			// A const/enum leaf, a pure presence constraint, or a branch
			// already covered by a combinator above carries no properties.
			if _, isConst := object["const"]; isConst {
				return
			}
			if _, isEnum := schemaVocabulary(object); isEnum {
				return
			}
			if combinators > 0 || onlyPresenceConstraint(object) {
				return
			}
			t.Fatalf("%s: schema node has no properties, type, const, enum, or combinator; classification would silently skip it (%v)", path, sortedKeysOf(object))
		}
		for name, child := range properties {
			walk(document, child, path+"."+name, depth+1)
		}
	}
	walk(root, documents[root], prefix, 0)
	sort.Strings(paths)
	return paths
}

// onlyPresenceConstraint reports whether a schema node constrains only
// which members must be present, carrying no shape of its own.
func onlyPresenceConstraint(node map[string]any) bool {
	if len(node) == 0 {
		return true
	}
	for key := range node {
		switch key {
		case "required", "not", "description", "title", "$comment", "additionalProperties", "minProperties", "maxProperties", "uniqueItems", "minItems", "maxItems", "if", "then", "else", "properties":
		default:
			return false
		}
	}
	return true
}

func sortedKeysOf(node map[string]any) []string {
	keys := make([]string, 0, len(node))
	for key := range node {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// resolveSchemaRef follows a $ref, returning the document it landed in so a
// subsequent local ref resolves against the right file. A pointer that does
// not resolve returns nil, which the caller turns into a test failure.
func resolveSchemaRef(t *testing.T, documents map[string]map[string]any, current, reference string) (string, any) {
	t.Helper()
	target := current
	pointer := reference
	if strings.Contains(reference, "#") {
		parts := strings.SplitN(reference, "#", 2)
		if parts[0] != "" {
			switch parts[0] {
			case "context_fabric_common.v1.schema.json":
				target = "common"
			default:
				t.Fatalf("unhandled cross-file $ref %q; classification would silently skip it", reference)
			}
		}
		pointer = parts[1]
	}
	var node any = documents[target]
	for _, key := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		if key == "" {
			continue
		}
		object, ok := node.(map[string]any)
		if !ok {
			return target, nil
		}
		next, exists := object[key]
		if !exists {
			return target, nil
		}
		node = next
	}
	return target, node
}

// TestProjectionEmitsArraysNotNull is the codex round-2 F1 regression at
// the contract level: the projection's array members are required, so a nil
// slice serializes to null and violates the schema the API publishes.
func TestProjectionEmitsArraysNotNull(t *testing.T) {
	projection := validAnswerProjection()
	projection.EvidenceRefIDs = nil
	if err := projection.Validate(); err == nil {
		t.Error("validator accepted a nil required evidence array")
	}
	encoded, err := json.Marshal(validAnswerProjection())
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"evidence_ref_ids", "committed_subjects", "principal_drivers", "key_facts", "coverage_summary", "limitations", "warnings", "subject_receipts", "strongest_pressures"} {
		if strings.Contains(string(encoded), fmt.Sprintf("%q:null", member)) {
			t.Errorf("%s serialized as null; the schema requires an array", member)
		}
	}
}

// legacyCohortMember builds a cohort member at the OLD Go-validator
// maximum: 50 inclusion reasons of 1024 characters. Rows of this shape were
// legitimately written by an earlier binary and are immutable, so they must
// stay readable forever.
func legacyCohortMember() ContextFabricCohortMember {
	reasons := make([]string, 0, contextFabricLegacyBounds.cohortInclusionReasons)
	for i := 0; i < contextFabricLegacyBounds.cohortInclusionReasons; i++ {
		head := "legacy-reason-" + strconv.Itoa(i) + "-"
		reasons = append(reasons, head+strings.Repeat("x", contextFabricLegacyBounds.cohortInclusionReasonLength-len(head)))
	}
	return ContextFabricCohortMember{
		Subject:          ContextFabricSubjectRef{Kind: ContextFabricSubjectTeam, CanonicalID: "team_legacy", Label: "Team Legacy"},
		Rank:             1,
		InclusionReasons: reasons,
		EvidenceRefIDs:   []string{},
	}
}

// TestLegacyCohortBoundsAreStrictOnWriteAndLenientOnRead is the codex
// round-3 P1-1 regression.
//
// Round 2 tightened the cohort inclusion-reason bound from 50x1024 to the
// published 32x1000. That was right for writes and wrong for reads:
// investigation results are IMMUTABLE, so a row written at the old maximum
// cannot be migrated, and a read path enforcing the new bound would turn it
// into a permanent API 500 and MCP retrieval failure after deploy.
//
// The rule is strict-write, lenient-read. This proves both halves on the
// SAME value: the write validator rejects it, the stored-read validator
// accepts it.
func TestLegacyCohortBoundsAreStrictOnWriteAndLenientOnRead(t *testing.T) {
	member := legacyCohortMember()

	if err := member.Validate(); err == nil {
		t.Error("the write path accepted a legacy-sized cohort member; new rows must not be creatable at the legacy size")
	}
	if err := member.validateStored(); err != nil {
		t.Errorf("the read path rejected a legacy-sized cohort member, making an immutable stored row unreadable: %v", err)
	}

	// And the same, end to end, through a whole result document.
	result := closureResult()
	result.Cohort = &ContextFabricCohort{
		Kind:      ContextFabricSubjectTeam,
		Members:   []ContextFabricCohortMember{member},
		Rationale: "Legacy cohort written by an earlier binary.",
		Complete:  true,
	}
	if err := result.Validate(); err == nil {
		t.Error("Validate accepted a legacy-sized result; writes must enforce the current contract")
	}
	if err := result.ValidateStored(); err != nil {
		t.Errorf("ValidateStored rejected a legacy stored result: %v", err)
	}

	// A value beyond even the legacy maximum stays invalid on both paths:
	// the allowance is bounded history, not an open door.
	beyond := member
	beyond.InclusionReasons = append(append([]string{}, member.InclusionReasons...), "one-too-many")
	if err := beyond.validateStored(); err == nil {
		t.Error("the read path accepted a member beyond the legacy maximum")
	}
}
