package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"
)

func TestSessionPublisherLiveKitIntegration(t *testing.T) {
	if os.Getenv("LIVENTO_LIVEKIT_INTEGRATION") != "1" {
		t.Skip("set LIVENTO_LIVEKIT_INTEGRATION=1 to run")
	}
	host := resolvePublisherLiveKitURL(os.Getenv("LIVEKIT_WS_URL"), os.Getenv("LIVEKIT_HOST"))
	apiKey := os.Getenv("LIVEKIT_API_KEY")
	apiSecret := os.Getenv("LIVEKIT_API_SECRET")
	if host == "" || apiKey == "" || apiSecret == "" {
		t.Fatal("LiveKit integration credentials are required")
	}

	contextWithTimeout, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sessionID := "integration-" + time.Now().UTC().Format("20060102150405")
	publisher, err := NewSessionPublisher(
		contextWithTimeout,
		sessionID,
		"livento-stream-"+sessionID,
		host,
		apiKey,
		apiSecret,
		10*time.Second,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatalf("connect publisher: %v", err)
	}
	defer publisher.Close()
}
