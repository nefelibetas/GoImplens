package lsp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestModuleDiskCacheRoundTrip(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("GOIMPLENS_CACHE_DIR", cacheDir)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/cached\n\ngo 1.26\n")
	srcPath := filepath.Join(root, "demo.go")
	writeFile(t, srcPath, `package cached

type Greeter interface {
	Greet() string
}

type Person struct{}

func (Person) Greet() string { return "hi" }
`)

	m, err := loadModuleWithCache(root)
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	if len(m.CodeLensesFor(srcPath)) != 2 {
		t.Fatalf("got %d lenses, want 2", len(m.CodeLensesFor(srcPath)))
	}

	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected cache file, err=%v entries=%d", err, len(entries))
	}

	snap, ok := computeModuleSnapshot(root)
	if !ok {
		t.Fatal("module should be cacheable")
	}
	cached := readModuleCache(root, snap)
	if cached == nil {
		t.Fatal("expected cache hit")
	}
	if len(cached.CodeLensesFor(srcPath)) != 2 {
		t.Fatalf("cached module has %d lenses, want 2", len(cached.CodeLensesFor(srcPath)))
	}
	if len(cached.fingerprints) == 0 {
		t.Fatal("cached module is missing fingerprints")
	}
	if got := cached.Implementations["example.com/cached.Greeter"]; len(got) != 1 || got[0].Name != "cached.Person" {
		t.Fatalf("cached implementations = %+v", got)
	}

	// Changing a declaration invalidates the snapshot, so the cache must miss.
	writeFile(t, srcPath, `package cached

type Greeter interface {
	Greet() string
	Bye() string
}

type Person struct{}

func (Person) Greet() string { return "hi" }
func (p *Person) Bye() string { return "bye" }
`)
	newSnap, ok := computeModuleSnapshot(root)
	if !ok {
		t.Fatal("module should still be cacheable")
	}
	if readModuleCache(root, newSnap) != nil {
		t.Fatal("cache must miss after declaration change")
	}

	// A fresh (uncached) load picks up the change and refreshes the cache.
	m2, err := loadModuleWithCache(root)
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if impls := m2.Implementations["example.com/cached.Greeter"]; len(impls) != 1 || impls[0].Name != "cached.Person" {
		t.Fatalf("reloaded implementations = %+v", impls)
	}
	if readModuleCache(root, newSnap) == nil {
		t.Fatal("cache should be refreshed after reload")
	}
}

func TestModuleCacheDisabledWithReplace(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("GOIMPLENS_CACHE_DIR", cacheDir)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/replaced\n\ngo 1.26\n\nreplace example.com/other => ../other\n")
	writeFile(t, filepath.Join(root, "demo.go"), "package replaced\n\ntype T struct{}\n")

	if _, ok := computeModuleSnapshot(root); ok {
		t.Fatal("module with replace directive must not be cacheable")
	}

	entries, _ := os.ReadDir(cacheDir)
	if len(entries) != 0 {
		t.Fatalf("expected no cache files, got %d", len(entries))
	}
}

func TestModuleCacheSkipsTestFiles(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("GOIMPLENS_CACHE_DIR", cacheDir)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/tests\n\ngo 1.26\n")
	writeFile(t, filepath.Join(root, "demo.go"), "package tests\n\ntype T struct{}\n")
	writeFile(t, filepath.Join(root, "demo_test.go"), "package tests\n\ntype Fake struct{}\n")

	snap, ok := computeModuleSnapshot(root)
	if !ok {
		t.Fatal("expected cacheable module")
	}
	for key := range snap.files {
		if filepath.Ext(key) == ".go" && len(key) > 8 && key[len(key)-8:] == "_test.go" {
			t.Fatalf("test file must not be tracked: %s", key)
		}
	}
}
