package lsp

import (
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// reloadDebounce coalesces bursts of file events (save + watcher events) into
// a single module reload. Reloads of an existing snapshot always run in the
// background; cached lens data keeps being served while a new snapshot is
// being computed.
const reloadDebounce = 300 * time.Millisecond

type cacheEntry struct {
	mod   *Module
	stale bool
}

// ModuleLoader caches one Module per module root.
//
// Cold start: the first request for a module waits for the initial load so
// every open buffer receives its lenses (Zed does not re-request CodeLens for
// background tabs after a refresh).
// Warm reload: once a snapshot exists, invalidation only marks it stale; the
// stale snapshot is served immediately and a debounced background reload
// refreshes the lenses when done.
type ModuleLoader struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
	gens    map[string]uint64
	timers  map[string]*time.Timer
	loading map[string]chan struct{}

	// includeTests controls whether _test.go files participate in analysis.
	includeTests bool

	// onReloaded is called after a background reload publishes a new module.
	onReloaded func()
}

func NewModuleLoader() *ModuleLoader {
	return &ModuleLoader{
		entries: make(map[string]*cacheEntry),
		gens:    make(map[string]uint64),
		timers:  make(map[string]*time.Timer),
		loading: make(map[string]chan struct{}),
	}
}

func (l *ModuleLoader) SetOnReloaded(fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onReloaded = fn
}

// SetIncludeTests updates whether test files are analyzed. Changing the setting
// marks all cached modules stale and schedules reloads; existing snapshots keep
// serving until the new ones are ready.
func (l *ModuleLoader) SetIncludeTests(includeTests bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.includeTests == includeTests {
		return
	}
	l.includeTests = includeTests
	for root, entry := range l.entries {
		if entry == nil {
			continue
		}
		l.gens[root]++
		entry.stale = true
		l.scheduleLocked(root)
	}
}

func (l *ModuleLoader) testsIncluded() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.includeTests
}

// Module returns the Module for fileURI's module.
//
// If a snapshot exists (even stale), it is returned immediately and a reload
// is scheduled when stale. If no snapshot exists, the call waits for the
// initial load to finish (sharing it with concurrent callers).
func (l *ModuleLoader) Module(fileURI string) (*Module, error) {
	filePath := URIToPath(fileURI)
	moduleRoot, err := findModuleRoot(filepath.Dir(filePath))
	if err != nil {
		return nil, err
	}

	for {
		l.mu.Lock()
		entry := l.entries[moduleRoot]
		if entry != nil {
			if entry.stale {
				l.scheduleLocked(moduleRoot)
			}
			l.mu.Unlock()
			return entry.mod, nil
		}
		if ch := l.loading[moduleRoot]; ch != nil {
			l.mu.Unlock()
			<-ch
			continue
		}
		ch := make(chan struct{})
		l.loading[moduleRoot] = ch
		gen := l.gens[moduleRoot]
		includeTests := l.includeTests
		l.mu.Unlock()

		m, loadErr := loadModuleWithCache(moduleRoot, includeTests)

		l.mu.Lock()
		delete(l.loading, moduleRoot)
		if loadErr == nil {
			stale := l.gens[moduleRoot] != gen
			l.entries[moduleRoot] = &cacheEntry{mod: m, stale: stale}
			close(ch)
			reloaded := l.onReloaded
			l.mu.Unlock()
			if reloaded != nil && stale {
				reloaded()
			}
			return m, nil
		}
		close(ch)
		l.mu.Unlock()
		return nil, loadErr
	}
}

// Invalidate re-checks the module owning filePath. If the changed file's
// declaration fingerprint matches the cached snapshot, the cached analysis is
// still valid and no reload is scheduled (body-only edits, comments, etc.).
// Any structural change marks the module stale and schedules a debounced
// background reload.
func (l *ModuleLoader) Invalidate(filePath string) {
	l.invalidateIfChanged(filePath)
}

func (l *ModuleLoader) invalidateIfChanged(filePath string) bool {
	// Test files are excluded unless includeTests is enabled; saving them
	// must not trigger a module reload when they are not analyzed.
	if strings.HasSuffix(strings.ToLower(filePath), "_test.go") && !l.testsIncluded() {
		return false
	}
	moduleRoot, err := findModuleRoot(filepath.Dir(filePath))
	if err != nil {
		return false
	}

	// Non-Go files (e.g. go.mod) always affect analysis.
	if !strings.EqualFold(filepath.Ext(filePath), ".go") {
		l.InvalidateRoot(moduleRoot)
		return true
	}

	key := pathKey(filePath)
	l.mu.Lock()
	entry := l.entries[moduleRoot]
	if entry == nil {
		// No snapshot yet; bump the generation so an in-flight load is
		// treated as stale when it completes.
		l.invalidateRootLocked(moduleRoot)
		l.mu.Unlock()
		return true
	}
	l.mu.Unlock()

	newFP, err := fileFingerprint(filePath)
	if err != nil {
		// Deleted or unreadable file: fall back to a reload.
		l.InvalidateRoot(moduleRoot)
		return true
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	entry = l.entries[moduleRoot]
	if entry == nil {
		// A reload completed or the module was cleared while we parsed.
		// Nothing to invalidate.
		return false
	}
	oldFP, ok := entry.mod.fingerprints[key]
	if ok && oldFP == newFP {
		return false
	}
	l.invalidateRootLocked(moduleRoot)
	return true
}

// InvalidateRoot marks the given module root as stale and schedules a reload.
func (l *ModuleLoader) InvalidateRoot(moduleRoot string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.invalidateRootLocked(moduleRoot)
}

func (l *ModuleLoader) invalidateRootLocked(moduleRoot string) {
	l.gens[moduleRoot]++
	entry := l.entries[moduleRoot]
	if entry != nil {
		entry.stale = true
		l.scheduleLocked(moduleRoot)
	}
}

func (l *ModuleLoader) scheduleLocked(moduleRoot string) {
	if l.loading[moduleRoot] != nil {
		return
	}
	if _, ok := l.timers[moduleRoot]; ok {
		return
	}
	l.timers[moduleRoot] = time.AfterFunc(reloadDebounce, func() {
		l.reload(moduleRoot)
	})
}

func (l *ModuleLoader) reload(moduleRoot string) {
	l.mu.Lock()
	delete(l.timers, moduleRoot)
	entry := l.entries[moduleRoot]
	if entry == nil || !entry.stale || l.loading[moduleRoot] != nil {
		l.mu.Unlock()
		return
	}
	ch := make(chan struct{})
	l.loading[moduleRoot] = ch
	gen := l.gens[moduleRoot]
	includeTests := l.includeTests
	l.mu.Unlock()

	m, err := loadModuleWithCache(moduleRoot, includeTests)

	l.mu.Lock()
	delete(l.loading, moduleRoot)
	close(ch)
	if err != nil {
		// Keep the previous snapshot; the next invalidation/request retries.
		l.mu.Unlock()
		return
	}
	stale := l.gens[moduleRoot] != gen
	l.entries[moduleRoot] = &cacheEntry{mod: m, stale: stale}
	if stale {
		l.scheduleLocked(moduleRoot)
	}
	reloaded := l.onReloaded
	l.mu.Unlock()

	if reloaded != nil {
		reloaded()
	}
}
