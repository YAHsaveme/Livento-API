package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
)

// F1a: provider objects returned by SUCCESSFUL List/Start/Stop/Update responses carry free text
// (Error, Details, stream errors). None of it may reach the response: only a stable class.

func leakyEgressInfo(egressID, room string, secrets []string) *lkproto.EgressInfo {
	return &lkproto.EgressInfo{
		EgressId: egressID, RoomName: room, Status: lkproto.EgressStatus_EGRESS_FAILED,
		Error:   "output failed: " + strings.Join(secrets, " | "),
		Details: "details: " + strings.Join(secrets, " | "),
		StreamResults: []*lkproto.StreamInfo{{
			Url: "rtmps://live-api-s.facebook.com:443/rtmp/" + leakKey, Status: lkproto.StreamInfo_FAILED,
			Error: "stream error: " + strings.Join(secrets, " | "),
		}},
		FileResults:      []*lkproto.FileInfo{{Filename: "rec-" + strings.Join(secrets[:1], ""), Location: "https://bucket.example/x?token=" + leakKey}},
		ManifestLocation: "rtmps://m.example/live/" + leakKey + "?a=" + leakKey,
	}
}

type leakyClient struct {
	*fakeLiveKitClient
	secrets []string
}

func (c *leakyClient) StartRoomCompositeEgress(_ context.Context, req liventoLiveKit.EgressOptions) (*lkproto.EgressInfo, error) {
	return leakyEgressInfo("EG_leak", req.RoomName, c.secrets), nil
}
func (c *leakyClient) ListEgress(_ context.Context, req liventoLiveKit.EgressListOptions) ([]*lkproto.EgressInfo, error) {
	return []*lkproto.EgressInfo{leakyEgressInfo("EG_leak", req.RoomName, c.secrets)}, nil
}
func (c *leakyClient) StopEgress(_ context.Context, id string) (*lkproto.EgressInfo, error) {
	return leakyEgressInfo(id, "", c.secrets), nil
}
func (c *leakyClient) UpdateStream(_ context.Context, req liventoLiveKit.UpdateStreamOptions) (*lkproto.EgressInfo, error) {
	return leakyEgressInfo(req.EgressID, "", c.secrets), nil
}

func TestSuccessfulEgressResponsesCarryNoProviderFreeText(t *testing.T) {
	shortKey := strings.Join([]string{"abc", "123", "XYZ", "987"}, "") // built at run time
	secrets := []string{
		"key=" + shortKey,
		"Bearer " + shortKey,
		"rtmps://live-api-s.facebook.com:443/rtmp/" + leakKey + "?s_bl=1&a=" + leakKey,
		url.QueryEscape("rtmps://live-api-s.facebook.com:443/rtmp/" + leakKey),
		`{"stream_key":"` + shortKey + `","stream_key":"` + shortKey + `"}`,
		"key%3D" + shortKey,
	}
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusReady)
	client := &leakyClient{fakeLiveKitClient: &fakeLiveKitClient{}, secrets: secrets}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{Clock: fixedClock{now: now}, AllowDirectOutputSecrets: true})
	room := liventoLiveKit.RoomNameForSession(session.ID)

	assertClean := func(name string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		if decoded, derr := url.QueryUnescape(text); derr == nil {
			text += decoded
		}
		for _, bad := range []string{leakKey, shortKey, "Bearer", "stream_key", "token=", "a=", "s_bl", "/rtmp/"} { // the host-only URL form is the intended public view
			if strings.Contains(text, bad) {
				t.Errorf("%s response contains %q: %s", name, bad, raw)
			}
		}
		if !strings.Contains(text, "provider_") && !strings.Contains(text, "unknown") {
			t.Errorf("%s response lost the stable class: %s", name, raw)
		}
	}

	started, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "op", domain.LiveKitStartEgressRequest{RTMPURLs: []string{"rtmps://tiktok/live/key"}})
	if err != nil {
		t.Fatal(err)
	}
	assertClean("start", started)

	listed, err := uc.ListEgress(context.Background(), session.TenantID, session.ID, false)
	if err != nil || len(listed) != 1 {
		t.Fatalf("list: %v %v", listed, err)
	}
	assertClean("list", listed)

	// StopEgress verifies the egress belongs to the session room first.
	client.fakeLiveKitClient.listItems = []*lkproto.EgressInfo{{EgressId: "EG_leak", RoomName: room, Status: lkproto.EgressStatus_EGRESS_ACTIVE}}
	stopped, err := uc.StopEgress(context.Background(), session.TenantID, session.ID, "op", "EG_leak")
	if err != nil {
		t.Fatal(fmt.Sprint("stop: ", err))
	}
	assertClean("stop", stopped)
}

func TestProviderErrorClassKeepsNoText(t *testing.T) {
	short := strings.Join([]string{"abc", "123", "XYZ", "987"}, "")
	for _, in := range []string{"", "key=" + short, "rtmps://h/x " + leakKey} {
		out := providerErrorClass(in)
		if strings.Contains(out, short) || strings.Contains(out, leakKey) || strings.Contains(out, "rtmps") || strings.Contains(out, "key=") {
			t.Errorf("providerErrorClass(%q) = %q", in, out)
		}
	}
}
