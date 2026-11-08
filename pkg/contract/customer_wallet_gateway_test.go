package contract

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const walletPath = "/api/v1/workspaces/11111111-1111-4111-8111-111111111111/wallet"

// The three public gateways forward the wallet route to customer-service, and no earlier regex rule takes it elsewhere.
func TestGatewaysRouteTheWalletToCustomerService(t *testing.T) {
	loc := regexp.MustCompile(`(?m)^\s*location ~ (\S+) \{[^}]*proxy_pass http://(\w+);`)
	for _, file := range []string{"deployments/nginx/nginx.conf", "deployments/free-preview/gateway.conf"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		var upstream string
		for _, m := range loc.FindAllStringSubmatch(string(raw), -1) {
			if regexp.MustCompile(m[1]).MatchString(walletPath) {
				upstream = m[2]
				break
			}
		}
		if upstream != "customer_service" {
			t.Errorf("%s: the first matching regex location sends the wallet route to %q", file, upstream)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "infrastructure", "modules", "ecs-services", "locals.tf"))
	if err != nil {
		t.Fatal(err)
	}
	owner := ""
	for _, block := range strings.Split(string(raw), "service       = ")[1:] {
		end := strings.Index(block, "rewrite_regex")
		if end < 0 {
			continue
		}
		svc := block[:strings.Index(block, ",")]
		for _, m := range regexp.MustCompile(`"(\^/api/[^"]+)"`).FindAllStringSubmatch(block[:end], -1) {
			if regexp.MustCompile(m[1]).MatchString(walletPath) {
				owner += svc + " "
			}
		}
	}
	if strings.TrimSpace(owner) != `"customer-service"` {
		t.Errorf("ecs routing rules for the wallet route: %s", owner)
	}
}
