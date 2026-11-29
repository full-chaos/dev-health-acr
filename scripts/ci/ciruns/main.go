// Command ciruns prints the active run text of a workflow file (all jobs, or
// one with -job). scripts/ci/race-split.sh reads ci.yml through it.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/full-chaos/dev-health-acr/internal/releasebuild/ciruns"
)

func main() {
	job := flag.String("job", "", "print only this job id")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: ciruns [-job id] workflow.yml")
		os.Exit(2)
	}
	src, err := os.ReadFile(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	jobs, err := ciruns.Parse(src)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *job == "" {
		fmt.Println(ciruns.AllRuns(jobs))
		return
	}
	j, ok := jobs[*job]
	if !ok {
		fmt.Fprintf(os.Stderr, "no job %q in %s\n", *job, flag.Arg(0))
		os.Exit(1)
	}
	fmt.Println(j.Runs())
}
