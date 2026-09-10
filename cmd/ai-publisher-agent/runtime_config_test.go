package main

import "testing"

func TestResolvePublisherLiveKitURL(t *testing.T) {
	tests := []struct {
		name   string
		values []string
		want   string
	}{
		{name: "prefers explicit websocket URL", values: []string{"wss://live.example.vn/", "http://localhost:7880"}, want: "wss://live.example.vn"},
		{name: "converts local HTTP URL", values: []string{"", "http://localhost:7880/"}, want: "ws://localhost:7880"},
		{name: "converts secure HTTP URL", values: []string{"https://live.example.vn"}, want: "wss://live.example.vn"},
		{name: "rejects unsupported scheme", values: []string{"tcp://localhost:7880"}, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := resolvePublisherLiveKitURL(test.values...); got != test.want {
				t.Fatalf("expected %q, got %q", test.want, got)
			}
		})
	}
}
