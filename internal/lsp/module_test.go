package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPathURIWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-specific")
	}
	uri := PathToURI(`C:\Users\demo\proj\main.go`)
	if !strings.HasPrefix(uri, "file:///C:/Users/demo/proj/main.go") {
		t.Fatalf("unexpected uri: %q", uri)
	}
	if got := URIToPath(uri); got != `C:\Users\demo\proj\main.go` {
		t.Fatalf("roundtrip mismatch: %q", got)
	}
}

func TestPathURIRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "file.go")
	uri := PathToURI(path)
	if got := URIToPath(uri); got != path {
		t.Fatalf("roundtrip: got %q want %q (uri %q)", got, path, uri)
	}
}

func TestLoadModuleInterfacesAndMethods(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/demo\n\ngo 1.26\n")
	writeFile(t, filepath.Join(root, "demo.go"), `package demo

import "io"

type Shape interface {
	Area() int
}

type Named interface {
	Name() string
}

type Rect struct {
	w, h int
}

func (r Rect) Area() int { return r.w * r.h }

func (r *Rect) Name() string { return "rect" }

func ReadAll(r io.Reader) {}
`)

	m, err := LoadModule(root)
	if err != nil {
		t.Fatalf("LoadModule: %v", err)
	}

	shapeKey := "example.com/demo.Shape"
	impls := m.Implementations[shapeKey]
	if len(impls) != 1 || impls[0].Name != "demo.Rect" {
		t.Fatalf("Shape implementations = %+v, want [demo.Rect]", impls)
	}

	// Rect.Area implements Shape.Area, and Rect.Name implements Named.Name.
	areaKey := "example.com/demo.Rect.Area"
	methods := m.MethodImplementations[areaKey]
	if len(methods) != 1 || methods[0].InterfaceName != "demo.Shape" {
		t.Fatalf("Rect.Area implementations = %+v, want demo.Shape", methods)
	}
	nameKey := "example.com/demo.Rect.Name"
	methods = m.MethodImplementations[nameKey]
	if len(methods) != 1 || methods[0].InterfaceName != "demo.Named" {
		t.Fatalf("Rect.Name implementations = %+v, want demo.Named", methods)
	}

	// CodeLens on both interface declarations and on both methods.
	fileKey := pathKey(filepath.Join(root, "demo.go"))
	lenses := m.CodeLensesFor(filepath.Join(root, "demo.go"))
	if len(lenses) != 4 {
		t.Fatalf("got %d lenses (%s), want 4", len(lenses), fileKey)
	}
	seen := map[string]bool{}
	for _, l := range lenses {
		var d CodeLensData
		if err := json.Unmarshal(*l.Data, &d); err != nil {
			t.Fatal(err)
		}
		k := d.Kind + ":" + d.Key
		if seen[k] {
			t.Fatalf("duplicate lens %s", k)
		}
		seen[k] = true
	}
}

func TestLoadModuleInterfaceCountsOnlyConcreteTypes(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/demo\n\ngo 1.26\n")
	writeFile(t, filepath.Join(root, "demo.go"), `package demo

type Animal interface {
	Sound() string
}

// Not a concrete implementation: interfaces do not count as implementations.
type Dog interface {
	Animal
}

type Cat struct{}

func (Cat) Sound() string { return "meow" }
`)

	m, err := LoadModule(root)
	if err != nil {
		t.Fatalf("LoadModule: %v", err)
	}
	impls := m.Implementations["example.com/demo.Animal"]
	if len(impls) != 1 || impls[0].Name != "demo.Cat" {
		t.Fatalf("Animal implementations = %+v, want [demo.Cat]", impls)
	}
}

func TestImportedInterfaceMethodLocation(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/demo\n\ngo 1.26\n")
	writeFile(t, filepath.Join(root, "demo.go"), `package demo

import "io"

type Buf struct{}

func (Buf) Write(p []byte) (int, error) { return len(p), nil }

var _ io.Writer = Buf{}
`)

	m, err := LoadModule(root)
	if err != nil {
		t.Fatalf("LoadModule: %v", err)
	}

	refs := m.MethodImplementations["example.com/demo.Buf.Write"]
	if len(refs) == 0 {
		t.Fatalf("Buf.Write has no interface references")
	}
	var writer *MethodImplementation
	for i := range refs {
		if refs[i].InterfaceName == "io.Writer" {
			writer = &refs[i]
			break
		}
	}
	if writer == nil {
		t.Fatalf("Buf.Write references = %+v, want io.Writer", refs)
	}
	if writer.Location.URI == "" {
		t.Fatalf("io.Writer location is empty; click would do nothing")
	}
	path := filepath.ToSlash(URIToPath(writer.Location.URI))
	if !strings.HasSuffix(path, "/io/io.go") {
		t.Fatalf("io.Writer location path = %q, want .../io/io.go", path)
	}
	if writer.Location.Range.Start.Line == 0 {
		t.Fatalf("io.Writer location line = %v, want non-zero", writer.Location.Range.Start.Line)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
