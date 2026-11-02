package main

import (
	"errors"
	"log/slog"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

// buildProductIntake builds the product-intake service. main calls it ONLY when LIVENTO_PRODUCT_INTAKE_ENABLED is on. Flag on with
// no Runtime internal token (or a Runtime client that cannot extract) is an error: the service refuses to start half-configured.
func buildProductIntake(repo domain.ProductIntakeRepository, runtime any, getenv func(string) string, logger *slog.Logger) (*usecase.ProductIntakeService, error) {
	if strings.TrimSpace(getenv("AI_RUNTIME_INTERNAL_TOKEN")) == "" {
		return nil, errors.New("AI_RUNTIME_INTERNAL_TOKEN is required when LIVENTO_PRODUCT_INTAKE_ENABLED is on")
	}
	extractor, ok := runtime.(usecase.ProductIntakeExtractor)
	if !ok {
		return nil, errors.New("the AI Runtime client cannot extract product intake facts")
	}
	return usecase.NewProductIntakeService(repo, extractor, logger), nil
}
