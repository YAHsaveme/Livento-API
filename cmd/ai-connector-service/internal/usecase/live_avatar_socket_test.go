package usecase

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestLiveAvatarSocketManagerWaitsForConnectedAndChunksSpeech(t *testing.T) {
	t.Parallel()
	events := make(chan map[string]any, 8)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		if err := conn.WriteJSON(map[string]any{"type": "session.state_updated", "state": "connected"}); err != nil {
			t.Errorf("write connected event: %v", err)
			return
		}
		for {
			var event map[string]any
			if err := conn.ReadJSON(&event); err != nil {
				return
			}
			events <- event
		}
	}))
	defer server.Close()

	manager := NewLiveAvatarSocketManager(LiveAvatarSocketManagerOptions{
		AllowInsecureLocal: true,
		ConnectTimeout:     2 * time.Second,
		KeepAliveInterval:  time.Hour,
	})
	defer manager.CloseAll()
	if err := manager.Connect(context.Background(), LiveAvatarTransportRef{
		SessionID:       "db-session",
		TenantID:        "tenant",
		StreamSessionID: "stream",
	}, LiveAvatarTransportStart{
		WebSocketURL:       "ws" + strings.TrimPrefix(server.URL, "http"),
		LiveKitURL:         "wss://room.livekit.cloud",
		LiveKitClientToken: "viewer-token",
		MaxDurationSeconds: 60,
	}); err != nil {
		t.Fatalf("connect: %v", err)
	}
	pcm := make([]byte, liveAvatarFirstPCMChunk+10)
	eventID, err := manager.Speak(context.Background(), "tenant", "stream", pcm)
	if err != nil {
		t.Fatalf("speak: %v", err)
	}
	first := <-events
	second := <-events
	ended := <-events
	if first["type"] != "agent.speak" || second["type"] != "agent.speak" || ended["type"] != "agent.speak_end" {
		t.Fatalf("unexpected event sequence: %#v %#v %#v", first, second, ended)
	}
	if first["event_id"] != eventID || second["event_id"] != eventID || ended["event_id"] != eventID {
		t.Fatal("one utterance must use one event_id")
	}
	firstAudio, err := base64.StdEncoding.DecodeString(first["audio"].(string))
	if err != nil || len(firstAudio) != liveAvatarFirstPCMChunk {
		t.Fatalf("unexpected first audio chunk: len=%d err=%v", len(firstAudio), err)
	}
}
