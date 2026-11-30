package v1

import "fmt"

// ContextFabricRejectionClass is the closed, coarse vocabulary that names why
// a synthesis draft was rejected. It is the only rejection vocabulary a
// rejected-answer surface serves under rejection_class: the fine rule tokens
// stay in the server log.
type ContextFabricRejectionClass string

const (
	// ContextFabricRejectionGrounding: a claim, a subject or a derived value
	// did not match the facts the draft was written from.
	ContextFabricRejectionGrounding ContextFabricRejectionClass = "grounding"
	// ContextFabricRejectionFormat: the draft was malformed, or set a field
	// the model does not own.
	ContextFabricRejectionFormat ContextFabricRejectionClass = "format"
	// ContextFabricRejectionCitation: the draft cited evidence that is not
	// part of the input.
	ContextFabricRejectionCitation ContextFabricRejectionClass = "citation"
)

var contextFabricRejectionClasses = [...]ContextFabricRejectionClass{
	ContextFabricRejectionGrounding,
	ContextFabricRejectionFormat,
	ContextFabricRejectionCitation,
}

// ContextFabricRejectionClasses returns the closed vocabulary in published
// order (array return = caller gets a copy).
func ContextFabricRejectionClasses() [len(contextFabricRejectionClasses)]ContextFabricRejectionClass {
	return contextFabricRejectionClasses
}

func ValidContextFabricRejectionClass(class ContextFabricRejectionClass) bool {
	for _, known := range contextFabricRejectionClasses {
		if known == class {
			return true
		}
	}
	return false
}

// ContextFabricSuppliedSynthesisRejection is the typed details of the 422
// synthesis_rejected a rejected client-written draft is answered with.
// RejectionReason is the fine token that shipped before the coarse class;
// RejectionClass and Retryable are additive.
type ContextFabricSuppliedSynthesisRejection struct {
	RejectionReason string                      `json:"rejection_reason"`
	RejectionClass  ContextFabricRejectionClass `json:"rejection_class,omitempty"`
	Retryable       *bool                       `json:"retryable,omitempty"`
}

func (r ContextFabricSuppliedSynthesisRejection) Validate() error {
	if r.RejectionReason == "" {
		return fmt.Errorf("supplied synthesis rejection requires rejection_reason")
	}
	return validateRejectionClassPair(r.RejectionClass, r.Retryable)
}

// validateRejectionClassPair: rejection_class and retryable ride together or
// not at all, and the class is a member of the closed vocabulary.
func validateRejectionClassPair(class ContextFabricRejectionClass, retryable *bool) error {
	if class == "" && retryable == nil {
		return nil
	}
	if class == "" || retryable == nil {
		return fmt.Errorf("rejection_class and retryable are required together")
	}
	if !ValidContextFabricRejectionClass(class) {
		return fmt.Errorf("rejection class %q is invalid", class)
	}
	return nil
}
