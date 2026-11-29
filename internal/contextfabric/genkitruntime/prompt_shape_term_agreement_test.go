package genkitruntime

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// promptShapeWord reads the shape the prompt states for one expression kind.
func promptShapeWord(t *testing.T, kind contextfabric.SubjectExpressionKind) contextfabric.InvestigationShape {
	t.Helper()
	marker := "\n- " + string(kind) + ": shape "
	at := strings.Index(interpretationSystemPrompt, marker)
	if at < 0 {
		t.Fatalf("the prompt has no shape line for %q", kind)
	}
	rest := interpretationSystemPrompt[at+len(marker):]
	end := strings.IndexAny(rest, ",. ")
	if end < 0 {
		t.Fatalf("shape line for %q is not terminated", kind)
	}
	return contextfabric.InvestigationShape(rest[:end])
}

// wireOutputFor writes the model output the prompt asks for on one worked
// example: the frame plus the flat fields restated from its expression.
func wireOutputFor(t *testing.T, example scopedMemberExample, shape contextfabric.InvestigationShape, expression contextfabric.SubjectExpression) interpretationOutput {
	t.Helper()
	frame := scopedMemberExampleFrames[example.Question]
	raw := map[string]any{
		"shape":                string(shape),
		"requested_judgment":   "survey",
		"time_context":         map[string]any{"axis": "current"},
		"fact_requirements":    []any{map[string]any{"kind": "status"}},
		"clarification_needed": false,
		"question_frame": map[string]any{
			"goals":              json.RawMessage(frame.goals),
			"subject_expression": json.RawMessage(example.Expression),
			"temporal":           frame.temporal,
		},
		"subject_terms": expression.SubjectTerms(),
	}
	if comparison := expression.ComparisonTerms(); len(comparison) > 0 {
		raw["comparison_terms"] = comparison
	}
	if expression.Kind == contextfabric.SubjectExpressionChildrenOfScope {
		raw["scope_anchor_term"] = expression.Scoped.AnchorTerms[0]
		raw["scope_anchor_kind"] = example.AnchorKind
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var output interpretationOutput
	if err := json.Unmarshal(encoded, &output); err != nil {
		t.Fatalf("example %q: %v", example.Question, err)
	}
	return output
}

// Each worked example, written out as the prompt's own shape and flat-field
// rules say, is read back by the service as the same subject: the shape the
// prompt states for the kind is the shape the service derives, and the flat
// terms, comparison terms and anchor fields equal what the frame holds.
func TestScopedMemberExamplesRestateAsFlatFieldsTheServiceReadsBack(t *testing.T) {
	t.Parallel()
	for _, example := range interpretationScopedMemberExamples {
		capture := sanitizedExampleFrame(t, example)
		expression := capture.Frame.SubjectExpression
		output := wireOutputFor(t, example, promptShapeWord(t, expression.Kind), expression)

		interpreted, err := output.toDomain(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent})
		if err != nil {
			t.Errorf("example %q: the service refuses the restated output: %v", example.Question, err)
			continue
		}
		if divergence, diverged := contextfabric.ShapeAgreement(interpreted.Shape, expression); diverged {
			t.Errorf("example %q: the prompt's shape %q diverges from the derived %q", example.Question, divergence.Emitted, divergence.Derived)
		}
		if got, want := strings.Join(interpreted.SubjectTerms, "|"), strings.Join(expression.SubjectTerms(), "|"); got != want {
			t.Errorf("example %q: subject_terms %q, the expression holds %q", example.Question, got, want)
		}
		if got, want := strings.Join(interpreted.ComparisonTerms, "|"), strings.Join(expression.ComparisonTerms(), "|"); got != want {
			t.Errorf("example %q: comparison_terms %q, the expression holds %q", example.Question, got, want)
		}

		family := sanitizeFamilyOutput(output)
		scoped := expression.Kind == contextfabric.SubjectExpressionChildrenOfScope
		if !scoped {
			if family.ScopeAnchorTerm != "" || family.ScopeAnchorKind != "" {
				t.Errorf("example %q: anchor fields on a %s expression", example.Question, expression.Kind)
			}
			continue
		}
		if family.ScopeAnchorTerm != expression.Scoped.AnchorTerms[0] {
			t.Errorf("example %q: scope_anchor_term %q, the first anchor term is %q", example.Question, family.ScopeAnchorTerm, expression.Scoped.AnchorTerms[0])
		}
		if family.ScopeAnchorKindUnrecognized {
			t.Errorf("example %q: scope_anchor_kind %q is not a subject kind", example.Question, example.AnchorKind)
		}
		if kept := contextfabric.ScopeAnchorRetrievalKind(&capture.Frame, family.ScopeAnchorKind); kept != family.ScopeAnchorKind {
			t.Errorf("example %q: retrieval keeps anchor kind %q, the flat field says %q", example.Question, kept, family.ScopeAnchorKind)
		}
	}
}

// The control for the test above: a shape the prompt does not state for the
// kind is a divergence the service detects, so the agreement is not vacuous.
func TestScopedMemberExampleShapeControlDetectsADivergence(t *testing.T) {
	t.Parallel()
	for _, example := range interpretationScopedMemberExamples {
		expression := sanitizedExampleFrame(t, example).Frame.SubjectExpression
		stated := promptShapeWord(t, expression.Kind)
		other := contextfabric.ShapeOpen
		if stated == other {
			other = contextfabric.ShapeSingleSubject
		}
		if _, diverged := contextfabric.ShapeAgreement(other, expression); !diverged {
			t.Errorf("example %q: shape %q against %q was not detected as a divergence", example.Question, other, stated)
		}
	}
}

var promptKindWordPattern = regexp.MustCompile(`"([a-z ]+)"(?: and "([a-z ]+)")?(?:, "([a-z ]+)")? (?:says?|say) [a-z_]+`)

// No example term carries a kind word the prompt itself teaches: the closed
// subject-kind vocabulary (singular and plural) and every quoted word the
// prompt says names a kind.
func TestScopedMemberExampleTermsCarryNoKindWordTheServiceVocabularyNames(t *testing.T) {
	t.Parallel()
	words := map[string]bool{}
	for _, kind := range contractsv1.ContextFabricSubjectKindVocabulary() {
		for _, vocabulary := range []contractsv1.ContextFabricVocabulary{contractsv1.ContextFabricVocabularySubjectKind, contractsv1.ContextFabricVocabularySubjectKindPlural} {
			if label, ok := contractsv1.ContextFabricVocabularyLabel(vocabulary, string(kind)); ok {
				words[strings.ToLower(label)] = true
			}
		}
	}
	for _, match := range promptKindWordPattern.FindAllStringSubmatch(interpretationSystemPrompt, -1) {
		for _, word := range match[1:] {
			if word != "" {
				words[word] = true
			}
		}
	}
	if len(words) < 10 {
		t.Fatalf("only %d kind words found; the vocabulary or the prompt phrasing changed", len(words))
	}
	for _, example := range interpretationScopedMemberExamples {
		for _, term := range sanitizedExampleFrame(t, example).Frame.SubjectExpression.SubjectTerms() {
			for _, field := range strings.FieldsFunc(strings.ToLower(term), func(r rune) bool { return r == ' ' || r == '/' || r == '-' }) {
				if words[field] {
					t.Errorf("example %q: term %q carries the kind word %q", example.Question, term, field)
				}
			}
			if words[strings.ToLower(term)] {
				t.Errorf("example %q: term %q is a kind word", example.Question, term)
			}
		}
	}
}
