package livekit

import (
	"context"
	"fmt"
	"strings"

	lkproto "github.com/livekit/protocol/livekit"
)

type EgressOptions struct {
	RoomName       string
	Layout         string
	CustomBaseURL  string
	EncodingPreset string
	VideoWidth     int32
	VideoHeight    int32
	// KeyFrameIntervalSec and AudioCodec apply only to the advanced
	// (VideoWidth/VideoHeight) encoding. Zero/empty keep the historical
	// defaults (4 s, OPUS) so existing callers are unchanged.
	KeyFrameIntervalSec float64
	AudioCodec          string
	AudioOnly           bool
	VideoOnly           bool
	StreamOutputs       []StreamOutputOptions
	FileOutput          *FileOutputOptions
	SegmentOutput       *SegmentOutputOptions
	ImageOutput         *ImageOutputOptions
}

type StreamOutputOptions struct {
	Protocol string
	URLs     []string
}

type FileOutputOptions struct {
	FileType        string
	Filepath        string
	DisableManifest bool
	Storage         *StorageOptions
}

type SegmentOutputOptions struct {
	Protocol         string
	FilenamePrefix   string
	PlaylistName     string
	LivePlaylistName string
	SegmentDuration  uint32
	FilenameSuffix   string
	DisableManifest  bool
	Storage          *StorageOptions
}

type ImageOutputOptions struct {
	CaptureInterval uint32
	Width           int32
	Height          int32
	FilenamePrefix  string
	FilenameSuffix  string
	ImageCodec      string
	DisableManifest bool
	Storage         *StorageOptions
}

type StorageOptions struct {
	S3    *S3UploadOptions
	GCP   *GCPUploadOptions
	Azure *AzureUploadOptions
}

type S3UploadOptions struct {
	AccessKey            string
	Secret               string
	SessionToken         string
	AssumeRoleArn        string
	AssumeRoleExternalID string
	Region               string
	Endpoint             string
	Bucket               string
	ForcePathStyle       bool
	Metadata             map[string]string
	Tagging              string
	ContentDisposition   string
}

type GCPUploadOptions struct {
	Credentials string
	Bucket      string
}

type AzureUploadOptions struct {
	AccountName   string
	AccountKey    string
	ContainerName string
}

type EgressListOptions struct {
	RoomName string
	EgressID string
	Active   bool
}

type UpdateStreamOptions struct {
	EgressID         string
	AddOutputURLs    []string
	RemoveOutputURLs []string
}

// StartRTMPStream preserves the previous API for direct RTMP restreaming.
func (c *Client) StartRTMPStream(ctx context.Context, roomName string, rtmpURLs []string) (*lkproto.EgressInfo, error) {
	return c.StartRoomCompositeEgress(ctx, EgressOptions{
		RoomName: roomName,
		Layout:   "grid",
		StreamOutputs: []StreamOutputOptions{
			{Protocol: "rtmp", URLs: rtmpURLs},
		},
	})
}

func (c *Client) StartRoomCompositeEgress(ctx context.Context, opts EgressOptions) (*lkproto.EgressInfo, error) {
	if c.EgressClient == nil {
		return nil, ErrClientNotInit
	}
	req, err := buildRoomCompositeEgressRequest(opts)
	if err != nil {
		return nil, err
	}
	info, err := c.EgressClient.StartRoomCompositeEgress(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEgressStartFailed, err)
	}
	return info, nil
}

func (c *Client) ListEgress(ctx context.Context, opts EgressListOptions) ([]*lkproto.EgressInfo, error) {
	if c.EgressClient == nil {
		return nil, ErrClientNotInit
	}
	res, err := c.EgressClient.ListEgress(ctx, &lkproto.ListEgressRequest{
		RoomName: strings.TrimSpace(opts.RoomName),
		EgressId: strings.TrimSpace(opts.EgressID),
		Active:   opts.Active,
	})
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (c *Client) StopEgress(ctx context.Context, egressID string) (*lkproto.EgressInfo, error) {
	if c.EgressClient == nil {
		return nil, ErrClientNotInit
	}
	egressID = strings.TrimSpace(egressID)
	if egressID == "" {
		return nil, fmt.Errorf("%w: egress id is required", ErrInvalidEgressRequest)
	}

	return c.EgressClient.StopEgress(ctx, &lkproto.StopEgressRequest{
		EgressId: egressID,
	})
}

func (c *Client) UpdateStream(ctx context.Context, opts UpdateStreamOptions) (*lkproto.EgressInfo, error) {
	if c.EgressClient == nil {
		return nil, ErrClientNotInit
	}
	opts.EgressID = strings.TrimSpace(opts.EgressID)
	if opts.EgressID == "" {
		return nil, fmt.Errorf("%w: egress id is required", ErrInvalidEgressRequest)
	}
	if len(opts.AddOutputURLs) == 0 && len(opts.RemoveOutputURLs) == 0 {
		return nil, fmt.Errorf("%w: at least one stream url must be added or removed", ErrInvalidEgressRequest)
	}

	return c.EgressClient.UpdateStream(ctx, &lkproto.UpdateStreamRequest{
		EgressId:         opts.EgressID,
		AddOutputUrls:    normalizeURLs(opts.AddOutputURLs),
		RemoveOutputUrls: normalizeURLs(opts.RemoveOutputURLs),
	})
}

func buildRoomCompositeEgressRequest(opts EgressOptions) (*lkproto.RoomCompositeEgressRequest, error) {
	roomName := strings.TrimSpace(opts.RoomName)
	if roomName == "" {
		return nil, fmt.Errorf("%w: room name is required", ErrInvalidEgressRequest)
	}
	if opts.AudioOnly && opts.VideoOnly {
		return nil, fmt.Errorf("%w: audio_only and video_only cannot both be true", ErrInvalidEgressRequest)
	}

	streamOutputs, err := buildStreamOutputs(opts.StreamOutputs)
	if err != nil {
		return nil, err
	}
	fileOutput, err := buildFileOutput(opts.FileOutput)
	if err != nil {
		return nil, err
	}
	segmentOutput, err := buildSegmentOutput(opts.SegmentOutput)
	if err != nil {
		return nil, err
	}
	imageOutput, err := buildImageOutput(opts.ImageOutput)
	if err != nil {
		return nil, err
	}
	if len(streamOutputs) == 0 && fileOutput == nil && segmentOutput == nil && imageOutput == nil {
		return nil, fmt.Errorf("%w: at least one egress output is required", ErrInvalidEgressRequest)
	}

	req := &lkproto.RoomCompositeEgressRequest{
		RoomName:      roomName,
		Layout:        strings.TrimSpace(opts.Layout),
		CustomBaseUrl: strings.TrimSpace(opts.CustomBaseURL),
		AudioOnly:     opts.AudioOnly,
		VideoOnly:     opts.VideoOnly,
		StreamOutputs: streamOutputs,
	}
	if err := applyEncodingOptions(req, opts); err != nil {
		return nil, err
	}
	if fileOutput != nil {
		req.FileOutputs = []*lkproto.EncodedFileOutput{fileOutput}
	}
	if segmentOutput != nil {
		req.SegmentOutputs = []*lkproto.SegmentedFileOutput{segmentOutput}
	}
	if imageOutput != nil {
		req.ImageOutputs = []*lkproto.ImageOutput{imageOutput}
	}
	return req, nil
}

func applyEncodingOptions(req *lkproto.RoomCompositeEgressRequest, opts EgressOptions) error {
	if opts.AudioOnly {
		return nil
	}
	if opts.VideoWidth != 0 || opts.VideoHeight != 0 {
		if opts.VideoWidth < 240 || opts.VideoWidth > 3840 || opts.VideoHeight < 240 || opts.VideoHeight > 3840 {
			return fmt.Errorf("%w: advanced video dimensions must be between 240 and 3840", ErrInvalidEgressRequest)
		}
		audioCodec := lkproto.AudioCodec_OPUS
		switch strings.ToUpper(strings.TrimSpace(opts.AudioCodec)) {
		case "", "OPUS":
		case "AAC":
			audioCodec = lkproto.AudioCodec_AAC
		default:
			return fmt.Errorf("%w: unsupported audio codec %q", ErrInvalidEgressRequest, opts.AudioCodec)
		}
		keyFrame := 4.0
		if opts.KeyFrameIntervalSec != 0 {
			if opts.KeyFrameIntervalSec < 1 || opts.KeyFrameIntervalSec > 8 {
				return fmt.Errorf("%w: key frame interval must be between 1 and 8 seconds", ErrInvalidEgressRequest)
			}
			keyFrame = opts.KeyFrameIntervalSec
		}
		req.Options = &lkproto.RoomCompositeEgressRequest_Advanced{Advanced: &lkproto.EncodingOptions{
			Width: opts.VideoWidth, Height: opts.VideoHeight, Framerate: 30,
			AudioCodec: audioCodec, AudioBitrate: 128, AudioFrequency: 44100,
			VideoCodec: lkproto.VideoCodec_H264_MAIN, VideoBitrate: 4500, KeyFrameInterval: keyFrame,
		}}
		return nil
	}

	var preset lkproto.EncodingOptionsPreset
	switch strings.ToUpper(strings.TrimSpace(opts.EncodingPreset)) {
	case "", "H264_1080P_30":
		preset = lkproto.EncodingOptionsPreset_H264_1080P_30
	case "PORTRAIT_H264_1080P_30":
		preset = lkproto.EncodingOptionsPreset_PORTRAIT_H264_1080P_30
	default:
		return fmt.Errorf("%w: unsupported encoding preset %q", ErrInvalidEgressRequest, opts.EncodingPreset)
	}
	req.Options = &lkproto.RoomCompositeEgressRequest_Preset{Preset: preset}
	return nil
}

func buildStreamOutputs(outputs []StreamOutputOptions) ([]*lkproto.StreamOutput, error) {
	if len(outputs) == 0 {
		return nil, nil
	}
	result := make([]*lkproto.StreamOutput, 0, len(outputs))
	for _, output := range outputs {
		protocol, err := parseStreamProtocol(output.Protocol)
		if err != nil {
			return nil, err
		}
		result = append(result, &lkproto.StreamOutput{
			Protocol: protocol,
			Urls:     normalizeURLs(output.URLs),
		})
	}
	return result, nil
}

func buildFileOutput(output *FileOutputOptions) (*lkproto.EncodedFileOutput, error) {
	if output == nil {
		return nil, nil
	}
	result := &lkproto.EncodedFileOutput{
		FileType:        parseFileType(output.FileType),
		Filepath:        strings.TrimSpace(output.Filepath),
		DisableManifest: output.DisableManifest,
	}
	if err := applyFileStorage(result, output.Storage); err != nil {
		return nil, err
	}
	return result, nil
}

func buildSegmentOutput(output *SegmentOutputOptions) (*lkproto.SegmentedFileOutput, error) {
	if output == nil {
		return nil, nil
	}
	result := &lkproto.SegmentedFileOutput{
		Protocol:         parseSegmentProtocol(output.Protocol),
		FilenamePrefix:   strings.TrimSpace(output.FilenamePrefix),
		PlaylistName:     strings.TrimSpace(output.PlaylistName),
		LivePlaylistName: strings.TrimSpace(output.LivePlaylistName),
		SegmentDuration:  output.SegmentDuration,
		FilenameSuffix:   parseSegmentSuffix(output.FilenameSuffix),
		DisableManifest:  output.DisableManifest,
	}
	if err := applySegmentStorage(result, output.Storage); err != nil {
		return nil, err
	}
	return result, nil
}

func buildImageOutput(output *ImageOutputOptions) (*lkproto.ImageOutput, error) {
	if output == nil {
		return nil, nil
	}
	result := &lkproto.ImageOutput{
		CaptureInterval: output.CaptureInterval,
		Width:           output.Width,
		Height:          output.Height,
		FilenamePrefix:  strings.TrimSpace(output.FilenamePrefix),
		FilenameSuffix:  parseImageSuffix(output.FilenameSuffix),
		ImageCodec:      parseImageCodec(output.ImageCodec),
		DisableManifest: output.DisableManifest,
	}
	if err := applyImageStorage(result, output.Storage); err != nil {
		return nil, err
	}
	return result, nil
}

func applyFileStorage(output *lkproto.EncodedFileOutput, storage *StorageOptions) error {
	if storage == nil {
		return nil
	}
	switch {
	case storage.S3 != nil:
		output.Output = &lkproto.EncodedFileOutput_S3{S3: buildS3Upload(storage.S3)}
		return nil
	case storage.GCP != nil:
		output.Output = &lkproto.EncodedFileOutput_Gcp{Gcp: buildGCPUpload(storage.GCP)}
		return nil
	case storage.Azure != nil:
		output.Output = &lkproto.EncodedFileOutput_Azure{Azure: buildAzureUpload(storage.Azure)}
		return nil
	default:
		return fmt.Errorf("%w: unsupported file storage provider", ErrInvalidEgressRequest)
	}
}

func applySegmentStorage(output *lkproto.SegmentedFileOutput, storage *StorageOptions) error {
	if storage == nil {
		return nil
	}
	switch {
	case storage.S3 != nil:
		output.Output = &lkproto.SegmentedFileOutput_S3{S3: buildS3Upload(storage.S3)}
		return nil
	case storage.GCP != nil:
		output.Output = &lkproto.SegmentedFileOutput_Gcp{Gcp: buildGCPUpload(storage.GCP)}
		return nil
	case storage.Azure != nil:
		output.Output = &lkproto.SegmentedFileOutput_Azure{Azure: buildAzureUpload(storage.Azure)}
		return nil
	default:
		return fmt.Errorf("%w: unsupported segment storage provider", ErrInvalidEgressRequest)
	}
}

func applyImageStorage(output *lkproto.ImageOutput, storage *StorageOptions) error {
	if storage == nil {
		return nil
	}
	switch {
	case storage.S3 != nil:
		output.Output = &lkproto.ImageOutput_S3{S3: buildS3Upload(storage.S3)}
		return nil
	case storage.GCP != nil:
		output.Output = &lkproto.ImageOutput_Gcp{Gcp: buildGCPUpload(storage.GCP)}
		return nil
	case storage.Azure != nil:
		output.Output = &lkproto.ImageOutput_Azure{Azure: buildAzureUpload(storage.Azure)}
		return nil
	default:
		return fmt.Errorf("%w: unsupported image storage provider", ErrInvalidEgressRequest)
	}
}

func buildS3Upload(options *S3UploadOptions) *lkproto.S3Upload {
	return &lkproto.S3Upload{
		AccessKey:            strings.TrimSpace(options.AccessKey),
		Secret:               strings.TrimSpace(options.Secret),
		SessionToken:         strings.TrimSpace(options.SessionToken),
		AssumeRoleArn:        strings.TrimSpace(options.AssumeRoleArn),
		AssumeRoleExternalId: strings.TrimSpace(options.AssumeRoleExternalID),
		Region:               strings.TrimSpace(options.Region),
		Endpoint:             strings.TrimSpace(options.Endpoint),
		Bucket:               strings.TrimSpace(options.Bucket),
		ForcePathStyle:       options.ForcePathStyle,
		Metadata:             cloneStringMap(options.Metadata),
		Tagging:              strings.TrimSpace(options.Tagging),
		ContentDisposition:   strings.TrimSpace(options.ContentDisposition),
	}
}

func buildGCPUpload(options *GCPUploadOptions) *lkproto.GCPUpload {
	return &lkproto.GCPUpload{
		Credentials: strings.TrimSpace(options.Credentials),
		Bucket:      strings.TrimSpace(options.Bucket),
	}
}

func buildAzureUpload(options *AzureUploadOptions) *lkproto.AzureBlobUpload {
	return &lkproto.AzureBlobUpload{
		AccountName:   strings.TrimSpace(options.AccountName),
		AccountKey:    strings.TrimSpace(options.AccountKey),
		ContainerName: strings.TrimSpace(options.ContainerName),
	}
}

func parseStreamProtocol(value string) (lkproto.StreamProtocol, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "default":
		return lkproto.StreamProtocol_DEFAULT_PROTOCOL, nil
	case "rtmp":
		return lkproto.StreamProtocol_RTMP, nil
	case "srt":
		return lkproto.StreamProtocol_SRT, nil
	case "websocket", "ws":
		return lkproto.StreamProtocol_WEBSOCKET, nil
	default:
		return lkproto.StreamProtocol_DEFAULT_PROTOCOL, fmt.Errorf("%w: unsupported stream protocol %q", ErrInvalidEgressRequest, value)
	}
}

func parseFileType(value string) lkproto.EncodedFileType {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "mp4":
		return lkproto.EncodedFileType_MP4
	case "ogg":
		return lkproto.EncodedFileType_OGG
	case "mp3":
		return lkproto.EncodedFileType_MP3
	default:
		return lkproto.EncodedFileType_DEFAULT_FILETYPE
	}
}

func parseSegmentProtocol(value string) lkproto.SegmentedFileProtocol {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "hls":
		return lkproto.SegmentedFileProtocol_HLS_PROTOCOL
	default:
		return lkproto.SegmentedFileProtocol_DEFAULT_SEGMENTED_FILE_PROTOCOL
	}
}

func parseSegmentSuffix(value string) lkproto.SegmentedFileSuffix {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "timestamp":
		return lkproto.SegmentedFileSuffix_TIMESTAMP
	default:
		return lkproto.SegmentedFileSuffix_INDEX
	}
}

func parseImageSuffix(value string) lkproto.ImageFileSuffix {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "timestamp":
		return lkproto.ImageFileSuffix_IMAGE_SUFFIX_TIMESTAMP
	case "none", "overwrite", "none_overwrite":
		return lkproto.ImageFileSuffix_IMAGE_SUFFIX_NONE_OVERWRITE
	default:
		return lkproto.ImageFileSuffix_IMAGE_SUFFIX_INDEX
	}
}

func parseImageCodec(value string) lkproto.ImageCodec {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "jpeg", "jpg":
		return lkproto.ImageCodec_IC_JPEG
	default:
		return lkproto.ImageCodec_IC_DEFAULT
	}
}

func normalizeURLs(urls []string) []string {
	if len(urls) == 0 {
		return nil
	}
	out := make([]string, 0, len(urls))
	seen := make(map[string]struct{}, len(urls))
	for _, url := range urls {
		url = strings.TrimSpace(url)
		if url == "" {
			continue
		}
		if _, ok := seen[url]; ok {
			continue
		}
		seen[url] = struct{}{}
		out = append(out, url)
	}
	return out
}
