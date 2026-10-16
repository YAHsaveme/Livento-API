package facebookapi

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Facebook stopped returning stream_health for Live Videos created through the API, while the stream
// itself arrives: the Live's DASH preview manifest (dash_preview_url) is a live manifest with video and
// audio and a growing last-video-frame time. When stream_health is absent that manifest is the evidence
// that media is arriving; a reported stream_health (even one this code does not understand) is never
// overridden by it. A frozen or cached manifest must never pass, so the evidence is two reads a moment
// apart whose last video frame has advanced. The whole check stays within 2.5 s so that, after the two Graph
// reads that precede it (ownership check and health, about 1-2.5 s) it still fits the 5 s stream-service call
// deadline: when it cannot finish there is simply no evidence this round and the next poll tries again.
const (
	maxPreviewManifestSize = 256 << 10
	previewFetchTimeout    = 1 * time.Second
	previewTotalTimeout    = 2500 * time.Millisecond
	previewProgressGap     = 1000 * time.Millisecond
	// previewMinVideoMs is the least video that must already have arrived; previewMaxStaleMs how far the
	// last video frame may trail Facebook's own clock, previewMaxFutureMs how far it may lead it; the
	// last frame must advance by previewMinAdvanceMs between the two reads.
	previewMinVideoMs   = 2000
	previewMaxStaleMs   = 15000
	previewMaxFutureMs  = 30000
	previewMinAdvanceMs = 300
	// previewMaxMs bounds every manifest number so no arithmetic can overflow.
	previewMaxMs = int64(1) << 50
)

type previewManifest struct {
	Type                string `xml:"type,attr"`
	FirstAvTimeMs       int64  `xml:"firstAvTimeMs,attr"`
	LastVideoFrameTs    int64  `xml:"lastVideoFrameTs,attr"`
	CurrentServerTimeMs int64  `xml:"currentServerTimeMs,attr"`
	Periods             []struct {
		Sets []struct {
			Mime string `xml:"mimeType,attr"`
			Reps []struct {
				Mime string `xml:"mimeType,attr"`
			} `xml:"Representation"`
		} `xml:"AdaptationSet"`
	} `xml:"Period"`
}

// defaultPreviewAllowed lets the connector fetch only an https URL on Facebook's own CDN hosts, so a
// Graph response can never point it at an internal address.
func defaultPreviewAllowed(u *url.URL) bool {
	if u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, suffix := range []string{".fbcdn.net", ".facebook.com", ".fbsbx.com"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

var errNonPublicAddress = errors.New("preview host resolves to a non-public address")

// publicOnlyControl runs after DNS resolution, on the address actually being dialled, so a host that
// resolves to a loopback, private or link-local address is refused (DNS rebinding).
func publicOnlyControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return errNonPublicAddress
	}
	return nil
}

// newPreviewHTTPClient is deliberately not the Graph client: no OpenTelemetry transport (it would export
// the signed preview URL as a span attribute) and no Authorization header ever reaches the CDN.
func newPreviewHTTPClient(strict bool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// No environment proxy: the dial control below validates the address actually connected to, which with a
	// proxy would be the proxy and not the CDN.
	transport.Proxy = nil
	if strict {
		transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, Control: publicOnlyControl}).DialContext
	}
	return &http.Client{Timeout: previewFetchTimeout, Transport: transport}
}

func (c *Client) fetchPreviewManifest(ctx context.Context, u *url.URL) (previewManifest, string) {
	var manifest previewManifest
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return manifest, "preview=bad_request"
	}
	request.Header.Set("Accept", "application/dash+xml")
	request.Header.Set("User-Agent", "Livento-Platform-Connector/1.0")
	client := *c.previewClient
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 3 || !c.previewAllowed(next.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	response, err := client.Do(request)
	if err != nil {
		return manifest, "preview=fetch_failed " + previewErrorClass(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return manifest, fmt.Sprintf("preview=http_%d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxPreviewManifestSize+1))
	if err != nil || len(body) > maxPreviewManifestSize {
		return manifest, "preview=unreadable"
	}
	if err := xml.Unmarshal(body, &manifest); err != nil {
		return manifest, "preview=not_a_manifest"
	}
	return manifest, ""
}

// previewIngestHealth returns "good" only when the preview manifest proves a live stream with video and
// audio whose last video frame is current AND advancing between two reads. The second value is a short
// log-only reason (never the URL).
func (c *Client) previewIngestHealth(ctx context.Context, raw string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !c.previewAllowed(u) {
		return "", "preview=url_not_allowed"
	}
	ctx, cancel := context.WithTimeout(ctx, previewTotalTimeout)
	defer cancel()
	first, reason := c.fetchPreviewManifest(ctx, u)
	if reason != "" {
		return "", reason
	}
	if health, why := judgePreviewManifest(first); health == "" {
		return "", why
	}
	select {
	case <-time.After(previewProgressGap):
	case <-ctx.Done():
		return "", "preview=timeout"
	}
	second, reason := c.fetchPreviewManifest(ctx, u)
	if reason != "" {
		return "", reason
	}
	health, why := judgePreviewManifest(second)
	if health == "" {
		return "", why
	}
	if advance := second.LastVideoFrameTs - first.LastVideoFrameTs; advance < previewMinAdvanceMs {
		return "", fmt.Sprintf("preview=frozen advance_ms=%d", advance)
	}
	return "good", why
}

func judgePreviewManifest(m previewManifest) (string, string) {
	var video, audio bool
	for _, period := range m.Periods {
		for _, set := range period.Sets {
			mimes := []string{set.Mime}
			for _, rep := range set.Reps {
				mimes = append(mimes, rep.Mime)
			}
			for _, mime := range mimes {
				video = video || strings.HasPrefix(mime, "video/")
				audio = audio || strings.HasPrefix(mime, "audio/")
			}
		}
	}
	for _, value := range []int64{m.FirstAvTimeMs, m.LastVideoFrameTs, m.CurrentServerTimeMs} {
		if value < 0 || value > previewMaxMs {
			return "", "preview=implausible_time"
		}
	}
	switch {
	case m.Type != "dynamic":
		return "", "preview=not_live"
	case !video || !audio:
		return "", fmt.Sprintf("preview=missing_track video=%t audio=%t", video, audio)
	case m.FirstAvTimeMs == 0 || m.CurrentServerTimeMs == 0 || m.LastVideoFrameTs < previewMinVideoMs:
		return "", fmt.Sprintf("preview=too_little_video ms=%d", m.LastVideoFrameTs)
	}
	stale := m.CurrentServerTimeMs - (m.FirstAvTimeMs + m.LastVideoFrameTs)
	switch {
	case stale > previewMaxStaleMs:
		return "", fmt.Sprintf("preview=stale_ms=%d", stale)
	case stale < -previewMaxFutureMs:
		return "", fmt.Sprintf("preview=future_ms=%d", -stale)
	}
	return "good", fmt.Sprintf("preview=good video_ms=%d stale_ms=%d", m.LastVideoFrameTs, stale)
}

// previewErrorClass is the log-only cause of a failed preview fetch. A url.Error carries the request URL (a
// signed preview link), so only its inner error is reported, cut to 100 bytes at a character boundary.
func previewErrorClass(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	text := strings.ToValidUTF8(err.Error(), "")
	if len(text) > 100 {
		text = strings.ToValidUTF8(text[:100], "")
	}
	return "cause=" + strings.ReplaceAll(text, " ", "_")
}
