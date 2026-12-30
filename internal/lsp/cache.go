package lsp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// cacheSchemaVersion must be bumped whenever the cached Module format or the
// fingerprint semantics change.
const cacheSchemaVersion = 1

type moduleSnapshot struct {
	files     map[string]string // normalized path -> declaration fingerprint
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

func moduleCacheFile(moduleRoot string) string {
	dir := moduleCacheDir()
	if dir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(pathKey(moduleRoot)))
	return filepath.Join(dir, "module-"+hex.EncodeToString(sum[:8])+".json")
}

// computeModuleSnapshot fingerprints every non-test Go file in the module and
// hashes go.mod/go.sum. It returns ok=false when caching should be bypassed
// (unparseable files, local replace directives, missing module dir).
func computeModuleSnapshot(moduleRoot string) (moduleSnapshot, bool) {
	modBytes, err := os.ReadFile(filepath.Join(moduleRoot, "go.mod"))
	if err != nil {
		return moduleSnapshot{}, false
	}
	if hasReplaceDirective(string(modBytes)) {
		// Local replace targets can change without touching this module's
		// files, so a file-based cache key would be unsound.
		return moduleSnapshot{}, false
	}
	snap := moduleSnapshot{
		files:     make(map[string]string),
		goModHash: hashBytes(modBytes),
	}
	if sumBytes, err := os.ReadFile(filepath.Join(moduleRoot, "go.sum")); err == nil {
		snap.goSumHash = hashBytes(sumBytes)
	}

	ok := true
	_ = filepath.WalkDir(moduleRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			ok = false
			return fs.SkipAll
		}
		if d.IsDir() {
			if path == moduleRoot {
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
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		fp, fpErr := fileFingerprint(path)
		if fpErr != nil {
			// Files that fail to parse are not loaded by go/packages, but their
			// content must still affect the cache key so that fixing them
			// invalidates the cached snapshot. Hash the raw bytes with a
			// distinct prefix.
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				ok = false
				return fs.SkipAll
			}
			fp = "!unparsed:" + hashBytes(raw)
		}
		snap.files[pathKey(path)] = fp
		return nil
	})
	if !ok || len(snap.files) == 0 {
		return moduleSnapshot{}, false
	}
	return snap, true
}

func hasReplaceDirective(goMod string) bool {
	for raw := range strings.SplitSeq(goMod, "\n") {
		line := strings.TrimSpace(raw)
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "replace" {
			return true
		}
	}
	return false
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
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

func readModuleCache(moduleRoot string, snap moduleSnapshot) *Module {
	file := moduleCacheFile(moduleRoot)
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

func writeModuleCache(moduleRoot string, snap moduleSnapshot, m *Module) {
	file := moduleCacheFile(moduleRoot)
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
		if err := os.Rename(tmpName, file); err != nil {
			_ = os.Rename(tmpName, file)
		}
	}
}

// loadModuleWithCache loads a module, reusing a disk snapshot when every
// file's declaration fingerprint, go.mod and go.sum are unchanged.
func loadModuleWithCache(moduleRoot string) (*Module, error) {
	snap, cacheable := computeModuleSnapshot(moduleRoot)
	if cacheable {
		if m := readModuleCache(moduleRoot, snap); m != nil {
			return m, nil
		}
	}
	m, err := LoadModule(moduleRoot)
	if err != nil {
		return nil, err
	}
	if cacheable {
		writeModuleCache(moduleRoot, snap, m)
	}
	return m, nil
}
