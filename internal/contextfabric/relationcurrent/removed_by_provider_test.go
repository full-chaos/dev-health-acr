package relationcurrent

import (
	"strings"
	"testing"
)

func TestBlockerRemovedByProviderSQLCountsEndedRowsPerBucket(t *testing.T) {
	statement := BlockerRemovedByProviderSQL()
	for _, want := range []string{"WHERE ended", "GROUP BY provider", "{org_id:String}"} {
		if !strings.Contains(statement, want) {
			t.Errorf("statement lacks %q:\n%s", want, statement)
		}
	}
	for _, bucket := range ProviderBuckets {
		if !strings.Contains(statement, "'"+bucket+"'") {
			t.Errorf("statement lacks bucket %q", bucket)
		}
	}
}
