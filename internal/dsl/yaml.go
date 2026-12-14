package dsl

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
)

// ynode is a YAML value with line information and ordered mappings.
type ynode struct {
	line   int
	isMap  bool
	isSeq  bool
	pairs  []ypair
	items  []*ynode
	scalar any
}

type ypair struct {
	key  string
	line int
	val  *ynode
}

// get returns the value of key in a mapping node.
func (n *ynode) get(key string) (*ynode, bool) {
	if n == nil || !n.isMap {
		return nil, false
	}
	for _, p := range n.pairs {
		if p.key == key {
			return p.val, true
		}
	}
	return nil, false
}

// toAny converts the node to JSON-compatible Go values.
func (n *ynode) toAny() any {
	switch {
	case n == nil:
		return nil
	case n.isMap:
		m := make(map[string]any, len(n.pairs))
		for _, p := range n.pairs {
			m[p.key] = p.val.toAny()
		}
		return m
	case n.isSeq:
		l := make([]any, len(n.items))
		for i, it := range n.items {
			l[i] = it.toAny()
		}
		return l
	default:
		return n.scalar
	}
}

// yamlError is a YAML problem with its line.
type yamlError struct {
	line int
	msg  string
}

func (e *yamlError) Error() string { return e.msg }

// parseYAML parses a single-document YAML file.
func parseYAML(src []byte) (*ynode, error) {
	f, err := parser.ParseBytes(src, 0)
	if err != nil {
		var yerr yaml.Error
		if errors.As(err, &yerr) && yerr.GetToken() != nil {
			return nil, &yamlError{line: yerr.GetToken().Position.Line, msg: "yaml: " + yerr.GetMessage()}
		}
		return nil, &yamlError{line: 1, msg: "yaml: " + err.Error()}
	}
	if len(f.Docs) != 1 || f.Docs[0].Body == nil {
		return nil, &yamlError{line: 1, msg: "yaml: expected exactly one non-empty document"}
	}
	return convert(f.Docs[0].Body)
}

func convert(node ast.Node) (*ynode, error) {
	line := node.GetToken().Position.Line
	switch n := node.(type) {
	case *ast.MappingNode:
		return convertPairs(line, n.Values)
	case *ast.MappingValueNode:
		return convertPairs(line, []*ast.MappingValueNode{n})
	case *ast.SequenceNode:
		out := &ynode{line: line, isSeq: true}
		for _, v := range n.Values {
			c, err := convert(v)
			if err != nil {
				return nil, err
			}
			out.items = append(out.items, c)
		}
		return out, nil
	case *ast.TagNode:
		return convert(n.Value)
	case *ast.AnchorNode:
		return convert(n.Value)
	case *ast.AliasNode:
		return nil, &yamlError{line: line, msg: "yaml: aliases are not supported"}
	default:
		v, err := scalar(node)
		if err != nil {
			return nil, &yamlError{line: line, msg: "yaml: " + err.Error()}
		}
		return &ynode{line: line, scalar: v}, nil
	}
}

func convertPairs(line int, values []*ast.MappingValueNode) (*ynode, error) {
	out := &ynode{line: line, isMap: true}
	seen := map[string]bool{}
	for _, mv := range values {
		kv, err := scalar(mv.Key)
		if err != nil {
			return nil, &yamlError{line: mv.Key.GetToken().Position.Line, msg: "yaml: " + err.Error()}
		}
		key := fmt.Sprint(kv)
		kline := mv.Key.GetToken().Position.Line
		if seen[key] {
			return nil, &yamlError{line: kline, msg: fmt.Sprintf("duplicate key %q", key)}
		}
		seen[key] = true
		val, err := convert(mv.Value)
		if err != nil {
			return nil, err
		}
		out.pairs = append(out.pairs, ypair{key: key, line: kline, val: val})
	}
	return out, nil
}

// scalar decodes a scalar node into a JSON-compatible value.
func scalar(node ast.Node) (any, error) {
	if _, ok := node.(*ast.NullNode); ok {
		return nil, nil
	}
	var v any
	if err := yaml.NodeToValue(node, &v); err != nil {
		return nil, fmt.Errorf("decode scalar: %w", err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode scalar: %w", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("decode scalar: %w", err)
	}
	return out, nil
}
