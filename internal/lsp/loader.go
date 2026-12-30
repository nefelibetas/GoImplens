package lsp

import (
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// reloadDebounce coalesces bursts of file events (save + watcher events) into
// a single module reload. Reloads of an existing snapshot always run in the
// background; cached lens data keeps being served while a new snapshot is
// being computed.
const reloadDebounce = 200 * time.Millisecond

type cacheEntry struct {
	mod     *Module
	stale   bool
	snap    moduleSnapshot
	hasSnap bool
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
		entry.hasSnap = false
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

		start := time.Now()
		m, snap, cacheable, loadErr := loadModuleWithCacheInfo(moduleRoot, includeTests)
		log.Printf("goimplens: initial load of %s took %s (cacheable=%v)", moduleRoot, time.Since(start), cacheable)

		l.mu.Lock()
		delete(l.loading, moduleRoot)
		if loadErr == nil {
			stale := l.gens[moduleRoot] != gen
			l.entries[moduleRoot] = &cacheEntry{
				mod:     m,
				stale:   stale,
				snap:    snap,
				hasSnap: cacheable,
			}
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
// background reload. Cached module snapshots are updated in place for the
// changed file so reloads don't need to rescan every file in the module.
// It reports whether a reload was triggered or the module marked stale.
func (l *ModuleLoader) Invalidate(filePath string) bool {
	return l.invalidateIfChanged(filePath)
}

func (l *ModuleLoader) invalidateIfChanged(filePath string) bool {
	lower := strings.ToLower(filePath)
	// Test files are excluded unless includeTests is enabled; saving them
	// must not trigger a module reload when they are not analyzed.
	if strings.HasSuffix(lower, "_test.go") && !l.testsIncluded() {
		return false
	}

	key := pathKey(filePath)
	isGo := strings.EqualFold(filepath.Ext(filePath), ".go")

	var newFP string
	var fpErr error
	if isGo {
		newFP, fpErr = fileFingerprint(filePath)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	// Files in a local replace target are tracked by the snapshots of every
	// module that depends on them, not just by the target module's own entry.
	roots := make(map[string]bool)
	for root, entry := range l.entries {
		if entry == nil {
			continue
		}
		if !entry.hasSnap {
			continue
		}
		if _, tracked := entry.snap.files[key]; tracked {
			roots[root] = true
		}
	}
	// Also look up the module that owns the file so new files are added to the
	// owning module's snapshot.
	ownerRoot, err := findModuleRoot(filepath.Dir(filePath))
	if err == nil {
		if entry := l.entries[ownerRoot]; entry != nil && entry.hasSnap && isGo && fpErr == nil {
			roots[ownerRoot] = true
		}
	}
	// If no in-memory snapshot covers the file, fall back to the owning module.
	if len(roots) == 0 {
		if err != nil {
			return false
		}
		entry := l.entries[ownerRoot]
		if entry == nil {
			// No snapshot yet; bump the generation so an in-flight load is
			// treated as stale when it completes.
			l.invalidateRootLocked(ownerRoot)
			return true
		}
		if !isGo {
			entry.hasSnap = false
			l.invalidateRootLocked(ownerRoot)
			return true
		}
		if fpErr != nil {
			l.invalidateRootLocked(ownerRoot)
			return true
		}
		if oldFP, ok := entry.mod.fingerprints[key]; ok && oldFP == newFP {
			return false
		}
		l.invalidateRootLocked(ownerRoot)
		return true
	}

	changed := false
	for root := range roots {
		entry := l.entries[root]
		if entry == nil {
			continue
		}
		if !isGo {
			// go.mod / go.sum and other non-Go inputs: rescan the snapshot.
			entry.hasSnap = false
			l.invalidateRootLocked(root)
			changed = true
			continue
		}
		if fpErr != nil {
			// Deleted or unreadable file: rescan to drop it from the snapshot.
			entry.hasSnap = false
			l.invalidateRootLocked(root)
			changed = true
			continue
		}
		if oldFP, ok := entry.snap.files[key]; ok && oldFP == newFP {
			continue
		}
		entry.snap.files[key] = newFP
		l.invalidateRootLocked(root)
		changed = true
	}
	return changed
}

// InvalidateRoot marks the given module root as stale and schedules a reload.
func (l *ModuleLoader) InvalidateRoot(moduleRoot string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if entry := l.entries[moduleRoot]; entry != nil {
		entry.hasSnap = false
	}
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

func countModuleLenses(m *Module) int {
	if m == nil {
		return 0
	}
	n := 0
	for _, lenses := range m.CodeLens {
		n += len(lenses)
	}
	return n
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
	var snap moduleSnapshot
	useSnap := entry.hasSnap && len(entry.snap.files) > 0
	if useSnap {
		snap = entry.snap.clone()
	}
	l.mu.Unlock()

	var m *Module
	var err error
	start := time.Now()
	if useSnap {
		m, err = loadModuleWithSnapshot(moduleRoot, snap, includeTests)
	} else {
		var cacheable bool
		m, snap, cacheable, err = loadModuleWithCacheInfo(moduleRoot, includeTests)
		useSnap = cacheable
	}
	loadDur := time.Since(start)

	l.mu.Lock()
	delete(l.loading, moduleRoot)
	close(ch)
	if err != nil {
		// Keep the previous snapshot; the next invalidation/request retries.
		l.mu.Unlock()
		log.Printf("goimplens: reload of %s failed after %s: %v", moduleRoot, loadDur, err)
		return
	}
	log.Printf("goimplens: reload of %s took %s (incremental snapshot=%v, lenses=%d)", moduleRoot, loadDur, useSnap, countModuleLenses(m))
	stale := l.gens[moduleRoot] != gen
	l.entries[moduleRoot] = &cacheEntry{
		mod:     m,
		stale:   stale,
		snap:    snap,
		hasSnap: useSnap,
	}
	if stale {
		l.scheduleLocked(moduleRoot)
	}
	reloaded := l.onReloaded
	l.mu.Unlock()

	if reloaded != nil {
		reloaded()
	}
}
