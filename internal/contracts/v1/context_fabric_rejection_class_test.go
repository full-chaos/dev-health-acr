package v1

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const expectedRejectionClassSchemaSites = 8

func TestRejectionClassEnumMatchesTheGoVocabularyInEverySchema(t *testing.T) {
	want := []string{}
	for _, class := range ContextFabricRejectionClasses() {
		want = append(want, string(class))
	}
	sort.Strings(want)
	if len(want) != 3 {
		t.Fatalf("vocabulary = %v, want grounding, format, citation", want)
	}
	sites := 0
	for _, root := range coverageDetailSchemaRoots {
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			path := filepath.Join(root, entry.Name())
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var document any
			if err := json.Unmarshal(raw, &document); err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			for _, got := range failurePropertyEnums(document, "rejection_class") {
				sites++
				sorted := append([]string(nil), got...)
				sort.Strings(sorted)
				if !equalStringSlices(sorted, want) {
					t.Errorf("%s: rejection_class does not match the Go vocabulary\n schema: %v\n     go: %v", path, sorted, want)
				}
			}
		}
	}
	if sites != expectedRejectionClassSchemaSites {
		t.Fatalf("found %d rejection_class sites in the schemas, want %d -- a schema gained or lost the property; update the pin deliberately", sites, expectedRejectionClassSchemaSites)
	}
}

func TestRejectionClassEnumMatchesTheGoVocabularyInTheOpenAPI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "openapi", "acr-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	found := failurePropertyEnums(document, "rejection_class")
	if len(found) != 1 {
		t.Fatalf("found %d rejection_class sites in the OpenAPI, want 1", len(found))
	}
	want := []string{}
	for _, class := range ContextFabricRejectionClasses() {
		want = append(want, string(class))
	}
	sort.Strings(want)
	sort.Strings(found[0])
	if !equalStringSlices(found[0], want) {
		t.Fatalf("OpenAPI rejection_class = %v, want %v", found[0], want)
	}
}

func TestACoverageDetailRejectionClassRidesOnlyOnARejectedSynthesisFailure(t *testing.T) {
	rejected := validDetailForCode(ContextFabricCoverageDetailSynthesisModelFailed)
	rejected.RejectionClass = ContextFabricRejectionGrounding
	if err := rejected.Validate(); err != nil {
		t.Fatalf("a rejected synthesis failure with a class: %v", err)
	}
	unknown := rejected
	unknown.RejectionClass = "other"
	if unknown.Validate() == nil {
		t.Fatal("a class outside the vocabulary validated")
	}
	notRejected := rejected
	notRejected.FailureClass, notRejected.RetryHint = ContextFabricSynthesisFailureModelOutputInvalid, ContextFabricRetryMaySucceed
	notRejected.Label = ComposeCoverageDetailLabel(notRejected)
	if notRejected.Validate() == nil {
		t.Fatal("a class on a failure that is not a rejection validated")
	}
	otherCode := validDetailForCode(ContextFabricCoverageDetailSynthesisInputBounded)
	otherCode.RejectionClass = ContextFabricRejectionFormat
	if otherCode.Validate() == nil {
		t.Fatal("a class on another coverage code validated")
	}
}

func TestSuppliedSynthesisRejectionDetailsAreTyped(t *testing.T) {
	valid := ContextFabricSuppliedSynthesisRejection{RejectionReason: "claim_invalid", RejectionClass: ContextFabricRejectionFormat}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"rejection_reason":"claim_invalid","rejection_class":"format"}` {
		t.Fatalf("wire shape = %s", raw)
	}
	for name, bad := range map[string]ContextFabricSuppliedSynthesisRejection{
		"no reason":         {RejectionClass: ContextFabricRejectionFormat},
		"unknown the class": {RejectionReason: "claim_invalid", RejectionClass: "other"},
	} {
		if bad.Validate() == nil {
			t.Errorf("%s validated", name)
		}
	}
}
