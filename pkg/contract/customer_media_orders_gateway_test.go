package contract

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// nginxUpstream returns the upstream of the first regex location that matches path ("" if none).
func nginxUpstream(conf, path string) string {
	loc := regexp.MustCompile(`(?m)^\s*location ~ (\S+) \{[^}]*proxy_pass http://(\w+);`)
	for _, m := range loc.FindAllStringSubmatch(conf, -1) {
		if regexp.MustCompile(m[1]).MatchString(path) {
			return m[2]
		}
	}
	return ""
}

// ecsOwners lists the services whose ECS listener rules match path.
func ecsOwners(locals, path string) string {
	owner := ""
	for _, block := range strings.Split(locals, "service       = ")[1:] {
		end := strings.Index(block, "rewrite_regex")
		if end < 0 {
			continue
		}
		svc := block[:strings.Index(block, ",")]
		for _, m := range regexp.MustCompile(`"(\^/api/[^"]+)"`).FindAllStringSubmatch(block[:end], -1) {
			if regexp.MustCompile(m[1]).MatchString(path) {
				owner += svc + " "
			}
		}
	}
	return strings.TrimSpace(owner)
}

// Every media-orders and notifications path is forwarded to customer-service by all three gateways; unrelated paths are not.
func TestGatewaysRouteMediaOrdersToCustomerService(t *testing.T) {
	spec := readRepoFile(t, "docs/openapi/customer-media-orders.openapi.yaml")
	const ws = "11111111-1111-4111-8111-111111111111"
	var paths []string
	for _, m := range regexp.MustCompile(`(?m)^  (/api/v1/workspaces/\{tenantID\}/media-orders\S*):`).FindAllStringSubmatch(spec, -1) {
		p := strings.ReplaceAll(m[1], "{tenantID}", ws)
		p = regexp.MustCompile(`\{\w+\}`).ReplaceAllString(p, "22222222-2222-4222-8222-222222222222")
		paths = append(paths, p)
	}
	if len(paths) < 8 {
		t.Fatalf("expected at least 8 media-orders paths in the OpenAPI file, got %d", len(paths))
	}
	paths = append(paths, "/api/v1/workspaces/"+ws+"/notifications", "/api/v1/workspaces/"+ws+"/notifications/x")
	other := []string{
		"/api/v1/workspaces/" + ws + "/media-orders-evil",
		"/api/v1/workspaces/" + ws + "/x/media-orders",
		"/api/v1/media-orders",
		"/api/v1/platform-admin/media-orders",
	}
	nginx := readRepoFile(t, "deployments/nginx/nginx.conf")
	preview := readRepoFile(t, "deployments/free-preview/gateway.conf")
	locals := readRepoFile(t, "infrastructure/modules/ecs-services/locals.tf")
	confs := map[string]string{"nginx.conf": nginx, "gateway.conf": preview}
	for _, p := range paths {
		for name, conf := range confs {
			if got := nginxUpstream(conf, p); got != "customer_service" {
				t.Errorf("%s: %s goes to %q", name, p, got)
			}
		}
		if got := ecsOwners(locals, p); got != `"customer-service"` {
			t.Errorf("locals.tf: %s owned by %s", p, got)
		}
	}
	for _, p := range other {
		for name, conf := range confs {
			if got := nginxUpstream(conf, p); got == "customer_service" {
				t.Errorf("%s: %s must not go to customer_service", name, p)
			}
		}
		if got := ecsOwners(locals, p); strings.Contains(got, "customer-service") {
			t.Errorf("locals.tf: %s must not be owned by customer-service (%s)", p, got)
		}
	}
}

// regexValueCounts returns the number of quoted values in every regex_values list, ignoring brackets inside quotes.
func regexValueCounts(locals string) []int {
	var counts []int
	for rest := locals; ; {
		i := strings.Index(rest, "regex_values")
		if i < 0 {
			return counts
		}
		rest = rest[i+len("regex_values"):]
		open := strings.Index(rest, "[")
		if open < 0 {
			return counts
		}
		n, inQuote := 0, false
		end := len(rest)
		for j := open + 1; j < len(rest); j++ {
			c := rest[j]
			if inQuote {
				if c == '\\' {
					j++
				} else if c == '"' {
					inQuote = false
				}
			} else if c == '"' {
				inQuote = true
				n++
			} else if c == ']' {
				end = j
				break
			}
		}
		counts = append(counts, n)
		rest = rest[end:]
	}
}

// An ALB listener rule allows at most 3 values per condition and 5 evaluations in total; routing.tf adds one header condition.
func TestEcsRoutesStayWithinAlbRuleLimits(t *testing.T) {
	counts := regexValueCounts(readRepoFile(t, "infrastructure/modules/ecs-services/locals.tf"))
	if len(counts) == 0 {
		t.Fatal("no regex_values found")
	}
	for _, n := range counts {
		if n > 3 || n+1 > 5 {
			t.Errorf("rule with %d path regex values exceeds the ALB limits", n)
		}
	}
	if !containsCount(counts, 2) {
		t.Errorf("expected the folded customer rule (2 values) in %v", counts)
	}
	// The five-pattern customer list from commit 45cf268 must be counted as five (and so rejected).
	old := `regex_values  = ["^/api/v1/customer(?:/.*)?$", "^/api/v1/workspaces/[^/]+/billing(?:/.*)?$", "^/api/v1/workspaces/[^/]+/wallet/?$", "^/api/v1/workspaces/[^/]+/notifications(?:/.*)?$", "^/api/v1/workspaces/[^/]+/media-orders(?:/.*)?$"],`
	if got := regexValueCounts(old); len(got) != 1 || got[0] != 5 {
		t.Errorf("old five-pattern list counted as %v, want [5]", got)
	}
}

func containsCount(counts []int, want int) bool {
	for _, n := range counts {
		if n == want {
			return true
		}
	}
	return false
}
