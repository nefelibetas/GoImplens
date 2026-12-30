package lsp

import (
	"path/filepath"
	"sync"
	"time"
)

// reloadDebounce coalesces bursts of file events (save + watcher events) into
// a single module reload. Reloads always run in the background; cached lens
// data keeps being served while a new snapshot is being computed.
const reloadDebounce = 300 * time.Millisecond

type cacheEntry struct {
	mod   *Module
	stale bool
}

// ModuleLoader caches one Module per module root. Loading is lazy: the first
// request for a module (or a request after invalidation) triggers a background
// load and returns immediately (stale data or nil). When the load completes,
// the client is asked to refresh CodeLens.
type ModuleLoader struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
	gens    map[string]uint64
	timers  map[string]*time.Timer
	loading map[string]bool

	// onReloaded is called after a freshly loaded module is published.
	onReloaded func()
}

func NewModuleLoader() *ModuleLoader {
	return &ModuleLoader{
		entries: make(map[string]*cacheEntry),
		gens:    make(map[string]uint64),
		timers:  make(map[string]*time.Timer),
		loading: make(map[string]bool),
	}
}

func (l *ModuleLoader) SetOnReloaded(fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onReloaded = fn
}

// Module returns the cached Module for fileURI's module. It never blocks on
// loading: if there is no snapshot yet it returns nil, and if the snapshot is
// stale it returns the stale snapshot. In both cases a background reload is
// scheduled.
func (l *ModuleLoader) Module(fileURI string) *Module {
	filePath := URIToPath(fileURI)
	moduleRoot, err := findModuleRoot(filepath.Dir(filePath))
	if err != nil {
		return nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	entry := l.entries[moduleRoot]
	if entry == nil {
		l.scheduleLocked(moduleRoot)
		return nil
	}
	if entry.stale {
		l.scheduleLocked(moduleRoot)
	}
	return entry.mod
}

// Invalidate marks the module owning filePath as stale. The cached module is
// kept and served until a future CodeLens request triggers a background reload.
func (l *ModuleLoader) Invalidate(filePath string) {
	moduleRoot, err := findModuleRoot(filepath.Dir(filePath))
	if err != nil {
		return
	}
	l.InvalidateRoot(moduleRoot)
}

// InvalidateRoot marks the given module root as stale.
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
	}
}

func (l *ModuleLoader) scheduleLocked(moduleRoot string) {
	if l.loading[moduleRoot] {
		return
	}
	if _, ok := l.timers[moduleRoot]; ok {
		return
	}
	l.timers[moduleRoot] = time.AfterFunc(reloadDebounce, func() {
		l.startLoad(moduleRoot)
	})
}

func (l *ModuleLoader) startLoad(moduleRoot string) {
	l.mu.Lock()
	delete(l.timers, moduleRoot)
	if l.loading[moduleRoot] {
		l.mu.Unlock()
		return
	}
	l.loading[moduleRoot] = true
	gen := l.gens[moduleRoot]
	l.mu.Unlock()

	m, err := LoadModule(moduleRoot)

	l.mu.Lock()
	delete(l.loading, moduleRoot)
	if err != nil {
		// Keep any previous snapshot; a later request will retry.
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
