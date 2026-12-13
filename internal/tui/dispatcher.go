package tui

import (
	"sync"

	tea "github.com/charmbracelet/bubbletea"
)

// CoalesceFunc optionally merges two consecutive queued messages (e.g. stream chunks
// of the same turn generation) to prevent backpressure buildup.
type CoalesceFunc func(prev, next tea.Msg) (merged tea.Msg, ok bool)

// Dispatcher decouples external callers (state changes, tool events, stream chunks)
// from Bubble Tea's synchronous Program.Send channel so calling Send from inside
// Update() never deadlocks the event loop (TRAP-040), while preserving strict FIFO
// ordering and optional backpressure coalescing.
type Dispatcher struct {
	mu       sync.Mutex
	sendFn   func(tea.Msg)
	coalesce CoalesceFunc
	queue    []tea.Msg
	notify   chan struct{}
	done     chan struct{}
	closed   bool
	running  bool
	maxQueue int
}

// NewDispatcher creates a Dispatcher with optional message coalescing.
// Call Attach(program) once the Bubble Tea program is constructed.
func NewDispatcher(coalesce CoalesceFunc) *Dispatcher {
	return &Dispatcher{
		coalesce: coalesce,
		queue:    make([]tea.Msg, 0, 64),
		notify:   make(chan struct{}, 1),
		done:     make(chan struct{}),
		maxQueue: 4096,
	}
}

// NewDispatcherWithSender creates a Dispatcher backed by a custom send function
// (primarily for parallel unit tests without a live Bubble Tea program).
func NewDispatcherWithSender(sendFn func(tea.Msg), coalesce CoalesceFunc) *Dispatcher {
	d := NewDispatcher(coalesce)
	if sendFn != nil {
		d.AttachSender(sendFn)
	}
	return d
}

// Attach binds a Bubble Tea program and starts the async dispatch loop.
func (d *Dispatcher) Attach(p *tea.Program) {
	if d == nil {
		return
	}
	if p == nil {
		d.Stop()
		return
	}
	d.AttachSender(p.Send)
}

// AttachSender binds a custom send function and starts the async dispatch loop.
func (d *Dispatcher) AttachSender(sendFn func(tea.Msg)) {
	if d == nil || sendFn == nil {
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.sendFn = sendFn
	if !d.running {
		d.running = true
		go d.run()
	}
	d.mu.Unlock()
	select {
	case d.notify <- struct{}{}:
	default:
	}
}

func (d *Dispatcher) run() {
	for {
		d.mu.Lock()
		if len(d.queue) == 0 {
			closed := d.closed
			d.mu.Unlock()
			if closed {
				return
			}
			select {
			case <-d.done:
				return
			case <-d.notify:
				continue
			}
		}
		msg := d.queue[0]
		d.queue[0] = nil
		d.queue = d.queue[1:]
		if len(d.queue) == 0 {
			d.queue = d.queue[:0]
		}
		fn := d.sendFn
		d.mu.Unlock()

		if fn != nil {
			fn(msg)
		}
	}
}

// Stop shuts down the dispatch goroutine. Safe to call multiple times or on nil.
func (d *Dispatcher) Stop() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	done := d.done
	d.mu.Unlock()
	close(done)
}

// Send enqueues msg for asynchronous delivery without blocking the caller.
func (d *Dispatcher) Send(msg tea.Msg) {
	if d == nil || msg == nil {
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	if d.coalesce != nil && len(d.queue) > 0 {
		if merged, ok := d.coalesce(d.queue[len(d.queue)-1], msg); ok {
			d.queue[len(d.queue)-1] = merged
			d.mu.Unlock()
			select {
			case d.notify <- struct{}{}:
			default:
			}
			return
		}
	}
	if len(d.queue) < d.maxQueue {
		d.queue = append(d.queue, msg)
	}
	d.mu.Unlock()

	select {
	case d.notify <- struct{}{}:
	default:
	}
}

// QueueLen returns the current number of buffered messages (for testing/telemetry).
func (d *Dispatcher) QueueLen() int {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.queue)
}
