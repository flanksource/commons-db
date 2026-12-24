// Package plugintest checks that an executable keeps flanksource.connections/v1.
package plugintest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/connection/plugin"
	"github.com/flanksource/commons-db/models"
)

type Options struct {
	Binary plugin.Binary
	// Resolve are the references whose credentials to read; nil reads every
	// one listed.
	Resolve []string
	// Secrets are further values that must never appear in a list, beside the
	// credentials of what Resolve reads.
	Secrets []string
}

// Check runs the plugin and returns everything it does wrong, joined.
func Check(ctx context.Context, options Options) error {
	registry := plugin.Open(plugin.Options{Binaries: []plugin.Binary{options.Binary}, Host: "plugintest"})
	c := &checker{ctx: ctx, registry: registry, typ: options.Binary.Type}
	info, err := registry.Info(ctx, c.typ)
	if err != nil {
		return errors.Join(err, registry.Close(ctx))
	}
	c.info(info)
	entries, err := registry.List(ctx, c.typ, plugin.ListRequest{})
	c.wrong(err)
	c.entries(info, entries)
	c.missing()
	if options.Resolve == nil {
		options.Resolve = references(entries)
	}
	c.secrets(entries, slices.Concat(options.Secrets, c.resolve(options.Resolve, entries)))
	c.wrong(registry.Close(ctx))
	return errors.Join(c.problems...)
}

type checker struct {
	ctx      context.Context
	registry *plugin.Registry
	typ      string
	problems []error
}

func (c *checker) wrong(err error) {
	if err != nil {
		c.problems = append(c.problems, err)
	}
}

func (c *checker) info(info plugin.Info) {
	if info.Label == "" {
		c.wrong(errors.New("initialize: the type has no label"))
	}
	if len(info.Schema) == 0 {
		return
	}
	var schema map[string]any
	if err := json.Unmarshal(info.Schema, &schema); err != nil {
		c.wrong(fmt.Errorf("initialize: schema is not a JSON object: %w", err))
	}
}

func (c *checker) entries(info plugin.Info, entries []plugin.Entry) {
	seen := map[string]bool{}
	for _, entry := range entries {
		reference, ok := plugin.ParseReference(entry.Ref)
		if !ok || reference.Type != c.typ || reference.Child != "" || reference.Name != entry.Name || entry.Type != c.typ {
			c.wrong(fmt.Errorf("list: entry %q of type %q has the reference %q, not connection://%s/%s", entry.Name, entry.Type, entry.Ref, c.typ, entry.Name))
			continue
		}
		if seen[entry.Ref] {
			c.wrong(fmt.Errorf("list: %s is listed twice", entry.Ref))
		}
		seen[entry.Ref] = true
		for _, child := range entry.Children {
			if child.Ref != entry.Ref+"/"+child.Name || !slices.ContainsFunc(info.Children, func(t plugin.ChildType) bool { return t.Name == child.Name && t.Type == child.Type }) {
				c.wrong(fmt.Errorf("list: child %+v of %s is not one initialize declares, or has another's reference", child, entry.Ref))
			}
		}
		described, err := c.registry.Describe(c.ctx, reference)
		if err != nil {
			c.wrong(fmt.Errorf("describe %s: %w", entry.Ref, err))
		} else if encode(described) != encode(entry) {
			// Neither is repeated: a plugin that is wrong may have put a secret in one.
			c.wrong(fmt.Errorf("describe %s answers another entry than list", entry.Ref))
		}
	}
}

func (c *checker) missing() {
	reference := plugin.Reference{Type: c.typ, Name: "no-such-connection-plugintest"}
	_, err := c.registry.Describe(c.ctx, reference)
	if plugin.ReasonOf(err) != plugin.ReasonNotFound {
		c.wrong(fmt.Errorf("describe an unknown connection: expected a %s refusal, got %w", plugin.ReasonNotFound, orNothing(err)))
	}
	if _, err = c.registry.Resolve(c.ctx, reference); plugin.ReasonOf(err) != plugin.ReasonNotFound {
		c.wrong(fmt.Errorf("resolve an unknown connection: expected a %s refusal, got %w", plugin.ReasonNotFound, orNothing(err)))
	}
}

// resolve is the credentials of references.
func (c *checker) resolve(refs []string, entries []plugin.Entry) []string {
	types := map[string]string{}
	for _, entry := range entries {
		types[entry.Ref] = entry.Type
		for _, child := range entry.Children {
			types[child.Ref] = child.Type
		}
	}
	var secrets []string
	for _, ref := range refs {
		reference, _ := plugin.ParseReference(ref)
		connection, err := c.registry.Resolve(c.ctx, reference)
		if err != nil {
			c.wrong(fmt.Errorf("resolve %s: %w", ref, err))
			continue
		}
		if connection.Type != types[ref] {
			c.wrong(fmt.Errorf("resolve %s: it is a %q, and is listed as a %q", ref, connection.Type, types[ref]))
		}
		secrets = append(secrets, credentials(connection)...)
	}
	return secrets
}

func (c *checker) secrets(entries []plugin.Entry, secrets []string) {
	for _, entry := range entries {
		listed := encode(entry)
		for i, secret := range secrets {
			if secret != "" && strings.Contains(listed, secret) {
				c.wrong(fmt.Errorf("list: %s holds a credential (number %d, %d characters)", entry.Ref, i, len(secret)))
			}
		}
	}
}

func credentials(connection *models.Connection) []string {
	secrets := []string{connection.Password, connection.Certificate}
	for _, secret := range connection.Secrets {
		secrets = append(secrets, secret.ValueStatic)
	}
	return secrets
}

func references(entries []plugin.Entry) []string {
	var refs []string
	for _, entry := range entries {
		refs = append(refs, entry.Ref)
		for _, child := range entry.Children {
			refs = append(refs, child.Ref)
		}
	}
	return refs
}

func encode(entry plugin.Entry) string {
	raw, err := json.Marshal(entry)
	if err != nil {
		panic(err) // strings, maps of them and a time always encode
	}
	return string(raw)
}

func orNothing(err error) error {
	if err == nil {
		return errors.New("an answer")
	}
	return err
}
