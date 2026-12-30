package lsp

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

func (srv *Server) Initialize(s *Session, p InitializeParams) (map[string]any, error) {
	refresh := false
	if caps, ok := p.Capabilities["workspace"].(map[string]any); ok {
		if cl, ok := caps["codeLens"].(map[string]any); ok {
			if v, ok := cl["refreshSupport"].(bool); ok {
				refresh = v
			}
		}
	} else if p.InitializationOptions != nil {
		// Some clients pass capabilities under initializationOptions; ignore.
	}
	srv.clientSupportsRefresh.Store(refresh)

	return map[string]any{
		"capabilities": map[string]any{
			"textDocumentSync": map[string]any{
				"openClose": true,
				"save":      true,
			},
			"codeLensProvider": map[string]any{
				"resolveProvider": true,
			},
		},
		"serverInfo": map[string]any{
			"name":    "goimplens",
			"version": Version,
		},
	}, nil
}

func (srv *Server) Initialized(_ *Session, _ any) (any, error) {
	return nil, nil
}

func (srv *Server) TextDocumentCodeLens(_ *Session, p CodeLensParams) ([]CodeLens, error) {
	m, err := srv.ml.Module(p.TextDocument.URI)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return []CodeLens{}, nil
	}
	lenses := m.CodeLensesFor(URIToPath(p.TextDocument.URI))
	if lenses == nil {
		return []CodeLens{}, nil
	}
	return lenses, nil
}

func (srv *Server) CodeLensResolve(_ *Session, p CodeLens) (any, error) {
	if p.Data == nil {
		return p, nil
	}
	var d CodeLensData
	if err := json.Unmarshal(*p.Data, &d); err != nil {
		return p, nil
	}

	m, err := srv.ml.Module(d.URI)
	if err != nil || m == nil {
		return p, nil
	}

	switch d.Kind {
	case "impl":
		impls := m.Implementations[d.Key]
		title := countLabel(len(impls), "implementation")
		if names := shortImplementationNames(impls); names != "" {
			title += ": " + names
		}
		p.Command = &Command{
			Title:   title,
			Command: "editor.action.showReferences",
			Args:    []any{d.URI, p.Range.Start, uniqueImplementationLocations(impls)},
		}
	case "method":
		refs := m.MethodImplementations[d.Key]
		if len(refs) == 0 {
			return p, nil
		}
		names := interfaceNames(refs)
		p.Command = &Command{
			Title:   "implements " + strings.Join(names, ", "),
			Command: "editor.action.showReferences",
			Args:    []any{d.URI, p.Range.Start, uniqueInterfaceLocations(refs)},
		}
	default:
		return p, nil
	}
	return p, nil
}

func shortImplementationNames(impls []Implementation) string {
	if len(impls) == 0 {
		return ""
	}
	const maxNames = 2
	names := make([]string, 0, maxNames)
	for i := 0; i < len(impls) && i < maxNames; i++ {
		names = append(names, impls[i].Name)
	}
	if len(impls) > maxNames {
		return strings.Join(names, ", ") + fmt.Sprintf(", +%d more", len(impls)-maxNames)
	}
	return strings.Join(names, ", ")
}

func uniqueImplementationLocations(impls []Implementation) []Location {
	locs := make([]Location, 0, len(impls))
	seen := make(map[string]bool, len(impls))
	for _, impl := range impls {
		k := fmt.Sprintf("%s:%d:%d", impl.Location.URI, impl.Location.Range.Start.Line, impl.Location.Range.Start.Character)
		if seen[k] {
			continue
		}
		seen[k] = true
		locs = append(locs, impl.Location)
	}
	return locs
}

func uniqueInterfaceLocations(refs []MethodImplementation) []Location {
	locs := make([]Location, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if ref.Location.URI == "" {
			continue
		}
		k := fmt.Sprintf("%s:%d:%d", ref.Location.URI, ref.Location.Range.Start.Line, ref.Location.Range.Start.Character)
		if seen[k] {
			continue
		}
		seen[k] = true
		locs = append(locs, ref.Location)
	}
	return locs
}

func interfaceNames(refs []MethodImplementation) []string {
	seen := make(map[string]bool, len(refs))
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		if seen[ref.InterfaceName] {
			continue
		}
		seen[ref.InterfaceName] = true
		names = append(names, ref.InterfaceName)
	}
	return names
}

func countLabel(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func (srv *Server) TextDocumentDidSave(_ *Session, p DidSaveTextDocumentParams) (any, error) {
	srv.ml.Invalidate(URIToPath(p.TextDocument.URI))
	return nil, nil
}

func (srv *Server) WorkspaceDidChangeWatchedFiles(_ *Session, p DidChangeWatchedFilesParams) (any, error) {
	for _, e := range p.Changes {
		filePath := URIToPath(e.URI)
		if !strings.HasSuffix(strings.ToLower(filePath), ".go") && filepath.Base(filePath) != "go.mod" {
			continue
		}
		srv.ml.Invalidate(filePath)
	}
	return nil, nil
}

func (srv *Server) Shutdown(_ *Session, _ any) (any, error) {
	return nil, nil
}

func (srv *Server) Exit(_ *Session, _ any) (any, error) {
	return nil, nil
}
