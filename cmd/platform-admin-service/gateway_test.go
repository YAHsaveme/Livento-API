package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/pkg/middleware"
)

func TestPlatformAdminGateway(t *testing.T) {
	if os.Getenv("LIVENTO_028_GATEWAY_TEST") != "1" {
		t.Skip("run scripts/test-platform-admin-postgres.sh for mandatory Docker gateway proof")
	}
	repo, _ := testPGRepo(t)
	c := testConfig()
	var enabled atomic.Bool
	enabled.Store(true)
	on := newHandler(c, repo, func() time.Time { return fixtureNow })
	offConfig := c
	offConfig.Enabled = false
	off := newHandler(offConfig, repo, func() time.Time { return fixtureNow })
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if enabled.Load() {
			on.ServeHTTP(w, r)
		} else {
			off.ServeHTTP(w, r)
		}
	}))
	defer service.Close()
	var merchantWrites atomic.Int32
	merchant := httptest.NewServer(middleware.Auth(c.MerchantJWT)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { merchantWrites.Add(1); w.WriteHeader(204) })))
	defer merchant.Close()
	upstreamPattern := regexp.MustCompile(`server ([a-z][a-z0-9-]*):[0-9]+;`)
	image := os.Getenv("LIVENTO_028_NGINX_IMAGE")
	if image == "" {
		image = "nginx:1.27-alpine@sha256:65645c7bb6a0661892a8b03b89d0743208a18dd2f3f17a54ef4b76fb8e2f2a10"
	}
	for _, path := range []string{"deployments/nginx/nginx.conf", "deployments/free-preview/gateway.conf"} {
		t.Run(path, func(t *testing.T) {
			enabled.Store(true)
			data, e := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(path)))
			if e != nil {
				t.Fatal(e)
			}
			text := string(data)
			text = upstreamPattern.ReplaceAllStringFunc(text, func(line string) string {
				address := strings.TrimPrefix(merchant.URL, "http://")
				if strings.Contains(line, "platform-admin-service:") {
					address = strings.TrimPrefix(service.URL, "http://")
				}
				return "server " + address + ";"
			})
			// Keep the exact route precedence/proxy targets but bypass Nginx's
			// per-IP limiter in this security proof (service subject limit is tested
			// separately). Gateway limiter presence remains asserted below.
			if !strings.Contains(text, "limit_req zone=api_platform_admin burst=5 nodelay;") {
				t.Fatal("admin gateway rate limit absent")
			}
			text = strings.ReplaceAll(text, "limit_req zone=api_platform_admin burst=5 nodelay;", "")
			l, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			port := l.Addr().(*net.TCPAddr).Port
			_ = l.Close()
			text = strings.ReplaceAll(text, "listen 8080;", fmt.Sprintf("listen %d;", port))
			dir := t.TempDir()
			conf := filepath.Join(dir, "nginx.conf")
			if e := os.WriteFile(conf, []byte(text), 0644); e != nil {
				t.Fatal(e)
			}
			name := "livento-028-gateway-" + uuid.NewString()
			cmd := exec.Command("docker", "run", "-d", "--name", name, "--network", "host", "-v", conf+":/etc/nginx/nginx.conf:ro", image)
			if output, e := cmd.CombinedOutput(); e != nil {
				t.Fatalf("gateway container failed: %v %s", e, output)
			}
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
			base := fmt.Sprintf("http://127.0.0.1:%d", port)
			ready := false
			for i := 0; i < 100; i++ {
				r, e := http.Get(base + "/healthz")
				if e == nil {
					_ = r.Body.Close()
					if r.StatusCode == 200 {
						ready = true
						break
					}
				}
				time.Sleep(50 * time.Millisecond)
			}
			if !ready {
				out, _ := exec.Command("docker", "logs", name).CombinedOutput()
				t.Fatalf("gateway did not start: %s", out)
			}
			check := func(method, path, token string, status int) {
				t.Helper()
				r, _ := http.NewRequest(method, base+path, nil)
				if token != "" {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				res, e := http.DefaultClient.Do(r)
				if e != nil {
					t.Fatal(e)
				}
				body, _ := io.ReadAll(res.Body)
				_ = res.Body.Close()
				if res.StatusCode != status {
					t.Fatalf("%s %s got%d want%d %s", method, path, res.StatusCode, status, body)
				}
			}
			for _, role := range []string{"owner", "admin", "content", "operator", "moderator", "viewer", "member"} {
				check("GET", adminPrefix+"dashboard", merchantToken(t, c, role), 403)
			}
			check("GET", adminPrefix+"dashboard"+fixtureQuery, adminToken(t, c), 200)
			check("POST", "/api/v1/workspaces/10000000-0000-4000-8000-000000000001/streams", adminToken(t, c), 401)
			if merchantWrites.Load() != 0 {
				t.Fatal("platform administrator reached merchant write handler")
			}
			for _, p := range []string{"usage", "ai", "platforms", "sessions", "platform-admin"} {
				check("GET", "/api/v1/"+p+"/internal/secret", merchantToken(t, c, "owner"), 404)
			}
			enabled.Store(false)
			check("GET", adminPrefix+"dashboard", adminToken(t, c), 404)
		})
	}
}
