package facebookapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetLiveVideoHealthReadsOnlyHealthFieldsAndNeverTheStreamURL(t *testing.T) {
	var fields string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fields = r.URL.Query().Get("fields")
		_, _ = w.Write([]byte(`{"id":"live-a","status":"UNPUBLISHED","secure_stream_url":"rtmps://x/y","ingest_streams":{"data":[{"stream_health":""},{"stream_health":"GOOD"}]}}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v26.0"})
	if err != nil {
		t.Fatal(err)
	}
	health, err := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
	if err != nil || health.ID != "live-a" || health.Status != "UNPUBLISHED" || health.StreamHealth != "GOOD" {
		t.Fatalf("health=%+v err=%v", health, err)
	}
	if fields != "id,status,ingest_streams{stream_health}" {
		t.Fatalf("fields = %q", fields)
	}
	if _, err := client.GetLiveVideoHealth(context.Background(), "", "live-a"); err == nil {
		t.Fatal("missing token accepted")
	}
}

func TestFirstStreamHealthToleratesTheShapesGraphReturns(t *testing.T) {
	cases := []struct{ raw, want, sample string }{
		{`{"data":[{"stream_health":""},{"stream_health":"GOOD"}]}`, "GOOD", `""`},
		{`[{"stream_health":"EXCELLENT"}]`, "EXCELLENT", `"EXCELLENT"`},
		{`[{"stream_health":{"level":"GOOD"}}]`, "", `{"level":"GOOD"}`}, // no measurements: unknown
		{`[]`, "", ""},
		{`"unexpected"`, "", ""},
		{``, "", ""},
		{`null`, "", ""},
	}
	for _, c := range cases {
		got, sample := firstStreamHealth([]byte(c.raw))
		if got != c.want || sample != c.sample {
			t.Errorf("firstStreamHealth(%s) = %q, %q; want %q, %q", c.raw, got, sample, c.want, c.sample)
		}
	}
}

func TestHealthFromMetricsReadsTheRealGraphMeasurements(t *testing.T) {
	cases := map[string]string{
		// verbatim from the first real run
		`{"video_bitrate":4812337,"video_framerate":32.188843,"video_gop_size":2000,"video_height":1920,"video_width":1080,"audio_bitrate":157540.77}`: "good",
		`{"video_bitrate":0,"video_framerate":0,"audio_bitrate":0}`:                                                                                    "no_signal",
		`{"video_bitrate":4000000,"video_framerate":30,"audio_bitrate":0}`:                                                                             "no_signal",
		`{"video_bitrate":100000,"video_framerate":30,"audio_bitrate":157540}`:                                                                         "poor",
		`{"video_bitrate":4000000,"video_framerate":3,"audio_bitrate":157540}`:                                                                         "poor",
		`{"video_bitrate":4000000,"audio_bitrate":157540}`:                                                                                             "good",
		`{"level":"GOOD"}`: "",
		`[]`:               "",
	}
	for raw, want := range cases {
		if got := healthFromMetrics([]byte(raw)); got != want {
			t.Errorf("healthFromMetrics(%s) = %q, want %q", raw, got, want)
		}
	}
	got, sample := firstStreamHealth([]byte(`[{"stream_health":{"video_bitrate":4812337,"video_framerate":32,"audio_bitrate":157540}}]`))
	if got != "good" || sample == "" {
		t.Errorf("end to end: got %q sample %q", got, sample)
	}
}
