package tiktok

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const displayVideoFields = "id,create_time,title,video_description,cover_image_url,share_url,duration,height,width,view_count,like_count,comment_count,share_count,is_aigc"

var videoIDPattern = regexp.MustCompile(`^[0-9]{1,30}$`)

func ValidVideoID(id string) bool {
	return videoIDPattern.MatchString(id) && strings.Trim(id, "0") != ""
}

type DisplayVideo struct {
	ID            string `json:"id"`
	CreateTime    int64  `json:"create_time"`
	Title         string `json:"title"`
	Description   string `json:"video_description"`
	CoverImageURL string `json:"cover_image_url"`
	ShareURL      string `json:"share_url"`
	Duration      int32  `json:"duration"`
	Height        int32  `json:"height"`
	Width         int32  `json:"width"`
	ViewCount     *int64 `json:"view_count,omitempty"`
	LikeCount     *int64 `json:"like_count,omitempty"`
	CommentCount  *int64 `json:"comment_count,omitempty"`
	ShareCount    *int64 `json:"share_count,omitempty"`
	IsAIGC        *bool  `json:"is_aigc,omitempty"`
}
type DisplayVideoPage struct {
	Videos  []DisplayVideo `json:"videos"`
	Cursor  int64          `json:"cursor"`
	HasMore bool           `json:"has_more"`
}
type DisplayAPIError struct {
	Code       string
	HTTPStatus int
}

func (e *DisplayAPIError) Error() string {
	return fmt.Sprintf("TikTok Display API failed (HTTP %d, code %s)", e.HTTPStatus, e.Code)
}

func (c *Client) displayVideos(ctx context.Context, path, token string, body any) (*DisplayVideoPage, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+path+"?fields="+url.QueryEscape(displayVideoFields), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var result struct {
		Data  *DisplayVideoPage `json:"data"`
		Error ErrorObject       `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&result); err != nil {
		return nil, fmt.Errorf("invalid TikTok Display response: %w", err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 || result.Error.Code != "ok" {
		return nil, &DisplayAPIError{Code: result.Error.Code, HTTPStatus: res.StatusCode}
	}
	if result.Data == nil || len(result.Data.Videos) > 20 || result.Data.Cursor < 0 {
		return nil, fmt.Errorf("invalid TikTok Display data")
	}
	if result.Data.Videos == nil {
		result.Data.Videos = []DisplayVideo{}
	}
	for _, v := range result.Data.Videos {
		if !ValidVideoID(v.ID) || v.CreateTime < 0 || v.Duration < 0 {
			return nil, fmt.Errorf("invalid TikTok video metadata")
		}
	}
	return result.Data, nil
}
func (c *Client) ListVideos(ctx context.Context, token string, cursor int64) (*DisplayVideoPage, error) {
	if cursor < 0 {
		return nil, fmt.Errorf("invalid video cursor")
	}
	body := map[string]any{"max_count": 20}
	if cursor > 0 {
		body["cursor"] = cursor
	}
	result, err := c.displayVideos(ctx, "/v2/video/list/", token, body)
	if err != nil {
		return nil, err
	}
	if result.HasMore && (result.Cursor == 0 || result.Cursor == cursor || (cursor > 0 && result.Cursor > cursor)) {
		return nil, fmt.Errorf("TikTok pagination did not advance")
	}
	return result, nil
}
func (c *Client) QueryVideos(ctx context.Context, token string, ids []string) (*DisplayVideoPage, error) {
	if len(ids) == 0 || len(ids) > 20 {
		return nil, fmt.Errorf("video query requires 1 to 20 IDs")
	}
	requested := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !ValidVideoID(id) {
			return nil, fmt.Errorf("invalid video ID")
		}
		requested[id] = true
	}
	result, err := c.displayVideos(ctx, "/v2/video/query/", token, map[string]any{"filters": map[string]any{"video_ids": ids}})
	if err != nil {
		return nil, err
	}
	for _, video := range result.Videos {
		if !requested[video.ID] {
			return nil, fmt.Errorf("TikTok returned an unrequested video")
		}
	}
	result.HasMore = false
	result.Cursor = 0
	return result, nil
}
