package lsp

import (
	"path/filepath"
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
		l.mu.Unlock()

		m, loadErr := LoadModule(moduleRoot)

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

// Invalidate marks the module owning filePath as stale. The cached module is
// kept and served until the debounced background reload completes.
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
	l.mu.Unlock()

	m, err := LoadModule(moduleRoot)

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
