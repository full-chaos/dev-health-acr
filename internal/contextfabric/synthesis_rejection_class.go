package contextfabric

import contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"

// synthesisRejectionClasses maps every fine rejection reason to the coarse
// class served on the wire. Every reason in the vocabulary except
// RejectionReasonUnclassified has a row; a new reason fails
// TestEverySynthesisRejectionReasonHasAWireClass until it is mapped here.
var synthesisRejectionClasses = map[SynthesisRejectionReason]contractsv1.ContextFabricRejectionClass{
	RejectionReasonClaimValueContradicts:        contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonClaimFieldUnobserved:         contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonClaimNoCanonicalFact:         contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonClaimDerivationInputUnknown:  contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonClaimDerivationValueMismatch: contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonClaimSubjectOutOfScope:       contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonClaimSubjectLabelMismatch:    contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonDriverSubjectOutOfScope:      contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonDriverSubjectLabelMismatch:   contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonDriverPathUnknown:            contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonDriverClaimUngrounded:        contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonDriverGroupMemberForeign:     contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonFindingSubjectOutOfScope:     contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonFindingSubjectLabelMismatch:  contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonFindingClaimUngrounded:       contractsv1.ContextFabricRejectionGrounding,
	RejectionReasonFreeTextInstantUngrounded:    contractsv1.ContextFabricRejectionGrounding,

	RejectionReasonEvidenceUnknown:        contractsv1.ContextFabricRejectionCitation,
	RejectionReasonDriverEvidenceUnknown:  contractsv1.ContextFabricRejectionCitation,
	RejectionReasonFindingEvidenceUnknown: contractsv1.ContextFabricRejectionCitation,

	RejectionReasonStatusInvalid:                    contractsv1.ContextFabricRejectionFormat,
	RejectionReasonOutputSchemaMismatch:             contractsv1.ContextFabricRejectionFormat,
	RejectionReasonClaimInvalid:                     contractsv1.ContextFabricRejectionFormat,
	RejectionReasonClaimRowsModelAuthored:           contractsv1.ContextFabricRejectionFormat,
	RejectionReasonClaimTimeSeriesRowsModelAuthored: contractsv1.ContextFabricRejectionFormat,
	RejectionReasonClaimIDDuplicate:                 contractsv1.ContextFabricRejectionFormat,
	RejectionReasonClaimIDReservedNamespace:         contractsv1.ContextFabricRejectionFormat,
	RejectionReasonDriverInvalid:                    contractsv1.ContextFabricRejectionFormat,
	RejectionReasonFindingInvalid:                   contractsv1.ContextFabricRejectionFormat,
}

// SynthesisRejectionClassOf classifies the rejection err carries. It reports
// false for an error with no named reason (or the unclassified one): a rejection
// the vocabulary cannot place is not given a class.
func SynthesisRejectionClassOf(err error) (contractsv1.ContextFabricRejectionClass, bool) {
	class, ok := synthesisRejectionClasses[SynthesisRejectionReasonOf(err)]
	if !ok {
		return "", false
	}
	return class, true
}
