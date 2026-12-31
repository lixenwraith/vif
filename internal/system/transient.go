package system

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vmath"
)

// TransientSystem manages player-domain presentation: screen overlays, short-lived
// spatial explosion centers, visions, the Krakens burning away, the Devourers drawing
// back and the walls a maze laid fading in.
type TransientSystem struct {
	world *engine.World

	statGrayoutActive  *atomic.Bool
	statStrobeActive   *atomic.Bool
	statExplosionMerge *atomic.Int64
	statExplosionEvict *atomic.Int64

	evictNext int
	refusals  []string      // why visions did not show, each told once a game
	lit       []core.Entity // the data species the carried light fell on at the last tick

	toggle
}

func NewTransientSystem(world *engine.World) engine.System {
	s := &TransientSystem{
		world: world,
	}

	s.statGrayoutActive = world.Resources.Status.Bools.Get("effects.grayout_active")
	s.statStrobeActive = world.Resources.Status.Bools.Get("effects.strobe_active")
	s.statExplosionMerge = world.Resources.Status.Ints.Get("transient.explosion_merged")
	s.statExplosionEvict = world.Resources.Status.Ints.Get("transient.explosion_evicted")

	return s
}

func (s *TransientSystem) Init() {
	s.world.Resources.View.Reset()
	s.world.Resources.Transient.Clear()
	s.world.Resources.ForgetPictures()
	s.refusals, s.lit = s.refusals[:0], s.lit[:0]
	s.statGrayoutActive.Store(false)
	s.statStrobeActive.Store(false)
	s.statExplosionMerge.Store(0)
	s.statExplosionEvict.Store(0)
	s.evictNext = 0
	s.enabled = true
}

func (s *TransientSystem) Name() string {
	return "transient"
}

func (s *TransientSystem) Priority() int {
	return parameter.PriorityEffect
}

func (s *TransientSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventGrayoutStart,
		event.EventGrayoutEnd,
		event.EventStrobeRequest,
		event.EventSightRequest,
		event.EventVisionRequest,
		event.EventExplosionVisualRequest,
		event.EventExplosionVisualBatchRequest,
		event.EventKrakenBurnRequest,
		event.EventDevourerRecedeRequest,
		event.EventWallFadeInRequest,
		event.EventMetaSystemCommandRequest,
	}
}

func (s *TransientSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
		return
	}

	if !s.enabled {
		return
	}

	switch ev.Type {
	case event.EventGrayoutStart:
		if !s.scopedHere(ev) {
			return
		}
		s.world.Resources.View.Grayout = engine.GrayoutState{
			Active:    true,
			Intensity: 1.0,
		}
		s.statGrayoutActive.Store(true)

	case event.EventGrayoutEnd:
		if !s.scopedHere(ev) {
			return
		}
		s.world.Resources.View.Grayout.Active = false
		s.statGrayoutActive.Store(false)

	case event.EventStrobeRequest:
		if payload, ok := ev.Payload.(*event.StrobeRequestPayload); ok && s.ownedHere(payload.Cursor) {
			s.handleStrobeRequest(payload)
		}

	case event.EventSightRequest:
		if p, ok := ev.Payload.(*event.SightPayload); ok {
			share := func(percent int) float64 { return float64(min(max(percent, 0), 100)) / 100 }
			s.world.Resources.View.Sight = engine.SightState{Dark: p.Dark, Lit: p.Lit, Trail: p.Trail,
				Dim: share(p.Dim), Shrink: share(p.Shrink), Focus: share(p.Focus)}
			// Cast at once, so a held game shows its dark as it will play
			s.carry(0)
		}

	case event.EventVisionRequest:
		if p, ok := ev.Payload.(*event.VisionRequestPayload); ok {
			s.showVision(p)
		}

	case event.EventExplosionVisualRequest:
		if p, ok := ev.Payload.(*event.ExplosionVisualRequestPayload); ok {
			s.addExplosionCenter(engine.ExplosionCenter{X: p.X, Y: p.Y, Radius: p.Radius,
				DurNano: int64(p.Duration), Type: p.Type, Color: p.Color, Glow: p.Glow})
		}

	case event.EventExplosionVisualBatchRequest:
		if p, ok := ev.Payload.(*event.ExplosionVisualBatchRequestPayload); ok {
			for i := range p.Centers {
				s.addExplosionCenter(engine.ExplosionCenter{X: p.Centers[i].X, Y: p.Centers[i].Y,
					Radius: p.Radius, DurNano: int64(p.Duration), Type: p.Type})
			}
		}

	case event.EventKrakenBurnRequest:
		if p, ok := ev.Payload.(*component.KrakenBurn); ok {
			// Burns stand oldest first, and the oldest gives way to one past the cap
			transient := s.world.Resources.Transient
			if transient.BurnCount == parameter.KrakenBurnCap {
				transient.BurnCount = copy(transient.BurnBacking[:], transient.BurnBacking[1:])
			}
			transient.BurnBacking[transient.BurnCount] = *p
			transient.BurnCount++
		}

	case event.EventDevourerRecedeRequest:
		if p, ok := ev.Payload.(*component.DevourerRecede); ok {
			transient := s.world.Resources.Transient
			if transient.RecedeCount == parameter.DevourerRecedeCap {
				transient.RecedeCount = copy(transient.RecedeBacking[:], transient.RecedeBacking[1:])
			}
			transient.RecedeBacking[transient.RecedeCount] = *p
			transient.RecedeCount++
		}

	case event.EventWallFadeInRequest:
		// One maze stands at a time: a new one's walls take over the fade
		if p, ok := ev.Payload.(*component.WallFadeIn); ok {
			s.world.Resources.Transient.WallFadeIn = *p
		}
	}
}

// scopedHere reports whether a scoped screen effect is this instance's: one naming
// the cursor it looks through (Resources.Player.Viewed, a viewer's the one it
// follows), or none, which is session-wide, as a region belonging to nobody emits.
// Another participant's is that participant's to see.
func (s *TransientSystem) scopedHere(ev event.GameEvent) bool {
	p, ok := ev.Payload.(*event.CursorScopePayload)
	if !ok {
		return true
	}
	return s.ownedHere(p.Entity)
}

// ownedHere is the same admission against a cursor named directly, which is what
// a payload carrying a scope beside its own fields offers — the strobe.
func (s *TransientSystem) ownedHere(cursor core.Entity) bool {
	return cursor == 0 || cursor == s.world.Resources.Player.Viewed()
}

func (s *TransientSystem) Update() {
	if !s.enabled {
		return
	}
	s.updateExplosions()
	s.updateKrakenBurns()
	s.updateDevourerRecedes()
	s.carry(s.world.Resources.Time.DeltaTime)
	if fade := &s.world.Resources.Transient.WallFadeIn; fade.Duration > 0 {
		fade.Elapsed += s.world.Resources.Time.DeltaTime
		if fade.Elapsed >= fade.Duration {
			*fade = component.WallFadeIn{}
		}
	}

	strobe := &s.world.Resources.View.Strobe
	if !strobe.Active {
		return
	}

	dt := s.world.Resources.Time.DeltaTime
	strobe.Remaining -= dt

	if strobe.Remaining <= 0 {
		strobe.Active = false
		s.statStrobeActive.Store(false)
	}
}

// carry keeps the light the viewed cursor carries through a dark map, and tells of
// each data species it comes to fall on, once as it does: SightCatch of it, dimmed
// as the sight is, on a cell of the body
func (s *TransientSystem) carry(dt time.Duration) {
	view := s.world.Resources.View
	if !view.Sight.Dark || view.Sight.Lit {
		s.lit = s.lit[:0]
		return
	}
	pos, seen := s.world.CursorCell(s.world.Resources.Player.Viewed())
	view.Light.Carry(s.world, view.Sight, vmath.Point{X: pos.X, Y: pos.Y}, seen, dt)

	was, bright := len(s.lit), 1-view.Sight.Dim
	prototypes := s.world.Resources.Behaviors
	s.world.Components.Behavior.Each(func(header core.Entity, b *component.BehaviorComponent) bool {
		h, ok := s.world.Components.Header.GetComponent(header)
		if !ok || int(b.Program) >= len(prototypes) {
			return true
		}
		for _, member := range h.MemberEntries {
			at, ok := s.world.Positions.GetPosition(member.Entity)
			if l, _ := view.Light.On(at.X, at.Y); !ok || l*bright < parameter.SightCatch {
				continue
			}
			if s.lit = append(s.lit, header); !slices.Contains(s.lit[:was], header) {
				cell, _ := s.world.Positions.GetPosition(header)
				s.world.PushLocal(event.EventSightReached, &event.SightReachedPayload{
					Entity: header, Species: prototypes[b.Program].Species, X: cell.X, Y: cell.Y})
			}
			break
		}
		return true
	})
	s.lit = append(s.lit[:0], s.lit[was:]...)
}

func (s *TransientSystem) updateExplosions() {
	transient := s.world.Resources.Transient
	if transient.ExplosionCount == 0 {
		return
	}

	dtNano := s.world.Resources.Time.DeltaTimeNano()
	write := 0
	for i := range transient.ExplosionCount {
		c := &transient.ExplosionBacking[i]
		c.Age += dtNano
		if c.Age < c.DurNano {
			if write != i {
				transient.ExplosionBacking[write] = *c
			}
			write++
		}
	}
	transient.ExplosionCount = write
}

// updateKrakenBurns burns each dead Kraken further, its legs thrashing, until it is
// through. An install brings a Kraken back without a word, so its return ends its burn.
func (s *TransientSystem) updateKrakenBurns() {
	transient := s.world.Resources.Transient
	seconds := s.world.Resources.Time.DeltaTime.Seconds()
	write := 0
	for i := range transient.BurnCount {
		burn := &transient.BurnBacking[i]
		burn.Kraken.Time += seconds * parameter.KrakenBurnThrash
		burn.Burn += seconds / parameter.KrakenBurnDuration.Seconds()
		if burn.Burn < 1 && !s.world.Components.Kraken.HasEntity(burn.Entity) {
			if write != i {
				transient.BurnBacking[write] = *burn
			}
			write++
		}
	}
	transient.BurnCount = write
}

// updateDevourerRecedes draws each killed Devourer further back, its walls moving on,
// until it is gone. An install brings a Devourer back without a word, so its return
// ends its recede.
func (s *TransientSystem) updateDevourerRecedes() {
	transient := s.world.Resources.Transient
	dt := s.world.Resources.Time.DeltaTime
	write := 0
	for i := range transient.RecedeCount {
		r := &transient.RecedeBacking[i]
		r.Devourer.Elapsed += dt
		r.Recede += dt.Seconds() / parameter.DevourerRecede.Seconds()
		if r.Recede < 1 && !s.world.Components.Devourer.HasEntity(r.Entity) {
			if write != i {
				transient.RecedeBacking[write] = *r
			}
			write++
		}
	}
	transient.RecedeCount = write
}

// addExplosionCenter owns the visual-only merge and bounded center array. Neither
// decision is observable by ExplosionSystem's shared combat resolver.
func (s *TransientSystem) addExplosionCenter(e engine.ExplosionCenter) {
	if e.Type >= event.ExplosionTypeCount {
		return
	}
	spec := &event.ExplosionSpecs[e.Type]
	if e.Radius <= 0 {
		e.Radius = parameter.ExplosionFieldRadius
	}
	if e.DurNano <= 0 {
		e.DurNano = int64(spec.Duration)
	}

	transient := s.world.Resources.Transient
	transient.ExplosionSeq++
	for i := range transient.ExplosionCount {
		c := &transient.ExplosionBacking[i]
		if !spec.Joins || c.Type != e.Type {
			continue
		}
		dx, dy := float64(e.X-c.X), float64(e.Y-c.Y)
		if vmath.MagnitudeSq(dx, dy) > parameter.ExplosionMergeThresholdSq {
			continue
		}
		c.Age = 0
		c.Intensity = min(c.Intensity+parameter.ExplosionIntensityBoost, parameter.ExplosionIntensityCap)
		c.Radius = min(max(c.Radius, e.Radius)+parameter.ExplosionRadiusBoost, parameter.ExplosionRadiusCapFixed)
		s.statExplosionMerge.Add(1)
		return
	}

	var idx int
	if transient.ExplosionCount < parameter.ExplosionCenterCap {
		idx = transient.ExplosionCount
		transient.ExplosionCount++
	} else {
		idx = s.evictNext
		s.evictNext = (s.evictNext + 1) % parameter.ExplosionCenterCap
		s.statExplosionEvict.Add(1)
	}
	e.Intensity = 1
	transient.ExplosionBacking[idx] = e
}

// Reflow keeps each vision by the edge or the middle its cell stood by as the map resizes
func (s *TransientSystem) Reflow(stand func(x, y int) (int, int)) {
	s.world.Components.Vision.Each(func(_ core.Entity, v *component.VisionComponent) bool {
		v.X, v.Y = stand(v.X, v.Y)
		return true
	})
}

// showVision stands a vision for its whole life; one past the cap takes the oldest's
// place. One whose image cannot be shown is told once a game and stands undrawn, so a
// replay makes its run's entities whatever images it finds.
func (s *TransientSystem) showVision(p *event.VisionRequestPayload) {
	if _, err := s.world.Resources.Picture(p.Path); err != nil {
		why := "Vision not shown: " + err.Error()
		if !paths.ExternalFiles() {
			why = "Visions unavailable in a browser"
		}
		if len(s.refusals) < parameter.PictureCap && !slices.Contains(s.refusals, why) {
			s.refusals = append(s.refusals, why)
			s.world.DebugPrint(why)
		}
	}
	v := component.VisionComponent{
		Path: p.Path, X: p.X, Y: p.Y, Tint: p.Tint,
		In:   time.Duration(max(p.InMs, 0)) * time.Millisecond,
		Hold: time.Duration(max(p.HoldMs, 0)) * time.Millisecond,
		Out:  time.Duration(max(p.OutMs, 0)) * time.Millisecond,
	}
	if p.Radius > 0 {
		v.Radius = min(p.Radius, parameter.MaxMapWidth)
	}
	life := v.In + v.Hold + v.Out
	if life <= 0 {
		return
	}
	visions := s.world.Components.Vision
	if visions.CountEntities() >= parameter.VisionCap {
		s.world.DestroyEntity(slices.Min(visions.Entities()))
	}
	e := s.world.CreateEntity(core.DomainPlayer)
	visions.SetComponent(e, v)
	armTimer(s.world, e, component.TimerLifetime, life)
}

func (s *TransientSystem) handleStrobeRequest(req *event.StrobeRequestPayload) {
	current := &s.world.Resources.View.Strobe

	duration := time.Duration(req.DurationMs) * time.Millisecond
	if duration == 0 {
		duration = visual.StrobeDefaultDuration
	}

	// Max stacking: compare intensity * remaining seconds
	if current.Active {
		currentWeight := current.Intensity * current.Remaining.Seconds()
		incomingWeight := req.Intensity * duration.Seconds()
		if currentWeight >= incomingWeight {
			return // Keep current
		}
	}

	current.Active = true
	current.Color = req.Color
	current.Intensity = req.Intensity
	current.InitialDuration = duration
	current.Remaining = duration

	s.statStrobeActive.Store(true)
}

// transientLocal is the slot the next explosion past the cap takes and the refusals
// told, so a copy tells none of them again
type transientLocal struct {
	EvictNext int      `json:"evict_next"`
	Refusals  []string `json:"refusals,omitempty"`
}

func (s *TransientSystem) SaveLocal() ([]byte, error) {
	return json.Marshal(transientLocal{EvictNext: s.evictNext, Refusals: s.refusals})
}

func (s *TransientSystem) LoadLocal(data []byte) error {
	var l transientLocal
	if err := json.Unmarshal(data, &l); err != nil {
		return fmt.Errorf("transient: %w", err)
	}
	if l.EvictNext < 0 || l.EvictNext >= parameter.ExplosionCenterCap {
		return fmt.Errorf("transient: eviction slot %d past the explosion cap", l.EvictNext)
	}
	s.evictNext, s.refusals = l.EvictNext, l.Refusals
	return nil
}
