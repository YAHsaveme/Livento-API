package domain

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestInboxOpenAPIMatchesPublicFields(t *testing.T) {
	data, err := os.ReadFile("../../../../docs/openapi/notifications.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage
				Required   []string
			}
		}
	}
	if err = json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	for name, typ := range map[string]reflect.Type{"InboxAction": reflect.TypeFor[InboxAction](), "InboxNotification": reflect.TypeFor[InboxNotification](), "InboxPage": reflect.TypeFor[InboxPage](), "InboxReadResult": reflect.TypeFor[InboxReadResult]()} {
		schema, ok := spec.Components.Schemas[name]
		if !ok {
			t.Fatalf("missing schema %s", name)
		}
		if len(schema.Properties) != typ.NumField() || len(schema.Required) != typ.NumField() {
			t.Fatalf("public field count differs for%s", name)
		}
		for index := range typ.NumField() {
			field := typ.Field(index)
			tag := field.Tag.Get("json")
			if _, ok := schema.Properties[tag]; !ok {
				t.Fatalf("undocumented field%s.%s", name, tag)
			}
		}
	}
}
