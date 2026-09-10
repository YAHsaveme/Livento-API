package platformwebhooks

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"strings"
)

const (
	YouTubeSignatureHeaderSHA1   = "X-Hub-Signature"
	YouTubeSignatureHeaderSHA256 = "X-Hub-Signature-256"
)

type YouTubeFeed struct {
	XMLName xml.Name       `xml:"http://www.w3.org/2005/Atom feed"`
	Title   string         `xml:"title"`
	Updated string         `xml:"updated"`
	Links   []YouTubeLink  `xml:"link"`
	Entries []YouTubeEntry `xml:"entry"`
}

type YouTubeLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

type YouTubeEntry struct {
	ID        string        `xml:"id"`
	VideoID   string        `xml:"http://www.youtube.com/xml/schemas/2015 videoId"`
	ChannelID string        `xml:"http://www.youtube.com/xml/schemas/2015 channelId"`
	Title     string        `xml:"title"`
	Link      YouTubeLink   `xml:"link"`
	Author    YouTubeAuthor `xml:"author"`
	Published string        `xml:"published"`
	Updated   string        `xml:"updated"`
}

type YouTubeAuthor struct {
	Name string `xml:"name"`
	URI  string `xml:"uri"`
}

func ParseYouTubeFeed(raw []byte) (*YouTubeFeed, error) {
	var feed YouTubeFeed
	if err := xml.Unmarshal(raw, &feed); err != nil {
		return nil, fmt.Errorf("parse YouTube Atom feed: %w", err)
	}
	return &feed, nil
}

func VerifyYouTubeSignature(secret string, raw []byte, sha1Header string, sha256Header string) error {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil
	}

	if strings.TrimSpace(sha256Header) != "" {
		return verifyHubSignature(secret, raw, sha256Header, "sha256")
	}
	if strings.TrimSpace(sha1Header) != "" {
		return verifyHubSignature(secret, raw, sha1Header, "sha1")
	}
	return fmt.Errorf("missing YouTube hub signature header")
}

func YouTubeTopic(feed *YouTubeFeed) string {
	if feed == nil {
		return ""
	}
	for _, link := range feed.Links {
		if strings.EqualFold(link.Rel, "self") {
			return strings.TrimSpace(link.Href)
		}
	}
	return ""
}

func YouTubeEventType(feed *YouTubeFeed) string {
	if feed == nil || len(feed.Entries) == 0 {
		return "youtube.feed"
	}
	return "youtube.video.updated"
}

func YouTubeExternalAccountID(feed *YouTubeFeed) string {
	if feed == nil || len(feed.Entries) == 0 {
		return ""
	}
	return strings.TrimSpace(feed.Entries[0].ChannelID)
}

func verifyHubSignature(secret string, raw []byte, header string, algorithm string) error {
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(header, algorithm+"=") {
		return fmt.Errorf("invalid %s hub signature scheme", algorithm)
	}

	var expected string
	switch algorithm {
	case "sha1":
		mac := hmac.New(sha1.New, []byte(secret))
		_, _ = mac.Write(raw)
		expected = "sha1=" + hex.EncodeToString(mac.Sum(nil))
	case "sha256":
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(raw)
		expected = "sha256=" + hex.EncodeToString(mac.Sum(nil))
	default:
		return fmt.Errorf("unsupported hub signature algorithm: %s", algorithm)
	}

	if !hmac.Equal([]byte(expected), []byte(header)) {
		return fmt.Errorf("%s hub signature mismatch", algorithm)
	}
	return nil
}
