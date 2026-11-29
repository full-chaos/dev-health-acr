package projectionrun_test

import (
	"reflect"
	"testing"
)

func requireRebuildRequiredSources(t *testing.T, summary map[string]any, count float64, names []string) {
	t.Helper()
	if got := summaryNumber(t, summary, "sources_rebuild_required"); got != count {
		t.Errorf("sources_rebuild_required = %v, want %v", got, count)
	}
	value, ok := summary["rebuild_required_sources"]
	if !ok {
		t.Fatalf("the freshness summary carries no rebuild_required_sources field; line: %v", summary)
	}
	if got := stringList(value); !reflect.DeepEqual(got, names) {
		t.Errorf("rebuild_required_sources = %v, want %v", got, names)
	}
}

func TestTheSummaryCountsEachVersionRefusedSourceAndNamesIt(t *testing.T) {
	t.Parallel()
	h := newRefusalHarness(t, false, versionRefusedSource("source-a"), &fakeSource{name: "source-b", pages: 1}, versionRefusedSource("source-c"))
	summary := h.tick()
	requireBuckets(t, summary, 1, 0, 0, 1)
	requireRebuildRequiredSources(t, summary, 2, []string{"source-a", "source-c"})
}

func TestTheSummaryCountsZeroRebuildRequiredSourcesOnAHealthyTick(t *testing.T) {
	t.Parallel()
	h := newRefusalHarness(t, false, &fakeSource{name: "source-a", pages: 1})
	requireRebuildRequiredSources(t, h.tick(), 0, []string{})
}

func TestTheSummaryKeepsCountingARefusedSourceWhileBackoffWithholdsIt(t *testing.T) {
	t.Parallel()
	h := newRefusalHarness(t, false, versionRefusedSource("source-a"))
	h.tick()
	requireRebuildRequiredSources(t, h.tick(), 1, []string{"source-a"})
}

func TestTheBuildPhaseSummaryCountsARefusedSource(t *testing.T) {
	t.Parallel()
	h := newRefusalHarness(t, true, versionRefusedSource("dev_health_teams_projects"))
	requireRebuildRequiredSources(t, h.tick(), 1, []string{"dev_health_teams_projects"})
}

func TestTheSummaryStopsCountingASourceOnceABatchApplies(t *testing.T) {
	t.Parallel()
	source := versionRefusedSource("source-a")
	h := newRefusalHarness(t, false, source)
	h.tick()
	h.pastBackoff()
	source.err = nil
	source.pages = 5
	requireRebuildRequiredSources(t, h.tick(), 0, []string{})
}
