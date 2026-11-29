package contextfabric

// ModelReceiptOutcome is the closed terminal outcome vocabulary of a
// ModelExecutionReceipt (ADR 0008 plus rate_limited and cancelled). The empty
// value is the declared not-reached sentinel of a decision line and is not a
// member.
type ModelReceiptOutcome string

const (
	ModelReceiptOutcomePendingValidation ModelReceiptOutcome = "pending_validation"
	ModelReceiptOutcomeSuccess           ModelReceiptOutcome = "success"
	ModelReceiptOutcomeFallback          ModelReceiptOutcome = "fallback"
	ModelReceiptOutcomeInvalidOutput     ModelReceiptOutcome = "invalid_output"
	ModelReceiptOutcomeRateLimited       ModelReceiptOutcome = "rate_limited"
	ModelReceiptOutcomeUnavailable       ModelReceiptOutcome = "unavailable"
	ModelReceiptOutcomeCancelled         ModelReceiptOutcome = "cancelled"
)

var modelReceiptOutcomes = [...]ModelReceiptOutcome{
	ModelReceiptOutcomePendingValidation, ModelReceiptOutcomeSuccess, ModelReceiptOutcomeFallback,
	ModelReceiptOutcomeInvalidOutput, ModelReceiptOutcomeRateLimited, ModelReceiptOutcomeUnavailable,
	ModelReceiptOutcomeCancelled,
}

// ModelReceiptOutcomeVocabulary returns the closed vocabulary in declared order.
func ModelReceiptOutcomeVocabulary() [len(modelReceiptOutcomes)]ModelReceiptOutcome {
	return modelReceiptOutcomes
}

var modelPrimaryFailures = [...]ModelReceiptOutcome{
	ModelReceiptOutcomeInvalidOutput, ModelReceiptOutcomeRateLimited, ModelReceiptOutcomeUnavailable,
	ModelReceiptOutcomeCancelled,
}

// ModelPrimaryFailureVocabulary returns the outcomes a primary leg's failure
// classification can take: the terminal outcomes a failed leg reports. The
// empty value (the primary did not fail) is not a member.
func ModelPrimaryFailureVocabulary() [len(modelPrimaryFailures)]ModelReceiptOutcome {
	return modelPrimaryFailures
}

// InterpretAxisSource says whether the interpretation's time axis came from
// the model or from the caller's default. The empty value (the call returned
// before the model output was read) is not a member.
type InterpretAxisSource string

const (
	InterpretAxisSourceDefault InterpretAxisSource = "default"
	InterpretAxisSourceModel   InterpretAxisSource = "model"
)

var interpretAxisSources = [...]InterpretAxisSource{InterpretAxisSourceDefault, InterpretAxisSourceModel}

// InterpretAxisSourceVocabulary returns the closed vocabulary in declared order.
func InterpretAxisSourceVocabulary() [len(interpretAxisSources)]InterpretAxisSource {
	return interpretAxisSources
}
