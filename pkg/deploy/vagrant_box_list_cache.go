package deploy

import (
	"sync"
	"time"
)

// A listing checks the Vagrant box of every Hyper-V target, and each
// `vagrant box list` takes about three seconds on Windows. While a listing
// scope is active, every box check in the process shares one result per
// project dir, including checks made outside the scope's callback (the scope
// is process-wide, not per goroutine). Lifecycle commands read fresh boxes
// because each CLI invocation runs either a listing or a lifecycle command;
// code that adds or removes boxes must not run while a listing scope is
// active in the same process.
var vagrantBoxListScopes = struct {
	sync.Mutex
	depth   int
	results map[string]*vagrantBoxListResult
}{}

type vagrantBoxListResult struct {
	once   sync.Once
	output string
	err    error
}

var runVagrantBoxList = func(projectDir string) (string, error) {
	return runCommandWithCombinedOutput(projectDir, time.Minute, "vagrant", []string{"box", "list"})
}

// WithVagrantBoxListCache runs fn with `vagrant box list` evaluated at most
// once per project dir. Use it only for read-only listings: a box added or
// removed while fn runs stays invisible until the outermost scope ends.
func WithVagrantBoxListCache(fn func() error) error {
	vagrantBoxListScopes.Lock()
	if vagrantBoxListScopes.depth == 0 {
		vagrantBoxListScopes.results = make(map[string]*vagrantBoxListResult)
	}
	vagrantBoxListScopes.depth++
	vagrantBoxListScopes.Unlock()
	defer func() {
		vagrantBoxListScopes.Lock()
		defer vagrantBoxListScopes.Unlock()
		vagrantBoxListScopes.depth--
		if vagrantBoxListScopes.depth == 0 {
			vagrantBoxListScopes.results = nil
		}
	}()
	return fn()
}

// vagrantBoxList returns the output of `vagrant box list`, shared within an
// active listing scope. A failure is shared as well, so a hanging Vagrant
// costs one timeout per listing instead of one per target.
func vagrantBoxList(projectDir string) (string, error) {
	vagrantBoxListScopes.Lock()
	if vagrantBoxListScopes.depth == 0 {
		vagrantBoxListScopes.Unlock()
		return runVagrantBoxList(projectDir)
	}
	result := vagrantBoxListScopes.results[projectDir]
	if result == nil {
		result = &vagrantBoxListResult{}
		vagrantBoxListScopes.results[projectDir] = result
	}
	vagrantBoxListScopes.Unlock()
	result.once.Do(func() {
		result.output, result.err = runVagrantBoxList(projectDir)
	})
	return result.output, result.err
}

// VagrantBoxListCacheActive reports whether a listing scope is active, so
// command tests can check that a listing shares the box query.
func VagrantBoxListCacheActive() bool {
	vagrantBoxListScopes.Lock()
	defer vagrantBoxListScopes.Unlock()
	return vagrantBoxListScopes.depth > 0
}
