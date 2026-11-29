package eventspec

import "testing"

// A conditional request_id means the producer appends it only when the
// request context carries one; a constructor that took it would write it on
// every line. Every event that declares one must construct required-only.
func TestAConditionalRequestIDEventConstructsRequiredOnly(t *testing.T) {
	t.Parallel()
	checked := 0
	for _, e := range All {
		for _, f := range e.Fields {
			if f.Key != "request_id" || f.Presence != PresenceConditional {
				continue
			}
			checked++
			if !e.RequiredOnlyConstruction {
				t.Errorf("%s declares a conditional request_id but not RequiredOnlyConstruction: its constructor would write request_id on every line", e.ID)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no event declares a conditional request_id: the guard checked nothing")
	}
}
