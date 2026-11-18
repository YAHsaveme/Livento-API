package facebookapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	maxProviderResponseSize = 8 << 20
	defaultPollInterval     = 3 * time.Second
)

var (
	ErrAccessTokenRequired = errors.New("facebook page access token is required")
	ErrInvalidEndpoint     = errors.New("facebook Graph API endpoint is invalid")
)

var graphVersionPathPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+$`)

type Config struct {
	BaseURL    string
	HTTPClient *http.Client
	// PreviewAllowed overrides which preview manifest URLs may be fetched (tests only).
	PreviewAllowed func(*url.URL) bool
}

type Client struct {
	baseURL        *url.URL
	httpClient     *http.Client
	previewAllowed func(*url.URL) bool
	previewClient  *http.Client
	// previewSeen remembers the last preview reading of each Live so progress is measured between polls.
	previewMu   sync.Mutex
	previewSeen map[string]previewObservation
	now         func() time.Time
	// offsetFieldRejected is set once Graph accepted a comments request only after live_broadcast_timestamp was
	// dropped, so a Graph version without that field costs one retry, not every poll.
	offsetFieldRejected atomic.Bool
}

type APIError struct {
	StatusCode int
	Code       int
	Subcode    int
	Transient  bool
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	if e == nil {
		return "facebook Graph API error"
	}
	return fmt.Sprintf("facebook Graph API returned HTTP %d (code=%d, subcode=%d)", e.StatusCode, e.Code, e.Subcode)
}

type LiveVideoCommentPage struct {
	AfterCursor     string
	PollingInterval time.Duration
	Comments        []LiveVideoComment
}

type LiveVideoComment struct {
	ID             string
	AuthorID       string
	AuthorName     string
	Message        string
	CreatedTime    time.Time
	CreatedTimeRaw string
	// PermalinkURL is Graph permalink_url of the comment; empty when Facebook omits it. AuthorID/AuthorName are empty
	// when Facebook hides `from` for this commenter.
	PermalinkURL string
	// BroadcastOffsetSeconds is Graph live_broadcast_timestamp: seconds from the start of the Facebook video to the
	// comment, the 0:24 Facebook shows on a replay. Nil when Graph omits it or sends an unusable value.
	BroadcastOffsetSeconds *int
}

// maxBroadcastOffsetSeconds bounds a plausible live: Facebook lives last at most 8 hours; 48 h leaves room for clock
// oddities without storing garbage.
const maxBroadcastOffsetSeconds = 48 * 60 * 60

// LiveVideo contains only provider state and identity. SecureStreamURL is
// deliberately not serializable; callers must persist it in the destination
// vault and must never return or log it.
type LiveVideo struct {
	ID              string `json:"id"`
	Status          string `json:"status"`
	SecureStreamURL string `json:"-"`
}

func NewClient(config Config) (*Client, error) {
	baseURL := strings.TrimSpace(config.BaseURL)
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, ErrInvalidEndpoint
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopback(parsed.Hostname())) {
		return nil, ErrInvalidEndpoint
	}
	if parsed.Hostname() != "graph.facebook.com" && !isLoopback(parsed.Hostname()) {
		return nil, ErrInvalidEndpoint
	}
	if parsed.Hostname() == "graph.facebook.com" && !graphVersionPathPattern.MatchString(strings.Trim(parsed.Path, "/")) {
		return nil, ErrInvalidEndpoint
	}

	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second, Transport: otelhttp.NewTransport(http.DefaultTransport)}
	}
	allowed := config.PreviewAllowed
	if allowed == nil {
		allowed = defaultPreviewAllowed
	}
	// The strict dialler (public addresses only) applies unless a test overrides the allowed hosts.
	return &Client{baseURL: parsed, httpClient: client, previewAllowed: allowed, previewClient: newPreviewHTTPClient(config.PreviewAllowed == nil), previewSeen: map[string]previewObservation{}, now: time.Now}, nil
}

func (c *Client) ListLiveVideoComments(
	ctx context.Context,
	accessToken,
	liveVideoID,
	afterCursor string,
) (*LiveVideoCommentPage, error) {
	withOffset := !c.offsetFieldRejected.Load()
	page, err := c.listLiveVideoComments(ctx, accessToken, liveVideoID, afterCursor, withOffset)
	var apiErr *APIError
	if err != nil && withOffset && errors.As(err, &apiErr) && apiErr.Code == 100 {
		// Code 100 is Graph's "invalid parameter", which an unknown field also produces. Collecting comments matters
		// more than the video offset, so retry without it; only a success proves the field was the cause.
		retried, retryErr := c.listLiveVideoComments(ctx, accessToken, liveVideoID, afterCursor, false)
		if retryErr == nil {
			c.offsetFieldRejected.Store(true)
			return retried, nil
		}
	}
	return page, err
}

func (c *Client) listLiveVideoComments(
	ctx context.Context,
	accessToken,
	liveVideoID,
	afterCursor string,
	withOffset bool,
) (*LiveVideoCommentPage, error) {
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return nil, ErrAccessTokenRequired
	}
	liveVideoID = strings.TrimSpace(liveVideoID)
	if liveVideoID == "" {
		return nil, errors.New("facebook live video id is required")
	}

	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/" + url.PathEscape(liveVideoID) + "/comments"
	fields := "id,from{id,name},message,created_time,permalink_url"
	if withOffset {
		fields += ",live_broadcast_timestamp"
	}
	query := url.Values{
		"fields": {fields},
		"limit":  {"100"},
		"order":  {"chronological"},
	}
	if afterCursor = strings.TrimSpace(afterCursor); afterCursor != "" {
		query.Set("after", afterCursor)
	}
	endpoint.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create Facebook comments request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "Livento-Platform-Connector/1.0")

	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("Facebook Graph API unavailable: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxProviderResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("read Facebook Graph API response: %w", err)
	}
	if len(body) > maxProviderResponseSize {
		return nil, errors.New("facebook Graph API response exceeded size limit")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, parseAPIError(response, body)
	}

	var payload struct {
		Data []struct {
			ID   string `json:"id"`
			From struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"from"`
			Message                string   `json:"message"`
			PermalinkURL           string   `json:"permalink_url"`
			CreatedTime            string   `json:"created_time"`
			LiveBroadcastTimestamp *float64 `json:"live_broadcast_timestamp"`
		} `json:"data"`
		Paging struct {
			Cursors struct {
				After string `json:"after"`
			} `json:"cursors"`
		} `json:"paging"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("decode Facebook comments response")
	}

	page := &LiveVideoCommentPage{
		AfterCursor:     strings.TrimSpace(payload.Paging.Cursors.After),
		PollingInterval: defaultPollInterval,
		Comments:        make([]LiveVideoComment, 0, len(payload.Data)),
	}
	for _, item := range payload.Data {
		comment := LiveVideoComment{
			ID: strings.TrimSpace(item.ID), AuthorID: strings.TrimSpace(item.From.ID),
			AuthorName: strings.TrimSpace(item.From.Name), Message: strings.TrimSpace(item.Message),
			CreatedTime: parseTime(item.CreatedTime), CreatedTimeRaw: strings.TrimSpace(item.CreatedTime),
			PermalinkURL: strings.TrimSpace(item.PermalinkURL),
		}
		if offset := item.LiveBroadcastTimestamp; offset != nil && *offset >= 0 && *offset <= maxBroadcastOffsetSeconds {
			seconds := int(*offset)
			comment.BroadcastOffsetSeconds = &seconds
		}
		if comment.ID == "" || comment.Message == "" {
			continue
		}
		page.Comments = append(page.Comments, comment)
	}
	return page, nil
}

func (c *Client) CreateUnpublishedLiveVideo(ctx context.Context, accessToken, pageID, title, description string) (*LiveVideo, error) {
	accessToken = strings.TrimSpace(accessToken)
	pageID = strings.TrimSpace(pageID)
	if accessToken == "" {
		return nil, ErrAccessTokenRequired
	}
	if pageID == "" {
		return nil, errors.New("facebook page id is required")
	}
	form := url.Values{"status": {"UNPUBLISHED"}, "title": {strings.TrimSpace(title)}, "description": {strings.TrimSpace(description)}}
	return c.liveVideoRequest(ctx, http.MethodPost, pageID+"/live_videos", accessToken, form)
}

// GetLiveVideo reads a Live Video by ID. It proves nothing about ownership; it
// is only for resolving the authoritative state of an ID that a successful
// create response just returned. The create response itself carries no
// `status` (observed on real Graph v26.0), so status must come from this GET.
func (c *Client) GetLiveVideo(ctx context.Context, accessToken, liveVideoID string) (*LiveVideo, error) {
	liveVideoID = strings.TrimSpace(liveVideoID)
	if liveVideoID == "" {
		return nil, errors.New("facebook live video id is required")
	}
	return c.liveVideoRequest(ctx, http.MethodGet, liveVideoID, accessToken, url.Values{"fields": {"id,status,secure_stream_url"}})
}

// GetPageLiveVideo verifies that liveVideoID belongs to pageID. A supplied ID is
// never accepted from a global lookup without ownership proof.
//
// The Page's /live_videos list edge does NOT include UNPUBLISHED videos (real
// Graph v26.0), so it cannot be the only proof. Proof order:
//  1. GET /{id}?fields=id,status,secure_stream_url,video{from{id}}: the owner
//     (video.from.id) must equal pageID. Assumption (UNVERIFIED against real
//     Meta, official docs were not reachable): the LiveVideo node exposes
//     `video` and the Video node exposes `from`. A different owner is rejected.
//  2. If the node answers but exposes no owner, fall back to the list edge
//     (proves ownership for non-unpublished videos only).
//  3. Anything else fails closed with ErrLiveVideoNotFound.
//
// A failing GET (including an invalid-field 400) is returned as an error; it is
// never treated as proof.
func (c *Client) GetPageLiveVideo(ctx context.Context, accessToken, pageID, liveVideoID string) (*LiveVideo, error) {
	accessToken = strings.TrimSpace(accessToken)
	pageID = strings.TrimSpace(pageID)
	liveVideoID = strings.TrimSpace(liveVideoID)
	if accessToken == "" {
		return nil, ErrAccessTokenRequired
	}
	if pageID == "" || liveVideoID == "" {
		return nil, errors.New("facebook page and live video id are required")
	}
	live, ownerID, err := c.liveVideoWithOwner(ctx, accessToken, liveVideoID)
	if err != nil {
		return nil, err
	}
	if live.ID != liveVideoID {
		return nil, ErrLiveVideoNotFound
	}
	if ownerID != "" {
		if ownerID != pageID {
			return nil, ErrLiveVideoNotFound
		}
		return live, nil
	}
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/" + url.PathEscape(pageID) + "/live_videos"
	endpoint.RawQuery = url.Values{"fields": {"id"}, "limit": {"100"}}.Encode()
	body, err := c.do(ctx, http.MethodGet, endpoint, accessToken, nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("decode Facebook live video list response")
	}
	for _, item := range payload.Data {
		if strings.TrimSpace(item.ID) == liveVideoID {
			return live, nil
		}
	}
	return nil, ErrLiveVideoNotFound
}

// LiveVideoHealth is the ingest health of one Live Video. StreamHealth is the
// provider value as reported (semantics are M3); the stream URL is never read.
type LiveVideoHealth struct {
	ID           string
	Status       string
	StreamHealth string
	// StreamHealthRaw is the first reported stream_health exactly as Graph sent it (cut to 200
	// bytes), kept for operator diagnosis only: Meta documents it as an object, so its real shape
	// is not assumed. It never includes the stream URL or key, which are not requested.
	StreamHealthRaw string
}

// GetLiveVideoHealth reads id,status,ingest_streams{stream_health}. When
// several ingest streams exist the first reported health is returned; no
// stream reports an empty health.
func (c *Client) GetLiveVideoHealth(ctx context.Context, accessToken, liveVideoID string) (*LiveVideoHealth, error) {
	accessToken, liveVideoID = strings.TrimSpace(accessToken), strings.TrimSpace(liveVideoID)
	if accessToken == "" {
		return nil, ErrAccessTokenRequired
	}
	if liveVideoID == "" {
		return nil, errors.New("facebook live video id is required")
	}
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/" + url.PathEscape(liveVideoID)
	endpoint.RawQuery = url.Values{"fields": {"id,status,ingest_streams{stream_health},dash_preview_url,secure_stream_url"}}.Encode()
	body, err := c.do(ctx, http.MethodGet, endpoint, accessToken, nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		ID              string          `json:"id"`
		Status          string          `json:"status"`
		IngestStreams   json.RawMessage `json:"ingest_streams"`
		DashPreviewURL  string          `json:"dash_preview_url"`
		SecureStreamURL string          `json:"secure_stream_url"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("decode Facebook live health response")
	}
	health := &LiveVideoHealth{ID: strings.TrimSpace(payload.ID), Status: strings.TrimSpace(payload.Status)}
	health.StreamHealth, health.StreamHealthRaw = firstStreamHealth(payload.IngestStreams)
	previewNote := ""
	// Only when Facebook reported no stream_health at all (StreamHealthRaw is empty): a reported value, even
	// one this code does not understand, is never replaced by the preview.
	if health.StreamHealthRaw == "" && strings.TrimSpace(payload.DashPreviewURL) != "" {
		health.StreamHealth, previewNote = c.previewIngestHealth(ctx, liveVideoID, payload.DashPreviewURL)
		if health.StreamHealth != "" {
			health.StreamHealthRaw = "stream_health absent; " + previewNote
		}
	}
	if health.StreamHealthRaw == "" {
		// Diagnostics only (logged, never returned): what Facebook says when it reports no health at
		// all, e.g. no ingest stream yet. The query asks for stream_health only, so no URL or key.
		raw := strings.TrimSpace(string(payload.IngestStreams))
		if len(raw) > 200 {
			raw = strings.ToValidUTF8(raw[:200], "") // never leave half a multibyte character
		}
		// Only presence and a short fingerprint of the two URLs are logged, never the URLs themselves: a
		// preview that exists tells whether Facebook is receiving media; the fingerprint tells whether the
		// ingest URL Facebook currently reports for this Live is the one the egress was given.
		sum := sha256.Sum256([]byte(payload.SecureStreamURL))
		health.StreamHealthRaw = "no stream_health; status=" + health.Status + " ingest_streams=" + raw +
			" dash_preview=" + strconv.FormatBool(strings.TrimSpace(payload.DashPreviewURL) != "") + strings.TrimRight(" "+previewNote, " ") +
			" stream_url_sha=" + hex.EncodeToString(sum[:4]) + " url_parts=" + urlPartsFingerprint(payload.SecureStreamURL)
	}
	return health, nil
}

func (c *Client) liveVideoWithOwner(ctx context.Context, accessToken, liveVideoID string) (*LiveVideo, string, error) {
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/" + url.PathEscape(liveVideoID)
	endpoint.RawQuery = url.Values{"fields": {"id,status,secure_stream_url,video{from{id}}"}}.Encode()
	body, err := c.do(ctx, http.MethodGet, endpoint, accessToken, nil)
	if err != nil {
		return nil, "", err
	}
	var payload struct {
		ID              string `json:"id"`
		Status          string `json:"status"`
		SecureStreamURL string `json:"secure_stream_url"`
		Video           struct {
			From struct {
				ID string `json:"id"`
			} `json:"from"`
		} `json:"video"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, "", errors.New("decode Facebook live video response")
	}
	return &LiveVideo{ID: strings.TrimSpace(payload.ID), Status: strings.TrimSpace(payload.Status), SecureStreamURL: strings.TrimSpace(payload.SecureStreamURL)}, strings.TrimSpace(payload.Video.From.ID), nil
}

func (c *Client) PublishLiveVideo(ctx context.Context, accessToken, liveVideoID string) error {
	_, err := c.liveVideoRequest(ctx, http.MethodPost, strings.TrimSpace(liveVideoID), accessToken, url.Values{"status": {"LIVE_NOW"}})
	return err
}

func (c *Client) EndLiveVideo(ctx context.Context, accessToken, liveVideoID string) error {
	_, err := c.liveVideoRequest(ctx, http.MethodPost, strings.TrimSpace(liveVideoID), accessToken, url.Values{"end_live_video": {"true"}})
	return err
}

var ErrLiveVideoNotFound = errors.New("facebook live video was not found on the expected page")

func (c *Client) liveVideoRequest(ctx context.Context, method, path, accessToken string, form url.Values) (*LiveVideo, error) {
	accessToken = strings.TrimSpace(accessToken)
	path = strings.Trim(path, "/")
	if accessToken == "" {
		return nil, ErrAccessTokenRequired
	}
	if path == "" {
		return nil, errors.New("facebook live video path is required")
	}
	endpoint := *c.baseURL
	parts := strings.Split(path, "/")
	for index, part := range parts {
		parts[index] = url.PathEscape(part)
	}
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/" + strings.Join(parts, "/")
	if form != nil {
		endpoint.RawQuery = form.Encode()
	}
	body, err := c.do(ctx, method, endpoint, accessToken, nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		ID              string `json:"id"`
		Status          string `json:"status"`
		SecureStreamURL string `json:"secure_stream_url"`
		Success         bool   `json:"success"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("decode Facebook live video response")
	}
	if method == http.MethodPost && strings.TrimSpace(payload.ID) == "" && !payload.Success {
		return nil, errors.New("Facebook live video response did not confirm success")
	}
	return &LiveVideo{ID: strings.TrimSpace(payload.ID), Status: strings.TrimSpace(payload.Status), SecureStreamURL: strings.TrimSpace(payload.SecureStreamURL)}, nil
}

func (c *Client) do(ctx context.Context, method string, endpoint url.URL, accessToken string, body io.Reader) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
	if err != nil {
		return nil, fmt.Errorf("create Facebook Graph API request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "Livento-Platform-Connector/1.0")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("Facebook Graph API unavailable: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxProviderResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("read Facebook Graph API response: %w", err)
	}
	if len(responseBody) > maxProviderResponseSize {
		return nil, errors.New("facebook Graph API response exceeded size limit")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, parseAPIError(response, responseBody)
	}
	return responseBody, nil
}

func parseAPIError(response *http.Response, body []byte) *APIError {
	apiErr := &APIError{StatusCode: response.StatusCode, RetryAfter: parseRetryAfter(response.Header.Get("Retry-After"))}
	var payload struct {
		Error struct {
			Code      int  `json:"code"`
			Subcode   int  `json:"error_subcode"`
			Transient bool `json:"is_transient"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil {
		apiErr.Code = payload.Error.Code
		apiErr.Subcode = payload.Error.Subcode
		apiErr.Transient = payload.Error.Transient
	}
	return apiErr
}

func parseRetryAfter(value string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func parseTime(value string) time.Time {
	value = strings.TrimSpace(value)
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05.000-0700",
	} {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// firstStreamHealth reads stream_health from ingest_streams, which Graph returns either as an edge
// ({"data":[...]}) or as a plain list ([...]). A shape or value it does not understand reads as "no
// reported health", which the caller treats as not yet healthy, never as an error.
func firstStreamHealth(raw json.RawMessage) (value, sample string) {
	type stream struct {
		StreamHealth json.RawMessage `json:"stream_health"`
	}
	var list []stream
	if err := json.Unmarshal(raw, &list); err != nil {
		var edge struct {
			Data []stream `json:"data"`
		}
		if err := json.Unmarshal(raw, &edge); err != nil {
			return "", ""
		}
		list = edge.Data
	}
	for _, item := range list {
		if len(item.StreamHealth) == 0 || string(item.StreamHealth) == "null" {
			continue
		}
		if sample == "" {
			sample = string(item.StreamHealth)
			if len(sample) > 200 {
				sample = sample[:200]
			}
		}
		var text string
		if json.Unmarshal(item.StreamHealth, &text) == nil && strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text), sample
		}
		if word := healthFromMetrics(item.StreamHealth); word != "" {
			return word, sample
		}
	}
	return "", sample
}

// Video floors for reading Graph's stream_health measurements as a health word.
// Audio must be arriving, but bitrate cannot establish whether the host is speaking:
// encoded silence during preparation and pauses uses about 5-6 kbps in real runs.
// Requiring speech-level audio bitrate before READY prevents the host from starting.
const (
	minHealthyVideoBitrate   = 300_000 // bits/s
	minHealthyVideoFramerate = 10      // frames/s
)

// healthFromMetrics returns "good" when usable video and a positive audio signal
// are arriving (including encoded silence), "poor" when video is below the floors,
// "no_signal" when either signal is absent, and "" when a required measurement is missing.
func healthFromMetrics(raw json.RawMessage) string {
	var m struct {
		VideoBitrate   *float64 `json:"video_bitrate"`
		AudioBitrate   *float64 `json:"audio_bitrate"`
		VideoFramerate *float64 `json:"video_framerate"`
	}
	if json.Unmarshal(raw, &m) != nil || m.VideoBitrate == nil || m.AudioBitrate == nil {
		return ""
	}
	if *m.VideoBitrate <= 0 || *m.AudioBitrate <= 0 {
		return "no_signal"
	}
	if *m.VideoBitrate < minHealthyVideoBitrate ||
		(m.VideoFramerate != nil && *m.VideoFramerate < minHealthyVideoFramerate) {
		return "poor"
	}
	return "good"
}

// urlPartsFingerprint describes an ingest URL for the log without revealing it: the last path segment
// (the stream key) and each query parameter value as a 2-byte sha256 fingerprint, parameter names in
// sorted order. Comparing two URLs part by part shows which component differs.
func urlPartsFingerprint(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "unparsable"
	}
	fp := func(value string) string {
		sum := sha256.Sum256([]byte(value))
		return hex.EncodeToString(sum[:2])
	}
	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	parts := []string{"host=" + u.Host, "key=" + fp(segments[len(segments)-1])}
	query := u.Query()
	names := make([]string, 0, len(query))
	for name := range query {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		parts = append(parts, name+"="+fp(query.Get(name)))
	}
	return strings.Join(parts, ",")
}
