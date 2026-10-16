package facebookapi

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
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

// previewTestClient serves manifests from next(n), n being the 0-based read count, and a Graph answer whose
// dash_preview_url points at it.
func previewTestClient(t *testing.T, next func(n int) string, graph string) *Client {
	t.Helper()
	var reads atomic.Int32
	preview := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("the Graph token reached the preview host")
		}
		_, _ = w.Write([]byte(next(int(reads.Add(1)) - 1)))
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
	return client
}

func manifestAt(kind string, lastFrameMs, serverMs int64, audio string) string {
	return fmt.Sprintf(previewManifestFixture, kind, lastFrameMs, serverMs, audio)
}

// pollSeq reads a Live's health len(frames) times, 5 s apart on a fake clock, one manifest read per call.
func pollSeq(t *testing.T, kind string, audio string, frames []int64, gap time.Duration) []string {
	t.Helper()
	const graph = `{"id":"live-a","status":"UNPUBLISHED","ingest_streams":[{"id":"1"}],"dash_preview_url":"PREVIEW_URL"}`
	client := previewTestClient(t, func(n int) string {
		return manifestAt(kind, frames[n], 1000000+frames[n]+500, audio)
	}, graph)
	clock := time.Unix(1_800_000_000, 0)
	client.now = func() time.Time { return clock }
	var out []string
	for range frames {
		health, err := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, health.StreamHealth)
		clock = clock.Add(gap)
	}
	return out
}

func TestPreviewManifestIsIngestEvidenceOnceFramesAdvanceBetweenPolls(t *testing.T) {
	advancing := []int64{156000, 158000, 160000, 162000}
	for name, tc := range map[string]struct {
		kind, audio string
		frames      []int64
		gap         time.Duration
		want        []string
	}{
		"baseline then good":                 {"dynamic", previewAudioSet, advancing, 5 * time.Second, []string{"", "good", "good", "good"}},
		"frozen manifest never passes":       {"dynamic", previewAudioSet, []int64{156000, 156000, 156000, 156000}, 5 * time.Second, []string{"", "", "", ""}},
		"advance too small":                  {"dynamic", previewAudioSet, []int64{156000, 156400, 156800}, 5 * time.Second, []string{"", "", ""}},
		"polls closer than 3 s reuse":        {"dynamic", previewAudioSet, []int64{156000, 156000, 158000}, 1 * time.Second, []string{"", "", ""}},
		"baseline older than 60 s":           {"dynamic", previewAudioSet, advancing, 90 * time.Second, []string{"", "", "", ""}},
		"no audio":                           {"dynamic", "", advancing, 5 * time.Second, []string{"", "", "", ""}},
		"not a live manifest":                {"static", previewAudioSet, advancing, 5 * time.Second, []string{"", "", "", ""}},
		"too little video until 2 s arrived": {"dynamic", previewAudioSet, []int64{500, 2500, 4500}, 5 * time.Second, []string{"", "", "good"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := pollSeq(t, tc.kind, tc.audio, tc.frames, tc.gap)
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPreviewReusesTheLastVerdictForAPollRightBehindAnother(t *testing.T) {
	// 5 s apart: baseline, good; then a call 1 s later repeats "good" without a new comparison.
	const graph = `{"id":"live-a","status":"UNPUBLISHED","ingest_streams":[{"id":"1"}],"dash_preview_url":"PREVIEW_URL"}`
	frames := []int64{156000, 158000, 158000}
	client := previewTestClient(t, func(n int) string { return manifestAt("dynamic", frames[n], 1000000+frames[n]+500, previewAudioSet) }, graph)
	clock := time.Unix(1_800_000_000, 0)
	client.now = func() time.Time { return clock }
	var got []string
	for _, step := range []time.Duration{5 * time.Second, 1 * time.Second, 0} {
		health, _ := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
		got = append(got, health.StreamHealth)
		clock = clock.Add(step)
	}
	if fmt.Sprint(got) != fmt.Sprint([]string{"", "good", "good"}) {
		t.Fatalf("got %q", got)
	}
}

func TestPreviewFramesFarFromTheServerClockNeverPass(t *testing.T) {
	const graph = `{"id":"live-a","status":"UNPUBLISHED","ingest_streams":[{"id":"1"}],"dash_preview_url":"PREVIEW_URL"}`
	for name, offset := range map[string]int64{"trailing": 60000, "leading": -60000} {
		t.Run(name, func(t *testing.T) {
			client := previewTestClient(t, func(n int) string {
				ts := int64(156000 + n*2000)
				return manifestAt("dynamic", ts, 1000000+ts+offset, previewAudioSet)
			}, graph)
			clock := time.Unix(1_800_000_000, 0)
			client.now = func() time.Time { return clock }
			for range 3 {
				health, _ := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
				if health.StreamHealth != "" {
					t.Fatalf("%s manifest passed: %+v", name, health)
				}
				clock = clock.Add(5 * time.Second)
			}
		})
	}
}

func TestPreviewNeverOverridesAReportedStreamHealth(t *testing.T) {
	good := func(n int) string {
		ts := int64(156000 + n*2000)
		return manifestAt("dynamic", ts, 1000000+ts, previewAudioSet)
	}
	for name, graph := range map[string]string{
		"recognised":   `{"id":"live-a","status":"UNPUBLISHED","ingest_streams":{"data":[{"stream_health":"poor"}]},"dash_preview_url":"PREVIEW_URL"}`,
		"unrecognised": `{"id":"live-a","status":"UNPUBLISHED","ingest_streams":{"data":[{"stream_health":{"level":"GOOD"}}]},"dash_preview_url":"PREVIEW_URL"}`,
	} {
		t.Run(name, func(t *testing.T) {
			client := previewTestClient(t, good, graph)
			health, err := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
			if err != nil || health.StreamHealth == "good" {
				t.Fatalf("health=%+v err=%v: a reported stream_health must not be replaced by the preview", health, err)
			}
		})
	}
}

func TestPreviewManifestRejectsImplausibleNumbers(t *testing.T) {
	m := previewManifest{Type: "dynamic", FirstAvTimeMs: 1000000, LastVideoFrameTs: 5000, CurrentServerTimeMs: 1005000}
	m.Periods = append(m.Periods, struct {
		Sets []struct {
			Mime string `xml:"mimeType,attr"`
			Reps []struct {
				Mime string `xml:"mimeType,attr"`
			} `xml:"Representation"`
		} `xml:"AdaptationSet"`
	}{})
	for name, mutate := range map[string]func(*previewManifest){
		"negative": func(m *previewManifest) { m.LastVideoFrameTs = -5 },
		"huge":     func(m *previewManifest) { m.CurrentServerTimeMs = int64(1) << 62 },
	} {
		bad := m
		mutate(&bad)
		if health, why := judgePreviewManifest(bad); health != "" || !strings.Contains(why, "implausible") {
			t.Fatalf("%s: health=%q why=%q", name, health, why)
		}
	}
}

func TestPreviewOnlyFetchesFacebookCDNHostsOnPublicAddresses(t *testing.T) {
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
	for address, public := range map[string]bool{
		"157.240.1.1:443": true, "127.0.0.1:443": false, "10.0.0.5:443": false, "169.254.169.254:80": false,
		"192.168.1.1:443": false, "[::1]:443": false, "[fe80::1]:443": false, "0.0.0.0:443": false,
	} {
		if err := publicOnlyControl("tcp", address, nil); (err == nil) != public {
			t.Fatalf("%s public=%v err=%v", address, public, err)
		}
	}
}

func TestPreviewErrorClassIsAFixedWordNeverErrorText(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"timeout":     {fmt.Errorf("wrap: %w", context.DeadlineExceeded), "cause=timeout"},
		"dns":         {&net.DNSError{Err: "no such host", Name: "secret.example"}, "cause=dns"},
		"refused":     {&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "cause=refused"},
		"unreachable": {&net.OpError{Op: "dial", Err: syscall.ENETUNREACH}, "cause=unreachable"},
		"reset":       {io.EOF, "cause=reset"},
		"tls":         {x509.UnknownAuthorityError{}, "cause=tls"},
		"non public":  {fmt.Errorf("dial: %w", errNonPublicAddress), "cause=non_public_address"},
		"other":       {errors.New("https://x/secret-path?token=abc failed"), "cause=other"},
	} {
		if got := previewErrorClass(tc.err); got != tc.want {
			t.Fatalf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

// A redirect whose Location is malformed puts that Location into Go's own error text; the log must not.
func TestPreviewErrorClassDoesNotLeakAMalformedRedirectLocation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/secret-path%zz?token=abc")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	_, err := http.Get(server.URL)
	if err == nil || !strings.Contains(err.Error(), "token=abc") {
		t.Fatalf("setup: expected Go's error to embed the Location, got %v", err)
	}
	if got := previewErrorClass(err); got != "cause=other" {
		t.Fatalf("log value %q", got)
	}
}

func TestPreviewReplayedOlderSnapshotsNeverPass(t *testing.T) {
	// 158000 -> 156000 -> 158000 never exceeds the largest frame time seen, so it must never pass.
	got := pollSeq(t, "dynamic", previewAudioSet, []int64{158000, 156000, 158000, 158000}, 5*time.Second)
	if fmt.Sprint(got) != fmt.Sprint([]string{"", "", "", ""}) {
		t.Fatalf("got %q", got)
	}
}

func TestPreviewNewEpochNeedsItsOwnProgress(t *testing.T) {
	const graph = `{"id":"live-a","status":"UNPUBLISHED","ingest_streams":[{"id":"1"}],"dash_preview_url":"PREVIEW_URL"}`
	epoch := func(first int64, last int64) string {
		return fmt.Sprintf(previewManifestFixture, "dynamic", last, first+last+500, previewAudioSet)
	}
	client := previewTestClient(t, func(n int) string {
		switch n {
		case 0:
			return epoch(1000000, 156000)
		case 1:
			return epoch(1000000, 158000)
		default:
			return epoch(2000000, 160000) // a new stream epoch, read right after a good poll
		}
	}, graph)
	clock := time.Unix(1_800_000_000, 0)
	client.now = func() time.Time { return clock }
	var got []string
	for _, step := range []time.Duration{5 * time.Second, 1 * time.Second, 0} {
		health, _ := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
		got = append(got, health.StreamHealth)
		clock = clock.Add(step)
	}
	if fmt.Sprint(got) != fmt.Sprint([]string{"", "good", ""}) {
		t.Fatalf("got %q: a new epoch must not inherit the previous 'good'", got)
	}
}
