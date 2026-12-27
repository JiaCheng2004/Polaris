package audiohelper

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// synctest fails a test whose goroutines outlive it, which covers leaks.

func textEvent(text string) modality.AudioServerEvent {
	return modality.AudioServerEvent{Type: modality.AudioServerEventResponseTextDelta, Text: text}
}

func TestOutboxNeverWaitsForItsReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outbox := NewOutbox(t.Context())
		const posted = 10 * maxUnreadEvents
		for i := range posted {
			outbox.Post(textEvent(fmt.Sprint(i)))
		}
		outbox.Finish()
		read := 0
		for event := range outbox.Events() {
			if event.Text != fmt.Sprint(read) || event.EventID != fmt.Sprintf("evt_%06d", read+1) {
				t.Fatalf("event %d = %+v", read, event)
			}
			read++
		}
		if read != posted {
			t.Fatalf("read %d of %d events", read, posted)
		}
	})
}

func TestOutboxLetsProducersWaitForTheReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outbox := NewOutbox(t.Context())
		posted := 0
		go func() {
			for outbox.WaitForRoom(t.Context()) {
				outbox.Post(textEvent("chunk"))
				posted++
			}
		}()
		synctest.Wait()
		if posted != maxUnreadEvents {
			t.Fatalf("%d events are queued for an absent reader, want %d", posted, maxUnreadEvents)
		}
		for range 5 {
			<-outbox.Events()
		}
		synctest.Wait()
		if posted != maxUnreadEvents+5 {
			t.Fatalf("%d events were posted after 5 were read, want %d", posted, maxUnreadEvents+5)
		}
	})
}

func TestOutboxStopsWaitingWhenTheProducerIsCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outbox := NewOutbox(t.Context())
		for range maxUnreadEvents {
			outbox.Post(textEvent("unread"))
		}
		ctx, cancel := context.WithCancel(t.Context())
		waited := make(chan bool)
		go func() { waited <- outbox.WaitForRoom(ctx) }()
		synctest.Wait()
		cancel()
		if <-waited {
			t.Fatal("WaitForRoom() reported room in a full queue")
		}
	})
}

func TestOutboxEndsWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		outbox := NewOutbox(ctx)
		for range maxUnreadEvents {
			outbox.Post(textEvent("never read"))
		}
		cancel()
		synctest.Wait()
		if event, open := <-outbox.Events(); open {
			t.Fatalf("event %+v after the end of the session", event)
		}
		outbox.Post(textEvent("too late"))
		if outbox.WaitForRoom(context.Background()) {
			t.Fatal("WaitForRoom() reported room after the end of the session")
		}
		outbox.Finish()
	})
}

func TestOutboxFinishDeliversTheRestFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outbox := NewOutbox(t.Context())
		outbox.Post(textEvent("last words"))
		outbox.Finish()
		outbox.Finish()
		synctest.Wait()
		if event, open := <-outbox.Events(); !open || event.Text != "last words" {
			t.Fatalf("event = %+v, open = %t", event, open)
		}
		if _, open := <-outbox.Events(); open {
			t.Fatal("the event channel is still open")
		}
	})
}

func TestOutboxAcceptsConcurrentProducers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outbox := NewOutbox(t.Context())
		var producers sync.WaitGroup
		for range 8 {
			producers.Go(func() {
				for range 50 {
					outbox.WaitForRoom(t.Context())
					outbox.Post(textEvent("chunk"))
				}
			})
		}
		go func() {
			producers.Wait()
			outbox.Finish()
		}()
		read := 0
		for range outbox.Events() {
			read++
		}
		if read != 8*50 {
			t.Fatalf("read %d events, want %d", read, 8*50)
		}
	})
}
