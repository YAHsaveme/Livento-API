package livekit

import (
	"fmt"
	"strings"
	"time"

	"github.com/livekit/protocol/auth"
)

const defaultTokenTTL = time.Hour

// TokenRequest contains the permissions used to mint a LiveKit join token.
type TokenRequest struct {
	Identity             string
	Name                 string
	RoomName             string
	CanPublish           bool
	CanSubscribe         bool
	CanPublishData       bool
	CanPublishSources    []string
	CanUpdateOwnMetadata bool
	CanSubscribeMetrics  bool
	IsAdmin              bool
	IsRecorder           bool
	IsAgent              bool
	RoomRecord           bool
	IngressAdmin         bool
	Metadata             string
	Attributes           map[string]string
	ValidFor             time.Duration
}

// GenerateToken creates a signed LiveKit JWT for a room participant.
func (c *Client) GenerateToken(req TokenRequest) (string, error) {
	if c == nil {
		return "", ErrClientNotInit
	}
	req.Identity = strings.TrimSpace(req.Identity)
	req.RoomName = strings.TrimSpace(req.RoomName)
	if req.Identity == "" {
		return "", fmt.Errorf("%w: identity is required", ErrInvalidTokenRequest)
	}
	if req.RoomName == "" {
		return "", fmt.Errorf("%w: room name is required", ErrInvalidTokenRequest)
	}
	if req.ValidFor <= 0 {
		req.ValidFor = defaultTokenTTL
	}

	at := auth.NewAccessToken(c.cfg.APIKey, c.cfg.APISecret)

	grant := &auth.VideoGrant{
		RoomJoin:       true,
		Room:           req.RoomName,
		CanPublish:     boolPtr(req.CanPublish),
		CanSubscribe:   boolPtr(req.CanSubscribe),
		CanPublishData: boolPtr(req.CanPublishData),
	}
	if len(req.CanPublishSources) > 0 {
		grant.CanPublishSources = normalizeSources(req.CanPublishSources)
	}
	if req.CanUpdateOwnMetadata {
		grant.CanUpdateOwnMetadata = boolPtr(true)
	}
	if req.CanSubscribeMetrics {
		grant.CanSubscribeMetrics = boolPtr(true)
	}
	if req.IsRecorder {
		grant.Recorder = true
		grant.Hidden = true
	}
	if req.IsAgent {
		grant.Agent = true
	}
	if req.RoomRecord {
		grant.RoomRecord = true
	}
	if req.IngressAdmin {
		grant.IngressAdmin = true
	}
	if req.IsAdmin {
		grant.RoomCreate = true
		grant.RoomList = true
		grant.RoomAdmin = true
		grant.RoomRecord = true
	}

	at.SetVideoGrant(grant).
		SetIdentity(req.Identity).
		SetValidFor(req.ValidFor)

	if name := strings.TrimSpace(req.Name); name != "" {
		at.SetName(name)
	}
	if metadata := strings.TrimSpace(req.Metadata); metadata != "" {
		at.SetMetadata(metadata)
	}
	if len(req.Attributes) > 0 {
		at.SetAttributes(cloneStringMap(req.Attributes))
	}

	token, err := at.ToJWT()
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrTokenGeneration, err)
	}
	return token, nil
}

func boolPtr(value bool) *bool {
	return &value
}

func normalizeSources(sources []string) []string {
	out := make([]string, 0, len(sources))
	seen := make(map[string]struct{}, len(sources))
	for _, source := range sources {
		source = strings.ToLower(strings.TrimSpace(source))
		if source == "" {
			continue
		}
		if _, ok := seen[source]; ok {
			continue
		}
		seen[source] = struct{}{}
		out = append(out, source)
	}
	return out
}
