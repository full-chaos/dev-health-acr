package v1

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEscapedFixtureIsNWorstCaseRunes(t *testing.T) {
	for _, n := range []int{0, 1, 8, 256} {
		got := escaped(n)
		if got != strings.Repeat("<", n) || utf8.RuneCountInString(got) != n {
			t.Fatalf("escaped(%d) = %d runes, want %d copies of '<'", n, utf8.RuneCountInString(got), n)
		}
	}
}
