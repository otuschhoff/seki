package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// quotedRequiredKeys lists YAML config keys whose values are notorious for
// YAML implicit-typing or indicator-character pitfalls (leading-zero IDs,
// HH:MM times, IPv4 addresses, TermProto "@" addresses, control escapes, or
// boolean-like words such as "Off"/"No"). Unquoted scalars under these keys
// are rejected during YAML loading and always double-quoted on YAML export.
var quotedRequiredKeys = map[string]struct{}{
	"program_number":          {},
	"nightly_backup_time":     {},
	"sync_times":              {},
	"ip":                      {},
	"host_ip":                 {},
	"client_name":             {},
	"stream_name":             {},
	"streams":                 {},
	"encoding":                {},
	"wire_encoding":           {},
	"line_separator":          {},
	"shutdown_operating_mode": {},
	"blacklist":               {},
}

// IsYAMLPath reports whether path has a .yaml or .yml file extension.
func IsYAMLPath(path string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".yaml", ".yml":
		return true
	default:
		return false
	}
}

// UnmarshalConfig decodes a JSON or YAML configuration payload into dst.
// Format is selected by path extension (.yaml/.yml vs .json), falling back to
// content sniffing when path has no recognized extension.
//
// For YAML inputs, notorious string fields (e.g. program_number, ip,
// nightly_backup_time, sync_times, client_name, stream_name) must be quoted,
// duplicate mapping keys are rejected, and unknown fields are rejected.
func UnmarshalConfig(path string, raw []byte, dst any) error {
	isYAML := IsYAMLPath(path)
	if !isYAML && strings.ToLower(filepath.Ext(strings.TrimSpace(path))) != ".json" {
		trimmed := bytes.TrimSpace(raw)
		isYAML = len(trimmed) > 0 && trimmed[0] != '{' && trimmed[0] != '['
	}
	if !isYAML {
		return json.Unmarshal(raw, dst)
	}
	return unmarshalYAML(raw, dst)
}

func unmarshalYAML(raw []byte, dst any) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return errors.New("empty YAML document")
	}
	root := doc.Content[0]
	if err := validateYAMLNode(root, ""); err != nil {
		return err
	}
	val, err := yamlNodeToJSONValue(root)
	if err != nil {
		return err
	}
	jsonBytes, err := json.Marshal(val)
	if err != nil {
		return fmt.Errorf("convert YAML to JSON: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(jsonBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing content in YAML document")
	}
	return nil
}

func validateYAMLNode(node *yaml.Node, parentKey string) error {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.DocumentNode:
		for _, c := range node.Content {
			if err := validateYAMLNode(c, ""); err != nil {
				return err
			}
		}
	case yaml.AliasNode:
		return validateYAMLNode(node.Alias, parentKey)
	case yaml.MappingNode:
		seen := make(map[string]int, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i]
			v := node.Content[i+1]
			if prevLine, dup := seen[k.Value]; dup {
				return fmt.Errorf("line %d: duplicate YAML key %q (first defined on line %d)", k.Line, k.Value, prevLine)
			}
			seen[k.Value] = k.Line
			if err := validateYAMLNode(v, k.Value); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			if err := validateYAMLNode(item, parentKey); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if _, mustQuote := quotedRequiredKeys[parentKey]; mustQuote {
			if node.Tag == "!!null" && node.Value == "" {
				return nil
			}
			if node.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) == 0 {
				return fmt.Errorf("line %d: %q must be a quoted string (got unquoted %s — write %q)",
					node.Line, parentKey, node.Value, node.Value)
			}
		}
	}
	return nil
}

func yamlNodeToJSONValue(node *yaml.Node) (any, error) {
	if node == nil {
		return nil, nil
	}
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return nil, nil
		}
		return yamlNodeToJSONValue(node.Content[0])
	case yaml.AliasNode:
		return yamlNodeToJSONValue(node.Alias)
	case yaml.MappingNode:
		m := make(map[string]any, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i]
			v, err := yamlNodeToJSONValue(node.Content[i+1])
			if err != nil {
				return nil, err
			}
			m[k.Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(node.Content))
		for _, item := range node.Content {
			v, err := yamlNodeToJSONValue(item)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.ScalarNode:
		var v any
		if err := node.Decode(&v); err != nil {
			return nil, fmt.Errorf("line %d: decode scalar %q: %w", node.Line, node.Value, err)
		}
		return v, nil
	default:
		return nil, fmt.Errorf("line %d: unsupported YAML node kind %d", node.Line, node.Kind)
	}
}

// MarshalYAML encodes v as human-readable 2-space YAML using its JSON field
// layout, automatically double-quoting all notorious string fields so the
// output round-trips safely through UnmarshalConfig.
func MarshalYAML(v any) ([]byte, error) {
	jsonBytes, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	// JSON is valid YAML 1.2; parsing it into yaml.Node preserves Go struct field order.
	var doc yaml.Node
	if err := yaml.Unmarshal(jsonBytes, &doc); err != nil {
		return nil, err
	}
	styleYAMLNode(&doc, "")

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		_ = enc.Close()
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func styleYAMLNode(node *yaml.Node, parentKey string) {
	if node == nil {
		return
	}
	switch node.Kind {
	case yaml.DocumentNode:
		for _, c := range node.Content {
			styleYAMLNode(c, "")
		}
	case yaml.MappingNode:
		node.Style = 0 // block style instead of JSON flow style
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i]
			k.Style = 0
			styleYAMLNode(node.Content[i+1], k.Value)
		}
	case yaml.SequenceNode:
		node.Style = 0
		for _, item := range node.Content {
			styleYAMLNode(item, parentKey)
		}
	case yaml.ScalarNode:
		if node.Tag != "!!str" {
			node.Style = 0
			return
		}
		if _, mustQuote := quotedRequiredKeys[parentKey]; mustQuote || needsYAMLQuoting(node.Value) {
			node.Style = yaml.DoubleQuotedStyle
		} else {
			node.Style = 0
		}
	}
}

func needsYAMLQuoting(s string) bool {
	if s == "" {
		return true
	}
	if strings.ContainsAny(s, "\r\n\t") {
		return true
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "yes", "no", "on", "off", "~":
		return true
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return true
	}
	return false
}
