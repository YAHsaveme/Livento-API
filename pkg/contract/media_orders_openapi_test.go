package contract

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Group 2: the manual photo/video order API is documented, and the documents match the routes and error codes the code serves.

func mediaOrdersHandlerSource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "cmd", "customer-service", "internal", "delivery", "http", "media_orders.go"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// registeredMediaRoutes reads the two router groups out of registerMediaOrders: "METHOD /full/path" -> true.
func registeredMediaRoutes(t *testing.T) map[string]bool {
	src := mediaOrdersHandlerSource(t)
	start := strings.Index(src, "func (h *Handler) registerMediaOrders")
	if start < 0 {
		t.Fatal("registerMediaOrders not found")
	}
	body := src[start:]
	body = body[:strings.Index(body, "\n}\n")]
	route := regexp.MustCompile(`router\.Route\("([^"]+)"`)
	verb := regexp.MustCompile(`r\.(Get|Post)\("([^"]*)"`)
	out := map[string]bool{}
	groups := route.FindAllStringSubmatchIndex(body, -1)
	for i, g := range groups {
		prefix := body[g[2]:g[3]]
		end := len(body)
		if i+1 < len(groups) {
			end = groups[i+1][0]
		}
		for _, m := range verb.FindAllStringSubmatch(body[g[1]:end], -1) {
			out[strings.ToUpper(m[1])+" "+prefix+strings.TrimSuffix(m[2], "/")] = true
		}
	}
	return out
}

func documentedOperations(t *testing.T, doc map[string]any) map[string]map[string]any {
	paths, _ := doc["paths"].(map[string]any)
	out := map[string]map[string]any{}
	for path, item := range paths {
		for method, op := range item.(map[string]any) {
			out[strings.ToUpper(method)+" "+path] = op.(map[string]any)
		}
	}
	return out
}

func TestMediaOrdersOpenAPIMatchesRegisteredRoutes(t *testing.T) {
	customer := documentedOperations(t, loadOpenAPI(t, "customer-media-orders.openapi.yaml"))
	team := documentedOperations(t, loadOpenAPI(t, "platform-admin-media-orders.openapi.yaml"))
	want := map[string]bool{}
	for route := range registeredMediaRoutes(t) {
		if strings.Contains(route, "/internal/v1/admin/media-orders") {
			// Served to the UI by platform-admin-service under its own prefix.
			route = strings.Replace(route, "/internal/v1/admin/media-orders", "/api/v1/platform-admin/media-orders", 1)
			if _, ok := team[route]; !ok {
				t.Errorf("team route %s is not documented", route)
			}
			delete(team, route)
			continue
		}
		if _, ok := customer[route]; !ok {
			t.Errorf("customer route %s is not documented", route)
		}
		want[route] = true
		delete(customer, route)
	}
	if len(want) != 9 {
		t.Errorf("expected 9 customer routes in the router, found %d", len(want))
	}
	for left := range customer {
		t.Errorf("documented customer operation has no route: %s", left)
	}
	for left := range team {
		t.Errorf("documented team operation has no route: %s", left)
	}
}

func TestMediaOrdersOpenAPIOperationsAreCompletelyDescribed(t *testing.T) {
	for _, name := range []string{"customer-media-orders.openapi.yaml", "platform-admin-media-orders.openapi.yaml"} {
		ops := documentedOperations(t, loadOpenAPI(t, name))
		for key, op := range ops {
			if op["operationId"] == nil || op["summary"] == nil {
				t.Errorf("%s %s: operationId and summary are required", name, key)
			}
			if sec, _ := op["security"].([]any); len(sec) == 0 {
				t.Errorf("%s %s: security is required", name, key)
			}
			responses, _ := op["responses"].(map[string]any)
			errorsDocumented := 0
			for status := range responses {
				if strings.HasPrefix(status, "4") || strings.HasPrefix(status, "5") {
					errorsDocumented++
				}
			}
			if errorsDocumented == 0 {
				t.Errorf("%s %s: error responses must be documented", name, key)
			}
			if strings.HasPrefix(key, "POST") && !strings.Contains(key, "/files/") && op["requestBody"] == nil &&
				!strings.HasSuffix(key, "/cancel") && !strings.HasSuffix(key, "/claim") {
				t.Errorf("%s %s: a POST with a body must document it", name, key)
			}
		}
	}
}

func TestMediaOrdersOpenAPIErrorCodesMatchTheHandler(t *testing.T) {
	src := mediaOrdersHandlerSource(t)
	fn := src[strings.Index(src, "func (h *Handler) mediaError"):]
	fn = fn[:strings.Index(fn, "\n}\n")]
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`response\.Error\(w, r, [^,]+, "([A-Z_]+)"`).FindAllStringSubmatch(fn, -1) {
		used[m[1]] = true
	}
	// Used by other code of the same flow.
	used["ORDER_ALREADY_CLAIMED"] = true
	doc := loadOpenAPI(t, "customer-media-orders.openapi.yaml")
	schema, ok := resolveOpenAPIRef(doc, "#/components/schemas/Error")
	if !ok {
		t.Fatal("Error schema missing")
	}
	props := schema.(map[string]any)["properties"].(map[string]any)["error"].(map[string]any)["properties"].(map[string]any)["code"].(map[string]any)["enum"].([]any)
	documented := map[string]bool{}
	for _, c := range props {
		documented[c.(string)] = true
	}
	var missing []string
	for code := range used {
		if !documented[code] {
			missing = append(missing, code)
		}
	}
	for code := range documented {
		if !used[code] {
			missing = append(missing, "unused:"+code)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("error code enum and handler differ: %v", missing)
	}
}
