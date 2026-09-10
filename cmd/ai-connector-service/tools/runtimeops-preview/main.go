// runtimeops-preview is a loopback-only browser test harness. It never contacts AI.
package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/runtimeops"
	"github.com/livento/livento/pkg/middleware"
)

func main() {
	upstream := httptest.NewServer(http.HandlerFunc(fixture))
	defer upstream.Close()
	token := "fixture." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"sub":"preview-operator","exp":%d}`, time.Now().Add(time.Hour).Unix()))) + ".signature"
	r := chi.NewRouter()
	r.Post("/api/v1/auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": token, "expires_in": 3600})
	})
	r.Route("/api/v1/operations/ai-runtime", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+token {
					http.Error(w, "fixture login required", 401)
					return
				}
				ctx := context.WithValue(r.Context(), middleware.UserIDKey, "preview-operator")
				next.ServeHTTP(w, r.WithContext(ctx))
			})
		})
		runtimeops.New(runtimeops.Options{Origin: upstream.URL, ViewerToken: "fixture-viewer", AdminToken: "fixture-admin", UserIDs: []string{"preview-operator"}}).RegisterRoutes(r)
	})
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"status":"ok"}`)) })
	log.Print("Browser fixture only; no AI calls. Listening on http://127.0.0.1:4806")
	server := &http.Server{Addr: "127.0.0.1:4806", Handler: r, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.ListenAndServe())
}

func fixture(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/events") {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, stage := range []string{"started", "completed"} {
			if stage == "completed" {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Second):
				}
			}
			fmt.Fprintf(w, "event: progress\ndata: {\"fixture\":true,\"stage\":%q}\n\n", stage)
			w.(http.Flusher).Flush()
		}
		return
	}
	if strings.HasSuffix(r.URL.Path, "/preview") {
		// A short silent WAV verifies binary forwarding and the browser audio control.
		data := make([]byte, 44+16000)
		copy(data, "RIFF")
		binary.LittleEndian.PutUint32(data[4:], uint32(len(data)-8))
		copy(data[8:], "WAVEfmt ")
		binary.LittleEndian.PutUint32(data[16:], 16)
		binary.LittleEndian.PutUint16(data[20:], 1)
		binary.LittleEndian.PutUint16(data[22:], 1)
		binary.LittleEndian.PutUint32(data[24:], 8000)
		binary.LittleEndian.PutUint32(data[28:], 16000)
		binary.LittleEndian.PutUint16(data[32:], 2)
		binary.LittleEndian.PutUint16(data[34:], 16)
		copy(data[36:], "data")
		binary.LittleEndian.PutUint32(data[40:], 16000)
		w.Header().Set("Content-Type", "audio/wav")
		w.Write(data)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"fixture": true, "method": r.Method, "path": r.URL.Path, "status": "ok", "message": "Dữ liệu kiểm thử giao diện; chưa gọi dịch vụ AI thật."})
}
