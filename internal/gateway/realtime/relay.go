package realtime

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/gorilla/websocket"
)

// lastAnswerWait is how long a provider gets to say what an answer has used that
// was stopped.
const lastAnswerWait = 5 * time.Second

// relay passes events on between the client and the provider of one session.
type relay[Config, In, Out any] struct {
	protocol *protocol[Config, In, Out]
	snapshot *gwruntime.Snapshot
	socket   *socket
	provider conversation[In, Out]
	ledger   *ledger
	pay      func(ctx context.Context, nanos int64) error // nil if no budget limits the answers

	refusals int                // error events that did not come from the provider
	failure  *apierror.APIError // the latest one that did
}

// refusal is an event of the client that is not passed on.
type refusal struct {
	event   string // its ID, if the client gave it one
	failure *apierror.APIError
}

// ending says how a session came to its end.
type ending struct {
	code    int // for the client, with reason
	reason  string
	gone    bool               // the client has left, so nobody needs to be told
	failure *apierror.APIError // unless the session ended as sessions should
}

// run returns once the session is over, and what went wrong with it, if anything.
//
// Two goroutines share the work. This one writes to the client and ends the
// session; the other one reads from the client and writes to the provider.
func (r *relay[Config, In, Out]) run(ctx context.Context, stop <-chan struct{}, session modality.AudioSessionDescriptor) *apierror.APIError {
	defer r.socket.close() // also after a panic
	listening, stopListening := context.WithCancel(ctx)
	defer stopListening()
	refusals := make(chan refusal)
	left := make(chan ending, 1)
	finished := make(chan struct{})
	var panicked any
	go func() {
		defer close(finished)
		end := ending{code: websocket.CloseInternalServerErr, reason: "internal_error", failure: apierror.From(nil)}
		func() {
			defer func() { panicked = recover() }()
			end = r.listen(listening, refusals)
		}()
		left <- end
		r.socket.awaitGoodbye()
	}()

	end := ending{gone: true}
	if err := r.socket.write(r.protocol.opened(session)); err != nil {
		end.failure = apierror.Disconnected(err)
	} else {
		end = r.speak(ctx, stop, refusals, left)
	}
	stopListening()
	if !end.gone {
		if end.failure != nil {
			_ = r.refuse(refusal{failure: end.failure})
		}
		r.socket.sayGoodbye(end.code, end.reason)
		select {
		case <-finished:
		case <-time.After(closeWait):
		}
	}
	r.socket.close()
	<-finished
	if panicked != nil {
		panic(panicked) //nolint:forbidigo // of another goroutine, here the recovery middleware sees it
	}
	r.stopAnswer()
	if end.failure != nil {
		return end.failure
	}
	return r.failure
}

// speak writes to the client until the session ends.
func (r *relay[Config, In, Out]) speak(ctx context.Context, stop <-chan struct{}, refusals <-chan refusal, left <-chan ending) ending {
	pings := time.NewTicker(pingInterval)
	defer pings.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return ending{code: websocket.CloseGoingAway, reason: "session deadline reached"}
		case <-stop:
			return ending{code: websocket.CloseServiceRestart, reason: "server shutting down"}
		case end := <-left:
			return end
		case <-pings.C:
			err = r.socket.ping()
		case refusal := <-refusals:
			err = r.refuse(refusal)
		case event, open := <-r.provider.Events():
			if !open {
				return r.abandoned()
			}
			if failure := r.take(&event); failure != nil {
				return ending{code: websocket.CloseInternalServerErr, reason: failure.Code, failure: failure}
			}
			err = r.socket.write(event)
		}
		if err != nil {
			return ending{gone: true, failure: apierror.Disconnected(err)}
		}
	}
}

// abandoned is the end of a session that the provider ends. If something went wrong
// there, the client has got an event about it.
func (r *relay[Config, In, Out]) abandoned() ending {
	end := ending{code: websocket.CloseNormalClosure, reason: "the provider ended the session"}
	if r.failure != nil {
		end.code = websocket.CloseInternalServerErr
	}
	return end
}

// refuse tells the client what the gateway does not do, and why.
func (r *relay[Config, In, Out]) refuse(refused refusal) error {
	r.refusals++
	failure := refused.failure
	return r.socket.write(r.protocol.failed(fmt.Sprintf("evt_gateway_%06d", r.refusals), &modality.AudioError{
		Type: failure.Type, Code: failure.Code, Message: failure.Message, Param: failure.Param, EventID: refused.event,
	}))
}

// take enters an event of the provider into the books.
func (r *relay[Config, In, Out]) take(event *Out) *apierror.APIError {
	seen := r.protocol.inspectOutput(event)
	if seen.failure != nil && blamesProvider(seen.failure) {
		r.failure = apierror.NewError(http.StatusBadGateway, seen.failure.Type, seen.failure.Code, seen.failure.Param, seen.failure.Message)
	}
	return r.ledger.deliver(seen)
}

// blamesProvider tells failures of the provider from events that refuse what the
// client sent, or that end an answer as intended.
func blamesProvider(failure *modality.AudioError) bool {
	switch failure.Type {
	case "invalid_request_error", "response_cancelled", "response_incomplete":
		return false
	default:
		return true
	}
}

// listen passes on what the client sends until it leaves, ends the session, or
// exceeds a limit. An event that cannot be passed on does not end the session.
func (r *relay[Config, In, Out]) listen(ctx context.Context, refusals chan<- refusal) ending {
	cancelled := false // the client has given up on the running answer
	for {
		message, err := r.socket.read()
		if err != nil {
			return clientLeft(err)
		}
		event, seen, err := r.decode(message)
		if failure := r.ledger.receive(seen); failure != nil {
			return ending{code: websocket.ClosePolicyViolation, reason: failure.Code, failure: failure}
		}
		if err == nil && seen.close {
			return ending{code: websocket.CloseNormalClosure}
		}
		if err == nil && seen.response {
			err = r.prepay(ctx, cancelled)
		}
		if err == nil {
			cancelled = seen.cancel || cancelled && !seen.response
			err = r.send(event, seen)
		}
		if err == nil {
			continue
		}
		select {
		case refusals <- refusal{seen.id, apierror.From(err)}:
		case <-ctx.Done():
			return ending{gone: true}
		}
	}
}

func (r *relay[Config, In, Out]) decode(message []byte) (event In, seen input, err error) {
	if err := endpoint.DecodeObject(message, &event); err != nil {
		failure := apierror.From(err)
		if failure.Param == "" {
			failure.Message = "An event must be a valid JSON object."
		}
		seen, _ = r.protocol.inspectInput(r.snapshot, event) // for its ID, if it got that far
		return event, input{id: seen.id}, failure
	}
	seen, err = r.protocol.inspectInput(r.snapshot, event)
	return event, seen, err
}

// prepay makes room in the budget for another answer. The reservation of the
// session is enough for one, so whatever the answers before have cost needs to be
// known and paid first.
func (r *relay[Config, In, Out]) prepay(ctx context.Context, cancelled bool) error {
	if r.pay == nil {
		return nil
	}
	if ended := r.ledger.untilQuiet(); ended != nil {
		if !cancelled {
			return errResponseInProgress()
		}
		select {
		case <-ended:
		case <-ctx.Done():
			return errResponseInProgress()
		case <-time.After(lastAnswerWait):
			return errResponseInProgress()
		}
	}
	due := r.ledger.unpaid()
	if due == 0 {
		return nil
	}
	if err := r.pay(ctx, due); err != nil {
		return err
	}
	r.ledger.paid(due)
	return ctx.Err() // The session can be over by now.
}

func errResponseInProgress() error {
	return apierror.NewError(http.StatusConflict, "conflict_error", "response_in_progress", "", "Audio session is already generating a response.")
}

func (r *relay[Config, In, Out]) send(event In, seen input) error {
	if seen.response {
		r.ledger.begin()
	}
	err := r.provider.Send(event)
	if err != nil && seen.response {
		r.ledger.withdraw()
	}
	return err
}

// stopAnswer ends the answer that is still running when the client is gone, and
// waits for the provider to say what it has used. Otherwise the session would have
// to pay for the most expensive answer possible.
func (r *relay[Config, In, Out]) stopAnswer() {
	if r.ledger.untilQuiet() == nil || r.provider.Send(r.protocol.cancel) != nil {
		return
	}
	timeout := time.After(lastAnswerWait)
	for r.ledger.untilQuiet() != nil {
		select {
		case event, open := <-r.provider.Events():
			if !open || r.take(&event) != nil {
				return
			}
		case <-timeout:
			return
		}
	}
}
