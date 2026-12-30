package lsp

import (
	"sort"
	"strings"
)

// lineDiff describes a line-based replacement of oldLines[oldStart:oldEnd]
// with newLines[newStart:newEnd], plus character-level details when a single
// line is replaced by a single line.
type lineDiff struct {
	oldStart, oldEnd int
	newStart, newEnd int

	// valid when oldEnd-oldStart == 1 && newEnd-newStart == 1
	singleLine  bool
	oldLineText string
	newLineText string
}

func (d lineDiff) delta() int {
	return (d.newEnd - d.newStart) - (d.oldEnd - d.oldStart)
}

// diffLines computes the changed line range between oldText and newText using
// a common prefix/suffix match. This is sufficient for tracking lens positions
// across insertions/deletions of lines (e.g. pressing Enter) as well as edits
// within a single line.
func diffLines(oldText, newText string) lineDiff {
	oldLines := strings.Split(oldText, "\n")
	newLines := strings.Split(newText, "\n")

	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd := len(oldLines)
	newEnd := len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}
	d := lineDiff{
		oldStart: prefix,
		oldEnd:   oldEnd,
		newStart: prefix,
		newEnd:   newEnd,
	}
	if oldEnd-prefix == 1 && newEnd-prefix == 1 {
		d.singleLine = true
		d.oldLineText = oldLines[prefix]
		d.newLineText = newLines[prefix]
	}
	return d
}

// mapLine applies the diff to a 0-based line number. It returns the mapped
// line and whether the line still exists (lines inside a replaced region are
// mapped to the corresponding new line when possible).
func (d lineDiff) mapLine(line int) (int, bool) {
	if line < d.oldStart {
		return line, true
	}
	if line >= d.oldEnd {
		mapped := line + d.delta()
		if mapped < 0 {
			return 0, false
		}
		return mapped, true
	}
	newCount := d.newEnd - d.newStart
	if newCount <= 0 {
		return 0, false
	}
	offset := line - d.oldStart
	if offset >= newCount {
		offset = newCount - 1
	}
	return d.newStart + offset, true
}

// mapColumn adjusts a character offset on a line that took part in the edit.
// For single-line replacements it uses the common prefix/suffix of the two
// line texts; for other cases it leaves the column unchanged.
func (d lineDiff) mapColumn(line int, col uint) uint {
	if !d.singleLine || line != d.oldStart {
		return col
	}
	prefix, suffix := commonAffixes(d.oldLineText, d.newLineText)
	c := int(col)
	if c < prefix {
		return col
	}
	oldLen, newLen := len(d.oldLineText), len(d.newLineText)
	if c >= oldLen-suffix {
		mapped := c + (newLen - oldLen)
		if mapped < 0 {
			return 0
		}
		return uint(mapped)
	}
	// Position strictly inside the replaced middle: clamp to the end of the
	// common prefix in the new line.
	return uint(prefix)
}

func commonAffixes(oldLine, newLine string) (prefix, suffix int) {
	maxPrefix := min(len(newLine), len(oldLine))
	for prefix < maxPrefix && oldLine[prefix] == newLine[prefix] {
		prefix++
	}
	maxSuffix := min(len(newLine)-prefix, len(oldLine)-prefix)
	for suffix < maxSuffix && oldLine[len(oldLine)-1-suffix] == newLine[len(newLine)-1-suffix] {
		suffix++
	}
	// "abc" -> "abbc": prefix 2, suffix 1, insertion at 2. Fine.
	if prefix+suffix > len(oldLine) || prefix+suffix > len(newLine) {
		suffix = 0
	}
	return prefix, suffix
}

func (d lineDiff) mapRange(r Range) (Range, bool) {
	oldStartLine, oldEndLine := int(r.Start.Line), int(r.End.Line)
	start, ok := d.mapLine(oldStartLine)
	if !ok {
		return Range{}, false
	}
	end, ok := d.mapLine(oldEndLine)
	if !ok {
		return Range{}, false
	}
	startCol := d.mapColumn(oldStartLine, r.Start.Character)
	endCol := d.mapColumn(oldEndLine, r.End.Character)
	r.Start = Position{Line: uint(start), Character: startCol}
	r.End = Position{Line: uint(end), Character: endCol}
	return r, true
}

// adjustModuleText updates all positions stored in m that point at filePath
// according to the edit from oldText to newText.
func adjustModuleText(m *Module, filePath, oldText, newText string) {
	if m == nil || oldText == newText {
		return
	}
	fileKey := pathKey(filePath)
	diff := diffLines(oldText, newText)
	if diff.oldStart == diff.oldEnd && diff.newStart == diff.newEnd {
		return
	}

	if lenses, ok := m.CodeLens[fileKey]; ok {
		kept := lenses[:0]
		for _, lens := range lenses {
			r, ok := diff.mapRange(lens.Range)
			if !ok {
				continue
			}
			lens.Range = r
			kept = append(kept, lens)
		}
		if len(kept) == 0 {
			delete(m.CodeLens, fileKey)
		} else {
			m.CodeLens[fileKey] = kept
			sort.SliceStable(kept, func(i, j int) bool {
				a, b := kept[i].Range.Start, kept[j].Range.Start
				if a.Line != b.Line {
					return a.Line < b.Line
				}
				return a.Character < b.Character
			})
		}
	}

	matchPath := func(uri string) bool {
		return pathKey(URIToPath(uri)) == fileKey
	}

	for key, impls := range m.Implementations {
		for i := range impls {
			if !matchPath(impls[i].Location.URI) {
				continue
			}
			r, ok := diff.mapRange(impls[i].Location.Range)
			if !ok {
				impls[i].Location.URI = ""
				continue
			}
			impls[i].Location.Range = r
		}
		m.Implementations[key] = impls
	}

	for key, refs := range m.MethodImplementations {
		for i := range refs {
			if !matchPath(refs[i].Location.URI) {
				continue
			}
			r, ok := diff.mapRange(refs[i].Location.Range)
			if !ok {
				refs[i].Location.URI = ""
				continue
			}
			refs[i].Location.Range = r
		}
		m.MethodImplementations[key] = refs
	}
}
