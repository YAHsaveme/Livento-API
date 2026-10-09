package facebookapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetLiveVideoHealthReadsOnlyHealthFieldsAndNeverTheStreamURL(t *testing.T) {
	var fields string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fields = r.URL.Query().Get("fields")
		_, _ = w.Write([]byte(`{"id":"live-a","status":"UNPUBLISHED","secure_stream_url":"rtmps://x/y","ingest_streams":{"data":[{"stream_health":""},{"stream_health":"GOOD"}]}}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v26.0"})
	if err != nil {
		t.Fatal(err)
	}
	health, err := client.GetLiveVideoHealth(context.Background(), "page-token", "live-a")
	if err != nil || health.ID != "live-a" || health.Status != "UNPUBLISHED" || health.StreamHealth != "GOOD" {
		t.Fatalf("health=%+v err=%v", health, err)
	}
	if fields != "id,status,ingest_streams{stream_health}" {
		t.Fatalf("fields = %q", fields)
	}
	if _, err := client.GetLiveVideoHealth(context.Background(), "", "live-a"); err == nil {
		t.Fatal("missing token accepted")
	}
}

func TestFirstStreamHealthToleratesTheShapesGraphReturns(t *testing.T) {
	cases := []struct{ raw, want, sample string }{
		{`{"data":[{"stream_health":""},{"stream_health":"GOOD"}]}`, "GOOD", `""`},
		{`[{"stream_health":"EXCELLENT"}]`, "EXCELLENT", `"EXCELLENT"`},
		{`[{"stream_health":{"level":"GOOD"}}]`, "", `{"level":"GOOD"}`},
		{`[]`, "", ""},
		{`"unexpected"`, "", ""},
		{``, "", ""},
		{`null`, "", ""},
	}
	for _, c := range cases {
		got, sample := firstStreamHealth([]byte(c.raw))
		if got != c.want || sample != c.sample {
			t.Errorf("firstStreamHealth(%s) = %q, %q; want %q, %q", c.raw, got, sample, c.want, c.sample)
		}
	}
}
