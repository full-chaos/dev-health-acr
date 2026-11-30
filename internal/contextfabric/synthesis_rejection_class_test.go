package contextfabric

import (
	"errors"
	"fmt"
	"testing"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// A reason added to the fine vocabulary fails here until it is mapped to a
// wire class.
func TestEverySynthesisRejectionReasonHasAWireClass(t *testing.T) {
	for reason := range canonicalSynthesisRejectionReasons {
		class, mapped := synthesisRejectionClasses[reason]
		if reason == RejectionReasonUnclassified {
			if mapped {
				t.Errorf("%q has a wire class; a rejection the vocabulary cannot place is given none", reason)
			}
			continue
		}
		if !mapped {
			t.Errorf("rejection reason %q has no wire class; map it in synthesisRejectionClasses", reason)
			continue
		}
		if !contractsv1.ValidContextFabricRejectionClass(class) {
			t.Errorf("rejection reason %q maps to %q, which is not in the wire vocabulary", reason, class)
		}
	}
	for reason := range synthesisRejectionClasses {
		if !ValidSynthesisRejectionReason(reason) {
			t.Errorf("synthesisRejectionClasses holds %q, which is not a rejection reason", reason)
		}
	}
}

func TestSynthesisRejectionWireOfNamedExamples(t *testing.T) {
	cause := fmt.Errorf("%w: synthetic", ErrSynthesisRejected)
	for reason, want := range map[SynthesisRejectionReason]contractsv1.ContextFabricRejectionClass{
		RejectionReasonClaimValueContradicts: contractsv1.ContextFabricRejectionGrounding,
		RejectionReasonClaimFieldUnobserved:  contractsv1.ContextFabricRejectionGrounding,
		RejectionReasonEvidenceUnknown:       contractsv1.ContextFabricRejectionCitation,
		RejectionReasonDriverInvalid:         contractsv1.ContextFabricRejectionFormat,
		RejectionReasonFindingInvalid:        contractsv1.ContextFabricRejectionFormat,
		RejectionReasonStatusInvalid:         contractsv1.ContextFabricRejectionFormat,
	} {
		wire, ok := SynthesisRejectionWireOf(fmt.Errorf("wrapped: %w", NewSynthesisRejection(reason, cause)))
		if !ok || wire.Class != want || !wire.Retryable {
			t.Errorf("%s: wire = %+v ok = %v, want class %s retryable", reason, wire, ok, want)
		}
	}
	if _, ok := SynthesisRejectionWireOf(errors.New("no reason")); ok {
		t.Error("an error with no named reason was given a class")
	}
	if _, ok := SynthesisRejectionWireOf(NewSynthesisRejection(RejectionReasonUnclassified, cause)); ok {
		t.Error("the unclassified reason was given a class")
	}
}
