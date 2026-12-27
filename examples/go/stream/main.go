// Command stream asks a model and prints the answer while it arrives. See examples/README.md.
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/JiaCheng2004/Polaris/pkg/client"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	c, err := client.New(getenv("POLARIS_BASE_URL", "http://localhost:8080"),
		client.WithAPIKey(os.Getenv("POLARIS_API_KEY")),
	)
	if err != nil {
		return fmt.Errorf("new client: %w", err)
	}

	text := "Count to five, one number per line."
	stream, err := c.StreamInteraction(context.Background(), &client.InteractionRequest{
		ProtocolVersion: client.CanonicalProtocolVersion,
		Model:           getenv("POLARIS_MODEL", "default-chat"),
		Input: []client.InteractionItem{{
			ID:   "message_1",
			Type: client.InteractionItemTypeMessage,
			Message: &client.InteractionMessage{
				Role: client.InteractionRoleUser,
				Content: []client.InteractionContentPart{{
					Type: client.InteractionContentTypeInputText,
					Text: &text,
				}},
			},
		}},
		Output: client.OutputSpec{
			Modalities: []client.OutputModality{client.OutputModalityText},
			Text:       &client.TextOutputSpec{Format: client.TextFormatText},
		},
		Execution: client.ExecutionPolicy{Loss: client.LossPolicy{Mode: client.LossPolicyError}},
	})
	if err != nil {
		return fmt.Errorf("stream interaction: %w", err)
	}
	defer func() { _ = stream.Close() }()

	for stream.Next() {
		event := stream.Event()
		switch event.Type {
		case client.InteractionEventTextDelta:
			if event.Delta != nil {
				fmt.Print(*event.Delta)
			}
		case client.InteractionEventError:
			if event.Error != nil {
				fmt.Fprintf(os.Stderr, "\n%s: %s\n", event.Error.Code, event.Error.Message)
			}
		}
	}
	if err := stream.Err(); err != nil {
		return fmt.Errorf("stream interaction: %w", err)
	}
	if _, ok := stream.Result(); !ok {
		return fmt.Errorf("stream ended without a terminal interaction")
	}
	fmt.Println()
	return nil
}

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
