package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	analyticsconfig "github.com/livento/livento/cmd/analytics-service/internal/config"
	analyticshttp "github.com/livento/livento/cmd/analytics-service/internal/delivery/http"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
	"gopkg.in/yaml.v3"
)

type m3APINode = map[string]any

func m3APIObject(t *testing.T, node m3APINode, keys ...string) m3APINode {
	t.Helper()
	for _, key := range keys {
		value, ok := node[key].(map[string]any)
		if !ok {
			t.Fatalf("OpenAPI missing object %s", strings.Join(keys, "/"))
		}
		node = value
	}
	return node
}

// Validate the actual production-router JSON against every declared property,
// required field, scalar type, enum and nullability. Closed schemas detect new
// response fields as well as missing/renamed fields, including nested metrics.
func m3APIValidate(t *testing.T, doc, schema m3APINode, value any, path string) {
	t.Helper()
	if ref, ok := schema["$ref"].(string); ok {
		if !strings.HasPrefix(ref, "#/components/schemas/") {
			t.Fatalf("unsupported schema reference %s", ref)
		}
		schema = m3APIObject(t, doc, "components", "schemas", strings.TrimPrefix(ref, "#/components/schemas/"))
	}
	if value == nil {
		if schema["nullable"] != true {
			t.Errorf("%s: unexpected null", path)
		}
		return
	}
	if enum, ok := schema["enum"].([]any); ok {
		found := false
		for _, item := range enum {
			found = found || reflect.DeepEqual(item, value)
		}
		if !found {
			t.Errorf("%s: value outside OpenAPI enum", path)
		}
	}
	switch schema["type"] {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("%s: want object", path)
		}
		properties := m3APIObject(t, schema, "properties")
		required, _ := schema["required"].([]any)
		for _, key := range required {
			if _, ok := object[key.(string)]; !ok {
				t.Errorf("%s: missing required %s", path, key)
			}
		}
		if schema["additionalProperties"] != false {
			t.Fatalf("%s: parity requires a closed schema", path)
		}
		for key, child := range object {
			property, ok := properties[key].(map[string]any)
			if !ok {
				t.Errorf("%s: undocumented response field %s", path, key)
				continue
			}
			m3APIValidate(t, doc, property, child, path+"."+key)
		}
	case "array":
		items, ok := value.([]any)
		if !ok {
			t.Fatalf("%s: want array", path)
		}
		for i, item := range items {
			m3APIValidate(t, doc, m3APIObject(t, schema, "items"), item, fmt.Sprintf("%s[%d]", path, i))
		}
	case "string":
		text, ok := value.(string)
		if !ok {
			t.Fatalf("%s: want string", path)
		}
		if schema["format"] == "date-time" {
			if _, err := time.Parse(time.RFC3339Nano, text); err != nil {
				t.Errorf("%s: invalid date-time", path)
			}
		}
	case "number", "integer":
		n, ok := value.(float64)
		if !ok || (schema["type"] == "integer" && n != float64(int64(n))) {
			t.Errorf("%s: invalid number", path)
		}
		if minimum, ok := schema["minimum"].(int); ok && n < float64(minimum) {
			t.Errorf("%s: number below OpenAPI minimum", path)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			t.Errorf("%s: want boolean", path)
		}
	default:
		t.Fatalf("%s: missing/unsupported schema type %v", path, schema["type"])
	}
}

func TestMVPM3PostreviewInternalWebsiteOpenAPIParity(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi/livento-local.openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc m3APINode
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	operation := m3APIObject(t, doc, "paths", m3ReviewWebPath, "get")
	if operation["x-max-range-days"] != 366 || operation["x-singular-query"] != true {
		t.Fatal("OpenAPI must declare singular queries and the 366-day hard maximum")
	}
	security, ok := operation["security"].([]any)
	if !ok || len(security) != 1 || !reflect.DeepEqual(security[0], map[string]any{"platformAdminAnalyticsSecret": []any{}}) {
		t.Fatal("internal operation must require the dedicated service secret")
	}
	auth := m3APIObject(t, doc, "components", "securitySchemes", "platformAdminAnalyticsSecret")
	if auth["type"] != "apiKey" || auth["in"] != "header" || auth["name"] != m3ReviewSecretHeader {
		t.Fatal("OpenAPI dedicated authentication header drift")
	}
	params, ok := operation["parameters"].([]any)
	if !ok || len(params) != 3 {
		t.Fatal("only from/to/bucket are accepted query inputs; no caller targeting")
	}
	parameters := map[string]m3APINode{}
	for _, raw := range params {
		p := m3APINode(raw.(map[string]any))
		name, _ := p["name"].(string)
		if p["in"] != "query" || p["required"] != true || parameters[name] != nil {
			t.Fatal("queries must be required, singular and unique")
		}
		parameters[name] = p
	}
	for _, name := range []string{"from", "to"} {
		schema := m3APIObject(t, parameters[name], "schema")
		if schema["type"] != "string" || schema["format"] != "date-time" {
			t.Fatalf("%s must be RFC3339", name)
		}
	}
	buckets := m3APIObject(t, parameters["bucket"], "schema")["enum"]
	if !reflect.DeepEqual(buckets, []any{"day", "week", "month", "year"}) {
		t.Fatal("bucket enum drift")
	}
	repo := &m3ReviewWebRepository{report: m3ReviewPopulatedReport(t)}
	router := m3ReviewRouter(t, m3ReviewSecret(), repo)
	methods := []string{}
	if err := chi.Walk(router.(chi.Routes), func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if path == m3ReviewWebPath {
			methods = append(methods, strings.ToLower(method))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(methods, []string{"get"}) || len(m3APIObject(t, doc, "paths", m3ReviewWebPath)) != 1 {
		t.Fatalf("production/documented methods drift: %v", methods)
	}
	check := func(t *testing.T, rec *httptest.ResponseRecorder, status int) {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("HTTP status=%d want %d", rec.Code, status)
		}
		if strings.Split(rec.Header().Get("Content-Type"), ";")[0] != "application/json" {
			t.Fatal("response no longer uses the documented JSON media type")
		}
		schema := m3APIObject(t, operation, "responses", fmt.Sprint(status), "content", "application/json", "schema")
		var body any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		m3APIValidate(t, doc, schema, body, "response")
	}
	from, to := m3ReviewWindow()
	valid := m3ReviewQuery(from, to, "day")
	headers := map[string]string{auth["name"].(string): m3ReviewSecret()}
	for _, bucket := range buckets.([]any) {
		t.Run(bucket.(string), func(t *testing.T) {
			check(t, m3ReviewGet(router, m3ReviewWebPath+"?"+m3ReviewQuery(from, to, bucket.(string)), headers), 200)
		})
	}
	for _, report := range []domain.WebTrafficReport{{}, m3ReviewPopulatedReport(t)} {
		repo.report = report
		check(t, m3ReviewGet(router, m3ReviewWebPath+"?"+valid+"&tenant_id=other&site_id=other", headers), 200)
		call := repo.calls[len(repo.calls)-1]
		if call.tenantID != m3ReviewTenant || call.siteID != m3ReviewSite {
			t.Fatal("caller retargeted configured website")
		}
	}
	for name := range parameters {
		for _, action := range []string{"missing", "duplicate", "empty", "malformed"} {
			t.Run(name+"/"+action, func(t *testing.T) {
				values := httptest.NewRequest("GET", "/?"+valid, nil).URL.Query()
				switch action {
				case "missing":
					values.Del(name)
				case "duplicate":
					values.Add(name, values.Get(name))
				case "empty":
					values.Set(name, "")
				case "malformed":
					values.Set(name, "invalid")
				}
				before := len(repo.calls)
				check(t, m3ReviewGet(router, m3ReviewWebPath+"?"+values.Encode(), headers), 400)
				if len(repo.calls) != before {
					t.Fatal("invalid query reached repository")
				}
			})
		}
	}
	for _, days := range []int{366, 367} {
		status := 200
		if days > operation["x-max-range-days"].(int) {
			status = 400
		}
		check(t, m3ReviewGet(router, m3ReviewWebPath+"?"+m3ReviewQuery(to.Add(-time.Duration(days)*24*time.Hour), to, "day"), headers), status)
	}
	for _, start := range []time.Time{to, to.Add(time.Second)} {
		check(t, m3ReviewGet(router, m3ReviewWebPath+"?"+m3ReviewQuery(start, to, "day"), headers), 400)
	}
	for _, h := range []map[string]string{nil, {m3ReviewSecretHeader: "invalid"}, {"X-Livento-Internal-Secret": m3ReviewSecret()}, {"Authorization": "Bearer " + m3ReviewSecret()}} {
		before := len(repo.calls)
		check(t, m3ReviewGet(router, m3ReviewWebPath+"?"+valid, h), 401)
		if len(repo.calls) != before {
			t.Fatal("unauthenticated call reached repository")
		}
	}
	check(t, m3ReviewGet(m3ReviewRouter(t, "", repo), m3ReviewWebPath+"?"+valid, headers), 401)
	// Exercise documented source-unavailable and query-failure errors through
	// buildRouter too; no new production seams or dependency manifests.
	t.Setenv(m3ReviewSecretEnv, m3ReviewSecret())
	noProducer := buildRouter(analyticsconfig.Load(), fakePinger{}, analyticshttp.NewHandler(nil, 366), nil, nil)
	check(t, m3ReviewGet(noProducer, m3ReviewWebPath+"?"+valid, headers), 503)
	service := usecase.NewWebTrafficService(m3APIErrorRepository{}, m3ReviewTenant, m3ReviewSite, strings.Repeat("v", 32), time.Second, nil)
	failed := buildRouter(analyticsconfig.Load(), fakePinger{}, analyticshttp.NewHandler(nil, 366, analyticshttp.WithWebTrafficService(service)), nil, nil)
	check(t, m3ReviewGet(failed, m3ReviewWebPath+"?"+valid, headers), 500)
}

type m3APIErrorRepository struct{ domain.WebTrafficRepository }

func (m3APIErrorRepository) WebTrafficReport(context.Context, string, string, domain.TimeRange) (domain.WebTrafficReport, error) {
	return domain.WebTrafficReport{}, errors.New("test query unavailable")
}
