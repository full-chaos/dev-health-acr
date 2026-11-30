package eventspec

import (
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

// The model runtime resolver's withheld and not-sampled lines, and the model
// runtime's per-draw interpretation rejection line.

// ModelRuntimeNoModelConfiguredBasis is the basis the resolver names when a
// turn finds no model runtime that can serve the call.
const ModelRuntimeNoModelConfiguredBasis = "no_model_configured"

// PlatformModelWithheldBasisVocabulary is the closed set of bases a withheld
// turn carries: the service model gate's bases (a test in the api package
// holds them equal), or empty when the turn was withheld without one.
func PlatformModelWithheldBasisVocabulary() []string {
	return []string{"", "platform_model_fallback", "own_model", "own_model_gate_closed", "ai_features_turned_off",
		"byo_no_investigate_config", "own_model_turned_off", "client_model", "refused"}
}

// OfferPhrasingWithheldNoRuntime is the Warn line of an offer phrasing call
// that found no model runtime able to phrase.
var OfferPhrasingWithheldNoRuntime = Event{
	ID:                 "modelruntimeresolver.offer_phrasing_withheld",
	Msg:                "context fabric offer phrasing withheld: no model runtime",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per investigation: one per PhraseStructureOffers call, and the engine phrases offers at most once per turn.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{ModelRuntimeNoModelConfiguredBasis}},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// ReadPlannerWithheldNoRuntime is the Warn line of a read planning call that
// found no model runtime able to plan.
var ReadPlannerWithheldNoRuntime = Event{
	ID:                 "modelruntimeresolver.read_planner_withheld",
	Msg:                "context fabric read planner withheld: no model runtime",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per investigation: one per PlanReads call, and the engine calls the planner at most once per turn.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{ModelRuntimeNoModelConfiguredBasis}},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// DeploymentModelWithheld is the Warn line of a withheld turn that would have
// fallen through to the deployment model. The line carries no request id; it
// is attributed to the organization.
var DeploymentModelWithheld = Event{
	ID:                 "modelruntimeresolver.deployment_model_withheld",
	Msg:                "context fabric deployment model withheld at resolution",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"org_id"},
	UnboundedReason:    "one line per model call of a withheld turn that reaches the deployment default, and the line names the organization, not the request, so its scope spans every request of the organization.",
	BoundedAggregation: "one line per model call that would have used the deployment model in a withheld turn.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "org_config_support", Type: FieldBool, Presence: PresenceRequired},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: PlatformModelWithheldBasisVocabulary()},
	},
}

// ModelRuntimeNotSampled is the Warn line of a per-sample interpretation call
// whose resolved runtime cannot sample.
var ModelRuntimeNotSampled = Event{
	ID:                       "modelruntimeresolver.runtime_not_sampled",
	Msg:                      "context fabric model runtime does not support per-sample interpretation",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"org_id", "request_id"},
	UnboundedReason:          "one line per per-sample interpretation call the resolved runtime cannot serve, so the count follows the configured ensemble size and how often a turn interprets, which the request does not fix.",
	BoundedAggregation:       "one line per per-sample interpretation call that reaches a runtime without sampling.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "runtime_type", Type: FieldString, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// InterpretDrawRejected is the Info line of one interpretation draw the
// runtime rejected, written for each draw so a rejection a later redraw
// recovers from stays visible. The model's own fact kind is never logged: a
// kind outside the contract is the class "unrecognised", with its length.
var InterpretDrawRejected = Event{
	ID:                       "genkitruntime.interpret_draw_rejected",
	Msg:                      "context fabric interpret draw rejected",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	UnboundedReason:          "one line per rejected draw, so the count follows the configured redraw attempts and ensemble size of the deployment, which the request does not fix.",
	BoundedAggregation:       "one line per rejected interpretation draw.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "org_id_hash", Type: FieldString, Presence: PresenceRequired},
		{Key: "sample", Type: FieldInt, Presence: PresenceRequired},
		{Key: "attempt", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rejection_reason", Type: FieldString, Presence: PresenceRequired},
		{Key: "rejected_fact_kind", Type: FieldString, Presence: PresenceConditional, ClosedVocabulary: contextfabric.ProjectedRowsFactKindLogVocabulary(), Applicability: "written when the rejecting rule was fact_requirement_kind_invalid: a contract fact kind, or the class for any other kind"},
		{Key: "rejected_fact_kind_length", Type: FieldInt, Presence: PresenceConditional, Applicability: "written with rejected_fact_kind: the length in bytes of the kind the model proposed"},
	},
}
