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
	"strconv"

	"golang.org/x/tools/go/packages"
)

// fileFingerprint returns a hash of the declarations that can affect interface
// implementation results: the package clause, type declarations (including
// interface methods and struct fields) and method signatures. Function bodies,
// comments, imports, constants, variables and free functions are ignored.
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

// buildFingerprints fingerprints the Go files of the root (module) packages.
// Dependency files are not tracked; edits to them always trigger a reload.
func buildFingerprints(roots []*packages.Package) map[string]string {
	out := make(map[string]string)
	for _, pkg := range roots {
		if pkg == nil {
			continue
		}
		files := pkg.GoFiles
		if len(files) == 0 {
			files = pkg.CompiledGoFiles
		}
		for _, file := range files {
			if _, done := out[pathKey(file)]; done {
				continue
			}
			fp, err := fileFingerprint(file)
			if err != nil {
				// A missing fingerprint makes Invalidate treat the file as
				// changed, which is the safe default.
				continue
			}
			out[pathKey(file)] = fp
		}
	}
	return out
}
