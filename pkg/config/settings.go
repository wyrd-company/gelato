package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"github.com/wyrd-company/gelato/docs/specifications"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// Setting is one setting of the configuration: a field of Config, and what
// the configuration schema says about it.
type Setting struct {
	// Key is the path of the setting in the configuration file.
	Key string

	// Type is the Go type that holds the setting.
	Type reflect.Type

	// Schema is the setting's part of the configuration schema.
	Schema SettingSchema

	// index is the path of the field in Config.
	index []int
}

// SettingSchema is what the configuration schema says about a setting or a
// section of settings.
type SettingSchema struct {
	Description string                    `json:"description"`
	Default     any                       `json:"default"`
	Enum        []string                  `json:"enum"`
	Properties  map[string]*SettingSchema `json:"properties"`

	// Secret is true for a setting that can hold a password. It has no flag,
	// and Show does not print it.
	Secret bool `json:"x-secret"`

	// LegacySeparator separates the items of a list in the deprecated form
	// of its environment variable. It is empty when only JSON is read.
	LegacySeparator string `json:"x-legacy-separator"`

	// LegacySeconds is true for a duration that was a number of seconds.
	LegacySeconds bool `json:"x-legacy-seconds"`

	// LegacyIgnoreCase is true for a setting whose accepted values were read
	// in upper case too.
	LegacyIgnoreCase bool `json:"x-legacy-ignore-case"`

	// LegacyEmpty is true for a setting that an empty string in the
	// configuration file set to its default.
	LegacyEmpty bool `json:"x-legacy-empty"`

	// LegacyBlank is true for a string that the configuration file Gelato
	// 0.2.0 wrote holds as a key with no value, which means "".
	LegacyBlank bool `json:"x-legacy-blank"`
}

// EnvVar is the name of the setting's environment variable.
func (s Setting) EnvVar() string {
	return EnvPrefix + s.envSuffix()
}

// CompatEnvVar is the deprecated name of the setting's environment variable.
func (s Setting) CompatEnvVar() string {
	return CompatEnvPrefix + s.envSuffix()
}

func (s Setting) envSuffix() string {
	return strings.ToUpper(strings.NewReplacer(".", "_", "-", "_").Replace(s.Key))
}

// Flag is the name of the setting's command line flag, or "" when it has
// none.
func (s Setting) Flag() string {
	if s.Schema.Secret {
		return ""
	}
	return strings.ReplaceAll(s.Key, ".", "-")
}

var (
	durationType = reflect.TypeFor[time.Duration]()

	// schema validates one source of settings, or the settings in effect.
	schema = compileSchema()

	// rootSchema is the schema as data, for its descriptions.
	rootSchema = decodeSchema()

	// settings are the settings in the order of the fields of Config.
	settings = walkSettings(reflect.TypeFor[Config](), rootSchema, "", nil)
)

// Settings returns every setting, in the order of the fields of Config.
func Settings() []Setting {
	return slices.Clone(settings)
}

// Schema returns the configuration schema.
func Schema() *SettingSchema {
	return rootSchema
}

// ValidateYAML checks a configuration file's content, with none of the
// deprecated names, against the schema.
func ValidateYAML(data []byte) error {
	l := newLayer()
	l.readYAML("configuration", data)
	l.check()
	for _, w := range l.warnings {
		l.errs = append(l.errs, errors.New(w))
	}
	return errors.Join(l.errs...)
}

func compileSchema() *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(specifications.ConfigurationSchema))
	if err != nil {
		panic(fmt.Errorf("configuration schema: %w", err))
	}
	c := jsonschema.NewCompiler()
	const url = "configuration.schema.v1.json"
	if err := c.AddResource(url, doc); err != nil {
		panic(fmt.Errorf("configuration schema: %w", err))
	}
	s, err := c.Compile(url)
	if err != nil {
		panic(fmt.Errorf("configuration schema: %w", err))
	}
	return s
}

func decodeSchema() *SettingSchema {
	var s SettingSchema
	d := json.NewDecoder(bytes.NewReader(specifications.ConfigurationSchema))
	d.UseNumber()
	if err := d.Decode(&s); err != nil {
		panic(fmt.Errorf("configuration schema: %w", err))
	}
	return &s
}

// walkSettings lists the settings in struct type t, which s describes. It
// panics when the schema does not describe the fields of t exactly.
func walkSettings(t reflect.Type, s *SettingSchema, prefix string, index []int) []Setting {
	var out []Setting
	var fields int
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		fields++
		name := f.Tag.Get("yaml")
		child, ok := s.Properties[name]
		if !ok {
			panic(fmt.Errorf("configuration schema: no key %q for %s.%s", prefix+name, t.Name(), f.Name))
		}
		at := append(slices.Clone(index), i)
		if f.Type.Kind() == reflect.Struct {
			out = append(out, walkSettings(f.Type, child, prefix+name+".", at)...)
			continue
		}
		out = append(out, Setting{Key: prefix + name, Type: f.Type, Schema: *child, index: at})
	}
	if fields != len(s.Properties) {
		panic(fmt.Errorf("configuration schema: %d keys in %q for the %d fields of %s", len(s.Properties), prefix, fields, t.Name()))
	}
	return out
}

func findSetting(key string) (Setting, bool) {
	i := slices.IndexFunc(settings, func(s Setting) bool { return s.Key == key })
	if i < 0 {
		return Setting{}, false
	}
	return settings[i], true
}

// parseText reads a value from an environment variable or a flag. The value
// is a bool, an int64, a []string, or a string, which also holds a duration.
// With legacy it also reads the deprecated forms, and then returns the
// replacement for the text.
func (s Setting) parseText(text string, legacy bool) (v any, replacement string, err error) {
	switch s.Type.Kind() {
	case reflect.Bool:
		b, err := strconv.ParseBool(text)
		if err != nil {
			return nil, "", fmt.Errorf("want true or false, got %q", text)
		}
		return b, "", nil
	case reflect.Slice:
		if legacy && s.Schema.LegacySeparator != "" && !looksLikeJSON(text) {
			var list []string
			for _, item := range strings.Split(text, s.Schema.LegacySeparator) {
				if strings.TrimSpace(item) != "" {
					list = append(list, item)
				}
			}
			// Only [] empties a list: a blank text is more likely a variable
			// that something forgot to fill in.
			if len(list) > 0 {
				return list, formatText(list), nil
			}
		}
		list, err := parseJSONList(text)
		return list, "", err
	case reflect.Int, reflect.Int64:
		if s.Type == durationType {
			if seconds, ok := s.legacySeconds(text); ok && legacy {
				return seconds, seconds, nil
			}
			return text, "", nil
		}
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, "", fmt.Errorf("want a whole number, got %q", text)
		}
		return n, "", nil
	default:
		if lower := strings.ToLower(text); legacy && s.Schema.LegacyIgnoreCase && lower != text && slices.Contains(s.Schema.Enum, lower) {
			return lower, lower, nil
		}
		return text, "", nil
	}
}

// legacySeconds returns text with its unit when the setting was a number of
// seconds and text is one. 0 needs no unit.
func (s Setting) legacySeconds(text string) (string, bool) {
	n, err := strconv.ParseUint(text, 10, 32)
	if !s.Schema.LegacySeconds || err != nil || n == 0 {
		return "", false
	}
	return strconv.FormatUint(n, 10) + "s", true
}

// looksLikeJSON tells a JSON array, possibly a broken one, from a list with
// separators, whose first item can be an address in brackets.
func looksLikeJSON(text string) bool {
	text = strings.TrimSpace(text)
	if json.Valid([]byte(text)) {
		return true
	}
	rest, ok := strings.CutPrefix(text, "[")
	return ok && strings.HasPrefix(strings.TrimSpace(rest), `"`)
}

// parseJSONList reads a JSON array of strings. It refuses null, as the whole
// value or as an item, so a mistake cannot silently empty the list.
func parseJSONList(text string) ([]string, error) {
	const want = `want a JSON array of strings, such as ["a","b"]`
	var items *[]*string
	if err := json.Unmarshal([]byte(text), &items); err != nil {
		return nil, fmt.Errorf("%s: %w", want, err)
	}
	if items == nil {
		return nil, fmt.Errorf("%s, not null; [] is an empty list", want)
	}
	list := make([]string, len(*items))
	for i, item := range *items {
		if item == nil {
			return nil, fmt.Errorf("%s: item %d is null", want, i)
		}
		list[i] = *item
	}
	return list, nil
}

// formatText writes the value of a setting as its environment variable holds
// it.
func formatText(v any) string {
	list, ok := v.([]string)
	if !ok {
		return fmt.Sprint(v)
	}
	if len(list) == 0 {
		return "[]"
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(list) // strings always encode
	return strings.TrimSpace(b.String())
}

// assign sets the setting's field in c to a value that the schema allows.
func (s Setting) assign(c *Config, v any) error {
	field := reflect.ValueOf(c).Elem().FieldByIndex(s.index)
	if s.Type == durationType {
		d, err := time.ParseDuration(v.(string))
		if err != nil {
			return err
		}
		v = d
	}
	field.Set(reflect.ValueOf(v).Convert(s.Type))
	return nil
}

// explain says what a setting should be, from the schema rule it breaks. It
// does not repeat a value that may hold a password.
func (s Setting) explain(v any, rule jsonschema.ErrorKind) error {
	if _, ok := rule.(*kind.MinLength); ok {
		return errors.New("must not be empty")
	}
	if s.Schema.Secret {
		return errors.New("is not a valid value")
	}
	switch rule.(type) {
	case *kind.Enum:
		return fmt.Errorf("want one of %s, got %q", strings.Join(s.Schema.Enum, ", "), v)
	case *kind.Pattern:
		return s.wantDuration(fmt.Sprint(v))
	default:
		return errors.New(rule.LocalizedString(message.NewPrinter(language.English)))
	}
}

func (s Setting) wantDuration(got string) error {
	return fmt.Errorf("want a duration such as 90s, 5m or 1h30m, got %q", got)
}
