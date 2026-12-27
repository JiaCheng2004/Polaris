package audiohelper

import (
	"context"
	"fmt"
	"sync"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const cascadeName = "Audio pipeline"

// cascadeSession answers one turn at a time. Provider calls run in goroutines
// that end with ctx, so neither Send nor Close waits for one.
type cascadeSession struct {
	options CascadeOptions
	ctx     context.Context
	cancel  context.CancelFunc
	outbox  *Outbox

	mu         sync.Mutex
	settings   modality.AudioSessionConfig
	history    []modality.ChatMessage
	audio      []byte // appended after the last commit
	lastSpeech *utterance
	input      turnInput // what the next response will answer
	turns      int
	active     *cascadeTurn
}

func newCascadeSession(ctx context.Context, options CascadeOptions, settings modality.AudioSessionConfig) *cascadeSession {
	ctx, cancel := context.WithCancel(ctx)
	return &cascadeSession{options: options, ctx: ctx, cancel: cancel, outbox: NewOutbox(ctx), settings: settings}
}

func (s *cascadeSession) Events() <-chan modality.AudioServerEvent { return s.outbox.Events() }

func (s *cascadeSession) Close() error {
	s.cancel()
	return nil
}

func (s *cascadeSession) Send(event modality.AudioClientEvent) error {
	if s.ctx.Err() != nil {
		return ErrSessionClosed()
	}
	switch event.Type {
	case modality.AudioClientEventSessionUpdate:
		return s.update(event.Session)
	case modality.AudioClientEventInputAudioAppend:
		return s.appendAudio(event.Audio)
	case modality.AudioClientEventInputAudioCommit:
		return s.commitAudio()
	case modality.AudioClientEventInputText:
		return s.setText(event.Text)
	case modality.AudioClientEventResponseCreate:
		return s.createResponse(event.Response)
	case modality.AudioClientEventResponseCancel:
		s.cancelResponse(event.ResponseID)
		return nil
	case modality.AudioClientEventSessionClose:
		return s.Close()
	default:
		return ErrUnknownEvent()
	}
}

func (s *cascadeSession) update(update *modality.AudioSessionConfig) error {
	if update == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	settings, err := UpdateSettings(s.settings, *update, modality.TurnDetectionManual)
	if err != nil {
		return err
	}
	s.settings = settings
	s.outbox.Post(modality.AudioServerEvent{Type: modality.AudioServerEventSessionUpdated})
	return nil
}

func (s *cascadeSession) appendAudio(encoded string) error {
	pcm, err := DecodeAudio(encoded)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audio = append(s.audio, pcm...)
	return nil
}

func (s *cascadeSession) setText(text string) error {
	text, err := InputText(text)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.input.text = text
	return nil
}

func (s *cascadeSession) commitAudio() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.commit() {
		return ErrNothingToCommit()
	}
	return nil
}

// commit ends an utterance. It reports false if there is no new audio. The caller
// holds the lock.
func (s *cascadeSession) commit() bool {
	if len(s.audio) < bytesPerSample {
		return false
	}
	pcm := s.audio[:len(s.audio)-len(s.audio)%bytesPerSample]
	speech, previous := newUtterance(), s.lastSpeech
	s.audio, s.lastSpeech = nil, speech
	s.input.speech = append(s.input.speech, speech)
	go s.transcribe(speech, pcm, previous)
	return true
}

// transcribe turns committed audio into text. It waits for the utterance before,
// so that clients see transcripts in the order of their commits.
func (s *cascadeSession) transcribe(speech *utterance, pcm []byte, previous *utterance) {
	if previous != nil && previous.wait(s.ctx) != nil {
		return
	}
	var text string
	err := Contained(cascadeName, func() (err error) {
		text, err = s.transcript(pcm)
		return err
	})
	event := modality.AudioServerEvent{
		Type:       modality.AudioServerEventInputAudioCommitted,
		Transcript: text,
		Usage:      &modality.AudioUsage{InputAudioSeconds: PCMSeconds(pcm, ClientSampleRateHz)},
	}
	if err != nil {
		event = ErrorEvent(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	speech.finish(text, err)
	s.input = s.input.usable()
	s.outbox.Post(event)
}

func (s *cascadeSession) createResponse(overrides *modality.AudioResponseConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		return ErrResponseInProgress()
	}
	s.commit()
	if s.input.empty() {
		return ErrNoInput()
	}
	ctx, stop, err := s.turnContext()
	if err != nil {
		return apierror.ProviderTransportError(err, cascadeName)
	}
	s.turns++
	turn := &cascadeTurn{
		id:       fmt.Sprintf("resp_%06d", s.turns),
		ctx:      ctx,
		stop:     stop,
		settings: withOverrides(s.settings, overrides),
		history:  s.history,
		input:    s.input,
		usage:    unused,
	}
	s.active, s.input = turn, turnInput{}
	go func() {
		defer turn.stop()
		err := Contained(cascadeName, func() error { return s.respond(turn) })
		if err != nil {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.finish(turn, ResponseFailed(turn.id, err), false)
		}
	}()
	return nil
}

// turnContext returns the context for the provider calls of one turn. Both calls
// are reserved before the first is made, so that no turn pays for an answer that
// it cannot have spoken.
func (s *cascadeSession) turnContext() (context.Context, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(s.ctx)
	ctx, endScope := execution.WithChildScope(ctx)
	ctx, release, err := execution.ReserveOutboundAttempts(ctx, 2)
	stop := func() {
		release()
		endScope()
		cancel()
	}
	if err != nil {
		stop()
		return nil, nil, err
	}
	return ctx, stop, nil
}

// cancelResponse stops the running response. A client that names a response which
// has ended in the meantime does not mean the one that runs now.
func (s *cascadeSession) cancelResponse(responseID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.active
	if turn == nil || responseID != "" && responseID != turn.id {
		return
	}
	turn.stop()
	s.finish(turn, ResponseCancelled(turn.id, "client_cancelled"), turn.exchange != nil)
}

// emit queues an event of turn, unless the turn has ended.
func (s *cascadeSession) emit(turn *cascadeTurn, event modality.AudioServerEvent) {
	if !s.outbox.WaitForRoom(turn.ctx) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != turn {
		return
	}
	event.ResponseID = turn.id
	s.outbox.Post(event)
}

// finish ends turn with its last event, unless it has ended already: a turn that
// was cancelled may still complete or fail. The conversation keeps the exchange if
// keep is set; otherwise the client may ask for the response again.
//
// The caller holds the lock, so that the event precedes all of the next turn.
func (s *cascadeSession) finish(turn *cascadeTurn, last modality.AudioServerEvent, keep bool) {
	if s.active != turn {
		return
	}
	s.active = nil
	if turn.usage != (modality.AudioUsage{}) {
		usage := turn.usage
		last.Usage = &usage
	}
	s.outbox.Post(last)
	if keep {
		s.history = append(s.history, turn.exchange...)
	} else {
		s.input = turn.input.followedBy(s.input).usable()
	}
}
