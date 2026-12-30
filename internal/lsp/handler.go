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

	if opts, ok := p.InitializationOptions.(map[string]any); ok {
		srv.applySettings(opts)
	}

	return map[string]any{
		"capabilities": map[string]any{
			"textDocumentSync": map[string]any{
				"openClose": true,
				"change":    1, // full document sync
				"save":      true,
			},
			"codeLensProvider": map[string]any{
				// Lenses are returned fully resolved (title and command) in a
				// single textDocument/codeLens response, avoiding a per-lens
				// codeLens/resolve round trip before Zed can render them.
				"resolveProvider": false,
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

// WorkspaceDidChangeConfiguration applies settings pushed by the client.
func (srv *Server) WorkspaceDidChangeConfiguration(_ *Session, p DidChangeConfigurationParams) (any, error) {
	if settings, ok := p.Settings.(map[string]any); ok {
		srv.applySettings(settings)
	}
	return nil, nil
}

// applySettings reads the GoImplLens options from initializationOptions or
// workspace settings. Unknown keys are ignored.
func (srv *Server) applySettings(settings map[string]any) {
	if v, ok := settings["includeTests"].(bool); ok {
		srv.ml.SetIncludeTests(v)
	}
}

func (srv *Server) TextDocumentCodeLens(_ *Session, p CodeLensParams) ([]CodeLens, error) {
	m, err := srv.ml.Module(p.TextDocument.URI)
	if err != nil || m == nil {
		return []CodeLens{}, nil
	}
	srv.syncDocToModule(p.TextDocument.URI, m)
	lenses := m.CodeLensesFor(URIToPath(p.TextDocument.URI))
	if len(lenses) == 0 {
		return []CodeLens{}, nil
	}
	resolved := make([]CodeLens, 0, len(lenses))
	for _, lens := range lenses {
		resolved = append(resolved, resolveCodeLens(m, lens))
	}
	return resolved, nil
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
	srv.syncDocToModule(d.URI, m)
	return resolveCodeLens(m, p), nil
}

// resolveCodeLens attaches the display title and click command to a lens using
// the module snapshot.
func resolveCodeLens(m *Module, p CodeLens) CodeLens {
	if p.Data == nil {
		return p
	}
	var d CodeLensData
	if err := json.Unmarshal(*p.Data, &d); err != nil {
		return p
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
			return p
		}
		names := interfaceNames(refs)
		p.Command = &Command{
			Title:   "implements " + strings.Join(names, ", "),
			Command: "editor.action.showReferences",
			Args:    []any{d.URI, p.Range.Start, uniqueInterfaceLocations(refs)},
		}
	}
	return p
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

func (srv *Server) TextDocumentDidOpen(_ *Session, p DidOpenTextDocumentParams) (any, error) {
	path := URIToPath(p.TextDocument.URI)
	srv.docsMu.Lock()
	srv.docs[pathKey(path)] = &documentState{
		path:     path,
		current:  p.TextDocument.Text,
		saved:    p.TextDocument.Text,
		baseline: p.TextDocument.Text,
	}
	srv.docsMu.Unlock()
	return nil, nil
}

func (srv *Server) TextDocumentDidChange(_ *Session, p DidChangeTextDocumentParams) (any, error) {
	path := URIToPath(p.TextDocument.URI)
	key := pathKey(path)

	newText := ""
	for _, change := range p.ContentChanges {
		// Full sync: each change carries the complete document text.
		newText = change.Text
	}

	srv.docsMu.Lock()
	if doc := srv.docs[key]; doc != nil {
		doc.current = newText
	}
	srv.docsMu.Unlock()
	return nil, nil
}

func (srv *Server) TextDocumentDidClose(_ *Session, p DidCloseTextDocumentParams) (any, error) {
	path := URIToPath(p.TextDocument.URI)
	key := pathKey(path)
	srv.docsMu.Lock()
	doc := srv.docs[key]
	delete(srv.docs, key)
	srv.docsMu.Unlock()

	if doc != nil && doc.current != doc.saved {
		// Unsaved edits were discarded; make the next request re-read disk.
		srv.ml.Invalidate(path)
	}
	return nil, nil
}

func (srv *Server) TextDocumentDidSave(_ *Session, p DidSaveTextDocumentParams) (any, error) {
	path := URIToPath(p.TextDocument.URI)
	key := pathKey(path)
	srv.docsMu.Lock()
	changed := false
	if doc := srv.docs[key]; doc != nil {
		changed = doc.current != doc.saved
		doc.saved = doc.current
	}
	srv.docsMu.Unlock()
	reload := srv.ml.Invalidate(path)
	// When the declaration fingerprint is unchanged no background reload runs,
	// but any in-buffer edits may still have shifted lens positions. Ask the
	// client to re-request CodeLens so it gets the shifted positions at once.
	if changed && !reload {
		srv.refreshCodeLenses()
	}
	return nil, nil
}

// syncDocToModule brings the module's lens/location positions in line with an
// open buffer that may contain unsaved edits. It must be called from the
// single request-handling goroutine.
func (srv *Server) syncDocToModule(fileURI string, m *Module) {
	path := URIToPath(fileURI)
	key := pathKey(path)

	srv.docsMu.Lock()
	defer srv.docsMu.Unlock()

	doc := srv.docs[key]
	if doc == nil {
		return
	}
	if doc.module != m {
		doc.module = m
		doc.baseline = doc.saved
	}
	if doc.current != doc.baseline {
		adjustModuleText(m, doc.path, doc.baseline, doc.current)
		doc.baseline = doc.current
	}
}

func (srv *Server) WorkspaceDidChangeWatchedFiles(_ *Session, p DidChangeWatchedFilesParams) (any, error) {
	// Group changes by module root. Large batches (branch switches, code
	// generation) invalidate each affected module once instead of parsing a
	// fingerprint for every file.
	const largeBatchThreshold = 5
	byRoot := make(map[string][]string)
	for _, e := range p.Changes {
		filePath := URIToPath(e.URI)
		lowerPath := strings.ToLower(filePath)
		if !strings.HasSuffix(lowerPath, ".go") && filepath.Base(filePath) != "go.mod" {
			continue
		}
		if strings.HasSuffix(lowerPath, "_test.go") && !srv.ml.testsIncluded() {
			continue
		}
		root, err := findModuleRoot(filepath.Dir(filePath))
		if err != nil {
			continue
		}
		byRoot[root] = append(byRoot[root], filePath)
	}
	for root, paths := range byRoot {
		if len(paths) > largeBatchThreshold {
			srv.ml.InvalidateRoot(root)
			continue
		}
		for _, filePath := range paths {
			srv.ml.Invalidate(filePath)
		}
	}
	return nil, nil
}

func (srv *Server) Shutdown(_ *Session, _ any) (any, error) {
	return nil, nil
}

func (srv *Server) Exit(_ *Session, _ any) (any, error) {
	return nil, nil
}
