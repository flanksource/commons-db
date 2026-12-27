package document

import "github.com/flanksource/commons-db/curl"

// Schema adds document metadata and templated URLs to a fresh curl schema.
func Schema(s curl.JSONSchema) curl.JSONSchema {
	props := s["properties"].(curl.JSONSchema)
	target := props["url"].(curl.JSONSchema)
	delete(target, "format")
	target["pattern"] = target["pattern"].(string) + "|^" + variable.String()
	props["name"] = curl.JSONSchema{"type": "string", "title": "Request name"}
	props["disabled"] = curl.JSONSchema{"type": "boolean", "title": "Disabled"}
	s["x-order"] = append([]string{"name", "disabled"}, s["x-order"].([]string)...)
	return s
}
