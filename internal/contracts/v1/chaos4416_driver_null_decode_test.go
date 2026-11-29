package v1

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCohortDriverDecodeRejectsPresentNull(t *testing.T) {
	t.Parallel()
	const base = `"signal":"health.compounding_risk","weight":25,"window":"current"`
	cases := map[string]string{
		"value null":              `{` + base + `,"value":null,"weight_contributed":10}`,
		"weight_contributed null": `{` + base + `,"value":0.4,"weight_contributed":null}`,
		"threshold_labels null":   `{` + base + `,"value":0.4,"weight_contributed":10,"threshold_labels":null}`,
		"member value null":       `{"drivers":[{` + base + `,"value":null,"weight_contributed":10}]}`,
		"member labels null":      `{"drivers":[{` + base + `,"value":0.4,"weight_contributed":10,"threshold_labels":null}]}`,
	}
	for name, doc := range cases {
		doc := doc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var err error
			if strings.HasPrefix(doc, `{"drivers"`) {
				var m ContextFabricCohortMember
				err = json.Unmarshal([]byte(doc), &m)
			} else {
				var d ContextFabricCohortMemberDriver
				err = json.Unmarshal([]byte(doc), &d)
			}
			if err == nil {
				t.Fatal("decode accepted a present-but-null field, want an error")
			}
		})
	}
}

func TestCohortDriverDecodeKeepsRealValues(t *testing.T) {
	t.Parallel()
	doc := `{"signal":"investment_mix","value":0,"weight":30,"weight_contributed":0,"window":"current","threshold_labels":[]}`
	var d ContextFabricCohortMemberDriver
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatalf("decode of real zero values failed: %v", err)
	}
	if d.Signal != "investment_mix" || d.Weight != 30 || d.Value != 0 {
		t.Fatalf("decoded driver = %+v", d)
	}
	var unknown ContextFabricCohortMemberDriver
	if err := json.Unmarshal([]byte(`{"signal":"x","value":0,"weight":1,"weight_contributed":0,"window":"current","extra":1}`), &unknown); err == nil {
		t.Fatal("unknown key accepted, want the schema's additionalProperties:false")
	}
}
