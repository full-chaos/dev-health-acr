package releasebuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/releasebuild/ciruns"
)

func ciWorkflowJobs(t *testing.T) map[string]ciruns.Job {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := ciruns.Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	return jobs
}

func activeRunsOfAllJobs(t *testing.T) string {
	t.Helper()
	return ciruns.AllRuns(ciWorkflowJobs(t))
}

// requireActiveRuns fails unless every marker is in a run step of the job: a
// marker only in a comment does not count.
func requireActiveRuns(t *testing.T, job string, markers ...string) {
	t.Helper()
	j, ok := ciWorkflowJobs(t)[job]
	if !ok {
		t.Fatalf("ci.yml must define job %s", job)
	}
	runs := j.Runs()
	for _, m := range markers {
		if !strings.Contains(runs, m) {
			t.Fatalf("job %s must run %q in an active run step; runs:\n%s", job, m, runs)
		}
	}
}
