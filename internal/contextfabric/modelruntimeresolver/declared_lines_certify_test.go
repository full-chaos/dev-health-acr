package modelruntimeresolver_test

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec/certify"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/modelruntimeresolver"
	"github.com/full-chaos/dev-health-acr/internal/observability"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// TestTheResolverLinesCertify drives each resolver line through the
// production resolver and a slog JSON handler and certifies the bytes against
// its declaration.
func TestTheResolverLinesCertify(t *testing.T) {
	t.Parallel()
	const requestID = "req_0123456789abcdef0123456789abcdef"
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	unsupported := func(context.Context, contextfabric.ResolvedOrgModelConfig) (contextfabric.ModelRuntime, error) {
		t.Fatal("no organization runtime is built here")
		return nil, nil
	}

	// A deployment runtime that can neither phrase, plan nor sample.
	plain := modelruntimeresolver.New(&fakeRuntime{name: "deployment"}, nil, unsupported)
	plain.Logger = logger
	if _, _, err := plain.PhraseStructureOffers(context.Background(), storage.Principal{OrgID: "org-phrase"}, contextfabric.StructureOfferPhrasingInput{RequestID: "req-phrase"}); err == nil {
		t.Fatal("phrasing on a runtime that cannot phrase must fail")
	}
	if _, _, err := plain.PlanReads(context.Background(), storage.Principal{OrgID: "org-plan"}, contextfabric.ReadPlanningInput{RequestID: "req-plan"}); err == nil {
		t.Fatal("planning on a runtime that cannot plan must fail")
	}
	sampled := observability.WithRequestID(context.Background(), requestID)
	if _, _, err := plain.InterpretQuestionForSample(sampled, storage.Principal{OrgID: "org-sample"}, contextfabric.InvestigationRequest{}, 0); err == nil {
		t.Fatal("a runtime that cannot sample must fail the per-sample call")
	}
	if _, _, err := plain.InterpretQuestionForSample(context.Background(), storage.Principal{OrgID: "org-sample-bare"}, contextfabric.InvestigationRequest{}, 0); err == nil {
		t.Fatal("a runtime that cannot sample must fail the per-sample call")
	}

	// A withheld turn with no organization model, with and without a basis.
	withheld := modelruntimeresolver.New(&fakeRuntime{name: "deployment"}, noOrgModelConfig{}, unsupported)
	withheld.Logger = logger
	if _, _, err := withheld.InterpretQuestion(contextfabric.WithPlatformModelWithheldBasis(context.Background(), "own_model_gate_closed"),
		storage.Principal{OrgID: "org-withheld"}, contextfabric.InvestigationRequest{}); err == nil {
		t.Fatal("a withheld turn must not reach the deployment model")
	}
	bare := modelruntimeresolver.New(&fakeRuntime{name: "deployment"}, nil, unsupported)
	bare.Logger = logger
	if _, _, err := bare.InterpretQuestion(contextfabric.WithPlatformModelWithheld(context.Background()),
		storage.Principal{OrgID: "org-withheld-bare"}, contextfabric.InvestigationRequest{}); err == nil {
		t.Fatal("a withheld turn must not reach the deployment model")
	}

	log, err := certify.Parse(buf.Bytes())
	if err != nil {
		t.Fatalf("certify.Parse() error = %v", err)
	}
	for _, assertion := range []certify.Assertion{
		{Event: eventspec.OfferPhrasingWithheldNoRuntime, Want: map[string]any{
			"request_id": "req-phrase", "org_id": "org-phrase", "basis": eventspec.ModelRuntimeNoModelConfiguredBasis}},
		{Event: eventspec.ReadPlannerWithheldNoRuntime, Want: map[string]any{
			"request_id": "req-plan", "org_id": "org-plan", "basis": eventspec.ModelRuntimeNoModelConfiguredBasis}},
		{Event: eventspec.ModelRuntimeNotSampled, Want: map[string]any{"org_id": "org-sample", "request_id": requestID}},
		{Event: eventspec.ModelRuntimeNotSampled, Want: map[string]any{"org_id": "org-sample-bare"}, NoAttribution: []string{"request_id"}},
		{Event: eventspec.DeploymentModelWithheld, Want: map[string]any{
			"org_id": "org-withheld", "org_config_support": true, "basis": "own_model_gate_closed"}},
		{Event: eventspec.DeploymentModelWithheld, Want: map[string]any{
			"org_id": "org-withheld-bare", "org_config_support": false, "basis": ""}},
	} {
		if _, err := certify.Certify(log, assertion); err != nil {
			t.Errorf("certify %s: %v", assertion.Event.ID, err)
		}
	}
}
