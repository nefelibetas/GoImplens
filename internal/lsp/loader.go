package lsp

import (
	"path/filepath"
	"sync"
	"time"
)

// reloadDebounce coalesces bursts of file events (save + watcher events) into
// a single module reload.
const reloadDebounce = 150 * time.Millisecond

type cacheEntry struct {
	modType *Module
	loaded  time.Time
	gen     uint64
}

// ModuleLoader caches one Module per module root and deduplicates concurrent
// loads. A stale module is still served while a newer one is being built in
// the background, so CodeLens requests never block on a full type-check.
type ModuleLoader struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
	gens    map[string]uint64
	dirty   map[string]bool
	timers  map[string]*time.Timer
	loading map[string]chan struct{}

	// onReloaded is called from the loader goroutine when a deferred reload
	// finishes, so the server can refresh CodeLens in the client.
	onReloaded func()
}

func NewModuleLoader() *ModuleLoader {
	return &ModuleLoader{
		entries: make(map[string]*cacheEntry),
		gens:    make(map[string]uint64),
		dirty:   make(map[string]bool),
		timers:  make(map[string]*time.Timer),
		loading: make(map[string]chan struct{}),
	}
}

// SetOnReloaded registers a callback invoked after a background reload
// triggered by Invalidate settles.
func (l *ModuleLoader) SetOnReloaded(fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onReloaded = fn
}

// Module returns the cached Module for fileURI's module, loading it on demand.
// If a stale entry exists, it is returned immediately and a reload is
// scheduled in the background.
func (l *ModuleLoader) Module(fileURI string) (*Module, error) {
	filePath := URIToPath(fileURI)
	moduleRoot, err := findModuleRoot(filepath.Dir(filePath))
	if err != nil {
		return nil, err
	}

	l.mu.Lock()
	entry := l.entries[moduleRoot]
	loadingCh := l.loading[moduleRoot]
	l.mu.Unlock()

	if entry != nil {
		return entry.modType, nil
	}

	// No module yet: load synchronously, sharing the work with any concurrent
	// request for the same root.
	if loadingCh != nil {
		<-loadingCh
		l.mu.Lock()
		entry = l.entries[moduleRoot]
		l.mu.Unlock()
		if entry != nil {
			return entry.modType, nil
		}
	}

	ch := make(chan struct{})
	l.mu.Lock()
	if l.loading[moduleRoot] != nil {
		// Another goroutine started loading between our checks.
		existing := l.loading[moduleRoot]
		l.mu.Unlock()
		<-existing
		l.mu.Lock()
		entry = l.entries[moduleRoot]
		l.mu.Unlock()
		if entry != nil {
			return entry.modType, nil
		}
		return nil, nil
	}
	l.loading[moduleRoot] = ch
	gen := l.gens[moduleRoot]
	l.mu.Unlock()

	m, err := LoadModule(moduleRoot)
	close(ch)
	l.mu.Lock()
	delete(l.loading, moduleRoot)
	if err != nil {
		l.mu.Unlock()
		return nil, err
	}
	if l.gens[moduleRoot] == gen {
		l.entries[moduleRoot] = &cacheEntry{modType: m, loaded: time.Now(), gen: gen}
	} else {
		// Invalidated while loading; schedule a fresh load.
		l.entries[moduleRoot] = &cacheEntry{modType: m, loaded: time.Now(), gen: gen}
		l.scheduleReloadLocked(moduleRoot)
	}
	l.mu.Unlock()
	return m, nil
}

// Invalidate marks the module owning filePath as stale. The cached module is
// kept and served while a debounced background reload runs.
func (l *ModuleLoader) Invalidate(filePath string) {
	moduleRoot, err := findModuleRoot(filepath.Dir(filePath))
	if err != nil {
		return
	}
	l.InvalidateRoot(moduleRoot)
}

// InvalidateRoot marks the given module root as stale and schedules a reload.
func (l *ModuleLoader) InvalidateRoot(moduleRoot string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.invalidateRootLocked(moduleRoot)
}

func (l *ModuleLoader) invalidateRootLocked(moduleRoot string) {
	l.gens[moduleRoot]++
	l.dirty[moduleRoot] = true
	l.scheduleReloadLocked(moduleRoot)
}

func (l *ModuleLoader) scheduleReloadLocked(moduleRoot string) {
	if t, ok := l.timers[moduleRoot]; ok {
		t.Reset(reloadDebounce)
		return
	}
	l.timers[moduleRoot] = time.AfterFunc(reloadDebounce, func() {
		l.reload(moduleRoot)
	})
}

func (l *ModuleLoader) reload(moduleRoot string) {
	l.mu.Lock()
	delete(l.timers, moduleRoot)
	if !l.dirty[moduleRoot] {
		l.mu.Unlock()
		return
	}
	if l.loading[moduleRoot] != nil {
		// A load is already in flight; it will reschedule if generation changed.
		l.mu.Unlock()
		return
	}
	ch := make(chan struct{})
	l.loading[moduleRoot] = ch
	l.dirty[moduleRoot] = false
	gen := l.gens[moduleRoot]
	l.mu.Unlock()

	m, err := LoadModule(moduleRoot)
	close(ch)

	l.mu.Lock()
	delete(l.loading, moduleRoot)
	if err != nil {
		// Ensure a later event or request retries.
		l.mu.Unlock()
		return
	}
	l.entries[moduleRoot] = &cacheEntry{modType: m, loaded: time.Now(), gen: gen}
	if l.gens[moduleRoot] != gen {
		// More edits arrived while we were loading; load again.
		l.dirty[moduleRoot] = true
		l.scheduleReloadLocked(moduleRoot)
	}
	cb := l.onReloaded
	l.mu.Unlock()

	if cb != nil {
		cb()
	}
}
