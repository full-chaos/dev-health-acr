package devhealthfacts

import (
	"strings"
	"testing"
)

// TestOwnedUnitCountStatementCarriesTheMembershipScope fails when
// ownedUnitCountStatement drops the scope filter: the scoped read would then
// count every unit, the "all > in" cause would never fire, and the memory and
// read_rows bounds of the wide-id row do not see the drop.
func TestOwnedUnitCountStatementCarriesTheMembershipScope(t *testing.T) {
	t.Parallel()
	bound := factTimeBound{}
	unscoped := ownedUnitCountStatement(bound, membershipScope{mode: membershipScopeNone})
	for _, arm := range []struct {
		name  string
		scope membershipScope
	}{
		{"scope_filter_dropped/ids", membershipScope{mode: membershipScopeIDs, ids: []string{"wu-1"}}},
		{"scope_filter_dropped/ids_table", membershipScope{mode: membershipScopeTableIDs, ids: []string{"wu-1"}}},
		{"scope_filter_dropped/subquery", membershipScope{mode: membershipScopeSubquery}},
	} {
		arm := arm
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			filter := arm.scope.filter()
			if strings.TrimSpace(filter) == "" {
				t.Fatalf("%s: the scope renders no filter, the guard measures nothing", arm.name)
			}
			got := ownedUnitCountStatement(bound, arm.scope)
			if !strings.Contains(got, filter) {
				t.Errorf("%s: ownedUnitCountStatement carries no scope filter (starts %.60q)", arm.name, strings.TrimSpace(filter))
			}
			if got == unscoped {
				t.Errorf("%s: the scoped statement equals the unscoped one", arm.name)
			}
		})
	}
	if strings.Contains(unscoped, "work_unit_id IN (SELECT") {
		t.Errorf("scope_none control: the unscoped statement carries a scope predicate")
	}
}
