package platformwebhooks

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSplitFacebookNotificationsIsolatesEveryEntryAndCollection(t *testing.T) {
	_, raw, err := ParseFacebookPayload([]byte(`{"object":"page","entry":[{"id":"9007199254740993","time":1710000000,"changes":[{"field":"feed","value":{"comment_id":9007199254740993}},{"field":"live_videos","value":{"id":"live-1"}}],"messaging":[{"message":{"mid":"m-1"}},{"message":{"mid":"m-2"}}],"standby":[{"message":{"mid":"m-3"}}]},{"id":"page-2","time":1710000000,"changes":[{"field":"feed","value":{"message":"second-page"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := SplitFacebookNotifications(raw)
	if err != nil || len(notifications) != 6 {
		t.Fatalf("split = %d, %v", len(notifications), err)
	}
	for i, notification := range notifications {
		entries := notification.Payload["entry"].([]any)
		if len(entries) != 1 {
			t.Fatal("receipt retained a batch")
		}
		entry := entries[0].(map[string]any)
		collections := 0
		for _, name := range []string{"changes", "messaging", "standby"} {
			if values, ok := entry[name]; ok {
				collections++
				if len(values.([]any)) != 1 {
					t.Fatal("receipt retained multiple events")
				}
			}
		}
		if collections != 1 || entry["id"] != notification.EntryID {
			t.Fatalf("invalid isolated notification: %+v", notification)
		}
		encoded, _ := json.Marshal(notification.Payload)
		if i < 5 && strings.Contains(string(encoded), "second-page") {
			t.Fatal("another Page's payload leaked into the receipt")
		}
	}
	encoded, _ := json.Marshal(notifications[0].Payload)
	if !strings.Contains(string(encoded), `"comment_id":9007199254740993`) {
		t.Fatalf("large numeric ID lost precision: %s", encoded)
	}
}

func TestSplitFacebookNotificationsRejectsWholeMalformedBatch(t *testing.T) {
	for _, body := range []string{
		`{}`, `{"object":"page","entry":[]}`,
		`{"object":"page","entry":[{"id":"p","changes":{}}]}`,
		`{"object":"page","entry":[{"id":"p","changes":[{"field":"feed","value":{}}]},{"changes":[]}]}`,
		`{"object":"page","entry":[{"id":"p","messaging":[null]}]}`,
		`{"object":"page","entry":[{"id":"p","changes":[{"value":{}}]}]}`,
	} {
		t.Run(body, func(t *testing.T) {
			_, raw, err := ParseFacebookPayload([]byte(body))
			if err != nil {
				return // Typed envelope validation may reject malformed arrays first.
			}
			if notifications, err := SplitFacebookNotifications(raw); err == nil || notifications != nil {
				t.Fatalf("malformed batch produced %d notifications: %v", len(notifications), err)
			}
		})
	}
}

func TestSplitFacebookNotificationsBoundsTotalUpdates(t *testing.T) {
	for _, count := range []int{1000, 1001} {
		items := make([]any, count)
		for i := range items {
			items[i] = map[string]any{"field": "feed", "value": map[string]any{}}
		}
		input := map[string]any{"object": "page", "entry": []any{map[string]any{"id": "p", "changes": items}}}
		notifications, err := SplitFacebookNotifications(input)
		if count == 1000 && (err != nil || len(notifications) != count) {
			t.Fatalf("valid maximum batch failed: %v", err)
		}
		if count == 1001 && (err == nil || notifications != nil) {
			t.Fatal("oversized batch was partially accepted")
		}
	}
}
