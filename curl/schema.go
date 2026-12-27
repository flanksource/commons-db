package curl

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/curl/internal/catalog"
)

type Option = catalog.Option
type JSONSchema map[string]any

//go:embed catalog.json
var catalogJSON []byte
var options = Catalog()
var byName = func() map[string]Option {
	out := make(map[string]Option, len(options))
	for _, o := range options {
		out[o.Name] = o
	}
	return out
}()

func Catalog() []Option {
	var out []Option
	if err := json.Unmarshal(catalogJSON, &out); err != nil {
		panic(err)
	}
	return out
}
func Protocols() []Protocol {
	var out []Protocol
	for _, p := range strings.Fields(schemes) {
		out = append(out, Protocol(p))
	}
	return out
}
func Schema(p Protocol) (JSONSchema, error) { return schema(p, nil, true) }
func (c *Client) Schema(ctx context.Context, p Protocol) (JSONSchema, error) {
	v, err := c.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	result, err := schema(p, &v, c.options.AllowLocalFiles)
	if err == nil && !c.options.AllowCredentialForwarding {
		if auth, ok := result["properties"].(JSONSchema)["auth"].(JSONSchema); ok {
			delete(auth["properties"].(JSONSchema), "locationTrusted")
		}
	}
	return result, err
}

func object(title string) JSONSchema {
	return JSONSchema{"title": title, "type": "object", "properties": JSONSchema{}, "additionalProperties": false, "x-columns": 1, "x-col-span": "full"}
}

func schema(p Protocol, v *Capabilities, files bool) (JSONSchema, error) {
	if !slices.Contains(Protocols(), p) || v != nil && !slices.Contains(v.Protocols, p) {
		return nil, fmt.Errorf("unsupported protocol %q", p)
	}
	if p == ProtocolFILE && !files {
		return nil, fmt.Errorf("file requires AllowLocalFiles")
	}
	root := object(strings.ToUpper(string(p)) + " request")
	root["required"] = []string{"url"}
	root["x-order"] = []string{"url", "method", "timeout", "username", "password", "privateKey", "headers", "body"}
	props := root["properties"].(JSONSchema)
	props["username"] = JSONSchema{"type": "string", "title": "Username", "description": byName["user"].Description}
	props["password"] = JSONSchema{"type": "string", "title": "Password", "format": "password", "writeOnly": true}
	root["allOf"] = []JSONSchema{{"if": JSONSchema{"required": []string{"password"}}, "then": JSONSchema{"required": []string{"username"}, "properties": JSONSchema{"username": JSONSchema{"minLength": 1}}}}}
	if byName["header"].Supports(string(p)) {
		props["headers"] = JSONSchema{"type": "object", "title": "Headers", "additionalProperties": JSONSchema{"type": "string"}, "x-col-span": "full"}
	}
	if byName["data"].Supports(string(p)) {
		props["body"] = JSONSchema{"type": "string", "title": "Request body", "x-col-span": "full"}
	}
	for _, o := range Catalog() {
		if o.Field == "" || !o.Supports(string(p)) || o.Name == "user" || o.File && !files || v != nil && !v.supports(o) {
			continue
		}
		if o.Name == "request" && (p == ProtocolFTP || p == ProtocolFTPS) {
			o.Field = "ftpCommand"
			o.Help = "Custom FTP command"
		}
		dest := props
		if o.Group != "request" {
			if props[o.Group] == nil {
				props[o.Group] = object(strings.ToUpper(o.Group[:1]) + o.Group[1:])
			}
			dest = props[o.Group].(JSONSchema)["properties"].(JSONSchema)
		}
		dest[o.Field] = fieldSchema(o, p)
	}
	return root, nil
}

func fieldSchema(o Option, p Protocol) JSONSchema {
	f := JSONSchema{"type": o.Kind, "title": o.Help, "description": o.Description, "x-curl-option": o.Name, "x-curl-added": o.Added}
	if o.Requires != "" {
		f["x-curl-requires"] = o.Requires
	}
	if o.Mutex != "" {
		f["x-curl-conflicts"] = strings.Fields(o.Mutex)
	}
	if len(o.Examples) > 0 && !o.Secret {
		f["x-curl-examples"] = o.Examples
	}
	if o.Kind == "array" {
		f["items"] = JSONSchema{"type": "string"}
		f["x-col-span"] = "full"
	}
	if o.Kind == "integer" {
		f["minimum"] = 0
		if o.Name == "max-redirs" {
			f["minimum"] = -1
		}
	}
	if o.Kind == "duration" {
		f["type"] = "string"
		f["format"] = "duration"
		f["examples"] = []string{"5s", "1m30s"}
	}
	if o.Name == "url" {
		f["type"] = "string"
		delete(f, "items")
		f["format"] = "uri"
		f["pattern"] = "^" + string(p) + "://"
		f["title"] = "URL"
	}
	if o.Name == "request" && (p == ProtocolHTTP || p == ProtocolHTTPS) {
		f["examples"] = []string{GET, POST, PUT, PATCH, DELETE, HEAD, "OPTIONS"}
	}
	if o.Secret {
		target := f
		if o.Kind == "array" {
			target = f["items"].(JSONSchema)
		}
		target["format"] = "password"
		f["writeOnly"] = true
	}
	if o.File {
		f["x-curl-local-file"] = true
		f["x-col-span"] = "full"
	}
	if len(o.Enum) > 0 {
		f["enum"] = o.Enum
	}
	if len(o.EnumDescriptions) > 0 {
		descriptions := map[string]string{}
		for i, d := range o.EnumDescriptions {
			descriptions[o.Enum[i]] = d
		}
		f["x-enum-descriptions"] = descriptions
	}
	if o.Default != "" {
		f["default"] = o.Default
	}
	return f
}
