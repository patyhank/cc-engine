// Package bus is a small in-process pub/sub used by the GUI and extensions.
package bus

import (
	"sync"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

type sub struct {
	kinds map[model.EventKind]bool
	ch    chan model.Event
}

// Bus implements core.Bus. Slow subscribers drop events (buffer 256).
type Bus struct {
	mu   sync.RWMutex
	subs map[*sub]struct{}
}

func New() *Bus { return &Bus{subs: map[*sub]struct{}{}} }

func (b *Bus) Publish(ev model.Event) {
	if ev.ID == "" {
		ev.ID = model.NewID("e")
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for s := range b.subs {
		if len(s.kinds) > 0 && !s.kinds[ev.Kind] {
			continue
		}
		select {
		case s.ch <- ev:
		default:
		}
	}
}

func (b *Bus) Subscribe(kinds ...model.EventKind) (<-chan model.Event, func()) {
	s := &sub{kinds: map[model.EventKind]bool{}, ch: make(chan model.Event, 256)}
	for _, k := range kinds {
		s.kinds[k] = true
	}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return s.ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, s)
			b.mu.Unlock()
			close(s.ch)
		})
	}
}
