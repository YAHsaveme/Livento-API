package usecase

import (
	"testing"

	lkproto "github.com/livekit/protocol/livekit"
)

func TestEgressStreamInfosReadsTheLegacyListLiveKitCloudFills(t *testing.T) {
	legacy := &lkproto.EgressInfo{
		Result: &lkproto.EgressInfo_Stream{Stream: &lkproto.StreamInfoList{
			Info: []*lkproto.StreamInfo{{Status: lkproto.StreamInfo_ACTIVE}},
		}},
	}
	got := egressStreamInfos(legacy)
	if len(got) != 1 || got[0].GetStatus() != lkproto.StreamInfo_ACTIVE {
		t.Fatalf("legacy stream list not read: %v", got)
	}
	current := &lkproto.EgressInfo{StreamResults: []*lkproto.StreamInfo{{Status: lkproto.StreamInfo_FAILED}}}
	if got := egressStreamInfos(current); len(got) != 1 || got[0].GetStatus() != lkproto.StreamInfo_FAILED {
		t.Fatalf("stream_results must win when present: %v", got)
	}
	both := &lkproto.EgressInfo{
		StreamResults: []*lkproto.StreamInfo{{Status: lkproto.StreamInfo_FAILED}},
		Result: &lkproto.EgressInfo_Stream{Stream: &lkproto.StreamInfoList{
			Info: []*lkproto.StreamInfo{{Status: lkproto.StreamInfo_ACTIVE}},
		}},
	}
	if got := egressStreamInfos(both); len(got) != 1 || got[0].GetStatus() != lkproto.StreamInfo_FAILED {
		t.Fatalf("stream_results must win over the legacy list when both are set: %v", got)
	}
	if got := egressStreamInfos(&lkproto.EgressInfo{}); len(got) != 0 {
		t.Fatalf("empty egress must give no streams: %v", got)
	}
}
