package facebookapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestListLiveVideoCommentsUsesServerOwnedLiveIDAndCursor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v25.0/live-123/comments" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer page-token" {
			t.Fatalf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if !strings.Contains(r.URL.Query().Get("fields"), "permalink_url") {
			t.Fatalf("fields must request permalink_url, got %q", r.URL.Query().Get("fields"))
		}
		if r.URL.Query().Get("after") != "cursor-1" || r.URL.Query().Get("order") != "chronological" {
			t.Fatalf("query = %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"comment-1","from":{"id":"viewer-1","name":"Mai"},"message":"Giá bao nhiêu?","created_time":"2026-08-27T05:00:00Z","permalink_url":"https://www.facebook.com/page/videos/1/?comment_id=9"}],"paging":{"cursors":{"after":"cursor-2"}}}`))
	}))
	defer server.Close()

	client, err := NewClient(Config{BaseURL: server.URL + "/v25.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.ListLiveVideoComments(context.Background(), "page-token", "live-123", "cursor-1")
	if err != nil {
		t.Fatal(err)
	}
	if page.AfterCursor != "cursor-2" || len(page.Comments) != 1 {
		t.Fatalf("page = %+v", page)
	}
	comment := page.Comments[0]
	if comment.ID != "comment-1" || comment.AuthorID != "viewer-1" || comment.Message != "Giá bao nhiêu?" {
		t.Fatalf("comment = %+v", comment)
	}
	if !comment.CreatedTime.Equal(time.Date(2026, time.August, 27, 5, 0, 0, 0, time.UTC)) {
		t.Fatalf("created_time = %s", comment.CreatedTime)
	}
	if comment.PermalinkURL != "https://www.facebook.com/page/videos/1/?comment_id=9" || comment.AuthorName != "Mai" {
		t.Fatalf("author and permalink must be exposed: %+v", comment)
	}
	if comment.CreatedTimeRaw != "2026-08-27T05:00:00Z" {
		t.Fatalf("created_time raw = %q", comment.CreatedTimeRaw)
	}
}

func TestListLiveVideoCommentsRetainsMissingAndMalformedProviderTimesForQuarantine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"missing","from":{"id":"viewer-1"},"message":"missing time"},
			{"id":"malformed","from":{"id":"viewer-2"},"message":"bad time","created_time":"not-a-facebook-time"},
			{"id":"hidden","message":"no from, no permalink","created_time":"2026-08-27T05:00:00Z"}
		]}`))
	}))
	defer server.Close()

	client, err := NewClient(Config{BaseURL: server.URL + "/v25.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.ListLiveVideoComments(context.Background(), "page-token", "live-123", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Comments) != 3 {
		t.Fatalf("comments = %#v", page.Comments)
	}
	if !page.Comments[0].CreatedTime.IsZero() || page.Comments[0].CreatedTimeRaw != "" {
		t.Fatalf("missing provider time was altered: %#v", page.Comments[0])
	}
	if !page.Comments[1].CreatedTime.IsZero() || page.Comments[1].CreatedTimeRaw != "not-a-facebook-time" {
		t.Fatalf("malformed provider time was altered: %#v", page.Comments[1])
	}
	if hidden := page.Comments[2]; hidden.AuthorID != "" || hidden.AuthorName != "" || hidden.PermalinkURL != "" {
		t.Fatalf("a hidden commenter must decode to empty author fields: %#v", hidden)
	}
}

func TestListLiveVideoCommentsReadsTheVideoOffsetAndDropsUnusableOnes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Query().Get("fields"), "live_broadcast_timestamp") {
			t.Fatalf("fields must request live_broadcast_timestamp, got %q", r.URL.Query().Get("fields"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"c1","message":"Chốt A01 5","created_time":"2026-11-18T16:38:19+0000","live_broadcast_timestamp":24},
			{"id":"c2","message":"Chốt A02 7","created_time":"2026-11-18T16:38:24+0000","live_broadcast_timestamp":29.9},
			{"id":"c3","message":"no field","created_time":"2026-11-18T16:38:25+0000"},
			{"id":"c4","message":"negative","created_time":"2026-11-18T16:38:26+0000","live_broadcast_timestamp":-3},
			{"id":"c5","message":"too large","created_time":"2026-11-18T16:38:27+0000","live_broadcast_timestamp":999999999}
		]}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v25.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.ListLiveVideoComments(context.Background(), "page-token", "live-123", "")
	if err != nil || len(page.Comments) != 5 {
		t.Fatalf("page = %+v err = %v", page, err)
	}
	want := []*int{intRef(24), intRef(29), nil, nil, nil}
	for i, comment := range page.Comments {
		got := comment.BroadcastOffsetSeconds
		if (got == nil) != (want[i] == nil) || (got != nil && *got != *want[i]) {
			t.Fatalf("comment %s offset = %v, want %v", comment.ID, got, want[i])
		}
	}
}

func TestListLiveVideoCommentsRetriesWithoutTheOffsetFieldOnceGraphRejectsIt(t *testing.T) {
	var withField, withoutField int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Query().Get("fields"), "live_broadcast_timestamp") {
			withField++
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"(#100) Tried accessing nonexisting field","code":100}}`))
			return
		}
		withoutField++
		_, _ = w.Write([]byte(`{"data":[{"id":"c1","message":"Chốt A01 5","created_time":"2026-11-18T16:38:19+0000"}]}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v25.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		page, err := client.ListLiveVideoComments(context.Background(), "page-token", "live-123", "")
		if err != nil || len(page.Comments) != 1 || page.Comments[0].BroadcastOffsetSeconds != nil {
			t.Fatalf("poll %d: comments must still be collected without the offset: page=%+v err=%v", i, page, err)
		}
	}
	if withField != 1 || withoutField != 3 {
		t.Fatalf("the rejected field is asked once, then remembered: with=%d without=%d", withField, withoutField)
	}
}

func TestListLiveVideoCommentsKeepsAskingForTheOffsetWhenTheRetryFailsToo(t *testing.T) {
	var withField int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("fields"), "live_broadcast_timestamp") {
			withField++
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid cursor","code":100}}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v25.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := client.ListLiveVideoComments(context.Background(), "page-token", "live-123", "bad"); err == nil {
			t.Fatal("a Graph error that has nothing to do with the field must still be returned")
		}
	}
	if withField != 2 {
		t.Fatalf("a failed retry proves nothing about the field, so it is not given up: %d", withField)
	}
}

func intRef(v int) *int { return &v }

func TestListLiveVideoCommentsReturnsSanitizedProviderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"sensitive provider detail","code":4,"error_subcode":2446079,"is_transient":true}}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v25.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.ListLiveVideoComments(context.Background(), "page-token", "live-123", "")
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Code != 4 || apiErr.Subcode != 2446079 || apiErr.RetryAfter != 7*time.Second {
		t.Fatalf("error = %#v", err)
	}
	if strings.Contains(err.Error(), "sensitive provider detail") {
		t.Fatalf("provider message leaked: %v", err)
	}
}

func TestNewClientRejectsUntrustedEndpoint(t *testing.T) {
	if _, err := NewClient(Config{BaseURL: "https://attacker.example/v25.0"}); err != ErrInvalidEndpoint {
		t.Fatalf("NewClient() error = %v", err)
	}
	if _, err := NewClient(Config{BaseURL: "https://graph.facebook.com/latest"}); err != ErrInvalidEndpoint {
		t.Fatalf("NewClient() unversioned error = %v", err)
	}
}

func TestParseTimeAcceptsGraphAPIOffsetWithoutColon(t *testing.T) {
	got := parseTime("2026-08-27T12:00:00+0700")
	want := time.Date(2026, time.August, 27, 5, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("parseTime() = %s, want %s", got, want)
	}
}
