package main

import (
	"bytes"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/wyrd-company/gelato/pkg/config"
)

const configPage = "configuration-reference.md"

// setting is one value Gelato reads from its configuration.
type setting struct {
	key       string // YAML path; "" when the file does not hold it
	env       string // environment variable name without its prefix
	doc       string // one-line description
	typ       reflect.Type
	value     reflect.Value // built-in default
	separator string        // separator between list items in the environment
}

// section is a struct of settings in the configuration file.
type section struct {
	key   string
	doc   string
	items []item // in the order of the struct's fields
}

// item is a setting or a nested section.
type item struct {
	setting *setting
	section *section
}

// configReference is the configuration as the source defines it.
type configReference struct {
	pkg     *goPackage
	top     section    // the Config struct
	envOnly []setting  // settings with no key in the file
	envVars []constant // config.EnvVar constants
	keys    map[string]setting
}

func loadConfigReference(root string) (*configReference, error) {
	pkg, err := loadPackage(root, "pkg/config")
	if err != nil {
		return nil, err
	}
	ref := &configReference{pkg: pkg, keys: map[string]setting{}}

	defaults := reflect.ValueOf(config.DefaultConfig()).Elem()
	top, err := ref.walk(defaults.Type(), defaults, "", "")
	if err != nil {
		return nil, err
	}
	ref.top = top

	envVars, err := pkg.constants("Env")
	if err != nil {
		return nil, err
	}
	envType, err := pkg.typ("EnvVar")
	if err != nil {
		return nil, err
	}
	// Only constants of type EnvVar name variables; EnvPrefix and
	// CompatEnvPrefix are untyped.
	for _, c := range envVars {
		for _, tc := range envType.Consts {
			for _, n := range tc.Names {
				if n == c.name {
					if strings.TrimSpace(c.doc) == "" {
						return nil, fmt.Errorf("pkg/config: constant %s has no doc comment", c.name)
					}
					ref.envVars = append(ref.envVars, c)
				}
			}
		}
	}

	if err := ref.checkNames(); err != nil {
		return nil, err
	}
	return ref, nil
}

// walk reads the settings of struct type t, whose built-in defaults are v.
func (r *configReference) walk(t reflect.Type, v reflect.Value, keyPrefix, envPrefix string) (section, error) {
	var s section
	fields, err := r.pkg.fields(t.Name())
	if err != nil {
		return s, err
	}
	docs := map[string]string{}
	for _, f := range fields {
		docs[f.name] = f.doc
	}

	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		where := t.Name() + "." + f.Name
		yamlKey, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if yamlKey == "" {
			return s, fmt.Errorf("pkg/config: %s has no yaml tag", where)
		}
		doc := describe(f.Name, docs[f.Name])
		if doc == "" {
			return s, fmt.Errorf("pkg/config: %s has no doc comment", where)
		}
		key := ""
		if yamlKey != "-" {
			key = keyPrefix + yamlKey
		}

		if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeOf(time.Time{}) {
			nested, ok := f.Tag.Lookup("envPrefix")
			if !ok || key == "" {
				return s, fmt.Errorf("pkg/config: %s needs a yaml key and an envPrefix tag", where)
			}
			child, err := r.walk(f.Type, v.Field(i), key+".", envPrefix+nested)
			if err != nil {
				return s, err
			}
			child.key = key
			child.doc = doc
			s.items = append(s.items, item{section: &child})
			continue
		}

		env, ok := f.Tag.Lookup("env")
		if !ok || env == "" {
			return s, fmt.Errorf("pkg/config: %s has no env tag", where)
		}
		st := setting{
			key:       key,
			env:       envPrefix + env,
			doc:       doc,
			typ:       f.Type,
			value:     v.Field(i),
			separator: ",",
		}
		if sep, ok := f.Tag.Lookup("envSeparator"); ok {
			st.separator = sep
		}
		if f.Type == reflect.TypeOf(config.JSONList(nil)) {
			st.separator = jsonArraySeparator
		}
		if _, err := typeName(st.typ); err != nil {
			return s, fmt.Errorf("pkg/config: %s: %w", where, err)
		}
		if key == "" {
			r.envOnly = append(r.envOnly, st)
			continue
		}
		r.keys[key] = st
		s.items = append(s.items, item{setting: &st})
	}
	return s, nil
}

// checkNames fails when two settings or variables share an environment
// variable name.
func (r *configReference) checkNames() error {
	seen := map[string]string{}
	claim := func(env, what string) error {
		if other, ok := seen[env]; ok {
			return fmt.Errorf("pkg/config: %s and %s both use the environment variable %s%s", other, what, config.EnvPrefix, env)
		}
		seen[env] = what
		return nil
	}
	for _, key := range sortedKeys(r.keys) {
		if err := claim(r.keys[key].env, key); err != nil {
			return err
		}
	}
	for _, s := range r.envOnly {
		if err := claim(s.env, s.env); err != nil {
			return err
		}
	}
	for _, c := range r.envVars {
		if err := claim(c.value, c.name); err != nil {
			return err
		}
	}
	return nil
}

// link returns a Markdown link to the configuration reference entry for key,
// from another page in the reference.
func (r *configReference) link(key string) (string, error) {
	if _, ok := r.keys[key]; !ok {
		return "", fmt.Errorf("the configuration has no setting %s", key)
	}
	return fmt.Sprintf("[`%s`](%s)", key, configPage), nil
}

func (r *configReference) pages() (map[string][]byte, error) {
	b := page("Configuration reference", "pkg/config")
	b.WriteString("\n")
	b.WriteString(markdown(body(r.pkg.doc.Doc), 2))

	b.WriteString("\n## Environment variables outside the configuration file\n\n")
	b.WriteString("Gelato reads these variables only from the environment.\n\n")
	b.WriteString("| Variable | Description |\n| --- | --- |\n")
	for _, s := range r.envOnly {
		def, err := formatDefault(s.value)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(b, "| %s | %s Default: %s. |\n", envNames(s.env), cell(s.doc), def)
	}
	for _, c := range r.envVars {
		fmt.Fprintf(b, "| %s | %s |\n", envNames(c.value), cell(describe(c.name, c.doc)))
	}

	if err := r.writeSection(b, r.top, 2); err != nil {
		return nil, err
	}
	return map[string][]byte{configPage: b.Bytes()}, nil
}

func (r *configReference) writeSection(b *bytes.Buffer, s section, level int) error {
	if s.key != "" {
		fmt.Fprintf(b, "\n%s `%s`\n\n%s\n", strings.Repeat("#", level), s.key, s.doc)
		level++
	}
	for _, it := range s.items {
		if it.section != nil {
			if err := r.writeSection(b, *it.section, level); err != nil {
				return err
			}
			continue
		}
		st := it.setting
		def, err := formatDefault(st.value)
		if err != nil {
			return err
		}
		typ, _ := typeName(st.typ)
		fmt.Fprintf(b, "\n%s `%s`\n\n%s\n\n", strings.Repeat("#", level), st.key, st.doc)
		fmt.Fprintf(b, "- Type: %s\n", typ)
		fmt.Fprintf(b, "- Default: %s\n", def)
		fmt.Fprintf(b, "- Environment variable: %s\n", envNames(st.env))
		if st.typ.Kind() == reflect.Slice {
			fmt.Fprintf(b, "- In the environment variable, %s\n", separatorText(st.separator))
		}
	}
	return nil
}

func envNames(env string) string {
	return fmt.Sprintf("`%s%s`, or `%s%s` for compatibility", config.EnvPrefix, env, config.CompatEnvPrefix, env)
}

// jsonArraySeparator marks a list whose environment variable is a JSON array.
const jsonArraySeparator = "json"

func separatorText(sep string) string {
	switch sep {
	case jsonArraySeparator:
		return "write the list as a JSON array of strings, such as `[\"https://a.example/k\",\"https://b.example/k\"]`. `[]` is an empty list."
	case ",":
		return "separate the items with commas."
	case "\n":
		return "separate the items with newlines."
	default:
		return fmt.Sprintf("separate the items with %q.", sep)
	}
}

func typeName(t reflect.Type) (string, error) {
	switch {
	case t == reflect.TypeOf(time.Duration(0)):
		return "duration, such as `90s`, `5m` or `1h30m`", nil
	case t.Kind() == reflect.Bool:
		return "boolean", nil
	case t.Kind() == reflect.String:
		return "string", nil
	case t.Kind() == reflect.Int, t.Kind() == reflect.Int64:
		return "integer", nil
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.String:
		return "list of strings", nil
	default:
		return "", fmt.Errorf("unsupported setting type %s", t)
	}
}

func formatDefault(v reflect.Value) (string, error) {
	switch {
	case v.Type() == reflect.TypeOf(time.Duration(0)):
		return "`" + formatDuration(time.Duration(v.Int())) + "`", nil
	case v.Kind() == reflect.Bool:
		return "`" + strconv.FormatBool(v.Bool()) + "`", nil
	case v.Kind() == reflect.String:
		if v.String() == "" {
			return "empty", nil
		}
		return "`" + v.String() + "`", nil
	case v.Kind() == reflect.Int, v.Kind() == reflect.Int64:
		return "`" + strconv.FormatInt(v.Int(), 10) + "`", nil
	case v.Kind() == reflect.Slice:
		if v.Len() == 0 {
			return "empty", nil
		}
		items := make([]string, v.Len())
		for i := range items {
			items[i] = "`" + v.Index(i).String() + "`"
		}
		return strings.Join(items, ", "), nil
	default:
		return "", fmt.Errorf("unsupported default of type %s", v.Type())
	}
}

// formatDuration writes d without zero trailing units: 5m rather than 5m0s.
func formatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
