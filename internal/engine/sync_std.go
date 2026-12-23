//go:build !wasm || wasm.threads

package engine

import (
	"github.com/lixenwraith/vif/internal/parameter"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
)

// LockHoldWarn is parameter.LockHoldWarn, or LockHoldWarnRace in a race build
var LockHoldWarn = lockHoldWarn()

func lockHoldWarn() time.Duration {
	if core.RaceEnabled {
		return parameter.LockHoldWarnRace
	}
	return parameter.LockHoldWarn
}

// UpdateMutex wraps sync.Mutex for game tick serialization.
// Hold time is sampled only while debug logging is active.
type UpdateMutex struct {
	acquired time.Time // holder-exclusive between Lock and Unlock
	mu       sync.Mutex
	sample   atomic.Bool
	status   atomic.Pointer[status.Registry]
}

// BindStatus scopes recorder triggers to the world owning this mutex.
func (m *UpdateMutex) BindStatus(reg *status.Registry) { m.status.Store(reg) }

// SetSampling updates this world's hold-time gate once per tick.
func (m *UpdateMutex) SetSampling(on bool) { m.sample.Store(on) }

func (m *UpdateMutex) Lock() {
	m.mu.Lock()
	m.mark()
}

func (m *UpdateMutex) TryLock() bool {
	if !m.mu.TryLock() {
		return false
	}
	m.mark()
	return true
}

func (m *UpdateMutex) Unlock() {
	m.report()
	m.mu.Unlock()
}

// mark stamps the acquisition when sampling is active
func (m *UpdateMutex) mark() {
	if m.sample.Load() {
		m.acquired = time.Now()
		return
	}
	m.acquired = time.Time{}
}

// report emits holds exceeding LockHoldWarn, with the holder's call chain,
// and asks the flight recorder for the window around the stall
func (m *UpdateMutex) report() {
	if m.acquired.IsZero() {
		return
	}
	held := time.Since(m.acquired)
	m.acquired = time.Time{}
	if held <= LockHoldWarn {
		return
	}
	log, reg := vlog.Default(), m.status.Load()
	if reg != nil {
		log = reg.Log()
	}
	log.Trace("lock", vlog.LevelInfo, 4, "msg", "long hold", "us", held.Microseconds())
	if reg != nil {
		reg.Trigger(status.TrigLock)
	}
}
