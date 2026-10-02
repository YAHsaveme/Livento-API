package usecase

import (
	"regexp"
	"strings"
	"testing"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/pkg/safeerr"
)

var (
	allowedURL  = regexp.MustCompile(`^$|^\[redacted\]$|^(rtmp|rtmps|http|https|s3|gs|srt)://[a-z0-9.\-]{1,253}(:[0-9]{1,5})?(/…)?$`)
	allowedFile = regexp.MustCompile(`^(file|recording\.[a-z0-9]{2,4})$`)
)

// G2: arbitrary strings in EVERY free-text field of a provider egress object come out only as an
// allowlisted shape: a class, a host-only location, or a fixed file name.
func TestEveryEgressFieldEmitsOnlyAllowlistedShapes(t *testing.T) {
	for _, hostile := range safeerr.HostileStrings() {
		info := &lkproto.EgressInfo{
			EgressId: "EG_1", RoomName: "room", Status: lkproto.EgressStatus_EGRESS_FAILED,
			Error: hostile, Details: hostile, ManifestLocation: hostile,
			StreamResults: []*lkproto.StreamInfo{{Url: hostile, Error: hostile}},
			FileResults:   []*lkproto.FileInfo{{Filename: hostile, Location: hostile}},
		}
		got := mapLiveKitEgress(info)
		for name, class := range map[string]string{"Error": got.Error, "Details": got.Details, "stream Error": got.StreamResults[0].Error} {
			if class != "" && !safeerr.Classes[class] {
				t.Errorf("%s from %q = %q, not a class", name, hostile, class)
			}
		}
		for name, loc := range map[string]string{"Manifest": got.ManifestLocation, "stream URL": got.StreamResults[0].URL, "file Location": got.FileResults[0].Location} {
			if !allowedURL.MatchString(loc) {
				t.Errorf("%s from %q = %q, not host-only", name, hostile, loc)
			}
		}
		if !allowedFile.MatchString(got.FileResults[0].Filename) {
			t.Errorf("Filename from %q = %q", hostile, got.FileResults[0].Filename)
		}
		if strings.Contains(got.Error+got.Details, "kq9z") {
			t.Errorf("provider text survived for %q", hostile)
		}
	}
}

// The error classes of the stream-service mapping are members of the shared fixed set.
func TestEgressErrClassIsAlwaysInTheFixedSet(t *testing.T) {
	for _, hostile := range safeerr.HostileStrings() {
		if c := egressErrClass(rawErr(hostile)); c != "" && !safeerr.Classes[c] {
			t.Errorf("egressErrClass(%q) = %q", hostile, c)
		}
	}
}

type rawErr string

func (e rawErr) Error() string { return string(e) }
