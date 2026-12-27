package audiohelper

import (
	"context"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// turnInput is what the client said since the last response.
type turnInput struct {
	speech []*utterance
	text   string
}

func (in turnInput) empty() bool { return len(in.speech) == 0 && in.text == "" }

// usable returns in without the utterances whose transcription gave no text.
func (in turnInput) usable() turnInput {
	in.speech = slices.DeleteFunc(slices.Clone(in.speech), (*utterance).silent)
	return in
}

// followedBy joins in with what the client said later. Text replaces text.
func (in turnInput) followedBy(later turnInput) turnInput {
	joined := turnInput{speech: slices.Concat(in.speech, later.speech), text: later.text}
	if joined.text == "" {
		joined.text = in.text
	}
	return joined
}

// messages waits for the outstanding transcripts and returns in as messages of
// the user. An utterance without a transcript fails the turn: answering the rest
// would hide that the model did not hear everything.
func (in turnInput) messages(ctx context.Context) ([]modality.ChatMessage, error) {
	var messages []modality.ChatMessage
	for _, speech := range in.speech {
		if err := speech.wait(ctx); err != nil {
			return nil, err
		}
		if speech.err != nil {
			return nil, speech.err
		}
		if speech.text != "" {
			messages = append(messages, textMessage("user", speech.text))
		}
	}
	if in.text != "" {
		messages = append(messages, textMessage("user", in.text))
	}
	if len(messages) == 0 {
		return nil, ErrNoInput()
	}
	return messages, nil
}

// utterance is committed audio. Its transcript is there once done is closed.
type utterance struct {
	done chan struct{}
	text string
	err  error
}

func newUtterance() *utterance { return &utterance{done: make(chan struct{})} }

func (u *utterance) finish(text string, err error) {
	u.text, u.err = text, err
	close(u.done)
}

// wait returns when the transcription has ended, or an error when ctx has.
func (u *utterance) wait(ctx context.Context) error {
	select {
	case <-u.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// silent reports that the transcription ended without text.
func (u *utterance) silent() bool {
	select {
	case <-u.done:
		return u.text == ""
	default:
		return false
	}
}
