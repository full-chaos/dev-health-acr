package v1

import (
	"encoding/json"
	"fmt"
)

// UnmarshalJSON rejects an explicit JSON null for value, weight_contributed
// and threshold_labels: the non-pointer float64 fields would otherwise turn a
// null into a silent zero that passes every range check. Absent keys decode
// as before, and unknown keys are ignored so a row written by another version
// still reads.
func (d *ContextFabricCohortMemberDriver) UnmarshalJSON(data []byte) error {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	for _, key := range []string{"value", "weight_contributed", "threshold_labels"} {
		if raw, ok := probe[key]; ok && string(raw) == "null" {
			return fmt.Errorf("cohort member driver %s must not be null", key)
		}
	}
	type driverAlias ContextFabricCohortMemberDriver
	var decoded driverAlias
	if err := tolerantUnmarshal(data, &decoded); err != nil {
		return err
	}
	*d = ContextFabricCohortMemberDriver(decoded)
	return nil
}
