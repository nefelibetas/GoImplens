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

	m, err := loadModuleWithCache(root, false)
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

	snap, ok := computeModuleSnapshot(root, false)
	if !ok {
		t.Fatal("module should be cacheable")
	}
	cached := readModuleCache(root, snap, false)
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
	newSnap, ok := computeModuleSnapshot(root, false)
	if !ok {
		t.Fatal("module should still be cacheable")
	}
	if readModuleCache(root, newSnap, false) != nil {
		t.Fatal("cache must miss after declaration change")
	}

	// A fresh (uncached) load picks up the change and refreshes the cache.
	m2, err := loadModuleWithCache(root, false)
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if impls := m2.Implementations["example.com/cached.Greeter"]; len(impls) != 1 || impls[0].Name != "cached.Person" {
		t.Fatalf("reloaded implementations = %+v", impls)
	}
	if readModuleCache(root, newSnap, false) == nil {
		t.Fatal("cache should be refreshed after reload")
	}
}

func TestModuleCacheInvalidatesLocalReplaceTarget(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("GOIMPLENS_CACHE_DIR", cacheDir)

	base := t.TempDir()
	root := filepath.Join(base, "app")
	other := filepath.Join(base, "other")
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/replaced\n\ngo 1.26\n\nrequire example.com/other v0.0.0\n\nreplace example.com/other => ../other\n")
	writeFile(t, filepath.Join(root, "demo.go"), "package replaced\n\nimport \"example.com/other\"\n\ntype T struct{}\n\nvar _ = other.Kind{}\n")
	writeFile(t, filepath.Join(other, "go.mod"), "module example.com/other\n\ngo 1.26\n")
	otherFile := filepath.Join(other, "other.go")
	writeFile(t, otherFile, "package other\n\ntype Kind struct{}\n")

	if _, err := loadModuleWithCache(root, false); err != nil {
		t.Fatalf("first load: %v", err)
	}

	snap, ok := computeModuleSnapshot(root, false)
	if !ok {
		t.Fatal("module with local replace should be cacheable")
	}
	if readModuleCache(root, snap, false) == nil {
		t.Fatal("expected cache hit before target change")
	}

	// Changing a declaration in the local replace target must invalidate the cache.
	writeFile(t, otherFile, "package other\n\ntype Kind struct{ N int }\n")
	newSnap, ok := computeModuleSnapshot(root, false)
	if !ok {
		t.Fatal("module should still be cacheable")
	}
	if readModuleCache(root, newSnap, false) != nil {
		t.Fatal("cache must miss after local replace target change")
	}
}

func TestInvalidateSkipsTestAndExcludedFiles(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("GOIMPLENS_CACHE_DIR", cacheDir)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/skip\n\ngo 1.26\n")
	mainFile := filepath.Join(root, "demo.go")
	writeFile(t, mainFile, "package skip\n\ntype T struct{}\n")
	testFile := filepath.Join(root, "demo_test.go")
	writeFile(t, testFile, "package skip\n\nfunc TestX(t *testing.T) {}\n")
	excluded := filepath.Join(root, "plat_windows_arm64.go")
	writeFile(t, excluded, "//go:build windows && arm64\n\npackage skip\n\ntype W struct{}\n")

	ml := NewModuleLoader()
	if _, err := ml.Module(PathToURI(mainFile)); err != nil {
		t.Fatal(err)
	}
	if ml.invalidateIfChanged(testFile) {
		t.Fatal("test file save must not invalidate")
	}
	if ml.invalidateIfChanged(excluded) {
		t.Fatal("body-only edit in platform-excluded file must not invalidate")
	}

	// Removing the build constraint must still trigger a reload.
	writeFile(t, excluded, "package skip\n\ntype W struct{}\n")
	if !ml.invalidateIfChanged(excluded) {
		t.Fatal("build constraint change must invalidate")
	}
}

func TestModuleCacheSkipsTestFiles(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("GOIMPLENS_CACHE_DIR", cacheDir)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/tests\n\ngo 1.26\n")
	writeFile(t, filepath.Join(root, "demo.go"), "package tests\n\ntype T struct{}\n")
	writeFile(t, filepath.Join(root, "demo_test.go"), "package tests\n\ntype Fake struct{}\n")

	snap, ok := computeModuleSnapshot(root, false)
	if !ok {
		t.Fatal("expected cacheable module")
	}
	for key := range snap.files {
		if filepath.Ext(key) == ".go" && len(key) > 8 && key[len(key)-8:] == "_test.go" {
			t.Fatalf("test file must not be tracked: %s", key)
		}
	}
}
