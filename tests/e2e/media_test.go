package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/pkg/client"
)

// sentence is what the recordings say. sessionRate is the rate of audio in sessions.
const (
	sentence    = "The " + word + " is open."
	sessionRate = 16000
)

func (g *liveGateway) embed(ctx context.Context, model, text string) error {
	answer, err := g.CreateEmbedding(ctx, &client.EmbeddingRequest{Model: model, Input: client.NewSingleEmbeddingInput(text)})
	if err != nil {
		return err
	}
	if len(answer.Data) != 1 || len(answer.Data[0].Embedding.Float32) == 0 {
		return fmt.Errorf("the answer has no vector: %+v", answer)
	}
	return nil
}

func (g *liveGateway) draw(ctx context.Context, model string) error {
	answer, err := g.GenerateImage(ctx, &client.ImageGenerationRequest{Model: model, Prompt: "A small blue square on a white background"})
	if err != nil {
		return err
	}
	if len(answer.Data) != 1 || answer.Data[0].URL == "" {
		return fmt.Errorf("the answer has no image: %+v", answer)
	}
	return nil
}

// say lets a model of a realtime session speak the sentence, and returns the recording.
func (g *liveGateway) say(ctx context.Context, model, voice, turns string) ([]byte, error) {
	session, err := g.CreateAudioSession(ctx, &client.AudioSessionRequest{Model: model, Voice: voice, TurnDetection: &client.AudioTurnDetection{Mode: turns}})
	if err != nil {
		return nil, err
	}
	socket, err := g.DialAudioSession(ctx, session)
	if err != nil {
		return nil, err
	}
	defer context.AfterFunc(ctx, func() { _ = socket.Close() })()
	defer func() { _ = socket.Close() }()
	for _, event := range []*client.AudioClientEvent{
		{Type: string(modality.AudioClientEventInputText), Text: "Say only this sentence: " + sentence},
		{Type: string(modality.AudioClientEventResponseCreate)},
	} {
		if err := socket.Send(event); err != nil {
			return nil, err
		}
	}
	var pcm []byte
	var said string
	for {
		event, err := socket.Receive()
		if err != nil {
			return nil, err
		}
		if event.Error != nil {
			return nil, fmt.Errorf("the session reports %+v", *event.Error)
		}
		piece, err := base64.StdEncoding.DecodeString(event.Audio)
		if err != nil {
			return nil, err
		}
		pcm = append(pcm, piece...)
		said += event.Text + event.Transcript
		if event.Type != string(modality.AudioServerEventResponseCompleted) {
			continue
		}
		if len(pcm) == 0 || event.Usage == nil || event.Usage.TotalTokens == 0 {
			return nil, fmt.Errorf("the answer has %d bytes of audio and the usage %+v", len(pcm), event.Usage)
		}
		return wavFile(pcm), contains(said, word)
	}
}

// transcribe leaves it to the gateway to find out what kind of file the recording is.
func (g *liveGateway) transcribe(ctx context.Context, model string, recording []byte) error {
	transcript, err := g.CreateTranscription(ctx, &client.TranscriptionRequest{Model: model, File: recording})
	if err != nil {
		return err
	}
	return contains(transcript.Text, word)
}

// speak lets a model for speech read the sentence. The format pcm is that of sessions.
func (g *liveGateway) speak(ctx context.Context, model, voice, format string) ([]byte, error) {
	speech, err := g.CreateSpeech(ctx, &client.SpeechRequest{Model: model, Input: sentence, Voice: voice, ResponseFormat: format})
	if err != nil {
		return nil, err
	}
	if len(speech.Data) == 0 {
		return nil, errors.New("the speech is empty")
	}
	return speech.Data, nil
}

func (g *liveGateway) transcribeLive(ctx context.Context, model string, pcm []byte) error {
	session, err := g.CreateStreamingTranscriptionSession(ctx, &client.StreamingTranscriptionSessionRequest{Model: model})
	if err != nil {
		return err
	}
	socket, err := g.DialStreamingTranscriptionSession(ctx, session)
	if err != nil {
		return err
	}
	defer context.AfterFunc(ctx, func() { _ = socket.Close() })()
	defer func() { _ = socket.Close() }()
	for _, event := range []*client.StreamingTranscriptionClientEvent{
		{Type: modality.StreamingTranscriptionClientEventInputAudioAppend, Audio: base64.StdEncoding.EncodeToString(pcm)},
		{Type: modality.StreamingTranscriptionClientEventInputAudioCommit},
	} {
		if err := socket.Send(event); err != nil {
			return err
		}
	}
	for {
		event, err := socket.Receive()
		if err != nil {
			return err
		}
		if event.Error != nil {
			return fmt.Errorf("the session reports %+v", *event.Error)
		}
		if event.Type == modality.StreamingTranscriptionServerEventTranscriptCompleted {
			return contains(event.Transcript.Text, word)
		}
	}
}

// film starts a video and asks for its status.
func (g *liveGateway) film(ctx context.Context, model string) (string, error) {
	job, err := g.CreateVideoGeneration(ctx, &client.VideoGenerationRequest{
		Model: model, Prompt: "A paper boat on a quiet lake", Duration: 4, AspectRatio: "16:9", Resolution: "720p",
	})
	if err != nil {
		return "", err
	}
	status, err := g.GetVideoGeneration(ctx, job.JobID)
	if err != nil {
		return "", err
	}
	if status.Error != nil {
		return "", fmt.Errorf("the video is %s: %+v", status.Status, *status.Error)
	}
	return job.JobID, nil
}

// watch waits until a video is complete, and downloads it.
func (g *liveGateway) watch(ctx context.Context, job string) error {
	for {
		status, err := g.GetVideoGeneration(ctx, job)
		if err != nil {
			return err
		}
		switch status.Status {
		case "queued", "processing":
		case "completed":
			video, err := g.GetVideoGenerationContent(ctx, job)
			if err == nil && len(video.Data) == 0 {
				err = errors.New("the video is empty")
			}
			return err
		default:
			return fmt.Errorf("the video is %s: %+v", status.Status, status.Error)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the video is still %s: %w", status.Status, ctx.Err())
		case <-time.After(10 * time.Second):
		}
	}
}

// wavFile wraps the audio of a session, which has one channel and 16 bits per sample.
func wavFile(pcm []byte) []byte {
	const channels, bytesPerSample = 1, 2
	var file bytes.Buffer
	for _, field := range []any{
		[]byte("RIFF"), uint32(36 + len(pcm)), []byte("WAVEfmt "), uint32(16), uint16(1), uint16(channels),
		uint32(sessionRate), uint32(sessionRate * bytesPerSample), uint16(bytesPerSample), uint16(8 * bytesPerSample),
		[]byte("data"), uint32(len(pcm)), pcm,
	} {
		_ = binary.Write(&file, binary.LittleEndian, field)
	}
	return file.Bytes()
}
