package facebookapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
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
	if fields != "id,status,ingest_streams{stream_health},dash_preview_url,secure_stream_url" {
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

func TestGetLiveVideoHealthAcceptsSilentAudioBeforeTheHostSpeaks(t *testing.T) {
	// Captured from the blocked static-avatar preparation on 2026-10-14. Facebook
	// was receiving both tracks, but encoded silence used less than 16 kbps.
	const metrics = `{"video_bitrate":4557210,"video_framerate":30.372057,"video_gop_size":2000,"video_height":1920,"video_width":1080,"audio_bitrate":5954.948}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("fields") != "id,status,ingest_streams{stream_health},dash_preview_url,secure_stream_url" {
			t.Errorf("unexpected health request: %s %s", r.Method, r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"live-a","status":"UNPUBLISHED","ingest_streams":{"data":[{"stream_health":` + metrics + `}]}}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v26.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	health, err := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
	if err != nil {
		t.Fatal(err)
	}
	if health.Status != "UNPUBLISHED" || health.StreamHealth != "good" || health.StreamHealthRaw != metrics {
		t.Fatalf("silent preparation was not recognized as receiving both tracks: %+v", health)
	}
}

func TestSilentAudioHealthStillRequiresUsableVideoAndAnAudioSignal(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"silent audio", `{"video_bitrate":4000000,"video_framerate":30,"audio_bitrate":5300}`, "good"},
		{"no audio", `{"video_bitrate":4000000,"video_framerate":30,"audio_bitrate":0}`, "no_signal"},
		{"negative audio", `{"video_bitrate":4000000,"video_framerate":30,"audio_bitrate":-1}`, "no_signal"},
		{"missing audio", `{"video_bitrate":4000000,"video_framerate":30}`, ""},
		{"no video", `{"video_bitrate":0,"video_framerate":30,"audio_bitrate":5300}`, "no_signal"},
		{"weak video", `{"video_bitrate":100000,"video_framerate":30,"audio_bitrate":5300}`, "poor"},
		{"low frame rate", `{"video_bitrate":4000000,"video_framerate":3,"audio_bitrate":5300}`, "poor"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := healthFromMetrics([]byte(c.raw)); got != c.want {
				t.Fatalf("health = %q, want %q", got, c.want)
			}
		})
	}
}

func TestGetLiveVideoHealthExplainsAnEmptyIngestForTheLog(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"live-a","status":"UNPUBLISHED","ingest_streams":{"data":[]}}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v26.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	health, err := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
	if err != nil {
		t.Fatal(err)
	}
	if health.StreamHealth != "" || health.StreamHealthRaw != `no stream_health; status=UNPUBLISHED ingest_streams={"data":[]} dash_preview=false stream_url_sha=e3b0c442 url_parts=unparsable` {
		t.Fatalf("health=%+v", health)
	}
}

func TestGetLiveVideoHealthDiagnosticTruncatesOnARuneBoundary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// 150 two-byte runes put the 200-byte cut inside a character.
		_, _ = w.Write([]byte(`{"id":"live-a","status":"UNPUBLISHED","ingest_streams":{"data":[{"x":"` + strings.Repeat("é", 150) + `"}]}}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v26.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	health, err := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(health.StreamHealthRaw) {
		t.Fatalf("diagnostic is not valid UTF-8: %q", health.StreamHealthRaw)
	}
}

func TestURLPartsFingerprintHidesTheURLButShowsWhichPartDiffers(t *testing.T) {
	a := urlPartsFingerprint("rtmps://live-api-s.facebook.com:443/rtmp/KEY123?s_bl=1&a=tokenA")
	b := urlPartsFingerprint("rtmps://live-api-s.facebook.com:443/rtmp/KEY123?s_bl=1&a=tokenB")
	if strings.Contains(a, "KEY123") || strings.Contains(a, "tokenA") {
		t.Fatalf("fingerprint leaks the URL: %s", a)
	}
	if a == b || !strings.HasPrefix(a, "host=live-api-s.facebook.com:443,key=") {
		t.Fatalf("a=%s b=%s", a, b)
	}
	if urlPartsFingerprint("%%") != "unparsable" {
		t.Fatal("bad URL must not panic")
	}
}

const previewManifestFixture = `<?xml version="1.0"?>
<MPD type="%s" xmlns="urn:mpeg:dash:schema:mpd:2011" firstAvTimeMs="1000000" lastVideoFrameTs="%d" currentServerTimeMs="%d">
  <Period id="p" start="PT0S">
    <AdaptationSet segmentAlignment="true"><Representation id="v" mimeType="video/mp4" width="640" height="360"/></AdaptationSet>
    %s
  </Period>
</MPD>`

const previewAudioSet = `<AdaptationSet mimeType="application/mp4"><Representation id="a" mimeType="audio/mp4"/></AdaptationSet>`

func previewTestClient(t *testing.T, manifest string, graph string) (*Client, *httptest.Server) {
	t.Helper()
	preview := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(manifest))
	}))
	t.Cleanup(preview.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.ReplaceAll(graph, "PREVIEW_URL", preview.URL+"/m.mpd")))
	}))
	t.Cleanup(api.Close)
	client, err := NewClient(Config{BaseURL: api.URL + "/v26.0", HTTPClient: api.Client(), PreviewAllowed: func(*url.URL) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	return client, preview
}

func TestPreviewManifestIsIngestEvidenceWhenStreamHealthIsAbsent(t *testing.T) {
	const graph = `{"id":"live-a","status":"UNPUBLISHED","ingest_streams":[{"id":"1"}],"dash_preview_url":"PREVIEW_URL"}`
	cases := []struct {
		name, manifest, want string
	}{
		{"fresh video and audio", fmt.Sprintf(previewManifestFixture, "dynamic", 156000, 1000000+156000+500, previewAudioSet), "good"},
		{"frames trail the server clock", fmt.Sprintf(previewManifestFixture, "dynamic", 156000, 1000000+156000+60000, previewAudioSet), ""},
		{"no audio", fmt.Sprintf(previewManifestFixture, "dynamic", 156000, 1000000+156000, ""), ""},
		{"too little video", fmt.Sprintf(previewManifestFixture, "dynamic", 500, 1000000+500, previewAudioSet), ""},
		{"not a live manifest", fmt.Sprintf(previewManifestFixture, "static", 156000, 1000000+156000, previewAudioSet), ""},
		{"not xml", "<html>nope", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := previewTestClient(t, tc.manifest, graph)
			health, err := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
			if err != nil {
				t.Fatal(err)
			}
			if health.StreamHealth != tc.want {
				t.Fatalf("health=%q raw=%q, want %q", health.StreamHealth, health.StreamHealthRaw, tc.want)
			}
		})
	}
}

func TestPreviewIsIgnoredWhenStreamHealthIsPresent(t *testing.T) {
	const graph = `{"id":"live-a","status":"UNPUBLISHED","ingest_streams":{"data":[{"stream_health":"poor"}]},"dash_preview_url":"PREVIEW_URL"}`
	client, _ := previewTestClient(t, fmt.Sprintf(previewManifestFixture, "dynamic", 156000, 1000000+156000, previewAudioSet), graph)
	health, err := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
	if err != nil || health.StreamHealth != "poor" {
		t.Fatalf("health=%+v err=%v: a reported stream_health must win over the preview", health, err)
	}
}

func TestPreviewOnlyFetchesFacebookCDNHosts(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://scontent.fsgn2-6.fna.fbcdn.net/x.mpd": true,
		"http://scontent.fna.fbcdn.net/x.mpd":          false,
		"https://example.com/x.mpd":                    false,
		"https://fbcdn.net.evil.example/x.mpd":         false,
		"https://127.0.0.1/x.mpd":                      false,
	} {
		u, err := url.Parse(raw)
		if err != nil || defaultPreviewAllowed(u) != want {
			t.Fatalf("%s allowed=%v, want %v", raw, defaultPreviewAllowed(u), want)
		}
	}
}
