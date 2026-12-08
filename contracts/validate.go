package contracts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// schema is the supported JSON Schema subset.
type schema struct {
	Type                 string
	Required             []string
	Properties           map[string]*schema
	AdditionalProperties *bool
	Enum                 []any
	MinLength, MaxLength *int
	Minimum, Maximum     *float64
	MinItems, MaxItems   *int
	Items                *schema
	Format               string
}

var (
	once    sync.Once
	schemas map[string]*schema
	loadErr error
)

// Events returns the names of all known events, sorted.
func Events() []string {
	load()
	names := make([]string, 0, len(schemas))
	for n := range schemas {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func load() {
	once.Do(func() {
		schemas, loadErr = loadFS(FS, "events")
	})
	if loadErr != nil {
		panic("contracts: " + loadErr.Error())
	}
}

func loadFS(fsys fs.FS, dir string) (map[string]*schema, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	out := map[string]*schema{}
	for _, e := range entries {
		if e.IsDir() || path.Ext(e.Name()) != ".json" {
			continue
		}
		raw, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		s, err := parseSchema(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		out[strings.TrimSuffix(e.Name(), ".json")] = s
	}
	return out, nil
}

// Validate checks an event detail object against the schema of eventName.
func Validate(eventName string, detail []byte) error {
	load()
	s, ok := schemas[eventName]
	if !ok {
		return fmt.Errorf("unknown event %q", eventName)
	}
	dec := json.NewDecoder(bytes.NewReader(detail))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("invalid JSON: trailing data")
	}
	return s.validate("detail", v)
}

func parseSchema(raw []byte) (*schema, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return buildSchema(m, "$", true)
}

func buildSchema(m map[string]json.RawMessage, at string, root bool) (*schema, error) {
	s := &schema{}
	for k, raw := range m {
		var err error
		switch k {
		case "$schema", "$id", "title", "description":
			if !root && k != "title" && k != "description" {
				err = fmt.Errorf("keyword %q only allowed at the root", k)
			}
		case "type":
			err = json.Unmarshal(raw, &s.Type)
			switch s.Type {
			case "object", "string", "number", "integer", "boolean", "array":
			default:
				if err == nil {
					err = fmt.Errorf("unsupported type %q", s.Type)
				}
			}
		case "required":
			err = json.Unmarshal(raw, &s.Required)
		case "properties":
			var props map[string]map[string]json.RawMessage
			if err = json.Unmarshal(raw, &props); err != nil {
				break
			}
			s.Properties = map[string]*schema{}
			for name, pm := range props {
				if s.Properties[name], err = buildSchema(pm, at+"."+name, false); err != nil {
					return nil, err
				}
			}
		case "additionalProperties":
			var b bool
			if err = json.Unmarshal(raw, &b); err == nil {
				s.AdditionalProperties = &b
			}
		case "enum":
			// Only string enums: values are decoded with UseNumber, so a numeric
			// enum would never match.
			var vals []string
			if err = json.Unmarshal(raw, &vals); err == nil {
				s.Enum = make([]any, len(vals))
				for i, v := range vals {
					s.Enum[i] = v
				}
			}
		case "minLength":
			s.MinLength, err = intPtr(raw)
		case "maxLength":
			s.MaxLength, err = intPtr(raw)
		case "minItems":
			s.MinItems, err = intPtr(raw)
		case "maxItems":
			s.MaxItems, err = intPtr(raw)
		case "minimum":
			s.Minimum, err = floatPtr(raw)
		case "maximum":
			s.Maximum, err = floatPtr(raw)
		case "items":
			var im map[string]json.RawMessage
			if err = json.Unmarshal(raw, &im); err != nil {
				break
			}
			s.Items, err = buildSchema(im, at+"[]", false)
		case "format":
			err = json.Unmarshal(raw, &s.Format)
			if err == nil && s.Format != "date-time" {
				err = fmt.Errorf("unsupported format %q", s.Format)
			}
		default:
			err = fmt.Errorf("unsupported keyword %q", k)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", at, err)
		}
	}
	if s.Type == "" {
		return nil, fmt.Errorf("%s: missing type", at)
	}
	return s, nil
}

func intPtr(raw json.RawMessage) (*int, error) {
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, err
	}
	return &n, nil
}

func floatPtr(raw json.RawMessage) (*float64, error) {
	var n float64
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, err
	}
	return &n, nil
}

func (s *schema) validate(at string, v any) error {
	switch s.Type {
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want object", at)
		}
		for _, r := range s.Required {
			if _, ok := obj[r]; !ok {
				return fmt.Errorf("%s.%s: required", at, r)
			}
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p, ok := s.Properties[k]
			if !ok {
				if s.AdditionalProperties != nil && !*s.AdditionalProperties {
					return fmt.Errorf("%s.%s: additional property not allowed", at, k)
				}
				continue
			}
			if err := p.validate(at+"."+k, obj[k]); err != nil {
				return err
			}
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s: want array", at)
		}
		if s.MinItems != nil && len(arr) < *s.MinItems {
			return fmt.Errorf("%s: fewer than %d items", at, *s.MinItems)
		}
		if s.MaxItems != nil && len(arr) > *s.MaxItems {
			return fmt.Errorf("%s: more than %d items", at, *s.MaxItems)
		}
		if s.Items != nil {
			for i, e := range arr {
				if err := s.Items.validate(fmt.Sprintf("%s[%d]", at, i), e); err != nil {
					return err
				}
			}
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: want string", at)
		}
		n := utf8.RuneCountInString(str)
		if s.MinLength != nil && n < *s.MinLength {
			return fmt.Errorf("%s: shorter than %d", at, *s.MinLength)
		}
		if s.MaxLength != nil && n > *s.MaxLength {
			return fmt.Errorf("%s: longer than %d", at, *s.MaxLength)
		}
		if s.Format == "date-time" {
			if _, err := time.Parse(time.RFC3339, str); err != nil {
				return fmt.Errorf("%s: not an RFC 3339 date-time", at)
			}
		}
	case "number", "integer":
		num, ok := v.(json.Number)
		if !ok {
			return fmt.Errorf("%s: want %s", at, s.Type)
		}
		f, err := num.Float64()
		if err != nil || math.IsInf(f, 0) {
			return fmt.Errorf("%s: invalid number", at)
		}
		if s.Type == "integer" && f != math.Trunc(f) {
			return fmt.Errorf("%s: want integer", at)
		}
		if s.Minimum != nil && f < *s.Minimum {
			return fmt.Errorf("%s: below minimum %v", at, *s.Minimum)
		}
		if s.Maximum != nil && f > *s.Maximum {
			return fmt.Errorf("%s: above maximum %v", at, *s.Maximum)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s: want boolean", at)
		}
	}
	if s.Enum != nil {
		for _, e := range s.Enum {
			if e == v {
				return nil
			}
		}
		return fmt.Errorf("%s: not in enum", at)
	}
	return nil
}
