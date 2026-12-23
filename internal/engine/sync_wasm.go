//go:build wasm && !wasm.threads

package engine

import "github.com/lixenwraith/vif/internal/status"

// UpdateMutex is no-op on WASM's one thread; a build with threads has sync_std.go's
type UpdateMutex struct{}

func (m *UpdateMutex) Lock()                       {}
func (m *UpdateMutex) Unlock()                     {}
func (m *UpdateMutex) TryLock() bool               { return true }
func (m *UpdateMutex) BindStatus(*status.Registry) {}
func (m *UpdateMutex) SetSampling(bool)            {}
