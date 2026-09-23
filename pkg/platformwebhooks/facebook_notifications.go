package platformwebhooks

import (
	"fmt"
	"strings"
)

// MaxFacebookNotifications bounds work before any receipt is persisted. Meta can
// batch up to 1,000 updates; an oversized batch must not be partially accepted.
const MaxFacebookNotifications = 1000

// FacebookNotification contains exactly one change or messaging event from one
// entry. Payload retains the provider envelope, never the other entries in a batch.
type FacebookNotification struct {
	Object  string
	EntryID string
	Field   string
	Payload map[string]any
}

func (n FacebookNotification) EventType() string {
	return "facebook." + n.Object + "." + n.Field
}

func SplitFacebookNotifications(raw map[string]any) ([]FacebookNotification, error) {
	object, ok := raw["object"].(string)
	if !ok || strings.TrimSpace(object) == "" {
		return nil, fmt.Errorf("Facebook object is required")
	}
	entries, ok := raw["entry"].([]any)
	if !ok || len(entries) == 0 || len(entries) > MaxFacebookNotifications {
		return nil, fmt.Errorf("Facebook entry batch size is invalid")
	}
	notifications := make([]FacebookNotification, 0, len(entries))
	for _, value := range entries {
		entry, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("Facebook entry must be an object")
		}
		id, ok := entry["id"].(string)
		if !ok || strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("Facebook entry ID is required")
		}
		// Only entry-local metadata survives. Each supported array is removed
		// before adding one event, so feed and Messenger contents cannot mix.
		base := make(map[string]any, len(entry))
		for key, value := range entry {
			if key != "changes" && key != "messaging" && key != "standby" {
				base[key] = value
			}
		}
		appendNotification := func(field, collection string, event any) error {
			if len(notifications) >= MaxFacebookNotifications {
				return fmt.Errorf("Facebook notification batch exceeds limit")
			}
			singleEntry := make(map[string]any, len(base)+1)
			for key, value := range base {
				singleEntry[key] = value
			}
			if collection != "" {
				singleEntry[collection] = []any{event}
			}
			notifications = append(notifications, FacebookNotification{
				Object: object, EntryID: id, Field: field,
				Payload: map[string]any{"object": object, "entry": []any{singleEntry}},
			})
			return nil
		}
		before := len(notifications)
		for _, collection := range []string{"changes", "messaging", "standby"} {
			items, present := entry[collection]
			if !present {
				continue
			}
			list, ok := items.([]any)
			if !ok {
				return nil, fmt.Errorf("Facebook %s must be an array", collection)
			}
			for _, item := range list {
				event, ok := item.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("Facebook %s event must be an object", collection)
				}
				field := collection
				if collection == "changes" {
					field, ok = event["field"].(string)
					if !ok || strings.TrimSpace(field) == "" {
						return nil, fmt.Errorf("Facebook change field is required")
					}
				}
				if err := appendNotification(field, collection, event); err != nil {
					return nil, err
				}
			}
		}
		if len(notifications) == before {
			// Retain unknown entry-local events for investigation, without
			// projecting them into a customer session or an AI response.
			if err := appendNotification("entry", "", nil); err != nil {
				return nil, err
			}
		}
	}
	return notifications, nil
}
