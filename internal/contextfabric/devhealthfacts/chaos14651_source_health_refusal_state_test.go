package devhealthfacts_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

func sourceHealthNotServed(t *testing.T, reason string) contextfabric.FactProviderResult {
	t.Helper()
	caller := &fakeOperationCaller{outcome: devhealthfacts.OperationOutcome{Reason: reason}}
	return readSourceHealth(t, sourceHealthProvider(t, sourceHealthHolder(caller)), storage.Principal{OrgID: "org-1"}, organizationSubject("org-1"))
}

// A refusal about the caller is served unauthorized; every other not-served
// reason keeps unavailable. The reason text is unchanged for all of them.
func TestChaos14651SourceHealthRefusalState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		reason string
		want   contextfabric.SourceState
	}{
		{"refused:no_granted_scope", contextfabric.SourceUnauthorized},
		{"refused:scope_required", contextfabric.SourceUnauthorized},
		{"refused:operation_not_served_for_caller", contextfabric.SourceUnauthorized},
		{"refused:row_outside_grant", contextfabric.SourceUnavailable},
		{"refused:denied_or_not_found", contextfabric.SourceUnavailable},
		{"refused:policy_stale", contextfabric.SourceUnavailable},
		{"refused", contextfabric.SourceUnavailable},
		{"operation_unavailable", contextfabric.SourceUnavailable},
		{"upstream_timeout", contextfabric.SourceUnavailable},
		{"upstream_error", contextfabric.SourceUnavailable},
		{"upstream_error:no_granted_scope", contextfabric.SourceUnavailable},
		{"refused:no_granted_scope_extra", contextfabric.SourceUnavailable},
	}
	for _, tc := range cases {
		result := sourceHealthNotServed(t, tc.reason)
		if len(result.Facts) != 0 || result.State != tc.want {
			t.Errorf("reason %q: state = %q, facts = %d, want %q and none", tc.reason, result.State, len(result.Facts), tc.want)
		}
		if result.Reason != "source health root not served: "+tc.reason {
			t.Errorf("reason %q: served reason = %q, want the unchanged text", tc.reason, result.Reason)
		}
	}
}

// No existence oracle: a row outside the grant is served exactly as a subject
// that is not there, never as the caller-scoped unauthorized.
func TestChaos14651SourceHealthRowOutsideGrantKeepsTheNotFoundState(t *testing.T) {
	t.Parallel()
	outside := sourceHealthNotServed(t, "refused:row_outside_grant")
	absent := sourceHealthNotServed(t, "refused:denied_or_not_found")
	if outside.State != absent.State || len(outside.Facts) != len(absent.Facts) || outside.Truncated != absent.Truncated {
		t.Fatalf("row_outside_grant = %+v, denied_or_not_found = %+v, want the same served state", outside, absent)
	}
	if outside.State != contextfabric.SourceUnavailable {
		t.Fatalf("row_outside_grant state = %q, want today's unavailable", outside.State)
	}
}

func TestChaos14651QueryVersionIsBumped(t *testing.T) {
	t.Parallel()
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, "devhealthfacts.clickhouse.v"))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 298 {
		t.Fatalf("QueryVersion = %q, want v298 or later -- an answer saved under it may serve a caller refusal of source_health as unavailable", devhealthfacts.QueryVersion)
	}
}
