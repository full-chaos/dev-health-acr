package contextpacket

import (
	"strings"
	"testing"
)

func TestFileSourceFocusKeysFoldBackslashSeparators(t *testing.T) {
	seen := 0
	for _, q := range SourceQueryCatalogV1 {
		switch q.ID {
		case "git_commit_files.v1", "file_hotspots.v1", "file_complexity.v1":
		default:
			continue
		}
		seen++
		if !strings.Contains(q.Statement, `'\\', '/'`) {
			t.Errorf("%s focus_key copies the raw file_path", q.ID)
		}
	}
	if seen != 3 {
		t.Fatalf("file sources seen = %d, want 3", seen)
	}
}
