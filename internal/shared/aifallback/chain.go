// Package aifallback asks several AI models in turn, so that one being down or
// out of quota does not disable the features that depend on it.
package aifallback

import (
	"context"
	"errors"
	"log/slog"

	"github.com/mthidayat/dompet-cerdas-go/internal/domain"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/gemini"
)

// Model is what the app asks of an AI model.
type Model interface {
	ClassifyCategory(ctx context.Context, description string, categories []gemini.CategoryCandidate) (gemini.CategoryChoice, error)
	ParseTransaction(ctx context.Context, message string) (*domain.HybridTransactionParseResult, error)
	AnalyzeReceiptVision(ctx context.Context, imageBytes []byte, mimeType string) (string, error)
	GenerateInsights(ctx context.Context, prompt, systemInstruction string) (string, gemini.Usage, error)
	TranscribeAudio(ctx context.Context, audioBytes []byte, mimeType string) (string, error)
}

// Named is a model with the name used for it in logs.
type Named struct {
	Name string
	Model
}

// Chain tries its models in order until one answers.
type Chain []Named

func try[T any](ctx context.Context, chain Chain, call func(Model) (T, error)) (T, error) {
	var none T
	var failures []error
	for _, model := range chain {
		result, err := call(model)
		if err == nil {
			return result, nil
		}
		// "No transaction in this text" is an answer, not a failure.
		if errors.Is(err, gemini.ErrNoTransaction) {
			return none, err
		}
		slog.Warn("AI model failed", "model", model.Name, "error", err)
		failures = append(failures, err)
		if ctx.Err() != nil {
			break
		}
	}
	return none, errors.Join(failures...)
}

func (c Chain) ClassifyCategory(ctx context.Context, description string, categories []gemini.CategoryCandidate) (gemini.CategoryChoice, error) {
	return try(ctx, c, func(m Model) (gemini.CategoryChoice, error) {
		return m.ClassifyCategory(ctx, description, categories)
	})
}

func (c Chain) ParseTransaction(ctx context.Context, message string) (*domain.HybridTransactionParseResult, error) {
	return try(ctx, c, func(m Model) (*domain.HybridTransactionParseResult, error) {
		return m.ParseTransaction(ctx, message)
	})
}

func (c Chain) AnalyzeReceiptVision(ctx context.Context, imageBytes []byte, mimeType string) (string, error) {
	return try(ctx, c, func(m Model) (string, error) {
		return m.AnalyzeReceiptVision(ctx, imageBytes, mimeType)
	})
}

func (c Chain) TranscribeAudio(ctx context.Context, audioBytes []byte, mimeType string) (string, error) {
	return try(ctx, c, func(m Model) (string, error) {
		return m.TranscribeAudio(ctx, audioBytes, mimeType)
	})
}

func (c Chain) GenerateInsights(ctx context.Context, prompt, systemInstruction string) (string, gemini.Usage, error) {
	type insight struct {
		text  string
		usage gemini.Usage
	}
	result, err := try(ctx, c, func(m Model) (insight, error) {
		text, usage, err := m.GenerateInsights(ctx, prompt, systemInstruction)
		return insight{text, usage}, err
	})
	return result.text, result.usage, err
}
