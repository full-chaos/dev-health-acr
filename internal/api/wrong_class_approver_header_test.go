package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/auth"
)

// The pinned ops credential-classes.json names X-ACR-Approver-Reference as the
// second dedicated header of acr_web_assertion (ops CHAOS-13640). The gate must
// present it alone on its own request, as ops wrongclass.CarriersFor does, so a
// row that does not accept acr_web_assertion is shown that header too.
func TestWrongClassGateDrivesEveryHeaderOfTheWebAssertionClass(t *testing.T) {
	classesRaw, schemaRaw := wcgContractInputs(t)
	vocabulary, err := wcgVocabulary(schemaRaw)
	if err != nil {
		t.Fatal(err)
	}
	classes, err := wcgLoadClasses(classesRaw, vocabulary)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(classes, func(c wcgClass) bool { return c.ID == wcgWebAssertion })
	if i < 0 {
		t.Fatalf("the pinned registry has no class %s", wcgWebAssertion)
	}
	headers := classes[i].names("dedicated_header")
	for _, want := range []string{auth.WebAssertionHeader, auth.ApproverReferenceHeader} {
		if !slices.ContainsFunc(headers, func(h string) bool { return http.CanonicalHeaderKey(h) == http.CanonicalHeaderKey(want) }) {
			t.Errorf("the pinned %s markers %v do not name %s", wcgWebAssertion, headers, want)
		}
	}
	carriers, ok, err := wcgCarriersFor(classes[i], func(alg, typ string) string { return "h." + alg + typ + ".s" })
	if err != nil || !ok {
		t.Fatalf("carriers ok %v err %v", ok, err)
	}
	var driven []string
	for _, c := range carriers {
		if c.Class != wcgWebAssertion || c.Value != wcgFiller || c.BodyField != "" {
			t.Errorf("carrier %+v is not the class's header alone with the filler", c)
		}
		driven = append(driven, http.CanonicalHeaderKey(c.Header))
	}
	want := []string{http.CanonicalHeaderKey(auth.WebAssertionHeader), http.CanonicalHeaderKey(auth.ApproverReferenceHeader)}
	if !slices.Equal(driven, want) {
		t.Fatalf("driven headers %v, want %v", driven, want)
	}
}

func TestWrongClassCarriersForGivesOneCarrierPerDedicatedHeader(t *testing.T) {
	mint := func(alg, typ string) string { return "h." + alg + typ + ".s" }
	two := wcgClass{ID: "c", Markers: []wcgMarker{{Kind: "dedicated_header", Name: "X-A"}, {Kind: "jwt_header_typ", Name: "t"}, {Kind: "dedicated_header", Name: "X-B"}}}
	got, ok, err := wcgCarriersFor(two, mint)
	if err != nil || !ok || len(got) != 2 || got[0].Header != "X-A" || got[1].Header != "X-B" || got[1].Value != wcgFiller || got[1].Class != "c" {
		t.Fatalf("two headers: %+v ok %v err %v", got, ok, err)
	}
	prefixed := wcgClass{ID: "p", Markers: []wcgMarker{{Kind: "credential_prefix", Name: "pre_"}, {Kind: "dedicated_header", Name: "X-A"}, {Kind: "dedicated_header", Name: "X-B"}}}
	if got, ok, err := wcgCarriersFor(prefixed, mint); err != nil || !ok || len(got) != 1 || got[0].Header != wcgAuthorization {
		t.Fatalf("a class carried in Authorization gives its one carrier: %+v ok %v err %v", got, ok, err)
	}
	if got, ok, err := wcgCarriersFor(wcgClass{ID: "q", Markers: []wcgMarker{{Kind: "grant_type", Name: "g"}}}, mint); err != nil || ok || got != nil {
		t.Fatalf("a qualifier-only class has no carrier: %+v ok %v err %v", got, ok, err)
	}
}
