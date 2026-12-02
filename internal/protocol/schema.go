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
	if items, ok := m["items"].(map[string]interface{}); ok {
		cleanSchemaMap(items, stripAdditionalProps)
	}
}
