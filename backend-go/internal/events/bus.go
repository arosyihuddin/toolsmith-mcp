package events

import "sync"

type BrainChange struct {
	Project string `json:"project"`
	Brain   string `json:"brain"`
	Origin  string `json:"origin,omitempty"`
	Source  string `json:"source"`
}

type DashboardEvent struct {
	Type string `json:"type"`
	Data any    `json:"data,omitempty"`
}

type subscription[T any] struct {
	id uint64
	ch chan T
}

type Bus struct {
	mu        sync.Mutex
	nextID    uint64
	dashboard map[uint64]chan DashboardEvent
	brain     map[uint64]chan BrainChange
	revoked   map[uint64]chan string
	done      chan struct{}
	shutdown  sync.Once
}

func New() *Bus {
	return &Bus{
		dashboard: make(map[uint64]chan DashboardEvent),
		brain:     make(map[uint64]chan BrainChange),
		revoked:   make(map[uint64]chan string),
		done:      make(chan struct{}),
	}
}

func (b *Bus) Done() <-chan struct{} { return b.done }

// Shutdown tells every long-lived SSE handler to release its subscriptions.
func (b *Bus) Shutdown() { b.shutdown.Do(func() { close(b.done) }) }

func subscribe[T any](b *Bus, target map[uint64]chan T) (<-chan T, func()) {
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	ch := make(chan T, 64)
	target[id] = ch
	b.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(target, id)
			close(ch)
			b.mu.Unlock()
		})
	}
}

func (b *Bus) SubscribeDashboard() (<-chan DashboardEvent, func()) {
	return subscribe(b, b.dashboard)
}

func (b *Bus) SubscribeBrain() (<-chan BrainChange, func()) {
	return subscribe(b, b.brain)
}

func (b *Bus) SubscribeRevoked() (<-chan string, func()) {
	return subscribe(b, b.revoked)
}

func publish[T any](b *Bus, target map[uint64]chan T, value T) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, ch := range target {
		select {
		case ch <- value:
		default:
			// Brain watchers send a sequence watermark, so a later notification
			// catches up after a slow consumer instead of growing an unbounded queue.
		}
	}
}

func (b *Bus) PublishDashboard(event DashboardEvent) {
	publish(b, b.dashboard, event)
}

func (b *Bus) PublishBrain(change BrainChange) {
	publish(b, b.brain, change)
	b.PublishDashboard(DashboardEvent{Type: "brain.updated", Data: map[string]any{
		"project": change.Project,
		"source":  change.Source,
	}})
}

func (b *Bus) PublishPeerRevoked(replica string) {
	publish(b, b.revoked, replica)
}
