// SPDX-License-Identifier: Apache-2.0

// Package schemas embeds the published JSON Schemas and validates documents
// against them without any network access.
package schemas

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

//go:embed v1alpha1/*.json v1alpha2/*.json v1alpha3/*.json
var files embed.FS

const (
	Plan            = "v1alpha3/recovery-plan.schema.json"
	Report          = "v1alpha2/report.schema.json"
	Rehearsal       = "v1alpha2/rehearsal.schema.json"
	RehearsalReport = "v1alpha2/rehearsal-report.schema.json"
	Manifest        = "v1alpha2/adapter-manifest.schema.json"
	SourceMetadata  = "v1alpha2/source-metadata.schema.json"
	BackupCatalog   = "v1alpha2/backup-catalog.schema.json"
	BuiltinConfigs  = "v1alpha2/builtin-configs.json"

	// Released versions never change.
	PlanV1Alpha2   = "v1alpha2/recovery-plan.schema.json"
	PlanV1Alpha1   = "v1alpha1/recovery-plan.schema.json"
	ReportV1Alpha1 = "v1alpha1/report.schema.json"
	Manifest1      = "v1alpha1/adapter-manifest.schema.json"
)

// Bytes returns one embedded document by file name.
func Bytes(name string) ([]byte, error) {
	return fs.ReadFile(files, name)
}

var (
	mu       sync.Mutex
	compiled = map[string]*jsonschema.Schema{}
)

// Validate checks a JSON document against a named embedded schema.
func Validate(name string, document []byte) error {
	raw, err := Bytes(name)
	if err != nil {
		return err
	}
	return ValidateWith(raw, document)
}

var releasedConfigs = sync.OnceValues(func() (out map[string]struct{ ConfigSchema json.RawMessage }, err error) {
	b, err := Bytes("v1alpha1/builtin-configs.json")
	if err != nil {
		return nil, err
	}
	return out, json.Unmarshal(b, &out)
})

// ValidateReleasedConfig checks the config of an adapter in a v1alpha1 plan. An
// adapter that came later, or from a plugin, has no fixed schema.
func ValidateReleasedConfig(adapter string, config []byte) error {
	released, err := releasedConfigs()
	if err != nil {
		return err
	}
	a, ok := released[adapter]
	if !ok {
		return nil
	}
	if len(config) == 0 {
		config = []byte("{}")
	}
	return ValidateWith(a.ConfigSchema, config)
}

// ValidateWith checks a JSON document against the given schema.
func ValidateWith(schema, document []byte) error {
	s, err := compile(schema)
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		return errors.New("not a JSON document")
	}
	if err := s.Validate(value); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			return errors.New(describe(ve))
		}
		return errors.New("does not match the schema")
	}
	return nil
}

func compile(schema []byte) (*jsonschema.Schema, error) {
	mu.Lock()
	defer mu.Unlock()
	if s, ok := compiled[string(schema)]; ok {
		return s, nil
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return nil, fmt.Errorf("schema is not JSON: %w", err)
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	c.UseLoader(noLoader{})
	const url = "mem:///schema.json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	s, err := c.Compile(url)
	if err != nil {
		return nil, err
	}
	compiled[string(schema)] = s
	return s, nil
}

type noLoader struct{}

func (noLoader) Load(string) (any, error) {
	return nil, errors.New("external schemas are not loaded")
}

// describe names the failing locations and rules but never the rejected
// values, because a value may be something the user did not mean to print.
func describe(ve *jsonschema.ValidationError) string {
	seen := map[string]bool{}
	var out []string
	var walk func(*jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) > 0 {
			for _, c := range e.Causes {
				walk(c)
			}
			return
		}
		msg := "/" + strings.Join(e.InstanceLocation, "/") + ": "
		switch k := e.ErrorKind.(type) {
		case *kind.AdditionalProperties:
			msg += "unknown field " + quoteAll(k.Properties)
		case *kind.Required:
			msg += "missing field " + quoteAll(k.Missing)
		case *kind.Enum:
			msg += "must be one of " + jsonText(k.Want)
		case *kind.Const:
			msg += "must be " + jsonText(k.Want)
		case *kind.Type:
			msg += "must be of type " + strings.Join(k.Want, " or ")
		default:
			msg += "breaks the rule " + strings.Join(e.ErrorKind.KeywordPath(), "/")
		}
		if !seen[msg] {
			seen[msg] = true
			out = append(out, msg)
		}
	}
	walk(ve)
	sort.Strings(out)
	const limit = 5
	if len(out) > limit {
		out = append(out[:limit], fmt.Sprintf("and %d more", len(out)-limit))
	}
	return strings.Join(out, "; ")
}

func quoteAll(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		if len(n) > 64 {
			n = n[:64]
		}
		q[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(q, ", ")
}

func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "an allowed value"
	}
	return string(b)
}

// CheckSchema tells whether ValidateWith can use the schema.
func CheckSchema(schema []byte) error {
	_, err := compile(schema)
	return err
}

// ValidateReport checks the report of a run against the version that it names.
func ValidateReport(document []byte) error {
	var r struct{ SchemaVersion string }
	if err := json.Unmarshal(document, &r); err != nil {
		return err
	}
	if r.SchemaVersion == "1alpha1" {
		return Validate(ReportV1Alpha1, document)
	}
	return Validate(Report, document)
}
