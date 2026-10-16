package facebookapi

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Facebook stopped returning stream_health for Live Videos created through the API, while the stream
// itself arrives: the Live's DASH preview manifest (dash_preview_url) is a live manifest with video and
// audio and a growing last-video-frame time. When stream_health is absent that manifest is the evidence
// that media is arriving; when stream_health is present it is still the only thing used.
const (
	maxPreviewManifestSize = 256 << 10
	previewFetchTimeout    = 5 * time.Second
	// previewMinVideoMs is the least video that must already have arrived; previewMaxStaleMs how far the
	// last video frame may trail Facebook's own clock (both read from the manifest, so no clock skew).
	previewMinVideoMs = 2000
	previewMaxStaleMs = 15000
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

// previewIngestHealth returns "good" when the preview manifest proves a live stream with video and
// audio whose last video frame is current, otherwise "". The second value is a short log-only reason
// (never the URL).
func (c *Client) previewIngestHealth(ctx context.Context, raw string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !c.previewAllowed(u) {
		return "", "preview=url_not_allowed"
	}
	ctx, cancel := context.WithTimeout(ctx, previewFetchTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", "preview=bad_request"
	}
	request.Header.Set("Accept", "application/dash+xml")
	request.Header.Set("User-Agent", "Livento-Platform-Connector/1.0")
	client := *c.httpClient
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 3 || !c.previewAllowed(next.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	response, err := client.Do(request)
	if err != nil {
		return "", "preview=fetch_failed"
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return "", fmt.Sprintf("preview=http_%d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxPreviewManifestSize+1))
	if err != nil || len(body) > maxPreviewManifestSize {
		return "", "preview=unreadable"
	}
	var manifest previewManifest
	if err := xml.Unmarshal(body, &manifest); err != nil {
		return "", "preview=not_a_manifest"
	}
	return judgePreviewManifest(manifest)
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
	switch {
	case m.Type != "dynamic":
		return "", "preview=not_live"
	case !video || !audio:
		return "", fmt.Sprintf("preview=missing_track video=%t audio=%t", video, audio)
	case m.FirstAvTimeMs <= 0 || m.CurrentServerTimeMs <= 0 || m.LastVideoFrameTs < previewMinVideoMs:
		return "", fmt.Sprintf("preview=too_little_video ms=%d", m.LastVideoFrameTs)
	}
	stale := m.CurrentServerTimeMs - (m.FirstAvTimeMs + m.LastVideoFrameTs)
	if stale > previewMaxStaleMs {
		return "", fmt.Sprintf("preview=stale_ms=%d", stale)
	}
	return "good", fmt.Sprintf("preview=good video_ms=%d stale_ms=%d", m.LastVideoFrameTs, stale)
}
