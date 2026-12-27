package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/pkg/client"
)

func ExampleNew() {
	c, err := client.New(
		"https://gateway.example.com",
		client.WithAPIKey("sk-polaris-..."),
		client.WithTimeout(30*time.Second),
		client.WithHTTPClient(&http.Client{}),
	)
	if err != nil {
		log.Fatal(err)
	}
	_ = c
}

func ExampleClient_CreateInteraction() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("sk-polaris-..."))
	if err != nil {
		log.Fatal(err)
	}
	response, err := c.CreateInteraction(context.Background(), canonicalInteractionRequest())
	if err != nil {
		log.Fatal(err)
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
}

func ExampleClient_StreamInteraction() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("sk-polaris-..."))
	if err != nil {
		log.Fatal(err)
	}
	stream, err := c.StreamInteraction(context.Background(), canonicalInteractionRequest())
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	for stream.Next() {
		event := stream.Event()
		if event.Type == client.InteractionEventTextDelta && event.Delta != nil {
			fmt.Print(*event.Delta)
		}
	}
	if err := stream.Err(); err != nil {
		log.Print(err)
	}
}

func ExampleClient_CreateChatCompletion() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("sk-polaris-..."))
	if err != nil {
		log.Fatal(err)
	}
	resp, err := c.CreateChatCompletion(context.Background(), &client.ChatCompletionRequest{
		Model: "openai/gpt-6.2-sol",
		Messages: []client.ChatMessage{
			{Role: "system", Content: client.NewTextContent("You are concise.")},
			{Role: "user", Content: client.NewTextContent("Say hello in one word.")},
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	if text := resp.Choices[0].Message.Content.Text; text != nil {
		fmt.Println(*text)
	}
}

func ExampleClient_StreamChatCompletion() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("sk-polaris-..."))
	if err != nil {
		log.Fatal(err)
	}
	stream, err := c.StreamChatCompletion(context.Background(), &client.ChatCompletionRequest{
		Model:    "anthropic/claude-sonnet-5-6",
		Messages: []client.ChatMessage{{Role: "user", Content: client.NewTextContent("Count to three.")}},
		Stream:   true,
	})
	if err != nil {
		log.Fatal(err)
	}
	for stream.Next() {
		for _, choice := range stream.Chunk().Choices {
			fmt.Print(choice.Delta.Content)
		}
	}
	if err := stream.Err(); err != nil {
		log.Print(err)
	}
	_ = stream.Close()
}

func ExampleClient_CreateEmbedding() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("sk-polaris-..."))
	if err != nil {
		log.Fatal(err)
	}
	resp, err := c.CreateEmbedding(context.Background(), &client.EmbeddingRequest{
		Model: "openai/text-embedding-3-small",
		Input: client.NewMultiEmbeddingInput("first document", "second document"),
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("received %d embeddings\n", len(resp.Data))
}

func ExampleClient_ListModels() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("sk-polaris-..."))
	if err != nil {
		log.Fatal(err)
	}
	models, err := c.ListModels(context.Background(), true)
	if err != nil {
		log.Fatal(err)
	}
	for _, m := range models.Data {
		fmt.Println(m.ID)
	}
}

func ExampleClient_GetCurrentPrincipal() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("plr_prod_..."))
	if err != nil {
		log.Fatal(err)
	}
	principal, err := c.GetCurrentPrincipal(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(principal.ProjectID)
}

func ExampleClient_CreateHardBudget() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("plr_prod_..."))
	if err != nil {
		log.Fatal(err)
	}
	budget, err := c.CreateHardBudget(context.Background(), &client.CreateHardBudgetRequest{
		Name:       "monthly-production",
		LimitNanos: "250000000000", // exactly USD 250
		Window:     client.BudgetWindowMonthly,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(budget.ID)
}

// This example tells an error of the gateway from a request without an answer.
func ExampleAPIError() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("sk-polaris-..."))
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.CreateChatCompletion(context.Background(), &client.ChatCompletionRequest{
		Model:    "openai/does-not-exist",
		Messages: []client.ChatMessage{{Role: "user", Content: client.NewTextContent("hi")}},
	})
	var apiErr *client.APIError
	var requestErr *client.RequestError
	switch {
	case errors.As(err, &apiErr):
		fmt.Printf("the gateway refused request %s: %s (%s, HTTP %d)\n", apiErr.RequestID, apiErr.Message, apiErr.Code, apiErr.StatusCode)
	case errors.As(err, &requestErr):
		fmt.Printf("no answer: %v\n", requestErr)
	}
}

// This example repeats a request without the risk of a second video.
func ExampleAPIError_retry() {
	c, err := client.New("https://gateway.example.com", client.WithAPIKey("sk-polaris-..."))
	if err != nil {
		log.Fatal(err)
	}
	request := &client.VideoGenerationRequest{Model: "default-video", Prompt: "Waves at night", Duration: 8}
	job, err := c.CreateVideoGeneration(context.Background(), request)

	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
		time.Sleep(apiErr.RetryAfter)
		job, err = c.CreateVideoGenerationWithOptions(context.Background(), request,
			&client.VideoGenerationOptions{IdempotencyKey: apiErr.IdempotencyKey})
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(job.JobID)
}

func canonicalInteractionRequest() *client.InteractionRequest {
	text := "Say hello in one word."
	return &client.InteractionRequest{
		ProtocolVersion: client.CanonicalProtocolVersion,
		Model:           "default-chat",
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
	}
}
