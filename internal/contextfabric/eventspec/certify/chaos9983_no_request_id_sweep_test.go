package certify

import (
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
)

func conditionalRequestIDAttribution(ev eventspec.Event) bool {
	field, ok := fieldForKey(ev, "request_id")
	if !ok || field.Presence != eventspec.PresenceConditional {
		return false
	}
	return contains(ev.Attribution, "request_id")
}

// TestEveryConditionalRequestIDEventCertifiesWithoutARequestID sweeps every
// declared event that attributes on a conditional request_id: its canonical
// line written without the id certifies under NoAttribution, and the same
// assertion refuses the line when it carries an id.
func TestEveryConditionalRequestIDEventCertifiesWithoutARequestID(t *testing.T) {
	swept := 0
	for _, ev := range eventspec.All {
		if !conditionalRequestIDAttribution(ev) {
			continue
		}
		swept++
		base := canonicalLineFor(ev)
		want := attributionWant(ev, base)
		delete(want, "request_id")

		withoutID := deepCopyLine(t, base)
		delete(withoutID, "request_id")
		assertion := Assertion{Event: ev, Want: want, NoAttribution: []string{"request_id"}}
		if _, err := certifyRecovered(t, logFromLine(t, withoutID), assertion); err != nil {
			t.Errorf("%s: a line without a request id was refused under NoAttribution: %v", ev.ID, err)
		}

		withID := deepCopyLine(t, base)
		withID["request_id"] = "sweep-request"
		if _, err := certifyRecovered(t, logFromLine(t, withID), assertion); err == nil {
			t.Errorf("%s: a line carrying a request id certified under NoAttribution", ev.ID)
		}

		if _, err := certifyRecovered(t, logFromLine(t, deepCopyLine(t, withoutID)), Assertion{Event: ev, Want: want}); err == nil {
			t.Errorf("%s: a line without a request id certified when the assertion did not state its absence", ev.ID)
		}
	}
	if swept == 0 {
		t.Fatal("no event attributes on a conditional request_id: the sweep measured nothing")
	}
	t.Logf("swept %d events", swept)
}
