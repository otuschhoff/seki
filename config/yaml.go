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

// isQuotedRequiredKey reports whether key is a YAML config field prone to
// implicit-typing or indicator-character pitfalls (leading-zero IDs, HH:MM
// times, IPv4 addresses, TermProto "@" addresses, control escapes, or boolean-like
// words such as "Off"/"No"). Unquoted scalars under these keys are rejected on
// load and always double-quoted on export.
func isQuotedRequiredKey(key string) bool {
	switch key {
	case "program_number",
		"nightly_backup_time",
		"sync_times",
		"ip",
		"host_ip",
		"client_name",
		"stream_name",
		"streams",
		"encoding",
		"wire_encoding",
		"line_separator",
		"shutdown_operating_mode",
		"blacklist":
		return true
	default:
		return false
	}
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

const (
	maxYAMLDepth     = 32
	maxYAMLNodes     = 50_000
	yamlIndentSpaces = 2
)

// UnmarshalConfig decodes a JSON or YAML configuration payload into dst.
// Format is selected by path extension (.yaml/.yml vs .json), falling back to
// content sniffing when path has no recognized extension.
//
// For YAML inputs, notorious string fields (e.g. program_number, ip,
// nightly_backup_time, sync_times, client_name, stream_name) must be quoted,
// non-scalar/duplicate mapping keys are rejected, and alias/nesting depth is bounded.
// Unknown fields are rejected for both JSON and YAML configs.
func UnmarshalConfig(path string, raw []byte, dst any) error {
	isYAML := IsYAMLPath(path)
	if !isYAML && strings.ToLower(filepath.Ext(strings.TrimSpace(path))) != ".json" {
		trimmed := bytes.TrimSpace(raw)
		isYAML = len(trimmed) > 0 && trimmed[0] != '{' && trimmed[0] != '['
	}
	if !isYAML {
		return decodeStrictJSON(raw, dst)
	}
	return unmarshalYAML(raw, dst)
}

func decodeStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("decode JSON config: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing content in config document")
	}
	return nil
}

func unmarshalYAML(raw []byte, dst any) error {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("empty YAML document")
		}
		return fmt.Errorf("decode YAML config: %w", err)
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return errors.New("empty YAML document")
	}
	// Reject multi-document YAML streams ("--- ... ---") for strict parity with
	// decodeStrictJSON so trailing documents are never silently ignored.
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return fmt.Errorf("decode trailing YAML config: %w", err)
		}
		return errors.New("unexpected trailing YAML document in config")
	}
	budget := maxYAMLNodes
	val, err := convertYAMLNode(doc.Content[0], "", 0, &budget)
	if err != nil {
		return err
	}
	jsonBytes, err := json.Marshal(val)
	if err != nil {
		return fmt.Errorf("convert YAML to JSON: %w", err)
	}
	return decodeStrictJSON(jsonBytes, dst)
}

// convertYAMLNode validates quoting, key uniqueness, scalar keys, and
// nesting/alias budgets in a single pass while converting to JSON-compatible Go values.
func convertYAMLNode(node *yaml.Node, parentKey string, depth int, budget *int) (any, error) {
	if node == nil {
		return nil, errors.New("unexpected nil YAML node")
	}
	if depth > maxYAMLDepth {
		return nil, fmt.Errorf("line %d: YAML nesting/alias depth exceeds limit (%d)", node.Line, maxYAMLDepth)
	}
	*budget--
	if *budget < 0 {
		return nil, fmt.Errorf("line %d: YAML document exceeds maximum node budget (%d)", node.Line, maxYAMLNodes)
	}

	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return nil, errors.New("empty YAML document")
		}
		return convertYAMLNode(node.Content[0], "", depth+1, budget)
	case yaml.AliasNode:
		if node.Alias == nil {
			return nil, fmt.Errorf("line %d: dangling YAML alias", node.Line)
		}
		return convertYAMLNode(node.Alias, parentKey, depth+1, budget)
	case yaml.MappingNode:
		return convertYAMLMapping(node, depth, budget)
	case yaml.SequenceNode:
		out := make([]any, 0, len(node.Content))
		for _, item := range node.Content {
			v, err := convertYAMLNode(item, parentKey, depth+1, budget)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.ScalarNode:
		return convertYAMLScalar(node, parentKey)
	default:
		return nil, fmt.Errorf("line %d: unsupported YAML node kind %d", node.Line, node.Kind)
	}
}

func convertYAMLScalar(node *yaml.Node, parentKey string) (any, error) {
	if isQuotedRequiredKey(parentKey) &&
		(node.Tag != "!!null" || node.Value != "") &&
		node.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) == 0 {
		return nil, fmt.Errorf("line %d: %q must be a quoted string (got unquoted %s — write %q)",
			node.Line, parentKey, node.Value, node.Value)
	}
	var v any
	if err := node.Decode(&v); err != nil {
		return nil, fmt.Errorf("line %d: decode scalar %q: %w", node.Line, node.Value, err)
	}
	return v, nil
}

func convertYAMLMapping(node *yaml.Node, depth int, budget *int) (map[string]any, error) {
	const pairLen = 2
	seen := make(map[string]int, len(node.Content)/pairLen)
	m := make(map[string]any, len(node.Content)/pairLen)
	for i := 0; i+1 < len(node.Content); i += pairLen {
		k := node.Content[i]
		if k.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("line %d: YAML mapping keys must be scalar strings", k.Line)
		}
		if prevLine, dup := seen[k.Value]; dup {
			return nil, fmt.Errorf("line %d: duplicate YAML key %q (first defined on line %d)", k.Line, k.Value, prevLine)
		}
		seen[k.Value] = k.Line
		v, err := convertYAMLNode(node.Content[i+1], k.Value, depth+1, budget)
		if err != nil {
			return nil, err
		}
		m[k.Value] = v
	}
	return m, nil
}

// MarshalYAML encodes v as human-readable 2-space YAML using its JSON field
// layout, automatically double-quoting all notorious string fields so the
// output round-trips safely through UnmarshalConfig.
func MarshalYAML(v any) ([]byte, error) {
	jsonBytes, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal config to intermediate JSON: %w", err)
	}
	// JSON is valid YAML 1.2; parsing it into yaml.Node preserves Go struct field order.
	var doc yaml.Node
	if err := yaml.Unmarshal(jsonBytes, &doc); err != nil {
		return nil, fmt.Errorf("parse intermediate JSON as YAML: %w", err)
	}
	styleYAMLNode(&doc, "")

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(yamlIndentSpaces)
	if err := enc.Encode(&doc); err != nil {
		_ = enc.Close()
		return nil, fmt.Errorf("encode YAML config: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("close YAML encoder: %w", err)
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
		if isQuotedRequiredKey(parentKey) || needsYAMLQuoting(node.Value) {
			node.Style = yaml.DoubleQuotedStyle
		} else {
			node.Style = 0
		}
	case yaml.AliasNode:
		if node.Alias != nil {
			styleYAMLNode(node.Alias, parentKey)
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
