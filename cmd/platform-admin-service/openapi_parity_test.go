package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Read the checked-in documents, not a generated bundle that can be stale.
type adminAPINode struct {
	file  string
	value map[string]any
}

func adminAPIDocument(t *testing.T, file string) adminAPINode {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := yaml.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return adminAPINode{file, v}
}

func (n adminAPINode) at(t *testing.T, keys ...string) adminAPINode {
	t.Helper()
	n = n.resolve(t)
	for _, key := range keys {
		v, ok := n.value[key].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing object %s", n.file, strings.Join(keys, "/"))
		}
		n.value = v
		n = n.resolve(t)
	}
	return n
}

func (n adminAPINode) resolve(t *testing.T) adminAPINode {
	t.Helper()
	for depth := 0; depth < 30; depth++ {
		ref, ok := n.value["$ref"].(string)
		if !ok {
			return n
		}
		parts := strings.SplitN(ref, "#", 2)
		file := n.file
		if parts[0] != "" {
			file = filepath.Join(filepath.Dir(file), parts[0])
		}
		n = adminAPIDocument(t, file)
		if len(parts) != 2 || !strings.HasPrefix(parts[1], "/") {
			t.Fatalf("invalid reference %s", ref)
		}
		for _, key := range strings.Split(parts[1][1:], "/") {
			key = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
			v, ok := n.value[key].(map[string]any)
			if !ok {
				t.Fatalf("%s: unresolved reference %s", file, ref)
			}
			n.value = v
		}
	}
	t.Fatal("reference cycle")
	return n
}

func adminAPIRoot(t *testing.T) adminAPINode {
	return adminAPIDocument(t, filepath.Join("..", "..", "docs", "openapi", "platform-admin.openapi.yaml"))
}

func TestAdminOpenAPIReferences(t *testing.T) {
	root := adminAPIRoot(t)
	seen := map[string]bool{}
	var walk func(adminAPINode)
	walk = func(n adminAPINode) {
		if ref, ok := n.value["$ref"].(string); ok {
			key := n.file + "#" + ref
			if seen[key] {
				return
			}
			seen[key] = true
			walk(n.resolve(t))
		}
		for _, v := range n.value {
			switch child := v.(type) {
			case map[string]any:
				walk(adminAPINode{n.file, child})
			case []any:
				for _, item := range child {
					if m, ok := item.(map[string]any); ok {
						walk(adminAPINode{n.file, m})
					}
				}
			}
		}
	}
	walk(root)
}

func TestAdminOpenAPILiveRoutes(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "handler.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]bool{}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "ServeHTTP" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "creditRouteOf" {
					for template, route := range map[string]string{
						"credit-commands": creditCommandsRoute, "credit-commands/{id}": creditCommandsRoute,
						"credit-commands/{id}/dispatch": creditCommandsRoute, "credit-commands/{id}/reconcile": creditCommandsRoute,
						"tenants/{tenantId}/credit-summary": creditSummaryRoute, "tenants/{tenantId}/wallets": tenantWalletsRoute,
					} {
						path := strings.ReplaceAll(strings.ReplaceAll(template, "{id}", revealCase), "{tenantId}", tenantA)
						if creditRouteOf(adminPrefix+path) != route {
							t.Fatalf("runtime credit route mismatch: %s", template)
						}
						live[adminPrefix+template] = true
					}
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "plansRouteOf" {
					for template, want := range map[string][2]string{"plans": {plansRoute, planCommandsRoute}, "plans/{code}": {plansRoute, planCommandsRoute}} {
						path := strings.ReplaceAll(template, "{code}", "live30")
						if plansRouteOf(adminPrefix+path, "GET") != want[0] || plansRouteOf(adminPrefix+path, "POST") != want[1] || plansRouteOf(adminPrefix+path, "PATCH") != want[1] {
							t.Fatalf("runtime plan route mismatch: %s", template)
						}
						live[adminPrefix+template] = true
					}
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "reportsRouteOf" {
					for template, want := range map[string]string{"revenue/plans": revenuePlansRoute, "costs/tenants": costsTenantsRoute, "costs/rates": costsRatesRoute,
						"audit/rows": auditRowsRoute, "orders/{orderId}/cancel": orderCmdRoute, "orders/{orderId}/refund": orderCmdRoute} {
						path := strings.ReplaceAll(template, "{orderId}", avatarID1)
						if reportsRouteOf(adminPrefix+path, "GET") != want {
							t.Fatalf("runtime reports route mismatch: %s", template)
						}
						live[adminPrefix+template] = true
					}
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "avatarRouteOf" {
					for template, route := range map[string]string{"avatars": avatarCommandsRoute, "avatars/{id}": avatarCommandsRoute, "avatars/{id}/status": avatarCommandsRoute} {
						path := strings.ReplaceAll(template, "{id}", avatarID1)
						if avatarRouteOf(adminPrefix+path, "POST") != route || avatarRouteOf(adminPrefix+path, "GET") != avatarsRoute {
							t.Fatalf("runtime avatar route mismatch: %s", template)
						}
						live[adminPrefix+template] = true
					}
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "supportTarget" {
					for template, route := range map[string]string{"support-cases": "support-list", "support-cases/summary": "support-summary", "support-cases/{id}": "support-detail", "support-cases/{id}/history": "support-history", "support-cases/{id}/commands": "support-command"} {
						if _, kind, ok := supportTarget(adminPrefix + strings.ReplaceAll(template, "{id}", revealCase)); !ok || kind != route {
							t.Fatal("runtime support route mismatch")
						}
						live[adminPrefix+template] = true
					}
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "customerTarget" {
					for template, route := range map[string]string{"customers/{id}": "customer-detail", "customers/{id}/state": "customer-state", "workspaces/{id}/business-profile": "customer-profile"} {
						if target, kind, ok := customerTarget(adminPrefix + strings.ReplaceAll(template, "{id}", revealCustomer)); !ok || target != revealCustomer || kind != route {
							t.Fatal("runtime customer route mismatch")
						}
						live[adminPrefix+template] = true
					}
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "contactRevealTarget" {
					// Dynamic route is recognized by this runtime matcher, not a
					// literal switch case. Prove its template before inventorying it.
					if id, ok := contactRevealTarget(revealPath(revealCustomer)); !ok || id != revealCustomer {
						t.Fatal("runtime reveal matcher does not match the documented template")
					}
					live[adminPrefix+"customers/{id}/contacts/reveal"] = true
				}
			}
			b, ok := n.(*ast.BinaryExpr)
			if !ok || b.Op != token.ADD {
				return true
			}
			id, ok := b.X.(*ast.Ident)
			lit, literal := b.Y.(*ast.BasicLit)
			if ok && literal && id.Name == "adminPrefix" && lit.Kind == token.STRING {
				value, _ := strconv.Unquote(lit.Value)
				live[adminPrefix+value] = true
			}
			return true
		})
	}
	paths := adminAPIRoot(t).at(t, "paths")
	methods := map[string][]string{
		"authoring-settings": {"get", "put"}, "system-flags": {"get"}, "credit-commands": {"get", "post"},
		"credit-commands/{id}": {"get"}, "credit-commands/{id}/dispatch": {"post"},
		"credit-commands/{id}/reconcile": {"post"}, "tenants/{tenantId}/credit-summary": {"get"}, "tenants/{tenantId}/wallets": {"get"},
		"plans": {"get", "post"}, "plans/{code}": {"patch"},
		"revenue/plans": {"get"}, "costs/tenants": {"get"}, "costs/rates": {"get"}, "audit/rows": {"get"},
		"orders/{orderId}/cancel": {"post"}, "orders/{orderId}/refund": {"post"},
		"avatars": {"get", "post"}, "avatars/{id}": {"get", "put"}, "avatars/{id}/status": {"post"},
	}
	operations := 0
	for path := range live {
		t.Run(strings.TrimPrefix(path, adminPrefix), func(t *testing.T) {
			method := "get"
			if strings.HasSuffix(path, "/login") || strings.HasSuffix(path, "/logout") || strings.HasSuffix(path, "/contacts/reveal") || strings.HasSuffix(path, "/state") || strings.HasSuffix(path, "/business-profile") || strings.HasSuffix(path, "/commands") || strings.HasPrefix(path, "orders/") {
				method = "post"
			}
			wantMethods, mainRoute := methods[strings.TrimPrefix(path, adminPrefix)]
			if !mainRoute {
				wantMethods = []string{method}
			}
			documented := paths.at(t, path)
			for _, verb := range []string{"get", "post", "put", "patch", "delete", "head", "options", "trace"} {
				_, exists := documented.value[verb]
				want := false
				for _, allowed := range wantMethods {
					want = want || allowed == verb
				}
				if exists != want {
					t.Fatalf("method inventory mismatch for %s %s", verb, path)
				}
			}
			for _, method := range wantMethods {
				operations++
				op := paths.at(t, path, method)
				if op.value["operationId"] == nil {
					t.Fatal("operationId required")
				}
				if mainRoute {
					if op.value["x-required-role"] != "platform_admin" {
						t.Fatal("credit and authoring require an allowlisted platform operator")
					}
					continue
				}
				if !strings.HasSuffix(path, "/login") {
					route := strings.TrimPrefix(path, adminPrefix)
					if route == "feedback" {
						route = "feedback-list"
					}
					want := scopeAnalyticsRead
					if contactRoutes[route] {
						want = scopeContactsRead
					}
					if strings.HasSuffix(path, "/contacts/reveal") {
						want = scopeContactsReveal
					}
					if route == "customers/{id}" {
						want = scopeContactsRead
					}
					if strings.HasSuffix(path, "/state") {
						want = "admin.users.manage"
					}
					if strings.HasSuffix(path, "/business-profile") {
						want = "admin.customers.manage_profile"
					}
					if strings.HasPrefix(route, "support-cases") {
						want = "admin.support.read"
						if strings.HasSuffix(path, "/commands") {
							want = "admin.support.manage"
						}
					}
					if op.value["x-required-scope"] != want {
						t.Fatalf("route scope: got %v want %s", op.value["x-required-scope"], want)
					}
				}
			}
		})
	}
	for path := range paths.value {
		if strings.HasPrefix(path, adminPrefix) && !live[path] {
			t.Errorf("documented route is not live: %s", path)
		}
	}
	if len(live) != 49 || operations != 54 {
		t.Fatalf("review changed route inventory: %d paths, %d operations", len(live), operations)
	}
}

// All exported response fields (including nested and embedded structs) must
// remain reachable from the operation's actual success schema.
func TestAdminOpenAPIResponseFields(t *testing.T) {
	responses := map[string]any{
		"dashboard": dashboard{}, "overview": AdminOverviewResult{}, "users": AdminUsersResult{},
		"revenue": AdminRevenueResult{}, "revenue/orders": AdminRevenueOrdersResult{}, "costs/sessions": AdminSessionCostsResult{}, "operations/communications": AdminCommunicationsResult{}, "merchants": AdminMerchantsResult{}, "audit-security": AdminAuditSecurityResult{},
		"analytics/web": AnalyticsSurfaceReport{}, "analytics/studio": AnalyticsSurfaceReport{},
		"analytics/realtime": AnalyticsRealtimeReport{}, "analytics/geography": AnalyticsGeographyReport{},
		"data-quality": foundationQualityReport{}, "feedback/summary": FeedbackSummaryResult{},
		"feedback": FeedbackPageResult{}, "survey-contacts": SurveyContactPage{}, "me": meResponse{}, "fx": fxResponse{}, "system-flags": systemFlagsResponse{},
		"customers/{id}/contacts/reveal": contactRevealResponse{},
		"customers/{id}":                 AdminCustomerDetail{}, "customers/{id}/state": stateCommandResult{}, "workspaces/{id}/business-profile": businessProfile{},
		"plans": planList{}, "tenants/{tenantId}/wallets": tenantWalletsView{},
		"revenue/plans": RevenuePlansResult{}, "costs/tenants": AdminTenantCostsResult{}, "costs/rates": AdminCostRatesResult{}, "audit/rows": AuditRowsResult{},
		"orders/{orderId}/cancel": OrderCancelResultDoc{}, "orders/{orderId}/refund": OrderRefundResultDoc{},
		"support-cases": supportPage{}, "support-cases/{id}": supportCase{}, "support-cases/{id}/history": supportHistory{}, "support-cases/summary": supportSummary{}, "support-cases/{id}/commands": supportCommandResult{},
	}
	var check func(*testing.T, adminAPINode, reflect.Type, string)
	var properties func(adminAPINode) map[string]adminAPINode
	properties = func(n adminAPINode) map[string]adminAPINode {
		n = n.resolve(t)
		out := map[string]adminAPINode{}
		if all, ok := n.value["allOf"].([]any); ok {
			for _, v := range all {
				for k, p := range properties(adminAPINode{n.file, v.(map[string]any)}) {
					out[k] = p
				}
			}
		}
		if props, ok := n.value["properties"].(map[string]any); ok {
			for k, p := range props {
				out[k] = adminAPINode{n.file, p.(map[string]any)}
			}
		}
		return out
	}
	check = func(t *testing.T, n adminAPINode, typ reflect.Type, path string) {
		t.Helper()
		n = n.resolve(t)
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ == reflect.TypeOf(time.Time{}) {
			if n.value["format"] != "date-time" {
				t.Errorf("%s: time must be date-time", path)
			}
			return
		}
		wantType := map[reflect.Kind]string{
			reflect.String: "string", reflect.Bool: "boolean", reflect.Int: "integer",
			reflect.Int64: "integer", reflect.Uint64: "integer", reflect.Float64: "number",
			reflect.Slice: "array", reflect.Array: "array",
		}[typ.Kind()]
		if wantType != "" && n.value["type"] != wantType {
			t.Errorf("%s: schema type %v, response type %s", path, n.value["type"], wantType)
		}
		switch typ.Kind() {
		case reflect.Struct:
			props := properties(n)
			var fields func(reflect.Type)
			fields = func(typ reflect.Type) {
				for i := 0; i < typ.NumField(); i++ {
					f := typ.Field(i)
					name := strings.Split(f.Tag.Get("json"), ",")[0]
					if f.Anonymous && name == "" {
						fields(f.Type)
						continue
					}
					if name == "" || name == "-" {
						continue
					}
					p, ok := props[name]
					if !ok {
						t.Errorf("%s: response field %s absent from schema", path, name)
						continue
					}
					check(t, p, f.Type, path+"."+name)
				}
			}
			fields(typ)
		case reflect.Slice, reflect.Array:
			check(t, n.at(t, "items"), typ.Elem(), path+"[]")
		}
	}
	paths := adminAPIRoot(t).at(t, "paths")
	for path, value := range responses {
		t.Run(path, func(t *testing.T) {
			method := "get"
			if strings.HasPrefix(path, "orders/") || path == "customers/{id}/contacts/reveal" || strings.HasSuffix(path, "/state") || strings.HasSuffix(path, "/business-profile") || strings.HasSuffix(path, "/commands") {
				method = "post"
			}
			check(t, paths.at(t, adminPrefix+path, method, "responses", "200", "content", "application/json", "schema"), reflect.TypeOf(value), path)
		})
	}
}

func TestAdminOpenAPIMetricCategories(t *testing.T) {
	n := adminAPIRoot(t).at(t, "components", "schemas", "Metric", "properties", "category")
	got := map[string]bool{}
	for _, value := range n.value["enum"].([]any) {
		got[value.(string)] = true
	}
	for _, spec := range catalog {
		if !got[spec.category] {
			t.Errorf("dashboard category %s missing from OpenAPI", spec.category)
		}
	}
	if !got["business"] {
		t.Error("readBusiness emits business category")
	}
}

func TestRevenueOrdersBasisOpenAPI(t *testing.T) {
	schema := adminAPIRoot(t).at(t, "paths", adminPrefix+"revenue/orders", "get", "responses", "200", "content", "application/json", "schema")
	field := schema.at(t, "properties", "time_basis")
	if !reflect.DeepEqual(field.value["enum"], []any{"paid_at"}) {
		t.Fatalf("unexpected response basis enum: %v", field.value["enum"])
	}
	for _, key := range schema.value["required"].([]any) {
		if key == "time_basis" {
			t.Fatal("legacy responses must be valid without time_basis")
		}
	}
}

func TestAdminOpenAPIQueryParameters(t *testing.T) {
	queries := map[string]string{
		"dashboard": "from to limit offset", "overview": "from to bucket limit offset search state plan",
		"users": "from to bucket limit offset search state plan account_kind organization_kind operating_scale", "revenue": "from to bucket limit offset plan plan_code product_kind", "revenue/orders": "from to bucket limit offset order_status credit_grant plan_code product_kind time_basis order_id",
		"revenue/plans": "from to plan_code product_kind", "costs/tenants": "from to limit offset", "costs/rates": "from to",
		"audit/rows": "from to operator subject_id route outcome limit offset", "costs/sessions": "from to limit offset", "operations/communications": "from to bucket limit offset",
		"merchants": "from to bucket limit offset search state plan", "audit-security": "from to bucket limit offset",
		"analytics/web": "from to bucket", "analytics/studio": "from to bucket", "analytics/realtime": "",
		"analytics/geography": "from to bucket", "data-quality": "from to bucket", "me": "", "fx": "amount_usd",
		"feedback/summary": "from to bucket", "feedback": "from to category rating follow_up status limit offset",
		"survey-contacts": "from to channel cohort limit offset",
		"support-cases":   "limit offset status priority assignee requester_id tenant_id", "support-cases/{id}": "", "support-cases/{id}/history": "limit offset", "support-cases/summary": "status priority assignee requester_id tenant_id",
	}
	paths := adminAPIRoot(t).at(t, "paths")
	for path, keys := range queries {
		t.Run(path, func(t *testing.T) {
			op := paths.at(t, adminPrefix+path, "get")
			got := []string{}
			if params, ok := op.value["parameters"].([]any); ok {
				for _, param := range params {
					p := (adminAPINode{op.file, param.(map[string]any)}).resolve(t)
					if p.value["in"] == "query" {
						got = append(got, p.value["name"].(string))
					}
				}
			}
			want := strings.Fields(keys)
			sort.Strings(want)
			sort.Strings(got)
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Fatalf("query keys got %v want %v", got, want)
			}
		})
	}
}

func TestFinanceOpenAPIQueryParameters(t *testing.T) {
	root := adminAPIDocument(t, filepath.Join("..", "..", "docs", "openapi", "platform-admin-finance.openapi.yaml"))
	paths := root.at(t, "paths")
	count := 0
	for report, keys := range financeParams {
		formats := []string{""}
		if report == "cash" || report == "movements" {
			formats = append(formats, ".csv", ".xlsx", ".pdf")
		}
		for _, format := range formats {
			path := adminPrefix + "finance/" + report + format
			t.Run(path, func(t *testing.T) {
				if live, _, _ := financeRouteOf(path); live != report {
					t.Fatal("missing runtime route")
				}
				op := paths.at(t, path, "get")
				if op.value["x-required-scope"] != financeScope {
					t.Fatal("missing finance grant")
				}
				var got []string
				for _, param := range op.value["parameters"].([]any) {
					p := (adminAPINode{op.file, param.(map[string]any)}).resolve(t)
					if p.value["in"] == "query" {
						got = append(got, p.value["name"].(string))
					}
				}
				want := strings.Fields(keys)
				sort.Strings(got)
				sort.Strings(want)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("query keys got %v want %v", got, want)
				}
			})
			count++
		}
	}
	if count != len(paths.value) {
		t.Fatalf("documented finance path count %d, expected %d", len(paths.value), count)
	}
}
