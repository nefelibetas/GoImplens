package lsp

import (
	"go/ast"
	"go/parser"
	"go/token"
)

// sourceResolver locates declaration positions in imported packages by
// parsing their Go source files on demand. Dependencies type-checked from
// export data do not carry usable source positions, so this is needed to make
// "implements io.Writer"-style CodeLenses navigable.
type sourceResolver struct {
	filesByPath map[string][]string
	packages    map[string]*parsedPackage
}

type parsedPackage struct {
	fset   *token.FileSet
	ifaces map[string]*parsedInterface
	// anyMethod maps a method name to the first interface method declaration
	// with that name, used as a fallback when the method comes from an
	// embedded interface declared in another package.
	anyMethod map[string]Location
}

type parsedInterface struct {
	loc      Location
	methods  map[string]Location
	embedded []string // same-package embedded interface names
}

func newSourceResolver(filesByPath map[string][]string) *sourceResolver {
	return &sourceResolver{
		filesByPath: filesByPath,
		packages:    make(map[string]*parsedPackage),
	}
}

// methodLocation returns the source position of methodName for the interface
// declared in ifacePkgPath with the given type name. If the method is not
// declared directly on that interface (for example it comes from an embedded
// interface), it falls back to any matching method declaration in the method's
// own package, then to the interface declaration itself.
func (r *sourceResolver) methodLocation(ifacePkgPath, ifaceName, methodPkgPath, methodName string) Location {
	pp := r.packageFor(ifacePkgPath)
	if pp != nil {
		if is := pp.ifaces[ifaceName]; is != nil {
			if loc, ok := pp.findMethod(ifaceName, methodName, map[string]bool{}); ok {
				return loc
			}
			if is.loc.URI != "" {
				// Method comes from an embedded interface; still open the right
				// file when we can locate the actual declaration elsewhere.
				if methodPkgPath != "" && methodPkgPath != ifacePkgPath {
					if other := r.packageFor(methodPkgPath); other != nil {
						if loc, ok := other.anyMethod[methodName]; ok {
							return loc
						}
					}
				}
				return is.loc
			}
		}
	}
	if methodPkgPath != "" {
		if other := r.packageFor(methodPkgPath); other != nil {
			if loc, ok := other.anyMethod[methodName]; ok {
				return loc
			}
		}
	}
	return Location{}
}

func (p *parsedPackage) findMethod(typeName, methodName string, visited map[string]bool) (Location, bool) {
	if visited[typeName] {
		return Location{}, false
	}
	visited[typeName] = true
	is := p.ifaces[typeName]
	if is == nil {
		return Location{}, false
	}
	if loc, ok := is.methods[methodName]; ok {
		return loc, true
	}
	for _, emb := range is.embedded {
		if loc, ok := p.findMethod(emb, methodName, visited); ok {
			return loc, true
		}
	}
	return Location{}, false
}

func (r *sourceResolver) packageFor(pkgPath string) *parsedPackage {
	if pp, ok := r.packages[pkgPath]; ok {
		return pp
	}
	files := r.filesByPath[pkgPath]
	if len(files) == 0 {
		r.packages[pkgPath] = nil
		return nil
	}

	fset := token.NewFileSet()
	pp := &parsedPackage{
		fset:      fset,
		ifaces:    make(map[string]*parsedInterface),
		anyMethod: make(map[string]Location),
	}
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil || f == nil {
			continue
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				it, ok := ts.Type.(*ast.InterfaceType)
				if !ok {
					continue
				}
				loc, _ := objectLocation(fset, ts.Name.Pos(), ts.Name.Name)
				pi := &parsedInterface{
					loc:     loc,
					methods: make(map[string]Location),
				}
				if it.Methods != nil {
					for _, field := range it.Methods.List {
						if len(field.Names) > 0 {
							for _, name := range field.Names {
								mloc, ok := objectLocation(fset, name.Pos(), name.Name)
								if !ok {
									continue
								}
								pi.methods[name.Name] = mloc
								if _, exists := pp.anyMethod[name.Name]; !exists {
									pp.anyMethod[name.Name] = mloc
								}
							}
							continue
						}
						if embName := embeddedTypeName(field.Type); embName != "" {
							pi.embedded = append(pi.embedded, embName)
						}
					}
				}
				pp.ifaces[ts.Name.Name] = pi
			}
		}
	}
	r.packages[pkgPath] = pp
	return pp
}

// embeddedTypeName returns the bare type name for embedded interface fields
// like `Reader` or `io.Reader`, or "" for unusual/unsupported forms.
func embeddedTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.IndexExpr, *ast.IndexListExpr:
		// Generic interface embedding, not resolvable by simple name.
		return ""
	default:
		return ""
	}
}
