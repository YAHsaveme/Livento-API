package tiktok

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	PrivacyPublicToEveryone = "PUBLIC_TO_EVERYONE"
	PrivacyMutualFollowers  = "MUTUAL_FOLLOW_FRIENDS"
	PrivacyFollowers        = "FOLLOWER_OF_CREATOR"
	PrivacySelfOnly         = "SELF_ONLY"

	SourceFileUpload  = "FILE_UPLOAD"
	SourcePullFromURL = "PULL_FROM_URL"
)

// CreatorInfo is returned by TikTok before rendering a direct-post flow.
type CreatorInfo struct {
	CreatorAvatarURL        string   `json:"creator_avatar_url"`
	CreatorUsername         string   `json:"creator_username"`
	CreatorNickname         string   `json:"creator_nickname"`
	PrivacyLevelOptions     []string `json:"privacy_level_options"`
	CommentDisabled         bool     `json:"comment_disabled"`
	DuetDisabled            bool     `json:"duet_disabled"`
	StitchDisabled          bool     `json:"stitch_disabled"`
	MaxVideoPostDurationSec int32    `json:"max_video_post_duration_sec"`
}

// DirectPostInfo contains TikTok post metadata.
type DirectPostInfo struct {
	Title                 string `json:"title,omitempty"`
	PrivacyLevel          string `json:"privacy_level"`
	DisableDuet           *bool  `json:"disable_duet,omitempty"`
	DisableComment        *bool  `json:"disable_comment,omitempty"`
	DisableStitch         *bool  `json:"disable_stitch,omitempty"`
	VideoCoverTimestampMS int32  `json:"video_cover_timestamp_ms,omitempty"`
	BrandContentToggle    *bool  `json:"brand_content_toggle,omitempty"`
	BrandOrganicToggle    *bool  `json:"brand_organic_toggle,omitempty"`
	IsAIGC                *bool  `json:"is_aigc,omitempty"`
}

// VideoSourceInfo tells TikTok how to fetch or receive the video.
type VideoSourceInfo struct {
	Source          string `json:"source"`
	VideoURL        string `json:"video_url,omitempty"`
	VideoSize       int64  `json:"video_size,omitempty"`
	ChunkSize       int64  `json:"chunk_size,omitempty"`
	TotalChunkCount int64  `json:"total_chunk_count,omitempty"`
}

// DirectVideoPostRequest initializes a TikTok Direct Post video upload.
type DirectVideoPostRequest struct {
	PostInfo   DirectPostInfo  `json:"post_info"`
	SourceInfo VideoSourceInfo `json:"source_info"`
}

// DirectVideoPostInit contains the publish id and optional upload URL.
type DirectVideoPostInit struct {
	PublishID string `json:"publish_id"`
	UploadURL string `json:"upload_url,omitempty"`
}

// PostStatus is returned by TikTok's post status endpoint.
type PostStatus struct {
	Status                  string  `json:"status"`
	FailReason              string  `json:"fail_reason,omitempty"`
	PubliclyAvailablePostID []int64 `json:"publicaly_available_post_id,omitempty"`
	UploadedBytes           int64   `json:"uploaded_bytes,omitempty"`
	DownloadedBytes         int64   `json:"downloaded_bytes,omitempty"`
}

type creatorInfoResponse struct {
	Data  CreatorInfo `json:"data"`
	Error ErrorObject `json:"error"`
}

type directVideoPostResponse struct {
	Data  DirectVideoPostInit `json:"data"`
	Error ErrorObject         `json:"error"`
}

type postStatusResponse struct {
	Data  PostStatus  `json:"data"`
	Error ErrorObject `json:"error"`
}

// QueryCreatorInfo returns current creator permissions for Content Posting API.
func (c *Client) QueryCreatorInfo(ctx context.Context, accessToken string) (*CreatorInfo, error) {
	var result creatorInfoResponse
	if err := c.postJSON(ctx, "/v2/post/publish/creator_info/query/", accessToken, map[string]any{}, &result); err != nil {
		return nil, fmt.Errorf("query creator info: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return nil, fmt.Errorf("query creator info: %w", err)
	}
	return &result.Data, nil
}

// InitDirectVideoPost initializes a direct video post. If source is FILE_UPLOAD,
// TikTok returns an upload_url that the caller uploads chunks to.
func (c *Client) InitDirectVideoPost(ctx context.Context, accessToken string, req DirectVideoPostRequest) (*DirectVideoPostInit, error) {
	if err := validateDirectVideoPost(req); err != nil {
		return nil, err
	}
	var result directVideoPostResponse
	if err := c.postJSON(ctx, "/v2/post/publish/video/init/", accessToken, req, &result); err != nil {
		return nil, fmt.Errorf("init direct video post: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return nil, fmt.Errorf("init direct video post: %w", err)
	}
	return &result.Data, nil
}

// FetchPostStatus returns Content Posting processing status for a publish_id.
func (c *Client) FetchPostStatus(ctx context.Context, accessToken, publishID string) (*PostStatus, error) {
	publishID = strings.TrimSpace(publishID)
	if publishID == "" {
		return nil, fmt.Errorf("publish_id is required")
	}
	var result postStatusResponse
	if err := c.postJSON(ctx, "/v2/post/publish/status/fetch/", accessToken, map[string]string{"publish_id": publishID}, &result); err != nil {
		return nil, fmt.Errorf("fetch post status: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return nil, fmt.Errorf("fetch post status: %w", err)
	}
	return &result.Data, nil
}

func (c *Client) postJSON(ctx context.Context, path, accessToken string, payload any, out any) error {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+path, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)
	httpReq.Header.Set("Content-Type", "application/json; charset=UTF-8")

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("TikTok content posting returned HTTP %d", resp.StatusCode)
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// ValidateDirectVideoPost validates media transport before a durable send is reserved.
func ValidateDirectVideoPost(req DirectVideoPostRequest) error { return validateDirectVideoPost(req) }

func validateDirectVideoPost(req DirectVideoPostRequest) error {
	if strings.TrimSpace(req.PostInfo.PrivacyLevel) == "" {
		return fmt.Errorf("privacy_level is required")
	}
	source := strings.TrimSpace(req.SourceInfo.Source)
	switch source {
	case SourcePullFromURL:
		parsed, err := url.Parse(req.SourceInfo.VideoURL)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
			return fmt.Errorf("video_url must be an HTTPS URL without credentials or fragment")
		}
	case SourceFileUpload:
		if req.SourceInfo.VideoSize <= 0 || req.SourceInfo.ChunkSize <= 0 || req.SourceInfo.TotalChunkCount <= 0 {
			return fmt.Errorf("video_size, chunk_size, and total_chunk_count are required for FILE_UPLOAD")
		}
	default:
		return fmt.Errorf("source must be FILE_UPLOAD or PULL_FROM_URL")
	}
	return nil
}
