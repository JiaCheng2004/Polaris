// Command functions lets a model call a function until it can answer. See examples/README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/JiaCheng2004/Polaris/pkg/client"
)

// maxRounds ends the conversation with a model that never stops calling.
const maxRounds = 5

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

	request := &client.InteractionRequest{
		ProtocolVersion: client.CanonicalProtocolVersion,
		Model:           getenv("POLARIS_MODEL", "default-chat"),
		Input: []client.InteractionItem{{
			ID:   "question",
			Type: client.InteractionItemTypeMessage,
			Message: &client.InteractionMessage{
				Role:    client.InteractionRoleUser,
				Content: text("Is it warmer in Paris or in Oslo?"),
			},
		}},
		Tools: []client.InteractionTool{{
			Type: client.InteractionToolTypeFunction,
			Function: &client.FunctionTool{
				Name:        "weather",
				Description: "Returns the weather in a city.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
			},
		}},
		Output: client.OutputSpec{Modalities: []client.OutputModality{client.OutputModalityText}},
	}
	for range maxRounds {
		answer, err := c.CreateInteraction(context.Background(), request)
		if err != nil {
			return fmt.Errorf("create interaction: %w", err)
		}
		if answer.Status != client.InteractionStatusRequiresAction {
			printText(answer)
			return nil
		}
		// What the model said and wants to call belongs to the conversation, too.
		request.Input = append(request.Input, answer.Output...)
		for _, item := range answer.Output {
			if item.FunctionCall != nil && item.Status != client.InteractionItemStatusIncomplete {
				request.Input = append(request.Input, call(item.FunctionCall))
			}
		}
	}
	return errors.New("the model does not stop calling functions")
}

// call runs a function. The model learns about failures, too, and can correct its mistakes.
func call(wanted *client.FunctionCall) client.InteractionItem {
	output, err := weather(wanted.Arguments)
	if err != nil {
		output = err.Error()
	}
	fmt.Fprintf(os.Stderr, "%s(%s) = %s\n", wanted.Name, wanted.Arguments, output)
	return client.InteractionItem{
		ID:             "result_of_" + wanted.CallID,
		Type:           client.InteractionItemTypeFunctionResult,
		FunctionResult: &client.FunctionResult{CallID: wanted.CallID, Content: text(output), IsError: err != nil},
	}
}

func weather(arguments json.RawMessage) (string, error) {
	var where struct {
		City string `json:"city"`
	}
	if err := json.Unmarshal(arguments, &where); err != nil {
		return "", err
	}
	switch where.City {
	case "Paris":
		return "18 °C, sunny", nil
	case "Oslo":
		return "4 °C, snow", nil
	default:
		return "", errors.New("there is no such city")
	}
}

func text(content string) []client.InteractionContentPart {
	return []client.InteractionContentPart{{Type: client.InteractionContentTypeInputText, Text: &content}}
}

func printText(answer *client.InteractionResponse) {
	for _, item := range answer.Output {
		if item.Message == nil {
			continue
		}
		for _, content := range item.Message.Content {
			if content.Text != nil {
				fmt.Println(*content.Text)
			}
		}
	}
}

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
