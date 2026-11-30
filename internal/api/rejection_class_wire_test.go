package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	cf "github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// The engine path serves a rejected model synthesis as a degraded 200. The
// synthesis_model_failed detail carries the coarse class of the rule that
// rejected the last draft and whether a fresh draw may pass. The fine rule
// token is never on the wire.
func TestADegradedAnswerForARejectedSynthesisCarriesItsRejectionClass(t *testing.T) {
	cases := []struct {
		name      string
		reason    cf.SynthesisRejectionReason
		wantClass contractsv1.ContextFabricRejectionClass
	}{
		{name: "a claim that contradicts the canonical value", reason: cf.RejectionReasonClaimValueContradicts, wantClass: contractsv1.ContextFabricRejectionGrounding},
		{name: "a citation the input does not hold", reason: cf.RejectionReasonEvidenceUnknown, wantClass: contractsv1.ContextFabricRejectionCitation},
		{name: "a malformed driver", reason: cf.RejectionReasonDriverInvalid, wantClass: contractsv1.ContextFabricRejectionFormat},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			cause := cf.NewSynthesisRejection(testCase.reason, fmt.Errorf("%w: %w: synthetic rejection", cf.ErrSynthesisRejected, cf.ErrModelOutput))
			logs := &bytes.Buffer{}
			app, token := teamSynthesisApp(t, scriptedSynthesisModel{err: cause, receipt: true}, nil, teamExpander{targets: 3, complete: true, workItemsOnly: true}, logs)

			response := postTeamQuestion(t, app, token)

			result := decodeTeamAnswer(t, response, logs)
			var failure *cf.CoverageDetail
			for index := range result.Coverage.Details {
				if result.Coverage.Details[index].Code == contractsv1.ContextFabricCoverageDetailSynthesisModelFailed {
					failure = &result.Coverage.Details[index]
				}
			}
			if failure == nil || failure.FailureClass != contractsv1.ContextFabricSynthesisFailureRejected {
				t.Fatalf("coverage.details = %+v, want one synthesis_model_failed with failure_class synthesis_rejected", result.Coverage.Details)
			}
			if failure.RejectionClass != testCase.wantClass || failure.Retryable == nil || !*failure.Retryable {
				t.Fatalf("rejection_class = %q retryable = %v, want %q and true", failure.RejectionClass, failure.Retryable, testCase.wantClass)
			}
			body := response.Body.String()
			if !strings.Contains(body, `"rejection_class":"`+string(testCase.wantClass)+`"`) {
				t.Fatalf("the served body does not carry rejection_class %q: %s", testCase.wantClass, body)
			}
			if strings.Contains(body, string(testCase.reason)) {
				t.Fatalf("the served body carries the fine reason %q", testCase.reason)
			}
		})
	}

	t.Run("a rejection the vocabulary cannot place carries no class", func(t *testing.T) {
		logs := &bytes.Buffer{}
		cause := fmt.Errorf("%w: %w: synthetic rejection", cf.ErrSynthesisRejected, cf.ErrModelOutput)
		app, token := teamSynthesisApp(t, scriptedSynthesisModel{err: cause, receipt: true}, nil, teamExpander{targets: 3, complete: true, workItemsOnly: true}, logs)

		response := postTeamQuestion(t, app, token)

		decodeTeamAnswer(t, response, logs)
		if strings.Contains(response.Body.String(), "rejection_class") {
			t.Fatalf("an unplaced rejection was given a class: %s", response.Body.String())
		}
	})

	t.Run("a model failure that is not a rejection carries no class", func(t *testing.T) {
		logs := &bytes.Buffer{}
		cause := fmt.Errorf("%w: provider status", cf.ErrModelOutput)
		app, token := teamSynthesisApp(t, scriptedSynthesisModel{err: cause, receipt: true}, nil, teamExpander{targets: 3, complete: true, workItemsOnly: true}, logs)

		response := postTeamQuestion(t, app, token)

		decodeTeamAnswer(t, response, logs)
		if strings.Contains(response.Body.String(), "rejection_class") {
			t.Fatalf("a model_output_invalid answer was given a rejection class: %s", response.Body.String())
		}
	})
}

// A rejected client-written draft is answered 422 synthesis_rejected with a
// typed details shape: the rejection_reason that shipped before, and the
// additive coarse class and retryable.
func TestASuppliedSynthesisRejectionCarriesItsRejectionClass(t *testing.T) {
	project := writeBackProject()
	cases := []struct {
		name      string
		mutate    func(*cf.SynthesisDraft)
		unknown   bool
		wantClass contractsv1.ContextFabricRejectionClass
	}{
		{name: "a fact value the input does not hold", mutate: func(d *cf.SynthesisDraft) {
			d.ClaimedFacts[0].Value = cf.ScalarValue{Boolean: boolPointer(true)}
		}, wantClass: contractsv1.ContextFabricRejectionGrounding},
		{name: "an unknown field", unknown: true, wantClass: contractsv1.ContextFabricRejectionFormat},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			rig := newWriteBackRouteRig(t)
			first := rig.firstCall(t)
			draft := writeBackDraft(project, writeBackMarker)
			if testCase.mutate != nil {
				testCase.mutate(&draft)
			}
			raw := writeBackOutputJSON(t, draft)
			if testCase.unknown {
				var document map[string]any
				if err := json.Unmarshal(raw, &document); err != nil {
					t.Fatal(err)
				}
				document["extra_field"] = "x"
				var err error
				if raw, err = json.Marshal(document); err != nil {
					t.Fatal(err)
				}
			}

			recorder := rig.writeBack(t, first.SynthesisInput, raw, nil)

			body := decodeRefusal(t, recorder, http.StatusUnprocessableEntity, "synthesis_rejected")
			detailsRaw, err := json.Marshal(body.Error.Details)
			if err != nil {
				t.Fatal(err)
			}
			var details contractsv1.ContextFabricSuppliedSynthesisRejection
			if err := json.Unmarshal(detailsRaw, &details); err != nil {
				t.Fatal(err)
			}
			if err := details.Validate(); err != nil {
				t.Fatalf("details are not the typed shape: %v", err)
			}
			if details.RejectionClass != testCase.wantClass || details.Retryable == nil || !*details.Retryable {
				t.Fatalf("details = %s, want rejection_class %q and retryable true", detailsRaw, testCase.wantClass)
			}
		})
	}
}
