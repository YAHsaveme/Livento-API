package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPrepareSpeechCanaryUsesBoundedNonCommercialData(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		encoded, _ := json.Marshal(body)
		if strings.Contains(string(encoded), "price") || strings.Contains(string(encoded), "promotion") {
			t.Errorf("canary must not include commercial price or promotion claims: %s", encoded)
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/plan/create") {
			_, _ = fmt.Fprint(w, `{"success":true,"data":{"ok":true}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"success":true,"data":{"ok":true}}`)
	}))
	defer server.Close()

	api := newHTTPLiventoAPI(server.URL+"/api/v1", "access-token", time.Second)
	if err := api.PrepareSpeechCanary(context.Background(), "tenant-1", "session-1"); err != nil {
		t.Fatalf("PrepareSpeechCanary: %v", err)
	}
	want := []string{
		"/api/v1/workspaces/tenant-1/ai-runtime/sessions/session-1/attach",
		"/api/v1/workspaces/tenant-1/ai-runtime/sessions/session-1/plan/create",
	}
	if len(paths) != len(want) || paths[0] != want[0] || paths[1] != want[1] {
		t.Fatalf("paths = %#v, want %#v", paths, want)
	}
}

func TestVerifyCommentSpeechSubscribesBeforeMutationAndRequiresAnswerCompletion(t *testing.T) {
	commentSubmitted := make(chan struct{})
	var closeComment sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access-token" {
			t.Errorf("authorization header was not set")
		}
		switch {
		case strings.Contains(r.URL.Path, "/realtime/workspaces/"):
			if r.URL.Query().Get("replay") != "false" || !strings.Contains(r.URL.Query().Get("event_types"), speechFinishedEvent) {
				t.Errorf("unexpected SSE query: %s", r.URL.RawQuery)
			}
			flusher, ok := w.(http.Flusher)
			if !ok {
				t.Fatal("test server does not support flushing")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: connected\ndata: {}\n\n")
			flusher.Flush()
			select {
			case <-commentSubmitted:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprintf(
				w,
				"event: %s\ndata: {\"payload\":{\"event\":{\"action\":\"answer_fact\",\"state\":\"completed\"}}}\n\n",
				speechFinishedEvent,
			)
			flusher.Flush()
		case strings.HasSuffix(r.URL.Path, "/events"):
			var request struct {
				Events []struct {
					EventID string `json:"event_id"`
					Type    string `json:"type"`
				} `json:"events"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode viewer event: %v", err)
			}
			if len(request.Events) != 1 || request.Events[0].EventID != "event-1" || request.Events[0].Type != "viewer.comment" {
				t.Errorf("unexpected viewer event: %#v", request.Events)
			}
			closeComment.Do(func() { close(commentSubmitted) })
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"success":true,"data":{"accepted":1,"duplicate":0,"rejected":0}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	api := newHTTPLiventoAPI(server.URL+"/api/v1", "access-token", time.Second)
	err := api.VerifyCommentSpeech(
		context.Background(),
		"tenant-1",
		"session-1",
		"event-1",
		time.Unix(1_700_000_000, 0),
		2*time.Second,
	)
	if err != nil {
		t.Fatalf("VerifyCommentSpeech: %v", err)
	}
}

func TestVerifyCommentSpeechRejectsInvalidIdentityBeforeNetworkMutation(t *testing.T) {
	api := newHTTPLiventoAPI("https://api.example.test/api/v1", "access-token", time.Second)
	err := api.VerifyCommentSpeech(
		context.Background(),
		"tenant-1",
		"session-1",
		" ",
		time.Unix(1_700_000_000, 0),
		time.Second,
	)
	if err == nil || !strings.Contains(err.Error(), "IDs are required") {
		t.Fatalf("invalid event ID error = %v", err)
	}
}

func TestVerifyCommentSpeechRequiresExactlyOneAcceptedEvent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/realtime/workspaces/") {
			flusher, ok := w.(http.Flusher)
			if !ok {
				t.Fatal("test server does not support flushing")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: connected\ndata: {}\n\n")
			flusher.Flush()
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"success":true,"data":{"accepted":0,"duplicate":1,"rejected":0}}`)
	}))
	defer server.Close()

	api := newHTTPLiventoAPI(server.URL+"/api/v1", "access-token", time.Second)
	err := api.VerifyCommentSpeech(
		context.Background(),
		"tenant-1",
		"session-1",
		"event-1",
		time.Unix(1_700_000_000, 0),
		time.Second,
	)
	if err == nil || !strings.Contains(err.Error(), "not accepted exactly once") {
		t.Fatalf("duplicate event error = %v", err)
	}
}

func TestEvaluateSpeechCanaryEventFailsClosed(t *testing.T) {
	success := []byte(`{"payload":{"event":{"action":"answer_cluster","state":"completed"}}}`)
	if terminal, err := evaluateSpeechCanaryEvent(speechFinishedEvent, success); !terminal || err != nil {
		t.Fatalf("completed answer = terminal %t, err %v", terminal, err)
	}
	if terminal, err := evaluateSpeechCanaryEvent(speechFinishedEvent, []byte(`{"payload":{"event":{"action":"speak_hook","state":"completed"}}}`)); terminal || err != nil {
		t.Fatalf("opening hook must be ignored, terminal %t, err %v", terminal, err)
	}
	for _, eventType := range []string{speechFailedEvent, terminalFailureEvent} {
		if terminal, err := evaluateSpeechCanaryEvent(eventType, nil); !terminal || err == nil {
			t.Fatalf("%s must fail closed, terminal %t, err %v", eventType, terminal, err)
		}
	}
}
