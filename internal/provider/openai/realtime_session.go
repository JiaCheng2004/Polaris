package openai

import (
	"context"
	"encoding/base64"
	"strings"
	"sync"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/audiohelper"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

// realtimeSession passes a conversation on to OpenAI and back.
type realtimeSession struct {
	adapter *realtimeAdapter
	ctx     context.Context
	cancel  context.CancelFunc
	outbox  *audiohelper.Outbox

	// sending is held while the commands for one client event are written, and
	// guards input and commands. A write can hang, so neither Close nor the reader
	// takes it.
	sending  sync.Mutex
	input    *audiohelper.Resampler
	commands int

	// mu guards the fields below and is never held during network I/O.
	mu       sync.Mutex
	settings modality.AudioSessionConfig // applied when the connection opens
	conn     *realtimeConn
	ended    bool // OpenAI is gone; the client may not have noticed yet
	turn     realtimeTurn
	output   *audiohelper.Resampler
	speaker  string // voice of the latest response
	voice    string // set once OpenAI has spoken: it cannot change afterwards
}

func newRealtimeSession(ctx context.Context, adapter *realtimeAdapter, settings modality.AudioSessionConfig) *realtimeSession {
	ctx, cancel := context.WithCancel(ctx)
	return &realtimeSession{
		adapter:  adapter,
		ctx:      ctx,
		cancel:   cancel,
		outbox:   audiohelper.NewOutbox(ctx),
		input:    newInputResampler(),
		settings: settings,
		output:   newOutputResampler(),
	}
}

func newInputResampler() *audiohelper.Resampler {
	return audiohelper.NewResampler(audiohelper.ClientSampleRateHz, pcmSampleRateHz)
}

func newOutputResampler() *audiohelper.Resampler {
	return audiohelper.NewResampler(pcmSampleRateHz, audiohelper.ClientSampleRateHz)
}

func (s *realtimeSession) Events() <-chan modality.AudioServerEvent { return s.outbox.Events() }

func (s *realtimeSession) Close() error {
	s.cancel()
	if conn := s.connection(); conn != nil {
		conn.close()
	}
	return nil
}

func (s *realtimeSession) connection() *realtimeConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

func (s *realtimeSession) over() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended || s.ctx.Err() != nil
}

func (s *realtimeSession) Send(event modality.AudioClientEvent) error {
	if event.Type == modality.AudioClientEventSessionClose {
		return s.Close()
	}
	s.sending.Lock()
	defer s.sending.Unlock()
	if s.over() {
		return audiohelper.ErrSessionClosed()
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
		return s.cancelResponse(event.ResponseID)
	default:
		return audiohelper.ErrUnknownEvent()
	}
}

func (s *realtimeSession) update(update *modality.AudioSessionConfig) error {
	if update == nil {
		return nil
	}
	changes, connected, err := s.change(*update)
	switch {
	case err != nil:
		return err
	case !connected:
		s.outbox.Post(modality.AudioServerEvent{Type: modality.AudioServerEventSessionUpdated})
		return nil
	}
	return s.write(changeSessionCommand(changes))
}

// change applies update, and returns the part of it that OpenAI has to learn if
// the session is connected.
func (s *realtimeSession) change(update modality.AudioSessionConfig) (changes modality.AudioSessionConfig, connected bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changes, err = audiohelper.UpdateSettings(modality.AudioSessionConfig{Model: s.settings.Model}, update, realtimeTurnModes...)
	if err == nil {
		err = s.checkVoice(changes.Voice)
	}
	if err != nil {
		return changes, false, err
	}
	if s.conn == nil {
		s.settings, err = audiohelper.UpdateSettings(s.settings, update, realtimeTurnModes...)
		return changes, false, err
	}
	if s.voice != "" {
		changes.Voice = "" // It is the same one, which can no longer be set.
	}
	s.turn.update(changes.TurnDetection)
	return changes, true, nil
}

func (s *realtimeSession) checkVoice(voice string) error {
	if s.voice == "" || voice == "" || voice == s.voice {
		return nil
	}
	return apierror.InvalidRequest("voice_immutable", "voice", "Audio session voice cannot be changed after audio output has started.")
}

func (s *realtimeSession) appendAudio(encoded string) error {
	pcm, err := audiohelper.DecodeAudio(encoded)
	if err != nil {
		return err
	}
	pcm = s.input.Resample(pcm)
	if len(pcm) == 0 {
		return nil
	}
	s.mu.Lock()
	s.turn.appended = true
	s.mu.Unlock()
	return s.write(appendAudioCommand(pcm))
}

func (s *realtimeSession) commitAudio() error {
	s.mu.Lock()
	commit, err := s.turn.commit()
	s.mu.Unlock()
	if err != nil || !commit {
		return err
	}
	return s.write(s.commitCommand())
}

// commitCommand ends an utterance. The next one starts with a new resampler.
func (s *realtimeSession) commitCommand() realtimeCommand {
	s.input = newInputResampler()
	return realtimeCommand{Type: commandCommitAudio}
}

func (s *realtimeSession) setText(text string) error {
	text, err := audiohelper.InputText(text)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turn.text = text
	return nil
}

func (s *realtimeSession) createResponse(overrides *modality.AudioResponseConfig) error {
	if overrides == nil {
		overrides = &modality.AudioResponseConfig{}
	}
	voice, commit, text, err := s.request(strings.TrimSpace(overrides.Voice))
	if err != nil {
		return err
	}
	var commands []realtimeCommand
	if commit {
		commands = append(commands, s.commitCommand())
	}
	if text != "" {
		commands = append(commands, createItemCommand(text))
	}
	return s.write(append(commands, createResponseCommand(voice, strings.TrimSpace(overrides.Instructions)))...)
}

func (s *realtimeSession) request(override string) (voice string, commit bool, text string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkVoice(override); err != nil {
		return "", false, "", err
	}
	commit, text, err = s.turn.request()
	// An override can have fixed a voice that differs from the session's.
	return core.FirstNonEmpty(override, s.voice), commit, text, err
}

func (s *realtimeSession) cancelResponse(id string) error {
	s.mu.Lock()
	connected := s.conn != nil
	s.turn.cancel(id)
	s.mu.Unlock()
	if !connected {
		return nil
	}
	return s.write(realtimeCommand{Type: commandCancelResponse, ResponseID: id})
}

// write sends commands in order, on a new connection if there is none yet.
func (s *realtimeSession) write(commands ...realtimeCommand) error {
	conn := s.connection()
	if conn == nil {
		var opening realtimeCommand
		var err error
		if conn, opening, err = s.connect(); err != nil {
			return err
		}
		commands = append([]realtimeCommand{opening}, commands...)
	}
	for _, command := range commands {
		if command.EventID == "" {
			s.commands++
			command.EventID = commandID(command.Type, s.commands)
		}
		if err := conn.write(command); err != nil {
			if s.over() {
				return audiohelper.ErrSessionClosed()
			}
			failure := apierror.ProviderTransportError(err, realtimeProvider)
			conn.fail(failure)
			conn.close() // The reader notices, and ends the session.
			return failure
		}
	}
	return nil
}

// connect opens the connection and returns the command that has to go first.
func (s *realtimeSession) connect() (*realtimeConn, realtimeCommand, error) {
	conn, err := s.adapter.dial(s.ctx)
	if err != nil {
		if s.over() {
			return nil, realtimeCommand{}, audiohelper.ErrSessionClosed()
		}
		s.mu.Lock()
		s.ended = true
		s.mu.Unlock()
		s.outbox.Post(audiohelper.ErrorEvent(err))
		s.outbox.Finish()
		return nil, realtimeCommand{}, err
	}
	s.mu.Lock()
	s.conn = conn
	s.turn.update(s.settings.TurnDetection)
	opening := openSessionCommand(s.adapter.providerModel, s.settings)
	s.mu.Unlock()
	context.AfterFunc(s.ctx, contained(conn.close))
	go contained(conn.keepAlive)()
	go contained(func() { s.end(conn, s.read(conn)) })()
	return conn, opening, nil
}

// contained returns fn without its panics; see audiohelper.Contained.
func contained(fn func()) func() {
	return func() {
		_ = audiohelper.Contained(realtimeProvider, func() error {
			fn()
			return nil
		})
	}
}

// read passes on what OpenAI sends until the connection or the session ends.
func (s *realtimeSession) read(conn *realtimeConn) error {
	return audiohelper.Contained(realtimeProvider, func() error {
		for s.outbox.WaitForRoom(s.ctx) {
			message, err := conn.read()
			if err != nil {
				return apierror.ProviderTransportError(err, realtimeProvider)
			}
			event, err := parseRealtimeEvent(message)
			switch {
			case err != nil:
				return err
			case event == nil:
			case event.command == openSessionID:
				// The model would answer without its instructions and limits.
				return event.failure
			default:
				if event.failure != nil {
					conn.fail(event.failure)
				}
				s.receive(event)
			}
		}
		return s.ctx.Err()
	})
}

func (s *realtimeSession) receive(event *realtimeEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case event.command == commandCancelResponse:
		return // The response had ended already, which is what the client wanted.
	case event.done:
		s.turn.ended(event.ResponseID, event.Type == modality.AudioServerEventResponseCompleted)
	case event.Type == modality.AudioServerEventError:
		event.ResponseRefused = s.turn.refused(event.command)
	case event.Type == modality.AudioServerEventSessionUpdated:
		s.turn.updated(true)
	case event.Type == modality.AudioServerEventInputAudioCommitted:
		s.turn.committed()
	case event.Type == modality.AudioServerEventResponseCreated:
		s.turn.created(event.ResponseID)
		s.speaker, s.output = event.voice, newOutputResampler()
	case event.Type == modality.AudioServerEventResponseAudioDelta:
		s.voice = s.speaker
		pcm := s.output.Resample(event.pcm)
		if len(pcm) == 0 {
			return
		}
		event.Audio = base64.StdEncoding.EncodeToString(pcm)
	}
	s.outbox.Post(event.AudioServerEvent)
}

// end finishes a session whose connection broke with err. If the session ended
// first, there is nobody left to tell.
func (s *realtimeSession) end(conn *realtimeConn, err error) {
	defer conn.close()
	if s.ctx.Err() != nil {
		return
	}
	conn.fail(err)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = true
	s.outbox.Post(audiohelper.ResponseFailed(s.turn.responseID, err))
	s.outbox.Finish()
}
