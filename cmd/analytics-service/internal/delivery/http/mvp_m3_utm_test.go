package httpdelivery

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMVPM3UTMAllowlistNormalizationAndPersistence(t *testing.T) {
	for _, tc := range []struct{ key, input, want string }{
		{"utm_source", "  FaceBook  ", "facebook"},
		{"utm_medium", "  Paid_Social  ", "paid_social"},
		{"utm_campaign", "  Launch_October  ", "Launch_October"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			repo := &webTrafficHTTPRepositoryStub{}
			h := newWebTrafficHTTPHandler(repo, 4096)
			w := m3CollectUTM(h, tc.key, tc.input)
			if w.Code != http.StatusAccepted || len(repo.events) != 1 {
				t.Fatalf("core UTM field not accepted/persisted: status=%d events=%d body=%s", w.Code, len(repo.events), w.Body.String())
			}
			// Inspect the actual event handed to the repository, not a test copy
			// of the normalization algorithm. Permit ordinary Go or JSON names.
			raw, err := json.Marshal(repo.events[0])
			if err != nil {
				t.Fatal(err)
			}
			var stored map[string]any
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			found := false
			for key, value := range stored {
				if strings.EqualFold(strings.ReplaceAll(key, "_", ""), strings.ReplaceAll(tc.key, "_", "")) && value == tc.want {
					found = true
				}
			}
			if !found {
				t.Errorf("normalized %s=%q missing from persisted event", tc.key, tc.want)
			}
		})
	}
}

func TestMVPM3UTMRejectsDeferredAndNonAttributionFields(t *testing.T) {
	for _, key := range []string{"utm_content", "utm_term", "first_touch", "last_touch", "multi_touch", "email", "visitor_account_link"} {
		t.Run(key, func(t *testing.T) {
			repo := &webTrafficHTTPRepositoryStub{}
			w := m3CollectUTM(newWebTrafficHTTPHandler(repo, 4096), key, "untrusted")
			if w.Code != http.StatusBadRequest || len(repo.events) != 0 {
				t.Fatalf("non-MVP dimension accepted: status=%d stored=%d", w.Code, len(repo.events))
			}
		})
	}
}

func m3CollectUTM(h *WebTrafficIngestHandler, key, value string) *httptest.ResponseRecorder {
	event := map[string]any{
		"event_id": "8ad6815c-0b54-4aa8-96c8-8c7896fbce60", "event_type": "page_view",
		"session_id": "69add858-13ec-43bb-8c3c-ae056a79d590", "path": "/",
		"device_class": "desktop", "occurred_at": "2026-08-31T08:59:59Z", key: value,
	}
	raw, _ := json.Marshal(map[string]any{"events": []any{event}})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/analytics/web-traffic/events", strings.NewReader(string(raw)))
	r.Header.Set("Origin", "https://livento.vn")
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: webAnalyticsConsentCookie, Value: "granted"})
	w := httptest.NewRecorder()
	h.Collect(w, r)
	return w
}
