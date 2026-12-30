package lsp

import "testing"

func TestDiffLinesColumnShift(t *testing.T) {
	oldText := "package demo\n\ntype Shape interface {\n\tArea() int\n}\n"
	newText := "package demo\n\ntype  Shape interface {\n\tArea() int\n}\n"
	d := diffLines(oldText, newText)

	// Lens on "Shape" (line 2, column 5) must move to column 6.
	r, ok := d.mapRange(Range{
		Start: Position{Line: 2, Character: 5},
		End:   Position{Line: 2, Character: 10},
	})
	if !ok {
		t.Fatal("expected range to map")
	}
	if r.Start.Line != 2 || r.Start.Character != 6 || r.End.Character != 11 {
		t.Fatalf("got %+v, want line 2 cols 6..11", r)
	}

	// A lens before the edit point stays unchanged.
	before, _ := d.mapRange(Range{
		Start: Position{Line: 1, Character: 0},
		End:   Position{Line: 1, Character: 4},
	})
	if before.Start.Line != 1 || before.Start.Character != 0 {
		t.Fatalf("earlier line moved unexpectedly: %+v", before)
	}
}

func TestDiffLinesIndentDeletionColumn(t *testing.T) {
	oldText := "func f() {\n\tArea() int\n}\n"
	newText := "func f() {\nArea() int\n}\n"
	d := diffLines(oldText, newText)
	r, ok := d.mapRange(Range{
		Start: Position{Line: 1, Character: 1},
		End:   Position{Line: 1, Character: 5},
	})
	if !ok {
		t.Fatal("expected range to map")
	}
	if r.Start.Character != 0 || r.End.Character != 4 {
		t.Fatalf("got %+v, want cols 0..4", r)
	}
}

func TestAdjustModuleTextKeepsLensOnSameLineEdit(t *testing.T) {
	oldText := "package demo\n\ntype Shape interface {\n\tArea() int\n}\n"
	newText := "package demo\n\ntype  Shape interface {\n\tArea() int\n}\n"
	m := &Module{
		CodeLens: map[string][]CodeLens{
			pathKey("C:/demo/a.go"): {CodeLensWithData(Range{
				Start: Position{Line: 2, Character: 5},
				End:   Position{Line: 2, Character: 10},
			}, "file:///C:/demo/a.go", "demo.Shape", "impl")},
		},
		Implementations:       map[string][]Implementation{},
		MethodImplementations: map[string][]MethodImplementation{},
	}
	adjustModuleText(m, "C:/demo/a.go", oldText, newText)
	lenses := m.CodeLens[pathKey("C:/demo/a.go")]
	if len(lenses) != 1 || lenses[0].Range.Start.Character != 6 {
		t.Fatalf("lens not shifted: %+v", lenses)
	}
}
