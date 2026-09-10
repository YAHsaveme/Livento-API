package platformwebhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestParseYouTubeFeed(t *testing.T) {
	body := []byte(`<feed xmlns:yt="http://www.youtube.com/xml/schemas/2015" xmlns="http://www.w3.org/2005/Atom">
  <link rel="hub" href="https://pubsubhubbub.appspot.com"/>
  <link rel="self" href="https://www.youtube.com/xml/feeds/videos.xml?channel_id=CHANNEL_ID"/>
  <title>YouTube video feed</title>
  <updated>2026-06-18T00:00:00+00:00</updated>
  <entry>
    <id>yt:video:VIDEO_ID</id>
    <yt:videoId>VIDEO_ID</yt:videoId>
    <yt:channelId>CHANNEL_ID</yt:channelId>
    <title>Video title</title>
    <link rel="alternate" href="https://www.youtube.com/watch?v=VIDEO_ID"/>
    <author>
      <name>Channel title</name>
      <uri>https://www.youtube.com/channel/CHANNEL_ID</uri>
    </author>
    <published>2026-06-17T00:00:00+00:00</published>
    <updated>2026-06-18T00:00:00+00:00</updated>
  </entry>
</feed>`)

	feed, err := ParseYouTubeFeed(body)
	if err != nil {
		t.Fatalf("ParseYouTubeFeed() error = %v", err)
	}
	if len(feed.Entries) != 1 {
		t.Fatalf("expected one entry, got %d", len(feed.Entries))
	}
	if feed.Entries[0].VideoID != "VIDEO_ID" || YouTubeExternalAccountID(feed) != "CHANNEL_ID" {
		t.Fatalf("unexpected feed: %+v", feed)
	}
	if got := YouTubeTopic(feed); got != "https://www.youtube.com/xml/feeds/videos.xml?channel_id=CHANNEL_ID" {
		t.Fatalf("unexpected topic: %s", got)
	}
}

func TestVerifyYouTubeSignature(t *testing.T) {
	secret := "youtube-secret"
	body := []byte(`<feed></feed>`)

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if err := VerifyYouTubeSignature(secret, body, "", signature); err != nil {
		t.Fatalf("expected signature to verify, got %v", err)
	}
}
