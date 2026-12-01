package devhealthfacts

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestBlockerRemovedLinksLogCarriesCoarseProviderCountsOnly(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	logBlockerRemovedLinks(context.Background(), map[string]int64{"github": 2, "gitlab": 1})

	line := out.String()
	for _, want := range []string{"devhealthfacts.blocker_removed_links", "removed_github=2", "removed_gitlab=1", "removed_jira=0", "removed_linear=0", "removed_other=0", "removed_total=3"} {
		if !strings.Contains(line, want) {
			t.Errorf("log line lacks %q: %s", want, line)
		}
	}
}
