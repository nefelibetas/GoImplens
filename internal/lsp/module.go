package lsp

import (
	"fmt"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

// We intentionally do not retain TypesInfo or load source for dependencies.
// Root module packages are type-checked from source (NeedSyntax) so unexported
// declarations and source positions are available; dependencies are loaded
// from export data via NeedImports without NeedDeps.
const packageLoadMode = packages.NeedName |
	packages.NeedFiles |
	packages.NeedCompiledGoFiles |
	packages.NeedImports |
	packages.NeedSyntax |
	packages.NeedTypes

// Module holds the computed CodeLens data for one Go module. It is immutable
// after LoadModule returns.
type Module struct {
	Root string

	// Implementations maps an interface type key to the concrete types in the
	// module that implement it.
	Implementations map[string][]Implementation

	// MethodImplementations maps a concrete method key to the interfaces whose
	// method it implements.
	MethodImplementations map[string][]MethodImplementation

	// CodeLens maps a normalized file path to unresolved CodeLens entries.
	CodeLens map[string][]CodeLens

	// fingerprints maps normalized file paths to declaration fingerprints
	// captured when this snapshot was loaded.
	fingerprints map[string]string
}

type Implementation struct {
	Name     string
	Location Location
}

type MethodImplementation struct {
	InterfaceKey  string
	InterfaceName string
	Location      Location // interface method declaration, may be zero if unavailable
}

type interfaceInfo struct {
	key         string
	named       *types.Named
	iface       *types.Interface
	location    Location
	displayName string
	isModule    bool
	fset        *token.FileSet
	pkgPath     string
	typeName    string
}

type concreteInfo struct {
	key         string
	named       *types.Named
	location    Location
	displayName string
	fset        *token.FileSet
}

// LoadModule loads every package under root and builds the CodeLens model.
func LoadModule(root string) (*Module, error) {
	return loadModule(root, nil, false)
}

// loadModule is LoadModule with optional precomputed module fingerprints.
func loadModule(root string, precomputedFingerprints map[string]string, includeTests bool) (*Module, error) {
	cfg := &packages.Config{Mode: packageLoadMode, Dir: root, Tests: includeTests}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, fmt.Errorf("load module: %w", err)
	}
	pkgs = selectRootPackages(pkgs)

	m := &Module{
		Root:                  root,
		Implementations:       make(map[string][]Implementation),
		MethodImplementations: make(map[string][]MethodImplementation),
		CodeLens:              make(map[string][]CodeLens),
		fingerprints:          precomputedFingerprints,
	}
	if m.fingerprints == nil {
		m.fingerprints = buildFingerprints(pkgs)
	}

	allInterfaces := make(map[string]*interfaceInfo)
	moduleInterfaces := make(map[string]*interfaceInfo)
	concretes := make(map[string]*concreteInfo)

	rootTypes := make(map[*types.Package]bool)
	for _, pkg := range pkgs {
		if pkg == nil || pkg.Types == nil {
			continue
		}
		rootTypes[pkg.Types] = true
		collectRootPackage(pkg, allInterfaces, moduleInterfaces, concretes)
	}

	// Interfaces from direct imports let method lenses say e.g.
	// "implements io.Reader" without loading syntax for the whole dependency
	// graph.
	filesByPath := collectPackageFiles(pkgs)
	seenImported := make(map[*types.Package]bool)
	for _, pkg := range pkgs {
		if pkg == nil || pkg.Types == nil {
			continue
		}
		for _, importedPkg := range pkg.Imports {
			if importedPkg == nil || importedPkg.Types == nil {
				continue
			}
			imported := importedPkg.Types
			if rootTypes[imported] || seenImported[imported] {
				continue
			}
			seenImported[imported] = true
			collectImportedInterfaces(imported, allInterfaces)
		}
	}

	resolver := newSourceResolver(filesByPath)

	// Interface lenses are only emitted for interfaces declared in the module.
	for key, ii := range moduleInterfaces {
		if _, ok := allInterfaces[key]; !ok {
			allInterfaces[key] = ii
		}
	}

	byMethodName := make(map[string][]*interfaceInfo)
	for _, ii := range allInterfaces {
		for method := range ii.iface.Methods() {
			name := method.Name()
			byMethodName[name] = append(byMethodName[name], ii)
		}
	}

	methodLocations := make(map[string]Location)
	methodRefs := make(map[string][]MethodImplementation)

	for _, c := range concretes {
		ptr := types.NewPointer(c.named)
		ms := types.NewMethodSet(ptr)

		// Map method selections that are declared directly on c to their keys.
		ownMethods := make(map[*types.Func]string)
		for sel := range ms.Methods() {
			fn, ok := sel.Obj().(*types.Func)
			if !ok {
				continue
			}
			ownerKey, ok := receiverTypeKey(fn)
			if !ok || ownerKey != c.key {
				continue
			}
			methodKey := c.key + "." + fn.Name()
			ownMethods[fn] = methodKey
			if _, exists := methodLocations[methodKey]; !exists {
				if loc, ok := objectLocation(c.fset, fn.Pos(), fn.Name()); ok {
					methodLocations[methodKey] = loc
				}
			}
		}
		if len(ownMethods) == 0 {
			continue
		}

		// Candidate interfaces are those sharing at least one method name with
		// the type's method set. This avoids checking every interface against
		// every concrete type.
		candidates := make(map[string]*interfaceInfo)
		for method := range ms.Methods() {
			obj := method.Obj()
			for _, ii := range byMethodName[obj.Name()] {
				candidates[ii.key] = ii
			}
		}

		for _, ii := range candidates {
			// *T implements I iff T or *T implements I.
			if !types.Implements(ptr, ii.iface) {
				continue
			}

			if ii.isModule {
				m.Implementations[ii.key] = append(m.Implementations[ii.key], Implementation{
					Name:     c.displayName,
					Location: c.location,
				})
			}

			for im := range ii.iface.Methods() {
				sel := ms.Lookup(im.Pkg(), im.Name())
				if sel == nil {
					continue
				}
				fn, ok := sel.Obj().(*types.Func)
				if !ok {
					continue
				}
				methodKey, ok := ownMethods[fn]
				if !ok {
					continue // promoted method: its own declaration is handled separately
				}
				ref := MethodImplementation{
					InterfaceKey:  ii.key,
					InterfaceName: ii.displayName,
				}
				if loc, ok := objectLocation(ii.fset, im.Pos(), im.Name()); ok {
					ref.Location = loc
				} else {
					ref.Location = resolver.methodLocation(ii.pkgPath, ii.typeName, im.Pkg().Path(), im.Name())
				}
				methodRefs[methodKey] = append(methodRefs[methodKey], ref)
			}
		}
	}

	for methodKey, refs := range methodRefs {
		sort.Slice(refs, func(i, j int) bool {
			if refs[i].InterfaceName != refs[j].InterfaceName {
				return refs[i].InterfaceName < refs[j].InterfaceName
			}
			return refs[i].InterfaceKey < refs[j].InterfaceKey
		})
		m.MethodImplementations[methodKey] = refs
	}

	for key := range m.MethodImplementations {
		if loc, ok := methodLocations[key]; ok {
			addCodeLens(m.CodeLens, loc, key, "method")
		}
	}

	for key, ii := range moduleInterfaces {
		if ii.location.URI == "" {
			continue
		}
		addCodeLens(m.CodeLens, ii.location, key, "impl")
	}

	for fileKey, lenses := range m.CodeLens {
		sort.SliceStable(lenses, func(i, j int) bool {
			a, b := lenses[i].Range.Start, lenses[j].Range.Start
			if a.Line != b.Line {
				return a.Line < b.Line
			}
			if a.Character != b.Character {
				return a.Character < b.Character
			}
			// Interface lens before method lens on the same position.
			return true
		})
		m.CodeLens[fileKey] = lenses
	}

	for key := range m.Implementations {
		sort.Slice(m.Implementations[key], func(i, j int) bool {
			if m.Implementations[key][i].Name != m.Implementations[key][j].Name {
				return m.Implementations[key][i].Name < m.Implementations[key][j].Name
			}
			return m.Implementations[key][i].Location.URI < m.Implementations[key][j].Location.URI
		})
	}

	return m, nil
}

// selectRootPackages drops the synthetic test main packages and, for packages
// with tests, prefers the augmented test variant (which contains both regular
// and _test.go files) over the base package to avoid collecting duplicate
// types.
func selectRootPackages(pkgs []*packages.Package) []*packages.Package {
	hasVariant := make(map[string]bool)
	for _, pkg := range pkgs {
		if pkg == nil || isTestMainPackage(pkg) {
			continue
		}
		if strings.Contains(pkg.ID, " [") {
			hasVariant[pkg.PkgPath] = true
		}
	}
	out := make([]*packages.Package, 0, len(pkgs))
	for _, pkg := range pkgs {
		if pkg == nil || isTestMainPackage(pkg) {
			continue
		}
		if strings.Contains(pkg.ID, " [") || !hasVariant[pkg.PkgPath] {
			out = append(out, pkg)
		}
	}
	return out
}

func isTestMainPackage(pkg *packages.Package) bool {
	return pkg.Name == "main" && pkg.PkgPath == pkg.ID && strings.HasSuffix(pkg.PkgPath, ".test")
}

func addCodeLens(m map[string][]CodeLens, loc Location, key, kind string) {
	if loc.URI == "" {
		return
	}
	fileKey := pathKey(URIToPath(loc.URI))
	m[fileKey] = append(m[fileKey], CodeLensWithData(loc.Range, loc.URI, key, kind))
}

// collectPackageFiles gathers source files (GoFiles) for the roots and every
// transitive dependency. They are used to resolve declaration positions in
// imported packages, which are otherwise only available as export data.
func collectPackageFiles(roots []*packages.Package) map[string][]string {
	out := make(map[string][]string)
	var walk func(p *packages.Package)
	walk = func(p *packages.Package) {
		if p == nil || p.PkgPath == "" {
			return
		}
		if _, seen := out[p.PkgPath]; seen {
			return
		}
		files := p.GoFiles
		if len(files) == 0 {
			files = p.CompiledGoFiles
		}
		out[p.PkgPath] = files
		for _, imp := range p.Imports {
			walk(imp)
		}
	}
	for _, pkg := range roots {
		walk(pkg)
	}
	return out
}

func collectRootPackage(
	pkg *packages.Package,
	allInterfaces map[string]*interfaceInfo,
	moduleInterfaces map[string]*interfaceInfo,
	concretes map[string]*concreteInfo,
) {
	scope := pkg.Types.Scope()
	for _, name := range scope.Names() {
		obj, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || obj.IsAlias() {
			continue
		}
		named, ok := obj.Type().(*types.Named)
		if !ok || named.TypeParams().Len() > 0 {
			continue
		}
		key := typeObjectKey(obj)
		if iface, ok := named.Underlying().(*types.Interface); ok {
			iface.Complete()
			if iface.NumMethods() == 0 {
				continue
			}
			loc, ok := objectLocation(pkg.Fset, obj.Pos(), obj.Name())
			if !ok {
				continue
			}
			ii := &interfaceInfo{
				key:         key,
				named:       named,
				iface:       iface,
				location:    loc,
				displayName: typeDisplayName(named),
				isModule:    true,
				fset:        pkg.Fset,
				pkgPath:     obj.Pkg().Path(),
				typeName:    obj.Name(),
			}
			moduleInterfaces[key] = ii
			allInterfaces[key] = ii
			continue
		}

		loc, ok := objectLocation(pkg.Fset, obj.Pos(), obj.Name())
		if !ok {
			continue
		}
		if _, exists := concretes[key]; exists {
			continue
		}
		concretes[key] = &concreteInfo{
			key:         key,
			named:       named,
			location:    loc,
			displayName: typeDisplayName(named),
			fset:        pkg.Fset,
		}
	}
}

func collectImportedInterfaces(pkg *types.Package, allInterfaces map[string]*interfaceInfo) {
	if pkg == nil {
		return
	}
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		obj, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || obj.IsAlias() || !obj.Exported() {
			continue
		}
		named, ok := obj.Type().(*types.Named)
		if !ok || named.TypeParams().Len() > 0 {
			continue
		}
		iface, ok := named.Underlying().(*types.Interface)
		if !ok {
			continue
		}
		iface.Complete()
		if iface.NumMethods() == 0 {
			continue
		}
		key := typeObjectKey(obj)
		if _, exists := allInterfaces[key]; exists {
			continue
		}
		// Source positions for imported packages are resolved on demand by
		// sourceResolver when a concrete method matches this interface.
		allInterfaces[key] = &interfaceInfo{
			key:         key,
			named:       named,
			iface:       iface,
			displayName: typeDisplayName(named),
			isModule:    false,
			pkgPath:     pkg.Path(),
			typeName:    obj.Name(),
			location:    Location{},
		}
	}
}

func (m *Module) CodeLensesFor(filePath string) []CodeLens {
	return m.CodeLens[pathKey(filePath)]
}

func findModuleRoot(dir string) (string, error) {
	current, err := filepath.Abs(dir)
	if err != nil {
		current = dir
	}
	current = filepath.Clean(current)
	for {
		if stat, err := os.Stat(filepath.Join(current, "go.mod")); err == nil && !stat.IsDir() {
			return current, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", fmt.Errorf("go.mod not found for %s", dir)
		}
		current = parent
	}
}

func typeObjectKey(obj types.Object) string {
	if obj.Pkg() == nil {
		return obj.Name()
	}
	return obj.Pkg().Path() + "." + obj.Name()
}

func receiverTypeKey(fn *types.Func) (string, bool) {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return "", false
	}
	t := sig.Recv().Type()
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return "", false
	}
	return typeObjectKey(named.Obj()), true
}

func typeDisplayName(named *types.Named) string {
	return types.TypeString(named, func(p *types.Package) string {
		if p == nil {
			return ""
		}
		return p.Name()
	})
}

func objectLocation(fset *token.FileSet, pos token.Pos, name string) (Location, bool) {
	if fset == nil || !pos.IsValid() || name == "" {
		return Location{}, false
	}
	position := fset.PositionFor(pos, false)
	if position.Filename == "" || position.Line <= 0 {
		return Location{}, false
	}
	return Location{
		URI:   PathToURI(position.Filename),
		Range: posRange(fset, pos, pos+token.Pos(len(name))),
	}, true
}

func posRange(fset *token.FileSet, start token.Pos, end token.Pos) Range {
	s := fset.PositionFor(start, false)
	e := fset.PositionFor(end, false)
	return Range{
		Start: Position{
			Line:      uint(max(s.Line-1, 0)),
			Character: uint(max(s.Column-1, 0)),
		},
		End: Position{
			Line:      uint(max(e.Line-1, 0)),
			Character: uint(max(e.Column-1, 0)),
		},
	}
}
