package main

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteJSON(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		payload    any
		wantStatus int
		wantBody   string
	}{
		{
			name:       "unencodable payload",
			status:     http.StatusOK,
			payload:    map[string]float64{"value": math.NaN()},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   `{"error":{"code":"PLATFORM_ADMIN_DATA_UNAVAILABLE","message":"Không thể tải dữ liệu quản trị hệ thống."}}` + "\n",
		},
		{
			name:       "bare JSON",
			status:     http.StatusCreated,
			payload:    map[string]string{"value": "<ok>"},
			wantStatus: http.StatusCreated,
			wantBody:   `{"value":"\u003cok\u003e"}` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			writeJSON(recorder, tt.status, tt.payload)
			response := recorder.Result()
			defer response.Body.Close()

			if response.StatusCode != tt.wantStatus {
				t.Errorf("status = %d, want %d", response.StatusCode, tt.wantStatus)
			}
			for name, want := range map[string]string{
				"Content-Type":           "application/json; charset=utf-8",
				"Cache-Control":          "no-store",
				"X-Content-Type-Options": "nosniff",
			} {
				if got := response.Header.Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != tt.wantBody {
				t.Errorf("body = %q, want %q", body, tt.wantBody)
			}
		})
	}
}
