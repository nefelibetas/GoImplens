package lsp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// cacheSchemaVersion must be bumped whenever the cached Module format or the
// fingerprint semantics change.
const cacheSchemaVersion = 4

type moduleSnapshot struct {
	files     map[string]string // normalized path -> declaration fingerprint (or raw/module hash)
	goModHash string
	goSumHash string
}

type diskCacheEntry struct {
	SchemaVersion      int               `json:"schemaVersion"`
	ServerVersion      string            `json:"serverVersion"`
	GoVersion          string            `json:"goVersion"`
	GOOS               string            `json:"goos"`
	GOARCH             string            `json:"goarch"`
	Root               string            `json:"root"`
	IncludeTests       bool              `json:"includeTests,omitempty"`
	GoModHash          string            `json:"goModHash"`
	GoSumHash          string            `json:"goSumHash"`
	Files              map[string]string `json:"files"`
	ModuleFingerprints map[string]string `json:"moduleFingerprints"`
	Module             *Module           `json:"module"`
}

func moduleCacheDir() string {
	if dir := os.Getenv("GOIMPLENS_CACHE_DIR"); dir != "" {
		return dir
	}
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "goimplens")
}

func moduleCacheFile(moduleRoot string, includeTests bool) string {
	dir := moduleCacheDir()
	if dir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(pathKey(moduleRoot)))
	suffix := ""
	if includeTests {
		suffix = "-tests"
	}
	return filepath.Join(dir, "module-"+hex.EncodeToString(sum[:8])+suffix+".json")
}

// computeModuleSnapshot fingerprints every non-test Go file in the module and
// in any local replace targets, and hashes go.mod/go.sum. Local replace
// targets are walked recursively so edits there invalidate the cache too.
// It returns ok=false when the file set cannot be determined reliably.
func computeModuleSnapshot(moduleRoot string, includeTests bool) (moduleSnapshot, bool) {
	modBytes, err := os.ReadFile(filepath.Join(moduleRoot, "go.mod"))
	if err != nil {
		return moduleSnapshot{}, false
	}
	snap := moduleSnapshot{
		files:     make(map[string]string),
		goModHash: hashBytes(modBytes),
	}
	if sumBytes, err := os.ReadFile(filepath.Join(moduleRoot, "go.sum")); err == nil {
		snap.goSumHash = hashBytes(sumBytes)
	}

	var files []string
	seenDir := make(map[string]bool)
	ok := true

	var walkModule func(dir string, goMod []byte)
	walkModule = func(dir string, goMod []byte) {
		key := pathKey(dir)
		if seenDir[key] {
			return
		}
		seenDir[key] = true

		goFiles, walkOK := collectModuleGoFiles(dir, includeTests && key == pathKey(moduleRoot))
		if !walkOK {
			ok = false
			return
		}
		files = append(files, goFiles...)

		// Include go.mod/go.sum hashes of local replace targets so edits to
		// their module definition also invalidate this module's snapshot.
		if key != pathKey(moduleRoot) {
			for _, name := range []string{"go.mod", "go.sum"} {
				target := filepath.Join(dir, name)
				if data, readErr := os.ReadFile(target); readErr == nil {
					snap.files[pathKey(target)] = hashBytes(data)
				}
			}
		}

		for _, target := range localReplaceDirs(dir, goMod) {
			targetMod, readErr := os.ReadFile(filepath.Join(target, "go.mod"))
			if readErr != nil {
				ok = false
				return
			}
			walkModule(target, targetMod)
		}
	}
	walkModule(moduleRoot, modBytes)
	if !ok || len(files) == 0 {
		return moduleSnapshot{}, false
	}

	maps.Copy(snap.files, fingerprintFiles(files))
	if len(snap.files) == 0 {
		return moduleSnapshot{}, false
	}
	return snap, true
}

// collectModuleGoFiles lists Go files in dir, skipping hidden and unrelated
// directories the same way the module scan does. Test files are included only
// when includeTests is set.
func collectModuleGoFiles(dir string, includeTests bool) ([]string, bool) {
	var files []string
	ok := true
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			ok = false
			return fs.SkipAll
		}
		if d.IsDir() {
			if path == dir {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				name == "vendor" || name == "testdata" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		if strings.HasSuffix(name, "_test.go") && !includeTests {
			return nil
		}
		files = append(files, path)
		return nil
	})
	return files, ok
}

// localReplaceDirs parses the go.mod replace directives and returns absolute
// directories of local replacement targets.
func localReplaceDirs(moduleRoot string, goMod []byte) []string {
	var dirs []string
	inBlock := false
	for raw := range strings.SplitSeq(string(goMod), "\n") {
		line := strings.TrimSpace(raw)
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if line == "replace (" {
			inBlock = true
			continue
		}
		if inBlock && line == ")" {
			inBlock = false
			continue
		}
		if inBlock {
			// inside replace block: parse the line below
		} else if strings.HasPrefix(line, "replace (") {
			inBlock = true
			rest := strings.TrimSpace(strings.TrimPrefix(line, "replace ("))
			if rest != "" && rest != ")" {
				if dir := parseReplaceTarget(moduleRoot, rest); dir != "" {
					dirs = append(dirs, dir)
				}
			}
			if strings.HasSuffix(rest, ")") {
				inBlock = false
			}
			continue
		} else if after, ok := strings.CutPrefix(line, "replace "); ok {
			line = strings.TrimSpace(after)
		} else {
			continue
		}
		if dir := parseReplaceTarget(moduleRoot, line); dir != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func parseReplaceTarget(moduleRoot, directive string) string {
	_, rhs, ok := strings.Cut(directive, "=>")
	if !ok {
		return ""
	}
	fields := strings.Fields(rhs)
	if len(fields) != 1 {
		// "old => new v1.2.3" replaces with a module version, not a local dir.
		return ""
	}
	target := fields[0]
	if !strings.HasPrefix(target, ".") && !filepath.IsAbs(target) {
		// Bare module paths are handled as versioned replacements.
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(moduleRoot, target)
	}
	return filepath.Clean(target)
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s moduleSnapshot) clone() moduleSnapshot {
	files := make(map[string]string, len(s.files))
	maps.Copy(files, s.files)
	return moduleSnapshot{files: files, goModHash: s.goModHash, goSumHash: s.goSumHash}
}

func (s moduleSnapshot) equal(other moduleSnapshot) bool {
	if s.goModHash != other.goModHash || s.goSumHash != other.goSumHash {
		return false
	}
	if len(s.files) != len(other.files) {
		return false
	}
	for k, v := range s.files {
		if other.files[k] != v {
			return false
		}
	}
	return true
}

func readModuleCache(moduleRoot string, snap moduleSnapshot, includeTests bool) *Module {
	file := moduleCacheFile(moduleRoot, includeTests)
	if file == "" {
		return nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var entry diskCacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil
	}
	if entry.SchemaVersion != cacheSchemaVersion ||
		entry.ServerVersion != Version ||
		entry.GoVersion != runtime.Version() ||
		entry.GOOS != runtime.GOOS ||
		entry.GOARCH != runtime.GOARCH ||
		entry.IncludeTests != includeTests ||
		entry.Module == nil ||
		entry.ModuleFingerprints == nil ||
		pathKey(entry.Root) != pathKey(moduleRoot) {
		return nil
	}
	cachedSnap := moduleSnapshot{
		files:     entry.Files,
		goModHash: entry.GoModHash,
		goSumHash: entry.GoSumHash,
	}
	if !cachedSnap.equal(snap) {
		return nil
	}
	entry.Module.Root = moduleRoot
	entry.Module.fingerprints = entry.ModuleFingerprints
	if entry.Module.Implementations == nil {
		entry.Module.Implementations = make(map[string][]Implementation)
	}
	if entry.Module.MethodImplementations == nil {
		entry.Module.MethodImplementations = make(map[string][]MethodImplementation)
	}
	if entry.Module.CodeLens == nil {
		entry.Module.CodeLens = make(map[string][]CodeLens)
	}
	return entry.Module
}

func writeModuleCache(moduleRoot string, snap moduleSnapshot, m *Module, includeTests bool) {
	file := moduleCacheFile(moduleRoot, includeTests)
	if file == "" || m == nil {
		return
	}
	entry := diskCacheEntry{
		SchemaVersion:      cacheSchemaVersion,
		ServerVersion:      Version,
		GoVersion:          runtime.Version(),
		GOOS:               runtime.GOOS,
		GOARCH:             runtime.GOARCH,
		Root:               moduleRoot,
		IncludeTests:       includeTests,
		GoModHash:          snap.goModHash,
		GoSumHash:          snap.goSumHash,
		Files:              snap.files,
		ModuleFingerprints: m.fingerprints,
		Module:             m,
	}
	data, err := json.Marshal(&entry)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), "tmp-*.json")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, file); err != nil {
		os.Remove(tmpName)
		_ = os.Remove(file)
		_ = os.Rename(tmpName, file)
	}
}

// loadModuleWithCache loads a module, reusing a disk snapshot when every
// file's declaration fingerprint, go.mod and go.sum are unchanged.
func loadModuleWithCache(moduleRoot string, includeTests bool) (*Module, error) {
	m, _, _, err := loadModuleWithCacheInfo(moduleRoot, includeTests)
	return m, err
}

func loadModuleWithCacheInfo(moduleRoot string, includeTests bool) (*Module, moduleSnapshot, bool, error) {
	snap, cacheable := computeModuleSnapshot(moduleRoot, includeTests)
	if cacheable {
		if m := readModuleCache(moduleRoot, snap, includeTests); m != nil {
			return m, snap, true, nil
		}
	}
	m, err := loadModule(moduleRoot, func() map[string]string {
		if cacheable {
			return snap.files
		}
		return nil
	}(), includeTests)
	if err != nil {
		return nil, moduleSnapshot{}, false, err
	}
	if cacheable {
		writeModuleCache(moduleRoot, snap, m, includeTests)
	}
	return m, snap, cacheable, nil
}

// loadModuleWithSnapshot loads a module using an already-known snapshot (for
// example after a single file edit), avoiding a full module rescan.
func loadModuleWithSnapshot(moduleRoot string, snap moduleSnapshot, includeTests bool) (*Module, error) {
	if m := readModuleCache(moduleRoot, snap, includeTests); m != nil {
		return m, nil
	}
	m, err := loadModule(moduleRoot, snap.files, includeTests)
	if err != nil {
		return nil, err
	}
	writeModuleCache(moduleRoot, snap, m, includeTests)
	return m, nil
}
