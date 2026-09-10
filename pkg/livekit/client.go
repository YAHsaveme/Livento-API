package livekit

import (
	"strings"

	lksdk "github.com/livekit/server-sdk-go/v2"
)

const roomNamePrefix = "livento-stream-"

// Client wraps LiveKit's server SDK behind Livento-friendly helpers.
type Client struct {
	cfg          Config
	RoomService  *lksdk.RoomServiceClient
	EgressClient *lksdk.EgressClient
}

// NewClient initializes a client for LiveKit server APIs.
func NewClient(cfg Config) (*Client, error) {
	cfg = cfg.normalized()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	roomClient := lksdk.NewRoomServiceClient(cfg.Host, cfg.APIKey, cfg.APISecret)
	egressClient := lksdk.NewEgressClient(cfg.Host, cfg.APIKey, cfg.APISecret)

	return &Client{
		cfg:          cfg,
		RoomService:  roomClient,
		EgressClient: egressClient,
	}, nil
}

func (c *Client) Host() string {
	if c == nil {
		return ""
	}
	return c.cfg.Host
}

func RoomNameForSession(sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if strings.HasPrefix(sessionID, roomNamePrefix) {
		return sessionID
	}
	return roomNamePrefix + sessionID
}
