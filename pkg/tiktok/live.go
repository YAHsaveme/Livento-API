package tiktok

import (
	"fmt"
	"net/url"
	"strings"
)

const DefaultLiveEmbedBaseURL = "https://www.tiktok.com/embed/live/"

// LiveEmbedOptions controls the embeddable TikTok LIVE player URL.
type LiveEmbedOptions struct {
	Username    string
	EmbedDomain string
	Autoplay    *bool
	Muted       *bool
	Controls    *bool
}

// BuildLiveEmbedURL builds the official TikTok LIVE embed URL for an existing
// creator LIVE room. It does not create or start a LIVE room.
func BuildLiveEmbedURL(opts LiveEmbedOptions) (string, error) {
	username := strings.TrimSpace(opts.Username)
	username = strings.TrimPrefix(username, "@")
	if username == "" {
		return "", fmt.Errorf("username is required")
	}
	domain := strings.TrimSpace(opts.EmbedDomain)
	if domain == "" {
		return "", fmt.Errorf("embed_domain is required")
	}

	base := strings.TrimRight(DefaultLiveEmbedBaseURL, "/") + "/@" + url.PathEscape(username)
	parsed, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse LIVE embed URL: %w", err)
	}
	values := parsed.Query()
	values.Set("embed_domain", domain)
	values.Set("autoplay", boolQuery(opts.Autoplay, true))
	values.Set("muted", boolQuery(opts.Muted, true))
	values.Set("controls", boolQuery(opts.Controls, true))
	parsed.RawQuery = values.Encode()
	return parsed.String(), nil
}

// BuildRTMPURL joins and validates a TikTok RTMP/RTMPS ingest URL and stream key.
func BuildRTMPURL(streamURL, streamKey string) (string, error) {
	streamURL = strings.TrimSpace(streamURL)
	streamKey = strings.TrimSpace(streamKey)
	if streamURL == "" {
		return "", fmt.Errorf("stream_url is required")
	}
	if streamKey == "" {
		return "", fmt.Errorf("stream_key is required")
	}
	joined := strings.TrimRight(streamURL, "/") + "/" + strings.TrimLeft(streamKey, "/")
	if err := ValidateRTMPURL(joined); err != nil {
		return "", err
	}
	return joined, nil
}

// ValidateRTMPURL validates an RTMP/RTMPS ingest URL before it is passed to
// the media runtime.
func ValidateRTMPURL(rawURL string) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fmt.Errorf("rtmp_url is required")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("parse rtmp_url: %w", err)
	}
	if parsed.Scheme != "rtmp" && parsed.Scheme != "rtmps" {
		return fmt.Errorf("rtmp_url must use rtmp or rtmps scheme")
	}
	if parsed.Host == "" {
		return fmt.Errorf("rtmp_url host is required")
	}
	if strings.Trim(parsed.Path, "/") == "" {
		return fmt.Errorf("rtmp_url must include a stream path/key")
	}
	return nil
}

func boolQuery(value *bool, fallback bool) string {
	selected := fallback
	if value != nil {
		selected = *value
	}
	if selected {
		return "1"
	}
	return "0"
}
