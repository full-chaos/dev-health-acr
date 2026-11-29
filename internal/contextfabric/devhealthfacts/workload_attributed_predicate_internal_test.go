package devhealthfacts

import (
	"os"
	"strings"
	"testing"
)

func TestWorkloadAttributedRowPredicateHasNoInlineCopy(t *testing.T) {
	src, err := os.ReadFile("workload.go")
	if err != nil {
		t.Fatal(err)
	}
	declared := 0
	for i, line := range strings.Split(string(src), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		for _, inline := range []string{"team_key != ''", "team_key = ''"} {
			if !strings.Contains(line, inline) {
				continue
			}
			if strings.HasPrefix(trimmed, "const workloadAttributedRowPredicate =") || strings.HasPrefix(trimmed, "const workloadUnattributedRowPredicate =") {
				declared++
				continue
			}
			t.Errorf("workload.go:%d spells %q inline; use workloadAttributedRowPredicate / workloadUnattributedRowPredicate", i+1, inline)
		}
	}
	if declared != 2 {
		t.Errorf("workload.go declares %d predicate consts, want 2", declared)
	}
}

func TestWorkloadAttributedRowPredicateBytesAreUnchanged(t *testing.T) {
	if workloadAttributedRowPredicate != "team_key != ''" || workloadUnattributedRowPredicate != "team_key = ''" {
		t.Errorf("predicates = %q, %q", workloadAttributedRowPredicate, workloadUnattributedRowPredicate)
	}
}
