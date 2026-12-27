package guardrails

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
)

const (
	defaultRemoteTimeout = 5 * time.Second
	maxRemoteTimeout     = 30 * time.Second
	// maxRemoteText bounds the text that a remote detector gets in one call. More
	// text is a failure: the detector must not judge a part of it.
	maxRemoteText = 1 << 20
)

// classifier is a remote service that inspects all texts in one call.
type classifier interface {
	classify(ctx context.Context, texts []string) ([]remoteFinding, error)
}

// remoteFinding is what a classifier found in the text with the given index.
type remoteFinding struct {
	text       int
	typ        string
	start, end int
}

// ask calls the detector with its own time limit and its own budget of network
// attempts, so that it neither spends the attempts that the request needs for its
// provider nor fails because those are used up.
func (d remoteDetector) ask(ctx context.Context, texts []string) ([]remoteFinding, error) {
	size := 0
	for _, text := range texts {
		size += len(text)
	}
	if size > maxRemoteText {
		return nil, fmt.Errorf("the text is larger than %d bytes", maxRemoteText)
	}
	scoped, release := execution.WithChildScope(ctx)
	defer release()
	limited, cancel := context.WithTimeout(scoped, d.timeout)
	defer cancel()
	findings, err := d.classify(limited, texts)
	if err != nil {
		if errors.Is(limited.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, fmt.Errorf("no answer within %s", d.timeout)
		}
		return nil, err
	}
	for _, f := range findings {
		if err := f.check(texts); err != nil {
			return nil, err
		}
	}
	return findings, nil
}

func (f remoteFinding) check(texts []string) error {
	if f.text < 0 || f.text >= len(texts) {
		return errors.New("a finding refers to a text that was not sent")
	}
	text := texts[f.text]
	if text == "" || f.start < 0 || f.end < f.start || f.end > len(text) {
		return errors.New("a finding is outside its text")
	}
	if !atCharacter(text, f.start) || !atCharacter(text, f.end) {
		return errors.New("a finding splits a character")
	}
	return nil
}

func atCharacter(text string, i int) bool { return i == len(text) || utf8.RuneStart(text[i]) }

// failureReason describes an error for the log. It leaves out the webhook URL,
// which can contain a credential, and the text of provider errors, which can
// repeat the content.
func failureReason(err error) string {
	if api, ok := errors.AsType[*apierror.APIError](err); ok {
		return fmt.Sprintf("the provider call failed: %s (status %d)", api.Code, api.Status)
	}
	if request, ok := errors.AsType[*url.Error](err); ok {
		err = request.Err
	}
	return err.Error()
}

// remoteTypeNames are the labels that a remote detector can put into redacted text,
// logs and metrics. Those reach other people and systems, so a remote service
// cannot choose the words.
var remoteTypeNames = []string{
	"child_safety", "confidential", "copyright", "harassment", "hate", "illegal",
	"jailbreak", "malware", "misinformation", "pii", "policy_violation", "profanity",
	"prompt_injection", "secrets", "self_harm", "sexual", "spam", "threat", "toxicity",
	"violence", "weapons",
}

// remoteType maps the label of a remote detector to one of remoteTypeNames, or to
// "flagged".
func remoteType(label string) string {
	typ := strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '/' {
			return '_'
		}
		return r
	}, strings.ToLower(strings.TrimSpace(label)))
	if slices.Contains(remoteTypeNames, typ) {
		return typ
	}
	return "flagged"
}
