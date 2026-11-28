package devhealthsource_test

import (
	"strings"
	"testing"
)

func TestOwnershipSubtestsUseDistinctOrganizationIDs(t *testing.T) {
	if err := ownershipOrgIDCollision(ownershipCases(), ownershipForeignOrgIDs); err != nil {
		t.Fatal(err)
	}
}

func TestOwnershipOrgIDGuardFailsOnAPlantedCollision(t *testing.T) {
	cases := ownershipCases()
	if len(cases) < 2 {
		t.Fatalf("ownership cases = %d, want at least 2 to plant a collision", len(cases))
	}
	last := len(cases) - 1
	for _, arm := range []struct {
		name    string
		cases   func() []ownershipCase
		foreign map[string]string
		want    string
	}{
		{
			name: "two cases share an organization id",
			cases: func() []ownershipCase {
				planted := append([]ownershipCase(nil), cases...)
				planted[last].orgID = planted[0].orgID
				return planted
			},
			foreign: ownershipForeignOrgIDs,
			want:    "share organization id",
		},
		{
			name:    "a foreign organization reuses a case organization id",
			cases:   func() []ownershipCase { return cases },
			foreign: map[string]string{cases[0].orgID: "planted foreign"},
			want:    "reuses organization id",
		},
	} {
		t.Run(arm.name, func(t *testing.T) {
			err := ownershipOrgIDCollision(arm.cases(), arm.foreign)
			if err == nil {
				t.Fatalf("planted collision %q passed the guard", arm.name)
			}
			if !strings.Contains(err.Error(), arm.want) {
				t.Fatalf("planted collision %q failed with %q, want it to contain %q", arm.name, err, arm.want)
			}
		})
	}
}
