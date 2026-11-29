// Package ciruns reads the active shell of each job in a GitHub workflow file.
// A marker that appears only in a YAML comment, a shell comment line, or a
// non-run key is not active: guards that need "this job runs X" read it here
// instead of searching the file text.
package ciruns

import (
	"fmt"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Job is the part of a workflow job the guards read.
type Job struct {
	Name  string   `yaml:"name"`
	Needs []string `yaml:"needs"`
	Steps []struct {
		Run string `yaml:"run"`
	} `yaml:"steps"`
}

// Parse returns the jobs of a workflow file by id.
func Parse(workflow []byte) (map[string]Job, error) {
	var doc struct {
		Jobs map[string]Job `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(workflow, &doc); err != nil {
		return nil, fmt.Errorf("parse workflow: %w", err)
	}
	if len(doc.Jobs) == 0 {
		return nil, fmt.Errorf("parse workflow: no jobs")
	}
	return doc.Jobs, nil
}

// Runs is the text of every `run:` step of the job, shell comment lines removed.
func (j Job) Runs() string {
	var out []string
	for _, s := range j.Steps {
		for _, line := range strings.Split(s.Run, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// AllRuns is Runs of every job, in job-id order.
func AllRuns(jobs map[string]Job) string {
	ids := make([]string, 0, len(jobs))
	for id := range jobs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var parts []string
	for _, id := range ids {
		parts = append(parts, jobs[id].Runs())
	}
	return strings.Join(parts, "\n")
}
