// Package events is the in-process event bus. It keeps the last 1,000 events with sequence numbers so SSE clients
// can resume with Last-Event-ID, and fans events out to subscribers.
package events

import (
	"sync"
	"time"
)

// Event types from the admin API.
const (
	JobProgress      = "job.progress"
	JobState         = "job.state"
	StoreUpdated     = "stores.updated"
	StoreRemoved     = "stores.removed"
	StowPlanUpdated  = "stow_plan.updated"
	StowPlanStale    = "stow_plan.stale"
	QueueState       = "queue.state"
	ServiceState     = "service.state"
	LanState         = "lan.state"
	Connectivity     = "connectivity"
	AlertRaised      = "alert"
	ManifestUpdated  = "manifest.updated"
	DockChanged      = "dock.changed"
	SeaworthyUpdated = "seaworthy.updated"
	Resync           = "resync"
)

const keep = 1000

// Event is one admin event. Data is marshalled as the event's `data` member.
type Event struct {
	Seq  uint64    `json:"-"`
	Type string    `json:"type"`
	At   time.Time `json:"at"`
	Data any       `json:"data,omitempty"`
}

type Bus struct {
	mu   sync.Mutex
	seq  uint64
	ring []Event
	subs map[*sub]struct{}
}

type sub struct {
	ch    chan Event
	types map[string]bool
}

func NewBus() *Bus {
	return &Bus{subs: map[*sub]struct{}{}}
}

// Publish records and delivers an event. Slow subscribers drop events rather than block the publisher.
func (b *Bus) Publish(typ string, data any) Event {
	b.mu.Lock()
	b.seq++
	ev := Event{Seq: b.seq, Type: typ, At: time.Now().UTC().Truncate(time.Millisecond), Data: data}
	b.ring = append(b.ring, ev)
	if len(b.ring) > keep {
		b.ring = b.ring[len(b.ring)-keep:]
	}
	for s := range b.subs {
		if len(s.types) > 0 && !s.types[typ] {
			continue
		}
		select {
		case s.ch <- ev:
		default:
		}
	}
	b.mu.Unlock()
	return ev
}

// Subscribe returns a channel of events of the given types (all when empty). If since > 0, events after that
// sequence number are replayed first; ok is false when they are no longer kept and the caller should send resync.
func (b *Bus) Subscribe(types []string, since uint64) (ch <-chan Event, replay []Event, ok bool, cancel func()) {
	s := &sub{ch: make(chan Event, 256)}
	if len(types) > 0 {
		s.types = map[string]bool{}
		for _, t := range types {
			s.types[t] = true
		}
	}
	b.mu.Lock()
	ok = true
	if since > 0 {
		if since < b.seq && (len(b.ring) == 0 || b.ring[0].Seq > since+1) {
			ok = false
		} else {
			for _, ev := range b.ring {
				if ev.Seq > since && (s.types == nil || s.types[ev.Type]) {
					replay = append(replay, ev)
				}
			}
		}
	}
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s.ch, replay, ok, func() {
		b.mu.Lock()
		delete(b.subs, s)
		b.mu.Unlock()
	}
}

// Seq returns the latest sequence number.
func (b *Bus) Seq() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}
