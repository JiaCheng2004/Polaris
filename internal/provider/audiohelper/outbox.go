package audiohelper

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// maxUnreadEvents is how far a session runs ahead of a client that reads slowly.
const maxUnreadEvents = 64

// Outbox carries the events of one session to its client. Posting an event never
// waits for the client, so a client that stops reading cannot block the session,
// not even while the session holds a lock.
type Outbox struct {
	posted  chan modality.AudioServerEvent
	events  chan modality.AudioServerEvent
	room    chan struct{}
	finish  chan struct{}
	stopped chan struct{}
	once    sync.Once
}

// NewOutbox returns an outbox that discards undelivered events and closes the
// event channel when ctx ends.
func NewOutbox(ctx context.Context) *Outbox {
	o := &Outbox{
		posted:  make(chan modality.AudioServerEvent),
		events:  make(chan modality.AudioServerEvent),
		room:    make(chan struct{}),
		finish:  make(chan struct{}),
		stopped: make(chan struct{}),
	}
	go func() {
		_ = Contained("Audio session", func() error {
			o.run(ctx)
			return nil
		})
	}()
	return o
}

// Events returns the channel the client reads.
func (o *Outbox) Events() <-chan modality.AudioServerEvent { return o.events }

// Post queues event. Whoever posts more than one event for each command of the
// client has to call WaitForRoom first, or the queue grows without limit.
func (o *Outbox) Post(event modality.AudioServerEvent) {
	select {
	case o.posted <- event:
	case <-o.stopped:
	}
}

// WaitForRoom waits until the client has read most of what was posted. It
// reports false if ctx or the session ended instead.
func (o *Outbox) WaitForRoom(ctx context.Context) bool {
	select {
	case <-o.room:
		return true
	case <-ctx.Done():
	case <-o.stopped:
	}
	return false
}

// Finish closes the event channel once the client has read what was posted.
func (o *Outbox) Finish() {
	o.once.Do(func() { close(o.finish) })
}

// run owns the queue. It blocks only in its select, which always accepts posted
// events.
func (o *Outbox) run(ctx context.Context) {
	defer close(o.events)
	defer close(o.stopped)

	var queue []modality.AudioServerEvent
	sequence := 0
	finish := o.finish
	for finish != nil || len(queue) > 0 {
		// Sending on a nil channel never succeeds, which disables the case.
		var events chan<- modality.AudioServerEvent
		var next modality.AudioServerEvent
		if len(queue) > 0 {
			events, next = o.events, queue[0]
		}
		var room chan<- struct{}
		if len(queue) < maxUnreadEvents {
			room = o.room
		}
		select {
		case <-ctx.Done():
			return
		case event := <-o.posted:
			sequence++
			event.EventID = fmt.Sprintf("evt_%06d", sequence)
			queue = append(queue, event)
		case events <- next:
			queue = slices.Delete(queue, 0, 1)
		case room <- struct{}{}:
		case <-finish:
			finish = nil
		}
	}
}
