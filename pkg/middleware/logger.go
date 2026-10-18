package middleware

import (
	"bufio"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type responseWriter struct {
	http.ResponseWriter
	statusCode   int
	bytesWritten int
	mu           sync.Mutex
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	n, err := rw.ResponseWriter.Write(b)
	rw.mu.Lock()
	rw.bytesWritten += n
	rw.mu.Unlock()
	return n, err
}

func (rw *responseWriter) Flush() {
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (rw *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := rw.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("hijack not supported by underlying response writer")
}

func Logger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()

			rw := &responseWriter{
				ResponseWriter: w,
				statusCode:     http.StatusOK,
			}

			next.ServeHTTP(rw, r)

			reqID := GetRequestID(r.Context())

			logger.Info("HTTP Request",
				"method", r.Method,
				"path", safeRequestLogPath(r.URL.Path),
				"status", rw.statusCode,
				"duration", time.Since(start).String(),
				"request_id", reqID,
				"bytes", rw.bytesWritten,
				"ip", r.RemoteAddr,
			)
		})
	}
}

func safeRequestLogPath(path string) string {
	for _, prefix := range []string{"/internal/v1/admin/", "/api/v1/platform-admin/"} {
		if strings.HasPrefix(path, prefix) {
			return prefix + "[redacted]"
		}
	}
	if marker := "/studio-layout/"; strings.Contains(path, marker) {
		return path[:strings.Index(path, marker)+len(marker)] + "[redacted]"
	}
	return path
}
