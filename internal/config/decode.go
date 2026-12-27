// SPDX-License-Identifier: Apache-2.0

// Package config turns untrusted plan files into normalized plans.
package config

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

const (
	MaxPlanBytes = 1 << 20
	maxDepth     = 32
	maxSafeInt   = 1<<53 - 1
)

func invalid(format string, args ...any) error {
	return &spec.Error{Code: spec.CodeConfigInvalid, Message: fmt.Sprintf(format, args...), Stage: "validate"}
}

func isJSON(name string) bool { return strings.EqualFold(filepath.Ext(name), ".json") }

func parsePlan(name string, data []byte) (map[string]any, error) {
	if len(data) > MaxPlanBytes {
		return nil, invalid("the plan is larger than %d bytes", MaxPlanBytes)
	}
	if !utf8.Valid(data) {
		return nil, invalid("the plan is not valid UTF-8")
	}
	parse := parseYAML
	if isJSON(name) {
		parse = parseJSON
	}
	tree, err := parse(data)
	if err != nil {
		return nil, err
	}
	top, ok := tree.(map[string]any)
	if !ok {
		return nil, invalid("the plan must be a mapping")
	}
	return top, nil
}

// planSchemas lists the versions that can be run. An older plan keeps its
// apiVersion and its meaning, and with them its digest.
var planSchemas = map[string]string{spec.APIVersion: schemas.Plan, spec.APIVersionV1Alpha2: schemas.PlanV1Alpha2, spec.APIVersionV1Alpha1: schemas.PlanV1Alpha1}

func unsupported(message string) error {
	return &spec.Error{Code: spec.CodeVersionUnsupported, Message: message, Stage: "validate"}
}

// Decode parses one plan. Files named *.json are read as JSON and everything
// else as YAML 1.2.
func Decode(name string, data []byte) (*spec.RecoveryPlan, error) {
	tree, err := parsePlan(name, data)
	if err != nil {
		return nil, err
	}
	schema := schemas.Plan
	if v, ok := tree["apiVersion"].(string); ok {
		if schema, ok = planSchemas[v]; !ok {
			if v == rehearseV1Alpha1 {
				return nil, unsupported("the plan was written for " + v + "; change it with: thawtest migrate --write -f FILE")
			}
			return nil, unsupported("this version of Thawtest reads plans with apiVersion " + spec.APIVersion + ", " + spec.APIVersionV1Alpha2 + " or " + spec.APIVersionV1Alpha1 + "; a newer plan needs a newer version")
		}
	}
	doc, err := json.Marshal(tree)
	if err != nil {
		return nil, invalid("the plan cannot be represented as JSON")
	}
	if err := schemas.Validate(schema, doc); err != nil {
		return nil, invalid("%s", err)
	}
	var plan spec.RecoveryPlan
	if err := json.Unmarshal(doc, &plan); err != nil {
		return nil, invalid("a value has the wrong type or a duration is out of range")
	}
	return &plan, nil
}

// DecodeRehearsal parses the description of a rehearsal on several machines.
func DecodeRehearsal(name string, data []byte) (*spec.Rehearsal, error) {
	tree, err := parsePlan(name, data)
	if err != nil {
		return nil, err
	}
	if v, ok := tree["apiVersion"].(string); ok && v != spec.RehearsalVersion {
		return nil, unsupported("this version of Thawtest reads rehearsals with apiVersion " + spec.RehearsalVersion)
	}
	doc, err := json.Marshal(tree)
	if err != nil {
		return nil, invalid("the rehearsal cannot be represented as JSON")
	}
	if err := schemas.Validate(schemas.Rehearsal, doc); err != nil {
		return nil, invalid("%s", err)
	}
	var r spec.Rehearsal
	if err := json.Unmarshal(doc, &r); err != nil {
		return nil, invalid("a value has the wrong type or a duration is out of range")
	}
	if r.Spec.Policies.MaxDuration > maxRun {
		return nil, invalid("policies.maxDuration may not exceed 24h")
	}
	return &r, nil
}

func parseYAML(data []byte) (any, error) {
	loader, err := yaml.NewLoader(bytes.NewReader(data))
	if err != nil {
		return nil, invalid("the plan cannot be read as YAML")
	}
	var doc yaml.Node
	if err := loader.Load(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, invalid("the plan is empty")
		}
		return nil, invalid("the plan is not valid YAML")
	}
	var extra yaml.Node
	if err := loader.Load(&extra); !errors.Is(err, io.EOF) {
		return nil, invalid("the file must contain exactly one YAML document")
	}
	root := &doc
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) != 1 {
			return nil, invalid("the plan is empty")
		}
		root = root.Content[0]
	}
	return fromNode(root, 1)
}

func fromNode(n *yaml.Node, depth int) (any, error) {
	if depth > maxDepth {
		return nil, invalid("line %d: nesting is deeper than %d levels", n.Line, maxDepth)
	}
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return nil, invalid("line %d: anchors and aliases are not allowed", n.Line)
	}
	if n.Style&yaml.TaggedStyle != 0 {
		return nil, invalid("line %d: explicit tags are not allowed", n.Line)
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return n.Value, nil
		}
		v, err := resolvePlain(n.Value)
		if err != nil {
			return nil, invalid("line %d: %s", n.Line, err)
		}
		return v, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := fromNode(c, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, err := fromNode(n.Content[i], depth+1)
			if err != nil {
				return nil, err
			}
			key, ok := k.(string)
			if !ok {
				return nil, invalid("line %d: mapping keys must be strings", n.Content[i].Line)
			}
			if _, dup := out[key]; dup {
				return nil, invalid("line %d: a key appears twice in the same mapping", n.Content[i].Line)
			}
			if out[key], err = fromNode(n.Content[i+1], depth+1); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return nil, invalid("line %d: unsupported YAML content", n.Line)
}

var (
	intPattern   = regexp.MustCompile(`^[-+]?[0-9]+$`)
	octalPattern = regexp.MustCompile(`^0o[0-7]+$`)
	hexPattern   = regexp.MustCompile(`^0x[0-9a-fA-F]+$`)
	floatPattern = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)
	nonFinite    = regexp.MustCompile(`^([-+]?\.(inf|Inf|INF)|\.(nan|NaN|NAN))$`)
)

// resolvePlain applies the YAML 1.2 core schema. The YAML library resolves
// some plain scalars by YAML 1.1 rules, which would turn dates into times and
// 0777 into 511.
func resolvePlain(s string) (any, error) {
	switch s {
	case "", "~", "null", "Null", "NULL":
		return nil, nil
	case "true", "True", "TRUE":
		return true, nil
	case "false", "False", "FALSE":
		return false, nil
	}
	switch {
	case intPattern.MatchString(s):
		return safeInt(strings.TrimPrefix(s, "+"), 10)
	case octalPattern.MatchString(s):
		return safeInt(s[2:], 8)
	case hexPattern.MatchString(s):
		return safeInt(s[2:], 16)
	case nonFinite.MatchString(s):
		return nil, errors.New("numbers must be finite")
	case floatPattern.MatchString(s):
		return safeFloat(s)
	}
	return s, nil
}

func safeInt(s string, base int) (any, error) {
	n, err := strconv.ParseInt(s, base, 64)
	if err != nil || n > maxSafeInt || n < -maxSafeInt {
		return nil, errors.New("the integer is too large to be represented exactly")
	}
	return n, nil
}

func safeFloat(s string) (any, error) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil, errors.New("the number is out of range")
	}
	if f == math.Trunc(f) && math.Abs(f) > maxSafeInt {
		return nil, errors.New("the integer is too large to be represented exactly")
	}
	return f, nil
}

func parseJSON(data []byte) (any, error) {
	d := jsontext.NewDecoder(bytes.NewReader(data))
	v, err := jsonValue(d)
	if err != nil {
		if spec.CodeOf(err) != "" {
			return nil, err
		}
		return nil, invalid("the plan is not valid JSON, or repeats a key")
	}
	if _, err := d.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, invalid("the file must contain exactly one JSON value")
	}
	return v, nil
}

func jsonValue(d *jsontext.Decoder) (any, error) {
	if d.StackDepth() >= maxDepth {
		return nil, invalid("nesting is deeper than %d levels", maxDepth)
	}
	t, err := d.ReadToken()
	if err != nil {
		return nil, err
	}
	switch t.Kind() {
	case jsontext.KindNull:
		return nil, nil
	case jsontext.KindTrue, jsontext.KindFalse:
		return t.Bool(), nil
	case jsontext.KindString:
		return t.String(), nil
	case jsontext.KindNumber:
		s := t.String()
		var v any
		if intPattern.MatchString(s) {
			v, err = safeInt(s, 10)
		} else {
			v, err = safeFloat(s)
		}
		if err != nil {
			return nil, invalid("%s", err)
		}
		return v, nil
	case jsontext.KindBeginArray:
		out := []any{}
		for d.PeekKind() != jsontext.KindEndArray {
			v, err := jsonValue(d)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err := d.ReadToken()
		return out, err
	case jsontext.KindBeginObject:
		out := map[string]any{}
		for d.PeekKind() != jsontext.KindEndObject {
			k, err := d.ReadToken()
			if err != nil {
				return nil, err
			}
			key := k.String()
			if out[key], err = jsonValue(d); err != nil {
				return nil, err
			}
		}
		_, err := d.ReadToken()
		return out, err
	}
	return nil, errors.New("unexpected token")
}
