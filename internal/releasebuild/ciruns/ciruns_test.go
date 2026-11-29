package ciruns

import (
	"strings"
	"testing"
)

const wf = `
jobs:
  a:
    name: job a
    needs: [x, y]
    steps:
      # race-split.sh pkg rest)
      - name: s1
        run: |
          # race-split.sh pkg commented)
          echo race-split.sh pkg live)
      - uses: some/action
        with:
          note: race-split.sh pkg with-key)
  b:
    steps:
      - run: echo b
`

func TestRunsKeepsOnlyActiveRunText(t *testing.T) {
	jobs, err := Parse([]byte(wf))
	if err != nil {
		t.Fatal(err)
	}
	runs := jobs["a"].Runs()
	if !strings.Contains(runs, "race-split.sh pkg live)") {
		t.Fatalf("live marker missing: %q", runs)
	}
	for _, dead := range []string{"commented)", "rest)", "with-key)"} {
		if strings.Contains(runs, dead) {
			t.Fatalf("inactive marker %q counted as active: %q", dead, runs)
		}
	}
	if got := jobs["a"].Name; got != "job a" {
		t.Fatalf("name = %q", got)
	}
	if !strings.Contains(AllRuns(jobs), "echo b") {
		t.Fatal("AllRuns misses job b")
	}
}

func TestParseRejectsNonWorkflow(t *testing.T) {
	if _, err := Parse([]byte("a: [")); err == nil {
		t.Fatal("malformed YAML accepted")
	}
	if _, err := Parse([]byte("name: x\n")); err == nil {
		t.Fatal("document with no jobs accepted")
	}
}
