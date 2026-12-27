// SPDX-License-Identifier: Apache-2.0

package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

var (
	maxRun         = spec.Duration((24 * time.Hour).Milliseconds())
	maxCleanup     = spec.Duration(time.Hour.Milliseconds())
	defaultTask    = spec.Duration((10 * time.Minute).Milliseconds())
	defaultRun     = spec.Duration(time.Hour.Milliseconds())
	defaultCleanup = spec.Duration((2 * time.Minute).Milliseconds())
)

// DefaultBytes is the maxBytes of a plan that states none.
const DefaultBytes = 20 << 30

const defaultFiles = 100000

// ApplyDefaults fills in the optional fields that do not depend on the
// adapters, and checks the time limits. The defaults of a released version never
// change, because they are part of the digest.
func ApplyDefaults(p *spec.RecoveryPlan) error {
	s := &p.Spec
	pol := &s.Policies
	if s.Environment.Adapter == "" {
		s.Environment = spec.Environment{Adapter: "data.local", Config: json.RawMessage("{}")}
	}
	if s.Cleanup.Strategy == "" {
		s.Cleanup.Strategy = "always"
	}
	if pol.ProductionAccess == "" {
		pol.ProductionAccess = "deny"
	}
	if pol.RequiredCapabilities == nil {
		pol.RequiredCapabilities = []string{}
	}
	if pol.MaxDuration == 0 {
		pol.MaxDuration = defaultRun
	}
	if pol.MaxBytes == 0 {
		pol.MaxBytes = DefaultBytes
	}
	if pol.MaxFiles == 0 {
		pol.MaxFiles = defaultFiles
	}
	if pol.MaxDuration > maxRun {
		return invalid("policies.maxDuration may not exceed 24h")
	}
	if pol.CleanupTimeout == 0 {
		pol.CleanupTimeout = defaultCleanup
	}
	if pol.CleanupTimeout > maxCleanup {
		return invalid("policies.cleanupTimeout may not exceed 1h")
	}
	if pol.MaxParallel == 0 {
		pol.MaxParallel = 1
	}
	if len(s.Outputs) == 0 {
		s.Outputs = []string{"json"}
	}
	timeout := func(id string, d *spec.Duration) error {
		if *d == 0 {
			*d = min(defaultTask, pol.MaxDuration)
		}
		if *d > pol.MaxDuration {
			return invalid("%s: timeout may not exceed policies.maxDuration", id)
		}
		return nil
	}
	for i := range s.Steps {
		if s.Steps[i].DependsOn == nil {
			s.Steps[i].DependsOn = []string{}
		}
		if err := timeout(s.Steps[i].ID, &s.Steps[i].Timeout); err != nil {
			return err
		}
	}
	for i := range s.Checks {
		required := s.Checks[i].IsRequired()
		s.Checks[i].Required = &required
		if err := timeout(s.Checks[i].ID, &s.Checks[i].Timeout); err != nil {
			return err
		}
	}
	return nil
}

// NormalizeConfig validates an adapter config and fills in the defaults that
// its schema declares.
func NormalizeConfig(schema, config json.RawMessage) (json.RawMessage, error) {
	if err := schemas.ValidateWith(schema, config); err != nil {
		return nil, invalid("config %s", err)
	}
	var decl struct {
		Properties map[string]struct {
			Default json.RawMessage `json:"default"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema, &decl); err != nil {
		return nil, invalid("the adapter has an unreadable config schema")
	}
	values := map[string]json.RawMessage{}
	if err := json.Unmarshal(config, &values); err != nil {
		return nil, invalid("config must be a mapping")
	}
	for name, p := range decl.Properties {
		if _, set := values[name]; !set && p.Default != nil {
			values[name] = p.Default
		}
	}
	return Canonical(values)
}

// Canonical returns the RFC 8785 form of v.
func Canonical(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	c := jsontext.Value(b)
	if err := c.Canonicalize(); err != nil {
		return nil, err
	}
	return c, nil
}

// Digest is the lowercase hex SHA-256 of the canonical form of v.
func Digest(v any) (string, error) {
	b, err := Canonical(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
