package webmaster

import (
	"fmt"
	"strings"
)

const (
	// diffContext is how many unchanged lines a hunk keeps on each side of a
	// change, enough to place the line without resending the page.
	diffContext = 2
	// diffMaxLines stops the line diff when the aligned change is longer than
	// this. That many changed lines is a rewrite, not an edit.
	diffMaxLines = 2000
	// diffMaxCells bounds the alignment table. Two middles past it have nothing
	// to align cheaply, so the diff is omitted rather than computed.
	diffMaxCells = 2_000_000
)

// changeDiff is one line of a diff: kind is ' ' for context, '-' for a line
// only the old text had, '+' for a line only the new text has.
type changeDiff struct {
	kind byte
	line string
}

// diffLines returns the hunks between two texts, line by line, each hunk
// keeping diffContext unchanged lines around its changes. Context lines start
// with a space, removed lines with "-" and added lines with "+"; a hunk starts
// with a unified "@@ -a,b +c,d @@" header. An alignment past diffMaxCells, or a
// change past diffMaxLines, returns one note line instead: the caller gets
// either the change or the fact that there was too much of it.
func diffLines(before, after string) []string {
	oldLines, newLines := splitLines(before), splitLines(after)

	head := 0
	for head < len(oldLines) && head < len(newLines) && oldLines[head] == newLines[head] {
		head++
	}
	tail := 0
	for tail < len(oldLines)-head && tail < len(newLines)-head &&
		oldLines[len(oldLines)-1-tail] == newLines[len(newLines)-1-tail] {
		tail++
	}
	oldMid := oldLines[head : len(oldLines)-tail]
	newMid := newLines[head : len(newLines)-tail]
	if len(oldMid) == 0 && len(newMid) == 0 {
		return nil
	}
	if len(oldMid)*len(newMid) > diffMaxCells {
		return []string{fmt.Sprintf(
			"diff omitted: %d old lines and %d new lines between the first and last change",
			len(oldMid),
			len(newMid),
		)}
	}

	// The trimmed head and tail are unchanged, so they are context for the
	// hunks the change produces.
	ops := make([]changeDiff, 0, len(oldLines)+len(newLines))
	for _, line := range oldLines[:head] {
		ops = append(ops, changeDiff{' ', line})
	}
	ops = append(ops, diffOps(oldMid, newMid)...)
	for _, line := range oldLines[len(oldLines)-tail:] {
		ops = append(ops, changeDiff{' ', line})
	}
	if changed := countChanged(ops); changed > diffMaxLines {
		return []string{fmt.Sprintf("diff omitted: %d lines changed", changed)}
	}
	return diffHunks(ops)
}

// countChanged counts the lines only one side has.
func countChanged(ops []changeDiff) int {
	changed := 0
	for _, op := range ops {
		if op.kind != ' ' {
			changed++
		}
	}
	return changed
}

// splitLines splits a text into lines. An empty text has no lines, and a
// trailing newline ends the last line instead of adding an empty one.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// diffOps aligns two runs of lines with a longest common subsequence, so a
// moved or retyped block costs one removal and one addition, not a rewrite.
func diffOps(oldMid, newMid []string) []changeDiff {
	n, m := len(oldMid), len(newMid)
	stride := m + 1
	table := make([]int, (n+1)*stride)
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if oldMid[i] == newMid[j] {
				table[i*stride+j] = table[(i+1)*stride+j+1] + 1
			} else {
				table[i*stride+j] = max(table[(i+1)*stride+j], table[i*stride+j+1])
			}
		}
	}

	ops := make([]changeDiff, 0, n+m)
	for i, j := 0, 0; i < n || j < m; {
		switch {
		case i < n && j < m && oldMid[i] == newMid[j]:
			ops = append(ops, changeDiff{' ', oldMid[i]})
			i++
			j++
		case j >= m || (i < n && table[(i+1)*stride+j] >= table[i*stride+j+1]):
			ops = append(ops, changeDiff{'-', oldMid[i]})
			i++
		default:
			ops = append(ops, changeDiff{'+', newMid[j]})
			j++
		}
	}
	return ops
}

// diffHunks groups the changed lines into hunks with diffContext lines of
// context, merging changes that are close enough to share their context. Line
// numbers in the hunk headers count from one.
func diffHunks(ops []changeDiff) []string {
	oldAt := make([]int, len(ops))
	newAt := make([]int, len(ops))
	oldLine, newLine := 1, 1
	for i, op := range ops {
		oldAt[i], newAt[i] = oldLine, newLine
		if op.kind != '+' {
			oldLine++
		}
		if op.kind != '-' {
			newLine++
		}
	}

	type span struct{ from, to int }
	var hunks []span
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		j := i
		for j < len(ops) && ops[j].kind != ' ' {
			j++
		}
		if n := len(hunks); n > 0 && i-hunks[n-1].to <= 2*diffContext {
			hunks[n-1].to = j
		} else {
			hunks = append(hunks, span{i, j})
		}
		i = j
	}

	var lines []string
	for _, hunk := range hunks {
		from := max(0, hunk.from-diffContext)
		to := min(len(ops), hunk.to+diffContext)
		oldCount, newCount := 0, 0
		for _, op := range ops[from:to] {
			if op.kind != '+' {
				oldCount++
			}
			if op.kind != '-' {
				newCount++
			}
		}
		lines = append(lines, fmt.Sprintf(
			"@@ -%d,%d +%d,%d @@",
			oldAt[from],
			oldCount,
			newAt[from],
			newCount,
		))
		for _, op := range ops[from:to] {
			lines = append(lines, string(op.kind)+op.line)
		}
	}
	return lines
}
