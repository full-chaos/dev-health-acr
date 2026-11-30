package contextfabric

import (
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// The closed vocabularies of the group read, budget lever, fact retention and
// offer phrasing lines, exported so the event specification reads them from
// the producer's own constants. line_vocab_drift_test.go holds each one equal
// to the constants of its type.

// GroupReadRefusalLogVocabulary is the closed set of group read refusals a line names; the empty refusal is a read that was not refused, and a value outside the set is logged as the class.
func GroupReadRefusalLogVocabulary() []string {
	return append(planLineStrings(GroupReadRefusalNone, GroupReadRefusalOverContractBound, GroupReadRefusalNoGroupAdmitted,
		GroupReadRefusalAuthorizationUnavailable, GroupReadRefusalNoReadRequirement, GroupReadRefusalMetadataConflict,
		GroupReadRefusalReadFailed), logUnclassified)
}

// GroupReadDisclosureLogVocabulary is the closed set of group read disclosures a line names, and the class a value outside it is logged as.
func GroupReadDisclosureLogVocabulary() []string {
	return append(planLineStrings(GroupReadDisclosureNone, GroupReadDisclosureUnread, GroupReadDisclosureOverBound), logUnclassified)
}

// GroupReadArmLogVocabulary is the closed set of reads a coverage state line names, and the class a value outside it is logged as.
func GroupReadArmLogVocabulary() []string {
	return append(planLineStrings(GroupReadArmMember, GroupReadArmGroup), logUnclassified)
}

// SourceStateLogVocabulary is the closed set of published source states a coverage state line names, and the class a value outside it is logged as.
func SourceStateLogVocabulary() []string {
	return append(planLineStrings(contractsv1.ContextFabricSourceAvailable, contractsv1.ContextFabricSourceStale,
		contractsv1.ContextFabricSourceUnavailable, contractsv1.ContextFabricSourceUnconfigured, contractsv1.ContextFabricSourceUnauthorized,
		contractsv1.ContextFabricSourceNoData, contractsv1.ContextFabricSourceTruncated, contractsv1.ContextFabricSourceConflicted,
		contractsv1.ContextFabricSourceNotApplicable, contractsv1.ContextFabricSourcePruned), logUnclassified)
}

// ClosedKindTokenVocabulary is the closed set of kinds a kind rendered through the published kind vocabulary names: a contract kind, or the class for any other value.
func ClosedKindTokenVocabulary() []string {
	all := contractsv1.ContextFabricSubjectKindVocabulary()
	return append(planLineStrings(all[:]...), boundaryKindUnclassified)
}

// RefusalBasisLogVocabulary is the closed set of wire refusal bases a line names; the empty basis is a gate that refused nothing.
func RefusalBasisLogVocabulary() []string {
	all := contractsv1.ContextFabricRefusalBasisVocabulary()
	return append([]string{""}, planLineStrings(all[:]...)...)
}

// FactRowTruncationDeclinedVocabulary is the closed set of reasons the fact row lever declined; the empty reason is a lever that served.
func FactRowTruncationDeclinedVocabulary() []string {
	return planLineStrings(FactRowTruncationNotApplicable, FactRowTruncationNotBytesAxis, FactRowTruncationNothingTruncatable,
		FactRowTruncationInsufficient, FactRowTruncationUnmeasurable, FactRowTruncationInvalidResult)
}

// ClaimDepthDeclinedVocabulary is the closed set of reasons the claim depth lever declined; the empty reason is a lever that served.
func ClaimDepthDeclinedVocabulary() []string {
	return planLineStrings(ClaimDepthNotApplicable, ClaimDepthNotItemsAxis, ClaimDepthNoCohort, ClaimDepthNothingCuttable,
		ClaimDepthInsufficient, ClaimDepthUnmeasurable, ClaimDepthInvalidResult)
}

// PathDropDeclinedVocabulary is the closed set of reasons the path drop lever declined; the empty reason is a lever that served.
func PathDropDeclinedVocabulary() []string {
	return planLineStrings(PathDropNotApplicable, PathDropNotBytesAxis, PathDropNothingDroppable, PathDropInsufficient,
		PathDropUnmeasurable, PathDropInvalidResult)
}

// MemberCutDeclinedVocabulary is the closed set of reasons a member cut declined; the empty reason is a cut that served.
func MemberCutDeclinedVocabulary() []string {
	return planLineStrings(MemberCutNotApplicable, MemberCutNotItemsAxis, MemberCutNoCohort, MemberCutClientSynthesis,
		MemberCutCohortKind, MemberCutNoStatedOrder, MemberCutNothingCuttable, MemberCutNoSynthesisTime, MemberCutStillOver,
		MemberCutNamesCutMember, MemberCutSynthesisFailed, MemberCutWithheld)
}

// MemberCutKeepBasisLogVocabulary is the closed set of ways a member cut sized what it keeps; the empty basis is a cut that did not size one.
func MemberCutKeepBasisLogVocabulary() []string {
	return append([]string{""}, planLineStrings(MemberCutKeepMeasured, MemberCutKeepHalf)...)
}

// OfferPhrasingOutcomeVocabulary is the closed set of offer phrasing guard outcomes.
func OfferPhrasingOutcomeVocabulary() []string {
	return planLineStrings(OfferPhrasingGenerated, OfferPhrasingRejectedByGuard, OfferPhrasingFellBackStructural,
		OfferPhrasingCallFailed, OfferPhrasingWithheld)
}

// ModelOperationLogVocabulary is the closed set of model operations a receipt names; the empty operation is a call that never reached a runtime.
func ModelOperationLogVocabulary() []string {
	return append([]string{""}, planLineStrings(ModelOperationInterpret, ModelOperationSynthesize, ModelOperationPhraseOffers, ModelOperationPlanReads)...)
}
