package devhealthfacts

import (
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/full-chaos/dev-health-go/readers"
)

func TestRepoLessAdmissionBasisNamesThePathThatAdmitted(t *testing.T) {
	wildcard := storage.Principal{OrgID: "org_1", RepositoryScopes: []string{"*"}}
	restricted := storage.Principal{OrgID: "org_1", RepositoryScopes: []string{"acme/widget"}}
	cases := []struct {
		name         string
		principal    storage.Principal
		paths        []string
		repositories []string
		want         contextfabric.SourceRowAdmissionBasis
	}{
		{name: "organization-wide grant", principal: wildcard, want: contextfabric.SourceRowBasisRepositoryGrant},
		{name: "project ownership", principal: restricted, paths: []string{readers.WorkItemAuthorizationProjectOwnership}, repositories: []string{"acme/widget"}, want: contextfabric.SourceRowBasisProjectOwnership},
		{name: "pull request link", principal: restricted, paths: []string{readers.WorkItemAuthorizationPullRequestLink}, repositories: []string{"acme/widget"}, want: contextfabric.SourceRowBasisPullRequestLink},
		{name: "both paths name project ownership first", principal: restricted, paths: []string{readers.WorkItemAuthorizationPullRequestLink, readers.WorkItemAuthorizationProjectOwnership}, repositories: []string{"acme/widget"}, want: contextfabric.SourceRowBasisProjectOwnership},
		{name: "a path to a repository outside the grant", principal: restricted, paths: []string{readers.WorkItemAuthorizationProjectOwnership}, repositories: []string{"acme/other"}, want: ""},
		{name: "no path and no wildcard", principal: restricted, repositories: []string{"acme/widget"}, want: ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := repoLessAdmissionBasis(testCase.principal, testCase.paths, testCase.repositories); got != testCase.want {
				t.Fatalf("basis = %q, want %q", got, testCase.want)
			}
		})
	}
}
