// Command chat asks a model and prints the answer. See examples/README.md.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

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
		client.WithTimeout(60*time.Second),
	)
	if err != nil {
		return fmt.Errorf("new client: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	text := "Say hello in one word."
	response, err := c.CreateInteraction(ctx, &client.InteractionRequest{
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
		return fmt.Errorf("create interaction: %w", err)
	}

	for _, item := range response.Output {
		if item.Message == nil {
			continue
		}
		for _, part := range item.Message.Content {
			if part.Type == client.InteractionContentTypeOutputText && part.Text != nil {
				fmt.Print(*part.Text)
			}
		}
	}
	fmt.Printf("\n[usage: %s, records: %d]\n", response.Usage.Completeness, len(response.Usage.Records))
	return nil
}

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
