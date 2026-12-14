package providers

import (
	"reflect"
	"testing"
)

// Strict mode requires additionalProperties:false on every object, so a tool
// with a free-form map must be sent without strict instead of being rejected.
func TestCleanToolSchemas_OpenMapSkipsStrict(t *testing.T) {
	stringMap := map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
	anyMap := map[string]any{"type": "object", "additionalProperties": true}

	cases := map[string]map[string]any{
		"typed map property": {"type": "object", "properties": map[string]any{"headers": stringMap}},
		"any map property":   {"type": "object", "properties": map[string]any{"metadata": anyMap}},
		"map in array items": {"type": "object", "properties": map[string]any{
			"rows": map[string]any{"type": "array", "items": anyMap},
		}},
		"map behind ref": {
			"type":       "object",
			"properties": map[string]any{"headers": map[string]any{"$ref": "#/$defs/Headers"}},
			"$defs":      map[string]any{"Headers": stringMap},
		},
		"open root object": {
			"type":                 "object",
			"properties":           map[string]any{"name": map[string]any{"type": "string"}},
			"additionalProperties": true,
		},
	}

	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			before := copySchema(params)
			got := CleanToolSchemas("openai", []ToolDefinition{{
				Type:     "function",
				Function: &ToolFunctionSchema{Name: "mcp_tool", Parameters: params},
			}})[0].Function

			if got.Strict != nil {
				t.Errorf("Strict = %v, want nil", *got.Strict)
			}
			if _, ok := got.Parameters["required"]; ok {
				t.Errorf("strict transform applied: required = %v", got.Parameters["required"])
			}
			if !reflect.DeepEqual(params, before) {
				t.Errorf("input schema was mutated: %v", params)
			}
		})
	}
}

func TestCleanToolSchemas_ClosedObjectKeepsStrict(t *testing.T) {
	got := CleanToolSchemas("openai", []ToolDefinition{{
		Type: "function",
		Function: &ToolFunctionSchema{Name: "closed", Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				// A property that merely shares the keyword's name is not an open map.
				"additionalProperties": map[string]any{"type": "string"},
			},
			"additionalProperties": false,
		}},
	}})[0].Function

	if got.Strict == nil || !*got.Strict {
		t.Error("closed schema: expected Strict=true")
	}
}
