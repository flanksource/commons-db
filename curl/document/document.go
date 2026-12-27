// Package document prepares and executes ordered YAML request documents.
package document

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/flanksource/commons-db/curl"
	"go.yaml.in/yaml/v3"
)

type Source struct {
	File string `json:"file"`
	Text string `json:"text"`
}
type Input struct {
	Sources   []Source          `json:"sources"`
	Variables map[string]string `json:"variables"`
	Name      string            `json:"name"`
	Index     int               `json:"index"`
}
type Position struct {
	Index    int    `json:"index"`
	File     string `json:"file"`
	Document int    `json:"document"`
	Line     int    `json:"line"`
	Name     string `json:"name" yaml:"name"`
}

func (p Position) String() string {
	return fmt.Sprintf("%s:%d (document %d, %s)", p.File, p.Line, p.Document, p.Name)
}

type Query struct {
	Position
	Request curl.Request `json:"-"`
}
type metadata struct {
	Name     string `yaml:"name"`
	Disabled bool   `yaml:"disabled"`
}

func Prepare(ctx context.Context, c *curl.Client, in Input) ([]Query, error) {
	if in.Index < 0 || in.Index != 0 && in.Name != "" {
		return nil, errors.New("select by name or positive index")
	}
	var entries []Query
	index := 0
	for _, src := range in.Sources {
		dec := yaml.NewDecoder(strings.NewReader(src.Text))
		for number := 1; ; number++ {
			var node yaml.Node
			err := dec.Decode(&node)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("%s document %d: %w", src.File, number, err)
			}
			root := node.Content[0]
			if root.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("%s:%d document %d: expected request mapping", src.File, root.Line, number)
			}
			index++
			var meta metadata
			pos := Position{Index: index, Document: number, Line: root.Line, File: src.File}
			if err := root.Decode(&meta); err != nil {
				return nil, fmt.Errorf("%s: %w", pos, err)
			}
			pos.Name = meta.Name
			if pos.Name == "" {
				pos.Name = fmt.Sprintf("Request %d", index)
			}
			if meta.Disabled || in.Index != 0 && in.Index != index || in.Name != "" && in.Name != pos.Name {
				continue
			}
			entry, err := prepareQuery(ctx, c, Query{Position: pos}, root, in.Variables)
			if err != nil {
				return nil, err
			}
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil, errors.New("no enabled requests match the selection")
	}
	if in.Name != "" && len(entries) > 1 {
		return nil, fmt.Errorf("ambiguous request name %q", in.Name)
	}
	return entries, nil
}

func prepareQuery(ctx context.Context, c *curl.Client, entry Query, node *yaml.Node, vars map[string]string) (Query, error) {
	if err := expand(node, vars, &entry.Position); err != nil {
		return entry, err
	}
	data, err := yaml.Marshal(node)
	if err != nil {
		return entry, fmt.Errorf("%s: %w", entry.Position, err)
	}
	var doc struct {
		Metadata metadata     `yaml:",inline"`
		Request  curl.Request `yaml:",inline"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return entry, fmt.Errorf("%s: %w", entry.Position, err)
	}
	entry.Request = doc.Request
	if err := c.Validate(ctx, entry.Request); err != nil {
		return entry, fmt.Errorf("%s: %w", entry.Position, err)
	}
	return entry, nil
}

var variable = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_.-]*)\s*\}\}`)

func expand(n *yaml.Node, vars map[string]string, p *Position) error {
	if n.Kind == yaml.AliasNode {
		return fmt.Errorf("%s:%d: YAML aliases are unsupported", p.File, n.Line)
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
		var missing string
		n.Value = variable.ReplaceAllStringFunc(n.Value, func(token string) string {
			name := variable.FindStringSubmatch(token)[1]
			value, ok := vars[name]
			if !ok {
				missing = name
			}
			return value
		})
		if missing != "" {
			loc := *p
			loc.Line = n.Line
			return fmt.Errorf("%s: missing variable %q", loc, missing)
		}
	}
	for i, child := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			if child.Tag != "!!str" {
				return fmt.Errorf("%s:%d: expected string key", p.File, child.Line)
			}
			continue
		}
		if err := expand(child, vars, p); err != nil {
			return err
		}
	}
	return nil
}
