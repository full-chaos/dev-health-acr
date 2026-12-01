package eventspec

import (
	"sort"
	"strings"
	"testing"
)

// unboundedEvents is the reviewed list of zero_or_many_per_request events that
// carry no MaxLinesPerScope. Each one is a line whose number follows a
// quantity the request does not fix: the reads a provider makes (or the teams
// one read covers), the candidates a retrieval returns (the graphrank Debug
// traces), the graph searches and reads a resolution runs (the falkorgraph
// lines), the passes, retries and requirements a turn evaluates (the engine
// lines), or the configured draws and samples (the model lines); the
// certifier cannot count it per scope, so the declaration states why instead
// of a number.
// Adding an event here is a reviewed exemption.
var unboundedEvents = []string{
	"contextfabric.answer_item_left_without_claim",
	"contextfabric.client_synthesis_input_bound_pass",
	"contextfabric.coverage_details_not_reconciled",
	"contextfabric.coverage_disclosure_guard_discarded",
	"contextfabric.coverage_entries_over_bound",
	"contextfabric.degraded_answer_withheld_scores",
	"contextfabric.degraded_without_limitation",
	"contextfabric.facts_only_not_served",
	"contextfabric.group_read_coverage_state",
	"contextfabric.model_failure_detail_not_filed",
	"contextfabric.read_origin_state_contract_refused",
	"contextfabric.read_origin_state_no_served_source",
	"contextfabric.read_origin_state_skipped_not_a_fact_read",
	"contextfabric.read_origin_state_unrooted_read",
	"contextfabric.read_requirement_no_population_evidence",
	"contextfabric.read_requirement_no_population_owner",
	"contextfabric.read_requirement_undeclared_coverage_code",
	"contextfabric.read_requirement_unrecognised_quantifier",
	"contextfabric.score_dependent_items_dropped",
	"contextfabric.synthesis_coverage_details_not_filed",
	"contextfabric.synthesis_input_bounded",
	"contextfabric.synthesis_input_exhausted",
	"contextfabric.synthesis_input_headroom",
	"contextfabric.synthesis_model_failure_served",
	"contextfabric.synthesis_withheld_scores",
	"contextfabric.ungrounded_items_dropped",
	"contextfabric.work_item_link_reach",
	"devhealthfacts.fact_bytes_bound_exceeded",
	"devhealthfacts.health_daily_health_cap_cut",
	"devhealthfacts.investment_subcategory_breakdown_noncanonical_key",
	"devhealthfacts.investment_subcategory_breakdown_withheld",
	"devhealthfacts.owning_teams_truncated",
	"devhealthfacts.project_owning_team_rollup",
	"devhealthfacts.pull_request_project_native_first",
	"devhealthfacts.rule_basis_day_absent",
	"devhealthfacts.rule_basis_day_invalid",
	"devhealthfacts.subject_id_shape_rejected",
	"devhealthfacts.team_linked_mix_native_first",
	"devhealthfacts.team_linked_mix_set",
	"devhealthfacts.team_pr_link_state_native_first",
	"devhealthsource.table_read_drained",
	"devhealthsource.table_read_not_new",
	"devhealthsource.table_read_page",
	"falkorgraph.lexicon_expansion_fired",
	"falkorgraph.lexicon_expansion_not_fired",
	"falkorgraph.lexicon_expansion_truncated",
	"falkorgraph.query_embed_fallback",
	"falkorgraph.removed_team_lookup",
	"falkorgraph.subject_candidates_authz_dropped",
	"falkorgraph.vector_retrieval_suppressed",
	"genkitruntime.interpret_draw_rejected",
	"genkitruntime.llm_call",
	"genkitruntime.model_answer_format_path",
	"genkitruntime.model_answer_format_path_debug",
	"genkitruntime.model_attempt_started",
	"genkitruntime.model_call_failed",
	"genkitruntime.model_call_retry_decision",
	"genkitruntime.model_call_seed_dropped",
	"genkitruntime.model_refused",
	"genkitruntime.model_reply_output_cap",
	"genkitruntime.model_reply_schema_failed",
	"genkitruntime.model_reply_tool_input_lifted",
	"genkitruntime.model_reply_undeclared_dropped",
	"genkitruntime.unknown_window_pick_dropped",
	"graphrank.ranked_cut",
	"graphrank.raw_retrieval_signal",
	"graphrank.unknown_trace_stage",
	"modelruntimeresolver.deployment_model_withheld",
	"modelruntimeresolver.runtime_not_sampled",
}

// TestEveryZeroOrManyEventIsBoundedExceptTheListedOnes requires every
// zero_or_many_per_request event to carry a numeric MaxLinesPerScope, apart
// from the reviewed list above: a bound stated only in prose is not one the
// certifier can enforce.
func TestEveryZeroOrManyEventIsBoundedExceptTheListedOnes(t *testing.T) {
	t.Parallel()
	listed := map[string]bool{}
	for _, id := range unboundedEvents {
		listed[id] = true
	}
	var unbounded []string
	for _, event := range All {
		if event.Multiplicity == MultiplicityZeroOrManyPerRequest && event.MaxLinesPerScope <= 0 && !listed[event.ID] {
			unbounded = append(unbounded, event.ID)
		}
	}
	sort.Strings(unbounded)
	if len(unbounded) > 0 {
		t.Errorf("%d zero_or_many_per_request events have no numeric MaxLinesPerScope and are not a reviewed exemption: %s", len(unbounded), strings.Join(unbounded, ", "))
	}
}
