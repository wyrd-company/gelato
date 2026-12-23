package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

const (
	// FileName is the name of the configuration file in the data path.
	FileName = "config.yml"

	// legacyFileName is the deprecated name of that file.
	legacyFileName = "config.yaml"

	// envConfig names the configuration file to read.
	envConfig = EnvPrefix + "CONFIG"
)

// legacyEnvConfig are the deprecated names of envConfig, highest precedence
// first.
var legacyEnvConfig = []string{EnvPrefix + "CONFIG_LOCATION", CompatEnvPrefix + "CONFIG_LOCATION"}

// value is a setting as one source gives it.
type value struct {
	// v is a bool, an int64, a []string or a string.
	v any

	// source names the file and line, the environment variable or the flag.
	source string
}

// layer is the settings from one source, by key.
type layer struct {
	values   map[string]value
	warnings []string
	errs     []error
}

func (l *layer) warnf(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func (l *layer) fail(key, source string, err error) {
	l.errs = append(l.errs, fmt.Errorf("%s (%s): %w", key, source, err))
}

// Load reads the configuration from the defaults, the configuration file,
// the environment and flags, as the configuration schema describes. It
// returns a warning for each deprecated name it finds. The error names every
// problem.
func Load(flags *Flags) (*Config, []string, error) {
	if flags == nil {
		flags = &Flags{}
	}
	cfg := DefaultConfig()
	if v, ok := flags.values["data-path"]; ok {
		cfg.DataPath = v.v.(string)
	}

	file := cfg.readFile(flags.File)
	layers := append([]*layer{file}, envLayers()...)
	layers = append(layers, &layer{values: flags.values})

	var warnings []string
	var errs []error
	for _, l := range layers {
		l.checkSchema()
		warnings = append(warnings, l.warnings...)
		errs = append(errs, l.errs...)
	}
	if len(errs) > 0 {
		return nil, warnings, errors.Join(errs...)
	}

	if w := file.replacedAdminKeys(layers[1:]); w != "" {
		warnings = append(warnings, w)
	}
	if err := cfg.apply(layers); err != nil {
		return nil, warnings, err
	}
	for _, p := range cfg.validate() {
		source := "default"
		if v, ok := cfg.set[p.key]; ok {
			source = v.source
		}
		errs = append(errs, fmt.Errorf("%s (%s): %w", p.key, source, p.err))
	}
	if len(errs) > 0 {
		return nil, warnings, errors.Join(errs...)
	}
	return cfg, warnings, nil
}

// ParseEnv sets the settings that the environment holds, and validates the
// configuration.
func (c *Config) ParseEnv() error {
	layers := envLayers()
	var errs []error
	for _, l := range layers {
		l.checkSchema()
		errs = append(errs, l.errs...)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := c.apply(layers); err != nil {
		return err
	}
	return c.Validate()
}

// File returns the configuration file that Load read, or "" when there was
// none.
func (c *Config) File() string {
	return c.file
}

// apply sets the settings in layers, the last of which wins.
func (c *Config) apply(layers []*layer) error {
	c.set = map[string]value{}
	for _, l := range layers {
		for key, v := range l.values {
			c.set[key] = v
		}
	}
	for _, s := range settings {
		if v, ok := c.set[s.Key]; ok {
			if err := s.assign(c, v.v); err != nil {
				return fmt.Errorf("%s (%s): %w", s.Key, v.source, err)
			}
		}
	}
	return nil
}

// replacedAdminKeys warns when a deprecated file and a later source both set
// the admin keys, which earlier versions combined.
func (l *layer) replacedAdminKeys(later []*layer) string {
	const key = "initial-admin-keys"
	old, ok := l.values[key]
	if !ok || len(l.warnings) == 0 {
		return ""
	}
	for _, l := range slices.Backward(later) {
		if v, ok := l.values[key]; ok {
			return fmt.Sprintf("%s from %s replaces the list from %s; earlier versions combined them", key, v.source, old.source)
		}
	}
	return ""
}

// readFile reads the configuration file at path, or at the path in the
// environment, or in the data path. Only the last may be missing.
func (c *Config) readFile(path string) *layer {
	l := &layer{values: map[string]value{}}
	source := "--config"
	if path == "" {
		path, source = os.Getenv(envConfig), envConfig
	}
	for _, name := range legacyEnvConfig {
		if v := os.Getenv(name); v != "" {
			l.warnf("%s is deprecated; use %s or --config", name, envConfig)
			if path == "" {
				path, source = v, name
			}
		}
	}

	dataPath := expandHome(c.DataPath)
	c.explicitFile = path != ""
	if !c.explicitFile {
		path, source = filepath.Join(dataPath, FileName), "data-path"
	}
	path, err := filepath.Abs(expandHome(path))
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s: %w", source, err))
		return l
	}

	data, err := os.ReadFile(path)
	if !c.explicitFile {
		legacy := filepath.Join(filepath.Dir(path), legacyFileName)
		legacyData, legacyErr := os.ReadFile(legacy)
		missing := errors.Is(err, fs.ErrNotExist)
		switch {
		case missing && errors.Is(legacyErr, fs.ErrNotExist):
			return l
		case missing:
			l.warnf("%s is deprecated; rename it to %s and update its keys", legacy, FileName)
			path, data, err = legacy, legacyData, legacyErr
		case legacyErr == nil:
			l.warnf("%s is not read, because %s exists; delete it", legacy, path)
		}
	}
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s: read the configuration file: %w", source, err))
		return l
	}
	c.file = path
	l.readYAML(path, data)

	if v, ok := l.values["data-path"]; ok {
		if p := expandHome(v.v.(string)); p != "" && !filepath.IsAbs(p) {
			v.v = filepath.Join(filepath.Dir(path), p)
			l.values["data-path"] = v
		}
	}
	return l
}

// readYAML reads settings from the content of a configuration file.
func (l *layer) readYAML(path string, data []byte) {
	d := yaml.NewDecoder(strings.NewReader(string(data)))
	var doc yaml.Node
	if err := d.Decode(&doc); err != nil {
		if !errors.Is(err, io.EOF) {
			l.errs = append(l.errs, fmt.Errorf("%s: %w", path, err))
		}
		return
	}
	if err := d.Decode(&yaml.Node{}); !errors.Is(err, io.EOF) {
		l.errs = append(l.errs, fmt.Errorf("%s: want one YAML document", path))
		return
	}
	l.readMapping(path, doc.Content[0], rootSchema, "", "")
}

// readMapping reads the settings in node, which schema s describes. prefix
// is the path of node in the schema, and written is its path as the file
// spells it.
func (l *layer) readMapping(path string, node *yaml.Node, s *SettingSchema, prefix, written string) {
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node.Tag == "!!null" {
		return
	}
	at := func(n *yaml.Node) string { return fmt.Sprintf("%s:%d", path, n.Line) }
	if node.Kind != yaml.MappingNode {
		l.errs = append(l.errs, fmt.Errorf("%s: want keys and values in %q", at(node), strings.TrimSuffix(prefix, ".")))
		return
	}

	seen := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i], node.Content[i+1]
		name := strings.ReplaceAll(k.Value, "_", "-")
		child, ok := s.Properties[name]
		if !ok {
			l.errs = append(l.errs, fmt.Errorf("%s: unknown key %q", at(k), written+k.Value))
			continue
		}
		key := prefix + name
		if seen[name] {
			l.errs = append(l.errs, fmt.Errorf("%s: %s is set twice", at(k), key))
			continue
		}
		seen[name] = true
		if name != k.Value {
			l.warnf("%s: %s is deprecated; use %s", at(k), written+k.Value, key)
		}
		if child.Properties != nil {
			l.readMapping(path, v, child, key+".", written+k.Value+".")
			continue
		}
		setting, _ := findSetting(key)
		if v.Kind == yaml.AliasNode {
			v = v.Alias
		}
		if v.Tag == "!!null" {
			continue
		}
		got, replacement, err := setting.parseNode(v)
		if err != nil {
			l.fail(key, at(v), err)
			continue
		}
		if replacement != "" {
			l.warnf("%s: a number of seconds in %s is deprecated; use %s", at(v), key, replacement)
		}
		l.values[key] = value{got, at(v)}
	}
}

// parseNode reads a value from a configuration file, as parseText does from
// text.
func (s Setting) parseNode(node *yaml.Node) (v any, replacement string, err error) {
	if s.Type.Kind() == reflect.Slice {
		list := []string{}
		if node.Kind != yaml.SequenceNode {
			return nil, "", errors.New("want a list of strings")
		}
		for i, item := range node.Content {
			if item.Kind == yaml.AliasNode {
				item = item.Alias
			}
			if item.Kind != yaml.ScalarNode || item.Tag == "!!null" {
				return nil, "", fmt.Errorf("want a list of strings: item %d is not a string", i)
			}
			list = append(list, item.Value)
		}
		return list, "", nil
	}
	if node.Kind != yaml.ScalarNode {
		return nil, "", errors.New("want a single value")
	}
	if s.Type.Kind() == reflect.Bool {
		// YAML also writes a boolean as yes, no, on or off.
		var b bool
		if err := node.Decode(&b); err != nil {
			return nil, "", fmt.Errorf("want true or false, got %q", node.Value)
		}
		return b, "", nil
	}
	return s.parseText(node.Value, true)
}

// envLayers reads the settings in the environment: the deprecated variables,
// then the GELATO_ variables.
func envLayers() []*layer {
	compat := &layer{values: map[string]value{}}
	current := &layer{values: map[string]value{}}
	for _, s := range settings {
		// An empty deprecated variable counts as not set, as it always has.
		if text := os.Getenv(s.CompatEnvVar()); text != "" {
			compat.warnf("%s is deprecated; use %s", s.CompatEnvVar(), s.EnvVar())
			compat.readText(s, s.CompatEnvVar(), text)
		}
		if text, ok := os.LookupEnv(s.EnvVar()); ok {
			current.readText(s, s.EnvVar(), text)
		}
	}
	return []*layer{compat, current}
}

func (l *layer) readText(s Setting, name, text string) {
	v, replacement, err := s.parseText(text, true)
	if err != nil {
		l.fail(s.Key, name, err)
		return
	}
	if replacement != "" {
		l.warnf("%s=%q is a deprecated way to write %s; use %s", name, text, s.Key, replacement)
	}
	l.values[s.Key] = value{v, name}
}

// checkSchema adds an error for each value that the schema does not allow.
func (l *layer) checkSchema() {
	doc := map[string]any{}
	for key, v := range l.values {
		at := doc
		parts := strings.Split(key, ".")
		for _, p := range parts[:len(parts)-1] {
			next, ok := at[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				at[p] = next
			}
			at = next
		}
		got := v.v
		if list, ok := got.([]string); ok {
			items := make([]any, len(list))
			for i, item := range list {
				items[i] = item
			}
			got = items
		}
		at[parts[len(parts)-1]] = got
	}

	var invalid *jsonschema.ValidationError
	if err := schema.Validate(doc); errors.As(err, &invalid) {
		l.addInvalid(invalid)
	}
}

func (l *layer) addInvalid(e *jsonschema.ValidationError) {
	for _, cause := range e.Causes {
		l.addInvalid(cause)
	}
	if len(e.Causes) > 0 {
		return
	}
	key := strings.Join(e.InstanceLocation, ".")
	s, _ := findSetting(key)
	v := l.values[key]
	l.fail(key, v.source, s.explain(v.v, e.ErrorKind))
}
