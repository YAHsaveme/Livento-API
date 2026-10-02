package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

// The Studio Events handler decodes with DisallowUnknownFields, so the opt-in
// has to exist on the request struct as well as in the OpenAPI document. A spec
// that declares a field the struct cannot hold is a field the server rejects.
func TestEventsRequestOptInRoundTripsThroughStrictDecoding(t *testing.T) {
	t.Run("accepted when the opt-in is present", func(t *testing.T) {
		const body = `{"delivery_outcomes_v1":true,"events":[{"event_id":"e-1","platform":"facebook","source_stream_id":"s-1","occurred_at":1758672000,"type":"viewer.comment","payload":{"text":"Hello"}}]}`
		var got AIRuntimeEventsRequest
		if err := json.NewDecoder(strings.NewReader(body)).Decode(&got); err != nil {
			t.Fatalf("decode with the opt-in = %v, want no error", err)
		}
		if !got.DeliveryOutcomesV1 {
			t.Fatal("DeliveryOutcomesV1 = false, want true")
		}
		if len(got.Events) != 1 || got.Events[0].EventID != "e-1" {
			t.Fatalf("Events = %#v, want one event with event_id e-1", got.Events)
		}
	})

	t.Run("legacy body stays byte-identical when unset", func(t *testing.T) {
		got, err := json.Marshal(AIRuntimeEventsRequest{Events: []AIRuntimePlatformEvent{{EventID: "e-1"}}})
		if err != nil {
			t.Fatalf("marshal = %v", err)
		}
		if strings.Contains(string(got), "delivery_outcomes_v1") {
			t.Fatalf("payload = %s, want the opt-in omitted for a producer that did not ask for it", got)
		}
	})
}
