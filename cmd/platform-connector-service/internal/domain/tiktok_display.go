package domain

import "errors"

var ErrTikTokVideoListScope = errors.New("TikTok video.list authorization required")
var ErrTikTokDisplayUnavailable = errors.New("TikTok Display API unavailable")
var ErrTikTokDisplayRateLimited = errors.New("TikTok Display API rate limited")

type TikTokVideo struct {
	ID            string  `json:"id"`
	CreateTime    int64   `json:"create_time"`
	Title         string  `json:"title"`
	Description   string  `json:"video_description"`
	CoverImageURL string  `json:"cover_image_url,omitempty"`
	ShareURL      string  `json:"share_url,omitempty"`
	Duration      int32   `json:"duration"`
	Height        int32   `json:"height"`
	Width         int32   `json:"width"`
	ViewCount     *string `json:"view_count,omitempty"`
	LikeCount     *string `json:"like_count,omitempty"`
	CommentCount  *string `json:"comment_count,omitempty"`
	ShareCount    *string `json:"share_count,omitempty"`
	IsAIGC        *bool   `json:"is_aigc,omitempty"`
}
type TikTokVideoPage struct {
	Videos  []TikTokVideo `json:"videos"`
	Cursor  string        `json:"cursor,omitempty"`
	HasMore bool          `json:"has_more"`
}
type TikTokVideoQuery struct {
	VideoIDs []string `json:"video_ids"`
}
