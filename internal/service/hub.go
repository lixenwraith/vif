package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/vlog"
)

// Hub is the runtime container for service instances
// Manages lifecycle and provides type-safe access
type Hub struct {
	services    map[string]Service
	sorted      []string // Topological order, computed on InitAll
	initialized []string // completed Init(), for teardown
	started     []string // Services that completed Start(), for rollback
	mu          sync.RWMutex
	log         *vlog.Log
}

// NewHub creates an empty service hub writing through its runtime's log handle
func NewHub(log *vlog.Log) *Hub {
	return &Hub{
		services: make(map[string]Service),
		log:      log,
	}
}

// Register adds a service instance to the hub; refused once InitAll has
// ordered the services, since a late one would never be initialized or started
func (h *Hub) Register(svc Service) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	name := svc.Name()
	if _, exists := h.services[name]; exists {
		return fmt.Errorf("service already registered: %s", name)
	}
	if h.sorted != nil {
		return fmt.Errorf("service %s registered after InitAll", name)
	}

	h.services[name] = svc
	return nil
}

// MustGet retrieves a service and casts to type T
// Panics if service not found or type mismatch
func MustGet[T any](h *Hub, name string) T {
	h.mu.RLock()
	svc, ok := h.services[name]
	h.mu.RUnlock()

	if !ok {
		panic(fmt.Sprintf("service not found: %s", name))
	}

	typed, ok := svc.(T)
	if !ok {
		panic(fmt.Sprintf("service %s: type mismatch, got %T", name, svc))
	}
	return typed
}

// InitAll resolves dependencies and calls Init on all services
// On failure, calls Stop on already-initialized services in reverse order
func (h *Hub) InitAll() error {
	h.mu.Lock()
	defer h.mu.Unlock()

	order, err := h.topologicalSort()
	if err != nil {
		return err
	}
	h.sorted = order

	// Initialize in dependency order
	var initialized []string
	for _, name := range h.sorted {
		svc := h.services[name]
		start := time.Now()
		if err := svc.Init(); err != nil {
			h.log.Error("service", "msg", "service init failed", "service", name, "error", err.Error())
			// Rollback: stop already-initialized in reverse order
			for i := len(initialized) - 1; i >= 0; i-- {
				h.services[initialized[i]].Stop()
			}
			return fmt.Errorf("service %s init failed: %w", name, err)
		}
		h.log.Info("service", "msg", "service initialized", "service", name, "us", time.Since(start).Microseconds())
		initialized = append(initialized, name)
	}
	h.initialized = initialized

	return nil
}

// StartAll calls Start on all services in topological order
// On failure, calls Stop on already-started services in reverse order
func (h *Hub) StartAll() error {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.started = nil

	for _, name := range h.sorted {
		svc := h.services[name]
		start := time.Now()
		if err := svc.Start(); err != nil {
			h.log.Error("service", "msg", "service start failed", "service", name, "error", err.Error())
			for _, serviceID := range slices.Backward(h.started) {
				h.services[serviceID].Stop()
			}
			return fmt.Errorf("service %s start failed: %w", name, err)
		}
		h.log.Info("service", "msg", "service started", "service", name, "us", time.Since(start).Microseconds())
		h.started = append(h.started, name)
	}

	return nil
}

// StopAll calls Stop on every initialized service in reverse topological order,
// logging a failure and going on, so every service gets its Stop.
func (h *Hub) StopAll() {
	h.mu.Lock()
	defer h.mu.Unlock()

	// initialized is a superset of started and Stop is contractually
	// idempotent, so one reverse pass releases everything Init acquired. A
	// shutdown is one record; each service's own is there at debug.
	begin := time.Now()
	stopped := make([]string, 0, len(h.initialized))
	for _, name := range slices.Backward(h.initialized) {
		svc, ok := h.services[name]
		if !ok {
			continue
		}
		start := time.Now()
		if err := svc.Stop(); err != nil {
			h.log.Error("service", "msg", "service stop failed", "service", name, "error", err.Error())
			continue
		}
		if h.log.On("service", vlog.LevelDebug) {
			h.log.Debug("service", "msg", "service stopped", "service", name, "us", time.Since(start).Microseconds())
		}
		stopped = append(stopped, name)
	}
	if len(stopped) > 0 {
		h.log.Info("service", "msg", "services stopped",
			"services", strings.Join(stopped, ","), "us", time.Since(begin).Microseconds())
	}
	h.initialized, h.started = nil, nil
}

// topologicalSort computes initialization order with the shared resolver
// Returns error if a dependency is unregistered or a cycle exists
func (h *Hub) topologicalSort() ([]string, error) {
	deps := make(map[string][]string, len(h.services))
	for name, svc := range h.services {
		deps[name] = svc.Dependencies()
	}

	order, err := core.TopoSort(deps)
	if err != nil {
		var unknown *core.UnknownDependencyError
		if errors.As(err, &unknown) {
			return nil, fmt.Errorf("service %s depends on unregistered service: %s",
				unknown.Name, unknown.Dependency)
		}
		return nil, fmt.Errorf("circular dependency detected in services: %w", err)
	}
	return order, nil
}

// BindResources lets initialized services attach typed resources
func (h *Hub) BindResources(r *engine.Resource) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, name := range h.sorted {
		if c, ok := h.services[name].(ResourceContributor); ok {
			c.Contribute(r)
		}
	}
}
