package lsp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
)

// fileFingerprint returns a hash of the declarations that can affect interface
// implementation results: the package clause, build constraints, imports, type
// declarations (including interface methods and struct fields) and method
// signatures. Function bodies, comments (other than build constraints),
// constants, variables and free functions are ignored.
func fileFingerprint(path string) (string, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return sourceFingerprint(path, src)
}

func sourceFingerprint(filename string, src []byte) (string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}

	h := sha256.New()
	writePart := func(s string) {
		h.Write([]byte(strconv.Itoa(len(s))))
		h.Write([]byte{0})
		h.Write([]byte(s))
	}
	printNode := func(node any) string {
		var buf bytes.Buffer
		if err := printer.Fprint(&buf, fset, node); err != nil {
			return ""
		}
		return buf.String()
	}

	writePart(file.Name.Name)

	// Build constraints decide whether the file participates in the build at
	// all, so they must be part of the fingerprint.
	writePart(buildConstraints(src))

	// Imports (aliases and paths) can change which package a type resolves to
	// even when the type text itself is unchanged.
	for _, imp := range file.Imports {
		name := ""
		if imp.Name != nil {
			name = imp.Name.Name
		}
		writePart("import")
		writePart(name)
		writePart(imp.Path.Value)
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok != token.TYPE {
				continue
			}
			writePart("type")
			writePart(printNode(d))
		case *ast.FuncDecl:
			if d.Recv == nil {
				continue
			}
			// Print only the signature: receiver, name, type parameters,
			// parameters and results. The body is intentionally dropped.
			sig := *d
			sig.Body = nil
			writePart("method")
			writePart(printNode(&sig))
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// buildConstraints returns the normalized //go:build and // +build lines that
// appear before the package clause.
func buildConstraints(src []byte) string {
	var parts []string
	for raw := range strings.SplitSeq(string(src), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "package ") {
			break
		}
		if strings.HasPrefix(line, "//go:build") || strings.HasPrefix(line, "// +build") || strings.HasPrefix(line, "//+build") {
			parts = append(parts, line)
		}
	}
	return strings.Join(parts, "\n")
}

// buildFingerprints fingerprints the Go files of the root (module) packages.
// Dependency files are not tracked; edits to them always trigger a reload.
func buildFingerprints(roots []*packages.Package) map[string]string {
	seen := make(map[string]bool)
	var files []string
	for _, pkg := range roots {
		if pkg == nil {
			continue
		}
		list := pkg.GoFiles
		if len(list) == 0 {
			list = pkg.CompiledGoFiles
		}
		for _, file := range list {
			key := pathKey(file)
			if seen[key] {
				continue
			}
			seen[key] = true
			files = append(files, file)
		}
	}

	return fingerprintFiles(files)
}

// fingerprintFiles fingerprints the given files in parallel. Files that fail
// to parse fall back to a hash of their raw bytes (prefixed so it can never
// collide with a declaration fingerprint); unreadable files are omitted.
func fingerprintFiles(files []string) map[string]string {
	out := make(map[string]string, len(files))
	if len(files) == 0 {
		return out
	}

	workers := max(min(runtime.GOMAXPROCS(0), len(files)), 1)

	type result struct {
		key string
		fp  string
	}
	results := make(chan result, len(files))
	jobs := make(chan string)

	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for file := range jobs {
				fp, err := fileFingerprint(file)
				if err != nil {
					raw, readErr := os.ReadFile(file)
					if readErr != nil {
						continue
					}
					fp = "!unparsed:" + hashBytes(raw)
				}
				results <- result{key: pathKey(file), fp: fp}
			}
		}()
	}
	for _, file := range files {
		jobs <- file
	}
	close(jobs)

	wg.Wait()
	close(results)
	for r := range results {
		out[r.key] = r.fp
	}
	return out
}
