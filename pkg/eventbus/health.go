package eventbus

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/livento/livento/pkg/config"
)

var ErrNoKafkaBrokers = errors.New("no Kafka brokers are configured")

// CheckKafkaBrokers succeeds when at least one configured broker accepts a
// Kafka connection. Callers should provide a short context deadline.
func CheckKafkaBrokers(ctx context.Context, cfg config.KafkaConfig) error {
	dialer, err := NewKafkaDialer(cfg)
	if err != nil {
		return err
	}
	var lastErr error
	configured := 0
	for _, broker := range cfg.Brokers {
		broker = strings.TrimSpace(broker)
		if broker == "" {
			continue
		}
		configured++

		conn, err := dialer.DialContext(ctx, "tcp", broker)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}

	if configured == 0 {
		return ErrNoKafkaBrokers
	}
	return fmt.Errorf("all Kafka brokers are unavailable: %w", lastErr)
}
