package devhealthfacts

import (
	"regexp"
	"strconv"
	"testing"
)

// opsSourceOrder is a literal copy of the ops precedence list; the Enum8
// storage code is not a rank.
var opsSourceOrder = []struct {
	source string
	rank   int
}{
	{"native_team", 0},
	{"issue_project", 1},
	{"project_ownership", 2},
	{"repo_ownership", 3},
	{"assignee_membership", 4},
	{"linked_issue", 5},
	{"author_membership", 6},
	{"manual_fallback", 7},
	{"unassigned", 8},
}

func TestTeamAttributionSourceRankMirrorsOpsOrder(t *testing.T) {
	arm := regexp.MustCompile("a\\.source = '([a-z_]+)', ([0-9]+)")
	got := map[string]int{}
	for _, m := range arm.FindAllStringSubmatch(teamAttributionSourceRankSQL, -1) {
		rank, err := strconv.Atoi(m[2])
		if err != nil {
			t.Fatalf("rank %q: %v", m[2], err)
		}
		got[m[1]] = rank
	}
	if len(got) != len(opsSourceOrder) {
		t.Errorf("rank arms = %d, want %d: %v", len(got), len(opsSourceOrder), got)
	}
	for _, want := range opsSourceOrder {
		if rank, ok := got[want.source]; !ok || rank != want.rank {
			t.Errorf("source %s rank = %d (present %v), want %d", want.source, rank, ok, want.rank)
		}
	}
	tail := regexp.MustCompile(", ([0-9]+)\\)$").FindStringSubmatch(teamAttributionSourceRankSQL)
	if tail == nil || tail[1] != "9" {
		t.Errorf("unrecognised-source rank = %v, want 9 (after unassigned 8)", tail)
	}
}
