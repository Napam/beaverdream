package webmaster

import (
	"fmt"
	"strings"
	"testing"
)

func TestDiffLinesShowsOneChangeWithContext(t *testing.T) {
	got := diffLines(
		"alpha\nbravo\ncharlie\ndelta\necho",
		"alpha\nbravo\nCHARLIE\ndelta\necho",
	)
	want := []string{
		"@@ -1,5 +1,5 @@",
		" alpha",
		" bravo",
		"-charlie",
		"+CHARLIE",
		" delta",
		" echo",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("diff = %q, want %q", got, want)
	}
}

// The head and tail of a long page are not resent, and a trailing newline does
// not become a changed empty line.
func TestDiffLinesDropsTheUnchangedEnds(t *testing.T) {
	same := strings.Repeat("same\n", 10)
	before := "head\n" + same + "old\n" + same + "foot\n"
	after := "head\n" + same + "new\n" + same + "foot\n"
	got := strings.Join(diffLines(before, after), "\n")
	if strings.Contains(got, " head") || strings.Contains(got, " foot") {
		t.Errorf("diff kept the untouched ends:\n%s", got)
	}
	if !strings.Contains(got, "-old\n+new") {
		t.Errorf("diff has no change:\n%s", got)
	}
	if n := strings.Count(got, " same"); n != 2*diffContext {
		t.Errorf("diff has %d context lines, want %d:\n%s", n, 2*diffContext, got)
	}
}

func TestDiffLinesSplitsDistantChanges(t *testing.T) {
	lines := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12"}
	before := strings.Join(lines, "\n")
	lines[1] = "two"
	lines[10] = "eleven"
	after := strings.Join(lines, "\n")

	got := diffLines(before, after)
	if headers := strings.Count(strings.Join(got, "\n"), "@@ -"); headers != 2 {
		t.Errorf("got %d hunks, want 2:\n%s", headers, strings.Join(got, "\n"))
	}
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "-2\n+two") || !strings.Contains(joined, "-11\n+eleven") {
		t.Errorf("a change is missing:\n%s", joined)
	}
}

// Changes four unchanged lines apart share their context; five apart do not.
func TestDiffLinesMergesCloseChanges(t *testing.T) {
	before := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj"
	near := "A\nb\nc\nd\ne\nF\ng\nh\ni\nj"
	nearHunks := strings.Count(strings.Join(diffLines(before, near), "\n"), "@@ -")
	if nearHunks != 1 {
		t.Errorf("close changes made %d hunks, want 1", nearHunks)
	}
	far := "A\nb\nc\nd\ne\nf\nG\nh\ni\nj"
	farHunks := strings.Count(strings.Join(diffLines(before, far), "\n"), "@@ -")
	if farHunks != 2 {
		t.Errorf("distant changes made %d hunks, want 2", farHunks)
	}
}

func TestDiffLinesOfTheSameTextIsEmpty(t *testing.T) {
	if got := diffLines("a\nb\nc", "a\nb\nc"); len(got) != 0 {
		t.Errorf("identical text produced a diff: %q", got)
	}
}

// A rewrite too large to send is one note line, not a diff.
func TestDiffLinesOmitsALargeRewrite(t *testing.T) {
	before := strings.TrimSuffix(strings.Repeat("old line\n", 1500), "\n")
	after := strings.TrimSuffix(strings.Repeat("new line\n", 1500), "\n")
	got := diffLines(before, after)
	if len(got) != 1 {
		t.Fatalf("large rewrite = %q, want one note line", got)
	}
	if kind := got[0][0]; kind == ' ' || kind == '+' || kind == '-' {
		t.Errorf("large rewrite = %q, want a note, not a diff line", got[0])
	}
}

// A long page whose first and last lines changed is two small hunks. The
// unchanged middle between the edits is not part of the change.
func TestDiffLinesKeepsSparseChangesAtTheEdges(t *testing.T) {
	lines := make([]string, 1200)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
	}
	before := strings.Join(lines, "\n")
	lines[0] = "LINE 1"
	lines[len(lines)-1] = "LINE 1200"
	after := strings.Join(lines, "\n")

	got := strings.Join(diffLines(before, after), "\n")
	if !strings.Contains(got, "-line 1\n+LINE 1") ||
		!strings.Contains(got, "-line 1200\n+LINE 1200") {
		t.Fatalf("diff lost an edge change:\n%s", got)
	}
	if strings.Contains(got, "line 600") {
		t.Errorf("diff resends the unchanged middle:\n%s", got)
	}
}
