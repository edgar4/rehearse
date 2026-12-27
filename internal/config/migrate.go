// SPDX-License-Identifier: Apache-2.0

package config

import (
	"bytes"
	"encoding/json/jsontext"
	"maps"
	"reflect"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/edgar4/thawtest/pkg/spec"
)

// rehearseV1Alpha1 is v1alpha1 under the former name of this project.
const rehearseV1Alpha1 = "rehearse/v1alpha1"

// Migrate changes a plan to the newest version. Only the necessary characters
// change, so comments and formatting stay.
func Migrate(name string, data []byte) (out []byte, from string, err error) {
	before, err := parsePlan(name, data)
	if err != nil {
		return nil, "", err
	}
	from, _ = before["apiVersion"].(string)
	switch from {
	case spec.APIVersion:
		_, err := Decode(name, data)
		return data, from, err
	case spec.APIVersionV1Alpha2, spec.APIVersionV1Alpha1, rehearseV1Alpha1:
	default:
		return nil, from, unsupported("there is no migration from the apiVersion of this plan")
	}
	byHand := invalid("the apiVersion is written in an unusual way; change it to %s by hand", spec.APIVersion)
	at := versionOffset(name, data)
	if at < 0 || at > len(data) || !bytes.HasPrefix(data[at:], []byte(from)) {
		return nil, from, byHand
	}
	out = bytes.Join([][]byte{data[:at], []byte(spec.APIVersion), data[at+len(from):]}, nil)
	after, err := parsePlan(name, out)
	if err != nil {
		return nil, from, byHand
	}
	want := maps.Clone(before)
	want["apiVersion"] = spec.APIVersion
	if !reflect.DeepEqual(after, want) {
		return nil, from, byHand
	}
	_, err = Decode(name, out)
	return out, from, err
}

// versionOffset finds the text of the top-level apiVersion, or returns -1.
func versionOffset(name string, data []byte) int {
	at := -1
	if isJSON(name) {
		at, _ = JSONField(data, "apiVersion")
	} else {
		var doc yaml.Node
		if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) != 1 {
			return -1
		}
		top := doc.Content[0].Content
		for i := 0; i+1 < len(top); i += 2 {
			if top[i].Value != "apiVersion" {
				continue
			}
			at = 0
			for range top[i+1].Line - 1 {
				next := bytes.IndexByte(data[at:], '\n')
				if next < 0 {
					return -1
				}
				at += next + 1
			}
			for range top[i+1].Column - 1 {
				_, size := utf8.DecodeRune(data[at:])
				at += size
			}
		}
	}
	if at >= 0 && at < len(data) && (data[at] == '"' || data[at] == '\'') {
		at++
	}
	return at
}

// JSONField finds the raw value of a top-level property, or returns -1.
func JSONField(data []byte, name string) (start, end int) {
	d := jsontext.NewDecoder(bytes.NewReader(data))
	d.ReadToken()
	for d.PeekKind() == jsontext.KindString {
		key, err := d.ReadToken()
		if err != nil {
			break
		}
		found := key.String() == name
		v, err := d.ReadValue()
		if err != nil {
			break
		}
		if end := int(d.InputOffset()); found {
			return end - len(v), end
		}
	}
	return -1, -1
}
