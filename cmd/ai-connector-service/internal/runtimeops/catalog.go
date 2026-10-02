// Package runtimeops exposes the reviewed AI authoring APIs to named platform
// operators. Workspace roles never grant access to global AI resource stores.
package runtimeops

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

//go:embed contracts/backend.openapi.json
var backendContract []byte

type Parameter struct {
	Name     string          `json:"name"`
	In       string          `json:"in"`
	Required bool            `json:"required"`
	Schema   json.RawMessage `json:"schema"`
}

type Operation struct {
	ID           string          `json:"id"`
	Method       string          `json:"method"`
	Path         string          `json:"path"`
	Summary      string          `json:"summary"`
	Description  string          `json:"description"`
	Parameters   []Parameter     `json:"parameters"`
	Body         json.RawMessage `json:"body,omitempty"`
	BodyRequired bool            `json:"body_required"`
}

type Catalog struct {
	Operations []Operation                `json:"operations"`
	Schemas    map[string]json.RawMessage `json:"schemas"`
}

func loadCatalog() (Catalog, error) {
	var document struct {
		Paths map[string]map[string]struct {
			OperationID string      `json:"operationId"`
			Summary     string      `json:"summary"`
			Description string      `json:"description"`
			Parameters  []Parameter `json:"parameters"`
			RequestBody struct {
				Required bool `json:"required"`
				Content  map[string]struct {
					Schema json.RawMessage `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(backendContract, &document); err != nil {
		return Catalog{}, err
	}
	catalog := Catalog{Schemas: document.Components.Schemas}
	for path, methods := range document.Paths {
		// Execution evidence and commands cross the Livento-owned session and
		// generation fence. They must use the dedicated tenant-scoped facade,
		// never the generic operator proxy that accepts arbitrary path IDs.
		if strings.Contains(path, "/execution") {
			continue
		}
		for method, definition := range methods {
			if definition.OperationID == "" || sessionScopedMutation(path, method) {
				continue
			}
			catalog.Operations = append(catalog.Operations, Operation{
				ID: definition.OperationID, Method: strings.ToUpper(method), Path: path,
				Summary: definition.Summary, Description: definition.Description,
				Parameters: definition.Parameters, Body: definition.RequestBody.Content["application/json"].Schema,
				BodyRequired: definition.RequestBody.Required,
			})
		}
	}
	sort.Slice(catalog.Operations, func(i, j int) bool { return catalog.Operations[i].ID < catalog.Operations[j].ID })
	return catalog, nil
}

// sessionScopedMutation reports a Runtime operation that mutates one live
// session by caller-chosen ID (events, say, attach, config, script-set,
// interrupt, stop, plan/create, media room). The generic operator proxy has no
// tenant or P0 check, so these go only through the tenant-scoped facade that
// P0-FB-015 gates; a viewer-shaped event or free speech must never be injected
// into a P0 session from here.
func sessionScopedMutation(path, method string) bool {
	if strings.EqualFold(method, "get") {
		return false
	}
	return strings.HasPrefix(path, "/api/v1/sessions/{") || strings.HasPrefix(path, "/api/v1/media/livekit/room/{")
}

var resourceID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,256}$`)

func operationPath(op Operation, parameters map[string]string, query map[string]string) (string, error) {
	result := op.Path
	values := url.Values{}
	allowedPath, allowedQuery := map[string]bool{}, map[string]bool{}
	for _, parameter := range op.Parameters {
		switch parameter.In {
		case "path":
			allowedPath[parameter.Name] = true
			value := parameters[parameter.Name]
			if !resourceID.MatchString(value) {
				return "", fmt.Errorf("invalid %s", parameter.Name)
			}
			result = strings.ReplaceAll(result, "{"+parameter.Name+"}", value)
		case "query":
			allowedQuery[parameter.Name] = true
			value, exists := query[parameter.Name]
			if parameter.Required && (!exists || value == "") {
				return "", fmt.Errorf("missing %s", parameter.Name)
			}
			if exists {
				if len(value) > 4096 {
					return "", fmt.Errorf("query value too long")
				}
				values.Set(parameter.Name, value)
			}
		}
	}
	for key := range parameters {
		if !allowedPath[key] {
			return "", fmt.Errorf("unknown path parameter")
		}
	}
	for key := range query {
		if !allowedQuery[key] {
			return "", fmt.Errorf("unknown query parameter")
		}
	}
	if strings.ContainsAny(result, "{}") {
		return "", fmt.Errorf("unresolved path parameter")
	}
	if encoded := values.Encode(); encoded != "" {
		result += "?" + encoded
	}
	return result, nil
}
