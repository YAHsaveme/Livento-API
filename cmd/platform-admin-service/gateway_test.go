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
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/pkg/middleware"
)

func gatewayUpstreamHost(goos string) string {
	if goos == "linux" {
		return "127.0.0.1"
	}
	return "host.docker.internal"
}

func gatewayDockerNetworkArgs(goos string, hostPort int) (args []string, rewriteListen bool) {
	if goos == "linux" {
		return []string{"--network", "host"}, true
	}
	return []string{"--add-host", "host.docker.internal:host-gateway", "-p", fmt.Sprintf("127.0.0.1:%d:8080", hostPort)}, false
}
func TestGatewayDockerNetworkPlan(t *testing.T) {
	desktopArgs, desktopRewrite := gatewayDockerNetworkArgs("windows", 38192)
	if gatewayUpstreamHost("windows") != "host.docker.internal" || desktopRewrite || !strings.Contains(strings.Join(desktopArgs, " "), "-p 127.0.0.1:38192:8080") {
		t.Fatalf("Docker Desktop plan invalid: host=%s args=%v rewrite=%v", gatewayUpstreamHost("windows"), desktopArgs, desktopRewrite)
	}
	linuxArgs, linuxRewrite := gatewayDockerNetworkArgs("linux", 38192)
	if gatewayUpstreamHost("linux") != "127.0.0.1" || !linuxRewrite || strings.Join(linuxArgs, " ") != "--network host" {
		t.Fatalf("native Linux plan invalid: host=%s args=%v rewrite=%v", gatewayUpstreamHost("linux"), linuxArgs, linuxRewrite)
	}
}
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
			upstreamHost := gatewayUpstreamHost(runtime.GOOS)
			text = upstreamPattern.ReplaceAllStringFunc(text, func(line string) string {
				raw := merchant.URL
				if strings.Contains(line, "platform-admin-service:") {
					raw = service.URL
				}
				_, upstreamPort, err := net.SplitHostPort(strings.TrimPrefix(raw, "http://"))
				if err != nil {
					t.Fatal(err)
				}
				return "server " + net.JoinHostPort(upstreamHost, upstreamPort) + ";"
			})
			// Keep the exact route precedence/proxy targets but bypass Nginx's
			// per-IP limiter in this security proof (service subject limit is tested
			// separately). Gateway limiter presence remains asserted below.
			// The burst is tuned per gateway (nginx.conf 20, free-preview 5), so match any value.
			limiter := regexp.MustCompile(`limit_req zone=api_platform_admin burst=[0-9]+ nodelay;`)
			if !limiter.MatchString(text) {
				t.Fatal("admin gateway rate limit absent")
			}
			text = limiter.ReplaceAllString(text, "")
			l, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			port := l.Addr().(*net.TCPAddr).Port
			_ = l.Close()
			dir := t.TempDir()
			conf := filepath.Join(dir, "nginx.conf")
			if e := os.WriteFile(conf, []byte(text), 0644); e != nil {
				t.Fatal(e)
			}
			name := "livento-028-gateway-" + uuid.NewString()
			networkArgs, rewriteListen := gatewayDockerNetworkArgs(runtime.GOOS, port)
			if rewriteListen {
				text = strings.ReplaceAll(text, "listen 8080;", fmt.Sprintf("listen %d;", port))
				if e := os.WriteFile(conf, []byte(text), 0644); e != nil {
					t.Fatal(e)
				}
			}
			args := []string{"run", "-d", "--name", name}
			args = append(args, networkArgs...)
			args = append(args, "-v", conf+":/etc/nginx/nginx.conf:ro", image)
			cmd := exec.Command("docker", args...)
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
