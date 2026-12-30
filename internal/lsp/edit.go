package lsp

import (
	"sort"
	"strings"
)

// lineDiff describes a line-based replacement of oldLines[oldStart:oldEnd]
// with newLines[newStart:newEnd].
type lineDiff struct {
	oldStart, oldEnd int
	newStart, newEnd int
}

func (d lineDiff) delta() int {
	return (d.newEnd - d.newStart) - (d.oldEnd - d.oldStart)
}

// diffLines computes the changed line range between oldText and newText using
// a common prefix/suffix match. This is sufficient for tracking lens positions
// across insertions/deletions of lines (e.g. pressing Enter).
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
	return lineDiff{
		oldStart: prefix,
		oldEnd:   oldEnd,
		newStart: prefix,
		newEnd:   newEnd,
	}
}

// mapLine applies the diff to a 0-based line number. It returns the mapped
// line and whether the line still exists (lines inside a replaced region are
// dropped).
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

func (d lineDiff) mapRange(r Range) (Range, bool) {
	start, ok := d.mapLine(int(r.Start.Line))
	if !ok {
		return Range{}, false
	}
	end, ok := d.mapLine(int(r.End.Line))
	if !ok {
		return Range{}, false
	}
	// Preserve same-line character offsets; shifted lines keep their text.
	r.Start.Line = uint(start)
	r.End.Line = uint(end)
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
