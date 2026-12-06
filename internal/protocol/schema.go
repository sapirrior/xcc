package protocol

import "encoding/json"

// NormalizeSchema cleans up JSON Schema objects for strict upstream providers
// (strips $schema and ensures object types have a properties map).
func NormalizeSchema(raw json.RawMessage, stripAdditionalProps bool) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}
	cleanSchemaMap(m, stripAdditionalProps)
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

func cleanSchemaMap(m map[string]interface{}, stripAdditionalProps bool) {
	delete(m, "$schema")
	if stripAdditionalProps {
		delete(m, "additionalProperties")
	}
	if t, ok := m["type"].(string); ok && t == "object" {
		if _, hasProps := m["properties"]; !hasProps {
			m["properties"] = map[string]interface{}{}
		}
	}
	if props, ok := m["properties"].(map[string]interface{}); ok {
		for _, v := range props {
			if sub, ok := v.(map[string]interface{}); ok {
				cleanSchemaMap(sub, stripAdditionalProps)
			}
		}
	}
	if !stripAdditionalProps {
		if ap, ok := m["additionalProperties"].(map[string]interface{}); ok {
			cleanSchemaMap(ap, stripAdditionalProps)
		}
	}
	for _, defsKey := range []string{"$defs", "definitions"} {
		if defs, ok := m[defsKey].(map[string]interface{}); ok {
			for _, v := range defs {
				if sub, ok := v.(map[string]interface{}); ok {
					cleanSchemaMap(sub, stripAdditionalProps)
				}
			}
		}
	}
	for _, combKey := range []string{"anyOf", "oneOf", "allOf"} {
		if list, ok := m[combKey].([]interface{}); ok {
			for _, item := range list {
				if sub, ok := item.(map[string]interface{}); ok {
					cleanSchemaMap(sub, stripAdditionalProps)
				}
			}
		}
	}
	switch items := m["items"].(type) {
	case map[string]interface{}:
		cleanSchemaMap(items, stripAdditionalProps)
	case []interface{}:
		for _, item := range items {
			if sub, ok := item.(map[string]interface{}); ok {
				cleanSchemaMap(sub, stripAdditionalProps)
			}
		}
	}
}
