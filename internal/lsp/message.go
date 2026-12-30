package lsp

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
)

// LSP message types used by this server (subset of LSP 3.17).

type InitializeParams struct {
	Capabilities          map[string]any `json:"capabilities"`
	InitializationOptions any            `json:"initializationOptions,omitempty"`
	RootURI               *string        `json:"rootUri,omitempty"`
	WorkspaceFolders      []struct {
		URI  string `json:"uri"`
		Name string `json:"name"`
	} `json:"workspaceFolders,omitempty"`
}

type CodeLensParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
}

type TextDocumentIdentifier struct {
	URI string `json:"uri"`
}

type TextDocumentItem struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId"`
	Version    int    `json:"version"`
	Text       string `json:"text"`
}

type DidOpenTextDocumentParams struct {
	TextDocument TextDocumentItem `json:"textDocument"`
}

type TextDocumentContentChangeEvent struct {
	Range       *Range `json:"range,omitempty"`
	RangeLength *int   `json:"rangeLength,omitempty"`
	Text        string `json:"text"`
}

type DidChangeTextDocumentParams struct {
	TextDocument   VersionedTextDocumentIdentifier  `json:"textDocument"`
	ContentChanges []TextDocumentContentChangeEvent `json:"contentChanges"`
}

type VersionedTextDocumentIdentifier struct {
	URI     string `json:"uri"`
	Version int    `json:"version"`
}

type DidCloseTextDocumentParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
}

type CodeLens struct {
	Range   Range            `json:"range"`
	Command *Command         `json:"command"`
	Data    *json.RawMessage `json:"data,omitempty"`
}

// CodeLensData is stored in CodeLens.Data and sent back to the server in
// codeLens/resolve.
type CodeLensData struct {
	URI  string `json:"uri"`
	Key  string `json:"key"`
	Kind string `json:"kind"` // "impl" for interfaces, "method" for concrete methods
}

func CodeLensWithData(r Range, uri string, key string, kind string) CodeLens {
	raw, _ := json.Marshal(CodeLensData{URI: uri, Key: key, Kind: kind})
	return CodeLens{Range: r, Data: new(json.RawMessage(raw))}
}

type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

type Position struct {
	Line      uint `json:"line"`
	Character uint `json:"character"`
}

type Command struct {
	Title   string `json:"title"`
	Command string `json:"command"`
	Args    []any  `json:"arguments,omitempty"`
}

type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

// PathToURI converts a local filesystem path to a file:// URI.
// It handles Windows drive letters and UNC paths correctly.
func PathToURI(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	path = filepath.Clean(path)

	if runtime.GOOS == "windows" {
		if after, ok := strings.CutPrefix(path, `\\`); ok {
			rest := after
			host, sharePath, ok := strings.Cut(rest, `\`)
			if ok && host != "" {
				return (&url.URL{
					Scheme: "file",
					Host:   host,
					Path:   "/" + strings.ReplaceAll(sharePath, `\`, "/"),
				}).String()
			}
		}
		p := filepath.ToSlash(path)
		if len(p) >= 2 && p[1] == ':' {
			p = "/" + p
		} else if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		return (&url.URL{Scheme: "file", Path: p}).String()
	}

	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

// URIToPath converts a file:// URI to a local filesystem path.
func URIToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme == "" {
		return filepath.FromSlash(strings.TrimPrefix(uri, "file://"))
	}
	if u.Scheme != "file" {
		return filepath.FromSlash(u.Path)
	}

	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		p := "//" + u.Host + u.Path
		if runtime.GOOS == "windows" {
			return filepath.FromSlash(p)
		}
		return p
	}

	p := u.Path
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}

// pathKey normalizes a filesystem path for use as a map key. On Windows,
// paths are case-insensitive.
func pathKey(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

type Registration struct {
	ID              string `json:"id"`
	Method          string `json:"method"`
	RegisterOptions any    `json:"registerOptions,omitempty"`
}

type RegistrationParams struct {
	Registrations []Registration `json:"registrations"`
}

type DidChangeWatchedFilesRegistrationOptions struct {
	Watchers []FileSystemWatcher `json:"watchers"`
}

type DidSaveTextDocumentParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
}

type DidChangeWatchedFilesParams struct {
	Changes []FileEvent `json:"changes"`
}

type DidChangeConfigurationParams struct {
	Settings any `json:"settings"`
}

type FileEvent struct {
	URI  string         `json:"uri"`
	Type FileChangeType `json:"type"`
}

type FileChangeType uint

const (
	FileChangeTypeCreated FileChangeType = iota + 1
	FileChangeTypeChanged
	FileChangeTypeDeleted
)

type FileSystemWatcher struct {
	GlobPattern string    `json:"globPattern"`
	Kind        WatchKind `json:"kind,omitempty"`
}

type WatchKind uint

const (
	WatchKindCreate WatchKind = 1
	WatchKindChange WatchKind = 2
	WatchKindDelete WatchKind = 4
)
