package health

import (
	"fmt"
	"regexp"
	"sync"
)

var keyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Result is the public-safe outcome of a registered dependency check.
type Result struct {
	Key      string
	Status   string
	Critical bool
}

// StatResult is a registered public-safe aggregate counter.
type StatResult struct {
	Key   string
	Value int64
}

type check struct {
	key      string
	critical bool
	run      func() string
}

type stat struct {
	key  string
	read func() int64
}

// Registry keeps checks in registration order so the health response remains
// stable and new datasets can register without changing the health handler.
type Registry struct {
	mu     sync.RWMutex
	checks []check
	keys   map[string]struct{}
	stats  []stat
	statKeys map[string]struct{}
}

func NewRegistry() *Registry {
	return &Registry{keys: make(map[string]struct{}), statKeys: make(map[string]struct{})}
}

// RegisterStat adds a public-safe aggregate counter in stable registration order.
func (registry *Registry) RegisterStat(key string, read func() int64) error {
	if registry == nil || read == nil || !keyPattern.MatchString(key) {
		return fmt.Errorf("invalid health statistic registration")
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if _, exists := registry.statKeys[key]; exists {
		return fmt.Errorf("health statistic %q is already registered", key)
	}
	registry.statKeys[key] = struct{}{}
	registry.stats = append(registry.stats, stat{key: key, read: read})
	return nil
}

// Stats reads registered counters in registration order and clamps negative values.
func (registry *Registry) Stats() []StatResult {
	if registry == nil {
		return nil
	}
	registry.mu.RLock()
	stats := append([]stat(nil), registry.stats...)
	registry.mu.RUnlock()
	results := make([]StatResult, 0, len(stats))
	for _, registered := range stats {
		value := registered.read()
		if value < 0 {
			value = 0
		}
		results = append(results, StatResult{Key: registered.key, Value: value})
	}
	return results
}

// Register adds one stable dataset/dependency check. Disabled dependencies
// should not register a check. Duplicate or unsafe keys are rejected.
func (registry *Registry) Register(key string, critical bool, run func() string) error {
	if registry == nil || run == nil || !keyPattern.MatchString(key) {
		return fmt.Errorf("invalid health check registration")
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if _, exists := registry.keys[key]; exists {
		return fmt.Errorf("health check %q is already registered", key)
	}
	registry.keys[key] = struct{}{}
	registry.checks = append(registry.checks, check{key: key, critical: critical, run: run})
	return nil
}

// Unregister removes an optional dynamic check such as a configured data source.
func (registry *Registry) Unregister(key string) {
	if registry == nil {
		return
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if _, exists := registry.keys[key]; !exists {
		return
	}
	delete(registry.keys, key)
	for index, item := range registry.checks {
		if item.key == key {
			registry.checks = append(registry.checks[:index], registry.checks[index+1:]...)
			break
		}
	}
}

// Results runs each registered check and limits outcomes to the public-safe
// status vocabulary.
func (registry *Registry) Results() []Result {
	if registry == nil {
		return nil
	}
	registry.mu.RLock()
	checks := append([]check(nil), registry.checks...)
	registry.mu.RUnlock()
	results := make([]Result, 0, len(checks))
	for _, registered := range checks {
		status := registered.run()
		if status != "ok" && status != "degraded" && status != "error" {
			status = "error"
		}
		results = append(results, Result{Key: registered.key, Status: status, Critical: registered.critical})
	}
	return results
}
