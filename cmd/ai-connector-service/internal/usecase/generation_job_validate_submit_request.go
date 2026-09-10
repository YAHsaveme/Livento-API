package usecase

import (
	"encoding/json"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func validateSubmitRequest(req domain.SubmitJobRequest) error {
	if req.IdempotencyKey == "" {
		return fmt.Errorf("idempotency_key is required")
	}
	if req.Input.Type == "" {
		return fmt.Errorf("input.type is required")
	}
	if req.Input.Script == "" {
		return fmt.Errorf("input.script is required")
	}
	if req.Input.Language == "" {
		return fmt.Errorf("input.language is required")
	}
	return nil
}

// remarshal re-encodes a map[string]any into a concrete typed struct.
// This is the idiomatic way to convert generic JSON payload maps.
func remarshal(src any, dst any) error {
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func cloneMetadata(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func copyIntPtr(in *int) *int {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func copyBoolPtr(in *bool) *bool {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func copyPlaybackConfig(in *domain.PlaybackConfig) *domain.PlaybackConfig {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}
