package eventbus

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/livento/livento/pkg/config"
)

func TestCheckKafkaBrokersRejectsEmptyConfig(t *testing.T) {
	err := CheckKafkaBrokers(context.Background(), config.KafkaConfig{Brokers: []string{"", "  "}})
	if !errors.Is(err, ErrNoKafkaBrokers) {
		t.Fatalf("error = %v, want ErrNoKafkaBrokers", err)
	}
}

func TestCheckKafkaBrokersAcceptsReachableBroker(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()

	accepted := make(chan struct{})
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			close(accepted)
			_ = conn.Close()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := CheckKafkaBrokers(ctx, config.KafkaConfig{Brokers: []string{"127.0.0.1:1", listener.Addr().String()}}); err != nil {
		t.Fatalf("check brokers: %v", err)
	}

	select {
	case <-accepted:
	case <-time.After(time.Second):
		t.Fatal("health check did not connect to the reachable broker")
	}
}
