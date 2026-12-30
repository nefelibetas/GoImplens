package lsp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSourceFingerprintStructure(t *testing.T) {
	base := `package demo

type Shape interface {
	Area() int
}

type Rect struct {
	W, H int
}

func (r Rect) Area() int { return r.W * r.H }
`
	bodyChanged := `package demo

type Shape interface {
	// comments do not matter
	Area() int
}

type Rect struct {
	W, H int
}

func helper() {}

func (r Rect) Area() int {
	return 42
}
`
	baseFP, err := sourceFingerprint("a.go", []byte(base))
	if err != nil {
		t.Fatal(err)
	}
	bodyFP, err := sourceFingerprint("a.go", []byte(bodyChanged))
	if err != nil {
		t.Fatal(err)
	}
	if baseFP != bodyFP {
		t.Fatal("body/comment/free-function changes must not change the fingerprint")
	}

	sigChanged := `package demo

type Shape interface {
	Area() int64
}

type Rect struct {
	W, H int
}

func (r Rect) Area() int { return r.W * r.H }
`
	sigFP, _ := sourceFingerprint("a.go", []byte(sigChanged))
	if sigFP == baseFP {
		t.Fatal("interface method signature change must change the fingerprint")
	}

	fieldChanged := `package demo

type Shape interface {
	Area() int
}

type Rect struct {
	W, H, D int
}

func (r Rect) Area() int { return r.W * r.H }
`
	fieldFP, _ := sourceFingerprint("a.go", []byte(fieldChanged))
	if fieldFP == baseFP {
		t.Fatal("struct field change must change the fingerprint")
	}

	methodChanged := `package demo

type Shape interface {
	Area() int
}

type Rect struct {
	W, H int
}

func (r *Rect) Area() int { return r.W * r.H }
`
	methodFP, _ := sourceFingerprint("a.go", []byte(methodChanged))
	if methodFP == baseFP {
		t.Fatal("method receiver change must change the fingerprint")
	}
}

func TestSourceFingerprintImportsAndBuildTags(t *testing.T) {
	base := `package demo

import "io"

type Buf struct{}

func (Buf) Write(p []byte) (int, error) { return len(p), nil }

var _ io.Writer = Buf{}
`
	aliasChanged := `package demo

import stdio "io"

type Buf struct{}

func (Buf) Write(p []byte) (int, error) { return len(p), nil }

var _ stdio.Writer = Buf{}
`
	pathChanged := `package demo

import "bytes"

type Buf struct{}

func (Buf) Write(p []byte) (int, error) { return len(p), nil }
`

	baseFP, err := sourceFingerprint("a.go", []byte(base))
	if err != nil {
		t.Fatal(err)
	}
	aliasFP, err := sourceFingerprint("a.go", []byte(aliasChanged))
	if err != nil {
		t.Fatal(err)
	}
	if baseFP == aliasFP {
		t.Fatal("import alias change must change the fingerprint")
	}
	pathFP, err := sourceFingerprint("a.go", []byte(pathChanged))
	if err != nil {
		t.Fatal(err)
	}
	if baseFP == pathFP {
		t.Fatal("import path change must change the fingerprint")
	}

	linux := "//go:build linux\n\n" + base
	windows := "//go:build windows\n\n" + base
	linuxFP, err := sourceFingerprint("a.go", []byte(linux))
	if err != nil {
		t.Fatal(err)
	}
	windowsFP, err := sourceFingerprint("a.go", []byte(windows))
	if err != nil {
		t.Fatal(err)
	}
	if linuxFP == windowsFP {
		t.Fatal("build constraint change must change the fingerprint")
	}

	// Build constraints must also differ from a file without them.
	if linuxFP == baseFP {
		t.Fatal("adding a build constraint must change the fingerprint")
	}

	// Ordinary comments still do not affect the fingerprint.
	commented := "// package comment\n\n" + base
	commentFP, err := sourceFingerprint("a.go", []byte(commented))
	if err != nil {
		t.Fatal(err)
	}
	if commentFP != baseFP {
		t.Fatal("ordinary comments must not change the fingerprint")
	}
}

func TestLoaderSkipsBodyOnlySave(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/demo\n\ngo 1.26\n")
	srcPath := filepath.Join(root, "demo.go")
	writeFile(t, srcPath, `package demo

type Shape interface {
	Area() int
}

type Rect struct{ W, H int }

func (r Rect) Area() int { return r.W * r.H }
`)

	loader := NewModuleLoader()
	m1, err := loader.Module(PathToURI(srcPath))
	if err != nil || m1 == nil {
		t.Fatalf("initial load failed: m=%v err=%v", m1, err)
	}

	stopTimers := func() {
		loader.mu.Lock()
		defer loader.mu.Unlock()
		for root, timer := range loader.timers {
			timer.Stop()
			delete(loader.timers, root)
		}
	}
	defer stopTimers()

	// Body-only edit: declarations are unchanged, no reload needed.
	writeFile(t, srcPath, `package demo

type Shape interface {
	Area() int
}

type Rect struct{ W, H int }

func (r Rect) Area() int {
	// changed body
	return 42
}
`)
	if changed := loader.invalidateIfChanged(srcPath); changed {
		t.Fatal("body-only change should skip reload")
	}
	rootKey, _ := findModuleRoot(root)
	loader.mu.Lock()
	entry := loader.entries[rootKey]
	stale := entry != nil && entry.stale
	loader.mu.Unlock()
	if stale || entry == nil || entry.mod != m1 {
		t.Fatal("module snapshot should remain valid after body-only save")
	}

	// Signature change requires a reload.
	writeFile(t, srcPath, `package demo

type Shape interface {
	Area() int64
}

type Rect struct{ W, H int }

func (r Rect) Area() int64 { return int64(r.W * r.H) }
`)
	if changed := loader.invalidateIfChanged(srcPath); !changed {
		t.Fatal("signature change should trigger reload")
	}
	loader.mu.Lock()
	entry = loader.entries[rootKey]
	stale = entry != nil && entry.stale
	loader.mu.Unlock()
	if !stale {
		t.Fatal("module should be marked stale after declaration change")
	}

	// A newly created file has no fingerprint and must trigger a reload.
	newPath := filepath.Join(root, "extra.go")
	writeFile(t, newPath, "package demo\n\ntype Extra struct{}\n")
	if changed := loader.invalidateIfChanged(newPath); !changed {
		t.Fatal("new file should trigger reload")
	}

	// go.mod changes always trigger a reload.
	if changed := loader.invalidateIfChanged(filepath.Join(root, "go.mod")); !changed {
		t.Fatal("go.mod change should trigger reload")
	}
}

func TestInvalidateDeletedFileTriggersReload(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/demo\n\ngo 1.26\n")
	srcPath := filepath.Join(root, "demo.go")
	writeFile(t, srcPath, "package demo\n\ntype T struct{}\n")

	loader := NewModuleLoader()
	if _, err := loader.Module(PathToURI(srcPath)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		loader.mu.Lock()
		for r, timer := range loader.timers {
			timer.Stop()
			delete(loader.timers, r)
		}
		loader.mu.Unlock()
	}()
	if err := os.Remove(srcPath); err != nil {
		t.Fatal(err)
	}
	if changed := loader.invalidateIfChanged(srcPath); !changed {
		t.Fatal("deleted file should trigger reload")
	}
}
