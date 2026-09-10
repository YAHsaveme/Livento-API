package livekit

import (
	"testing"

	lkproto "github.com/livekit/protocol/livekit"
)

func TestBuildRoomCompositeEgressRequestUsesManagedCanvasEncoding(t *testing.T) {
	portrait, err := buildRoomCompositeEgressRequest(EgressOptions{
		RoomName: "room-1", EncodingPreset: "PORTRAIT_H264_1080P_30",
		StreamOutputs: []StreamOutputOptions{{Protocol: "rtmp", URLs: []string{"rtmps://example.test/live/key"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if portrait.GetPreset() != lkproto.EncodingOptionsPreset_PORTRAIT_H264_1080P_30 {
		t.Fatalf("portrait preset = %v", portrait.GetPreset())
	}

	square, err := buildRoomCompositeEgressRequest(EgressOptions{
		RoomName: "room-2", VideoWidth: 1080, VideoHeight: 1080,
		StreamOutputs: []StreamOutputOptions{{Protocol: "rtmp", URLs: []string{"rtmps://example.test/live/key"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	advanced := square.GetAdvanced()
	if advanced == nil || advanced.Width != 1080 || advanced.Height != 1080 || advanced.VideoCodec != lkproto.VideoCodec_H264_MAIN || advanced.AudioCodec != lkproto.AudioCodec_OPUS {
		t.Fatalf("square advanced encoding = %#v", advanced)
	}
}

func TestBuildRoomCompositeEgressRequestPropagatesRoleOnlyS3Upload(t *testing.T) {
	req, err := buildRoomCompositeEgressRequest(EgressOptions{
		RoomName: "room-recording",
		FileOutput: &FileOutputOptions{
			FileType: "mp4",
			Filepath: "recordings/tenant/session/artifact.mp4",
			Storage: &StorageOptions{S3: &S3UploadOptions{
				AssumeRoleArn:        "arn:aws:iam::123456789012:role/livento-livekit-recording",
				AssumeRoleExternalID: "livekit-generated-external-id",
				Region:               "ap-northeast-2",
				Bucket:               "livento-production-media",
			}},
		},
	})
	if err != nil {
		t.Fatalf("buildRoomCompositeEgressRequest() error = %v", err)
	}
	if len(req.FileOutputs) != 1 || req.FileOutputs[0].GetS3() == nil {
		t.Fatalf("file outputs = %#v, want one S3 output", req.FileOutputs)
	}
	s3 := req.FileOutputs[0].GetS3()
	if s3.AccessKey != "" || s3.Secret != "" || s3.SessionToken != "" {
		t.Fatal("role-only LiveKit S3 upload must not include AWS credentials")
	}
	if s3.AssumeRoleArn == "" || s3.AssumeRoleExternalId == "" || s3.Bucket != "livento-production-media" {
		t.Fatalf("role-only LiveKit S3 upload = %#v", s3)
	}
}
