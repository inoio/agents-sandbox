package driver

import (
	"sync"

	"github.com/inoio/agents-sandbox/internal/configpaths"
)

// configPathsLock serializes every replacement of the process-global
// configpaths.Get resolver in the suite. Concurrent cells swap it for
// isolated state roots, so an unlocked or separately locked swap could
// replace another cell's resolver or restore the wrong one.
var configPathsLock sync.Mutex

// UseConfigPaths installs the resolver build returns as the process-global
// configpaths.Get and returns the restore. The shared lock is held until
// restore runs, so every suite swap of the resolver is serialized; build
// receives the resolver it replaces, so a wrapper can delegate the paths it
// does not override. Calling restore more than once is a no-op.
func UseConfigPaths(build func(previous func() configpaths.ConfigPaths) configpaths.ConfigPaths) func() {
	configPathsLock.Lock()
	previous := configpaths.Get
	configpaths.Get = func() configpaths.ConfigPaths { return build(previous) }
	var once sync.Once
	return func() {
		once.Do(func() {
			configpaths.Get = previous
			configPathsLock.Unlock()
		})
	}
}

// installConfigPaths replaces the process-global resolver without restoring
// it, serialized with every scoped swap.
func installConfigPaths(resolver func() configpaths.ConfigPaths) {
	configPathsLock.Lock()
	defer configPathsLock.Unlock()
	configpaths.Get = resolver
}
