package lsp

import (
	"path/filepath"
	"testing"
	"time"
)

func TestIncludeTestsSetting(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("GOIMPLENS_CACHE_DIR", cacheDir)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/testsopt\n\ngo 1.26\n")
	ifaceFile := filepath.Join(root, "demo.go")
	writeFile(t, ifaceFile, `package testsopt

type Greeter interface {
	Greet() string
}

type Real struct{}

func (Real) Greet() string { return "real" }
`)
	testFile := filepath.Join(root, "mock_test.go")
	writeFile(t, testFile, `package testsopt

type Mock struct{}

func (Mock) Greet() string { return "mock" }
`)
	writeFile(t, filepath.Join(root, "ext_test.go"), `package testsopt_test

type ExtMock struct{}

func (ExtMock) Greet() string { return "ext" }
`)

	without, err := loadModuleWithCache(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if impls := without.Implementations["example.com/testsopt.Greeter"]; len(impls) != 1 {
		t.Fatalf("without tests: got %+v, want only Real", impls)
	}

	with, err := loadModuleWithCache(root, true)
	if err != nil {
		t.Fatal(err)
	}
	impls := with.Implementations["example.com/testsopt.Greeter"]
	if len(impls) != 3 {
		t.Fatalf("with tests: got %d implementations %+v, want 3 (Real, Mock, ExtMock)", len(impls), impls)
	}
	names := make(map[string]bool)
	for _, impl := range impls {
		names[impl.Name] = true
	}
	for _, want := range []string{"testsopt.Real", "testsopt.Mock", "testsopt_test.ExtMock"} {
		if !names[want] {
			t.Fatalf("missing implementation %q in %+v", want, impls)
		}
	}

	// With tests enabled, test files participate in the snapshot and cache.
	snapTests, ok := computeModuleSnapshot(root, true)
	if !ok {
		t.Fatal("expected cacheable module with tests")
	}
	if _, tracked := snapTests.files[pathKey(testFile)]; !tracked {
		t.Fatal("test file must be tracked when includeTests is enabled")
	}
	if readModuleCache(root, snapTests, true) == nil {
		t.Fatal("expected cache hit for tests variant")
	}
	// The tests variant cache must not satisfy the default mode.
	if readModuleCache(root, snapTests, false) != nil {
		t.Fatal("tests snapshot must not be used for non-test mode")
	}
}

func TestLoaderIncludeTestsToggleAndTestSave(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("GOIMPLENS_CACHE_DIR", cacheDir)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/toggletests\n\ngo 1.26\n")
	mainFile := filepath.Join(root, "demo.go")
	writeFile(t, mainFile, `package toggletests

type Greeter interface{ Greet() string }
`)
	testFile := filepath.Join(root, "mock_test.go")
	writeFile(t, testFile, `package toggletests

type Mock struct{}

func (Mock) Greet() string { return "mock" }
`)

	ml := NewModuleLoader()
	if _, err := ml.Module(PathToURI(mainFile)); err != nil {
		t.Fatal(err)
	}
	if ml.invalidateIfChanged(testFile) {
		t.Fatal("test save must be skipped by default")
	}

	ml.SetIncludeTests(true)
	m, err := ml.Module(PathToURI(mainFile))
	if err != nil {
		t.Fatal(err)
	}
	// The old snapshot is returned while the background reload runs.
	deadline := time.Now().Add(5 * time.Second)
	reloaded := false
	for time.Now().Before(deadline) {
		m, err = ml.Module(PathToURI(mainFile))
		if err != nil {
			t.Fatal(err)
		}
		if len(m.Implementations["example.com/toggletests.Greeter"]) == 1 {
			reloaded = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !reloaded {
		t.Fatal("expected Mock implementation after enabling includeTests")
	}

	// Now test file saves must be checked and structural edits must reload.
	writeFile(t, testFile, `package toggletests

type Mock2 struct{}

func (Mock2) Greet() string { return "changed" }
`)
	if !ml.invalidateIfChanged(testFile) {
		t.Fatal("test save with a new declaration must invalidate when includeTests is on")
	}
}
