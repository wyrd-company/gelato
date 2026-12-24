package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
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

	// envNoColor turns colour off, whatever any other source says, when it
	// is set, also to nothing.
	envNoColor = "NO_COLOR"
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

	// failed holds the keys the source sets, or may set, to a value that
	// cannot be used.
	failed map[string]bool
}

func newLayer() *layer {
	return &layer{values: map[string]value{}, failed: map[string]bool{}}
}

func (l *layer) warnf(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func (l *layer) fail(key, source string, err error) {
	l.errs = append(l.errs, fmt.Errorf("%s (%s): %w", key, source, err))
	l.failed[key] = true
}

// failSection records an error that hides the settings whose keys start with
// prefix.
func (l *layer) failSection(prefix string, err error) {
	l.errs = append(l.errs, err)
	l.hide(prefix)
}

// hide marks the settings whose keys start with prefix as failed, so that
// nothing is concluded from their values.
func (l *layer) hide(prefix string) {
	for _, s := range settings {
		if strings.HasPrefix(s.Key, prefix) {
			l.failed[s.Key] = true
		}
	}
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
	fromFlags := flags.layer()
	if v, ok := fromFlags.values["data-path"]; ok && v.v != "" {
		cfg.DataPath = v.v.(string)
	}

	file := cfg.readFile(flags)
	layers := append([]*layer{file}, envLayers()...)
	layers = append(layers, fromFlags, noColorLayer())
	err := cfg.load(layers)

	var warnings []string
	for _, l := range layers {
		warnings = append(warnings, l.warnings...)
	}
	if err != nil {
		return nil, warnings, err
	}
	if w := file.replacedAdminKeys(layers[1:]); w != "" {
		warnings = append(warnings, w)
	}
	return cfg, warnings, nil
}

// load checks each of layers, combines them, and checks the result. The error
// names every problem that the values without one of their own can show.
func (c *Config) load(layers []*layer) error {
	var errs []error
	for _, l := range layers {
		l.check()
		errs = append(errs, l.errs...)
	}
	unknown, err := c.apply(layers)
	if err != nil {
		errs = append(errs, err)
	}
	for _, p := range c.validate() {
		if unknown[p.key] || slices.ContainsFunc(p.needs, func(key string) bool { return unknown[key] }) {
			continue
		}
		source := "default"
		if v, ok := c.set[p.key]; ok {
			source = v.source
		}
		errs = append(errs, fmt.Errorf("%s (%s): %w", p.key, source, p.err))
	}
	return errors.Join(errs...)
}

// ParseEnv sets the settings that the environment holds, and validates the
// configuration.
func (c *Config) ParseEnv() error {
	return c.load(append(envLayers(), noColorLayer()))
}

// File returns the configuration file that Load read, or "" when there was
// none.
func (c *Config) File() string {
	return c.file
}

// apply sets the settings in layers, the last of which wins. A layer that sets
// a key of nats.creds replaces all of it, so that no source of credentials is
// put together from two layers. It returns the keys whose value is unknown,
// because the last layer that sets them failed.
func (c *Config) apply(layers []*layer) (map[string]bool, error) {
	c.set = map[string]value{}
	unknown := map[string]bool{}
	for _, l := range layers {
		if l.setsCreds() {
			maps.DeleteFunc(c.set, func(key string, _ value) bool { return strings.HasPrefix(key, credsPrefix) })
		}
		for key := range l.failed {
			unknown[key] = true
		}
		for key, v := range l.values {
			c.set[key] = v
			delete(unknown, key)
		}
	}
	for _, s := range settings {
		if v, ok := c.set[s.Key]; ok {
			if err := s.assign(c, v.v); err != nil {
				return unknown, fmt.Errorf("%s (%s): %w", s.Key, v.source, err)
			}
		}
	}
	return unknown, nil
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

// readFile reads the configuration file that the flag names, or the
// environment, or the one in the data path. Only the last may be missing.
func (c *Config) readFile(flags *Flags) *layer {
	l := newLayer()
	path, named := flags.file()
	source := "--config"
	if !named {
		path, named = os.LookupEnv(envConfig)
		source = envConfig
	}
	for _, name := range legacyEnvConfig {
		if v := os.Getenv(name); v != "" {
			l.warnf("%s is deprecated; use %s or --config", name, envConfig)
			if !named {
				path, source, named = v, name, true
			}
		}
	}

	if named && path == "" {
		l.failSection("", fmt.Errorf("%s: want the path of the configuration file, got an empty value", source))
		return l
	}
	if !named {
		dataPath, err := expandHome(c.DataPath)
		if err != nil {
			// validate reports the data path, with its source.
			l.hide("")
			return l
		}
		path, source = filepath.Join(dataPath, FileName), "data-path"
	}
	path, err := expandHome(path)
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		l.failSection("", fmt.Errorf("%s: %w", source, err))
		return l
	}

	data, err := os.ReadFile(path)
	if !named {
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
		l.failSection("", fmt.Errorf("%s: read the configuration file: %w", source, err))
		return l
	}
	c.file = path
	l.readYAML(path, data)

	if v, ok := l.values["data-path"]; ok {
		// validate reports a home directory that is not known.
		if p, err := expandHome(v.v.(string)); err == nil && p != "" && !filepath.IsAbs(p) {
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
			l.failSection("", fmt.Errorf("%s: %w", path, err))
		}
		return
	}
	if err := d.Decode(&yaml.Node{}); !errors.Is(err, io.EOF) {
		l.failSection("", fmt.Errorf("%s: want one YAML document", path))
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
	at := func(n *yaml.Node) string { return fmt.Sprintf("%s:%d", path, n.Line) }
	if node.ShortTag() == "!!null" {
		// A file whose settings are all commented out holds nothing.
		if prefix != "" || node.Value != "" {
			l.failSection(prefix, fmt.Errorf("%s: %q: %w", at(node), strings.TrimSuffix(prefix, "."), errNoValue))
		}
		return
	}
	if node.Kind != yaml.MappingNode {
		l.failSection(prefix, fmt.Errorf("%s: want keys and values in %q", at(node), strings.TrimSuffix(prefix, ".")))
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
			section := key
			if child.Properties != nil {
				section += "."
			}
			l.failSection(section, fmt.Errorf("%s: %s is set twice", at(k), key))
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
		got, replacement, err := setting.parseNode(v)
		if err != nil {
			l.fail(key, at(v), err)
			continue
		}
		if replacement != "" {
			old := strconv.Quote(v.Value)
			switch {
			case v.ShortTag() == "!!null":
				old = "no value"
			case setting.Type == durationType:
				old = "a number of seconds"
			}
			l.warnf("%s: %s in %s is deprecated; use %s", at(v), old, key, replacement)
		}
		l.values[key] = value{got, at(v)}
	}
}

var errNoValue = errors.New("has no value; give it one, or remove the key")

// parseNode reads a value from a configuration file, as parseText does from
// text. The value has the YAML type that the schema gives the setting, except
// in the deprecated forms.
func (s Setting) parseNode(node *yaml.Node) (v any, replacement string, err error) {
	if node.ShortTag() == "!!null" {
		if s.Schema.LegacyBlank && node.Value == "" {
			return "", `""`, nil
		}
		return nil, "", errNoValue
	}
	if s.Type.Kind() == reflect.Slice {
		if node.Kind != yaml.SequenceNode {
			return nil, "", errors.New("want a list of strings")
		}
		list := make([]string, len(node.Content))
		for i, item := range node.Content {
			if item.Kind == yaml.AliasNode {
				item = item.Alias
			}
			if list[i], err = s.stringNode(item); err != nil {
				return nil, "", fmt.Errorf("want a list of strings: item %d: %w", i, err)
			}
		}
		return list, "", nil
	}
	if node.Kind != yaml.ScalarNode {
		return nil, "", errors.New("want a single value")
	}

	switch tag := node.ShortTag(); s.Type.Kind() {
	case reflect.Bool:
		// Decode also reads yes, no, on and off, which are strings to the
		// schema.
		var b bool
		if err := node.Decode(&b); err != nil {
			return nil, "", fmt.Errorf("want true or false, got %q", node.Value)
		}
		if tag != "!!bool" {
			replacement = strconv.FormatBool(b)
		}
		return b, replacement, nil
	case reflect.Int, reflect.Int64:
		if s.Type == durationType {
			return s.durationNode(node)
		}
		var n int64
		if tag != "!!int" && tag != "!!float" || node.Decode(&n) != nil {
			return nil, "", fmt.Errorf("want a whole number, got %q", node.Value)
		}
		// Decode drops a fraction.
		var f float64
		if tag == "!!float" && (node.Decode(&f) != nil || f != math.Trunc(f)) {
			return nil, "", fmt.Errorf("want a whole number, got %q", node.Value)
		}
		return n, "", nil
	default:
		text, err := s.stringNode(node)
		if err != nil {
			return nil, "", err
		}
		if text == "" && s.Schema.LegacyEmpty {
			return s.DefaultText(), s.DefaultText(), nil
		}
		return s.parseText(text, true)
	}
}

// durationNode reads a duration: a string with units, the number 0, or the
// deprecated number of seconds.
func (s Setting) durationNode(node *yaml.Node) (v any, replacement string, err error) {
	switch node.ShortTag() {
	case "!!str":
		return node.Value, "", nil
	case "!!int":
	default:
		return nil, "", s.wantDuration(node.Value)
	}
	var n uint32
	if err := node.Decode(&n); err != nil || n > 0 && !s.Schema.LegacySeconds {
		return nil, "", s.wantDuration(node.Value)
	}
	if n == 0 {
		return "0", "", nil
	}
	seconds := strconv.FormatUint(uint64(n), 10) + "s"
	return seconds, seconds, nil
}

// stringNode reads a string. YAML reads a word such as 123 or true as another
// type unless it is in quotes. A date is a string, as it is to the schema.
func (s Setting) stringNode(node *yaml.Node) (string, error) {
	switch tag := node.ShortTag(); {
	case node.Kind != yaml.ScalarNode, tag == "!!null":
		return "", errors.New("want a string")
	case tag == "!!str", tag == "!!timestamp":
		return node.Value, nil
	case s.Schema.Secret:
		return "", errors.New("want a string; put the value in quotes")
	default:
		return "", fmt.Errorf("want a string; put %s in quotes", node.Value)
	}
}

// envLayers reads the settings in the environment: the deprecated variables,
// then the GELATO_ variables.
func envLayers() []*layer {
	compat, current := newLayer(), newLayer()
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

// noColorLayer holds the effect of NO_COLOR, which no other source can undo.
func noColorLayer() *layer {
	l := newLayer()
	if _, ok := os.LookupEnv(envNoColor); ok {
		l.values["no-color"] = value{true, envNoColor}
	}
	return l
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

const (
	credsPrefix      = "nats.creds."
	credsVaultPrefix = credsPrefix + "vault."
)

func (l *layer) setsCreds() bool {
	for key := range l.values {
		if strings.HasPrefix(key, credsPrefix) {
			return true
		}
	}
	return false
}

// checkCreds adds an error when the layer names two sources of NATS
// credentials, or half of one. The layer that hands a hook its settings holds
// every key, so an empty address there means that nothing under it is set.
func (l *layer) checkCreds() {
	set := func(key string) bool {
		v, ok := l.values[key]
		return ok && v.v != ""
	}
	_, hasAddress := l.values[credsVaultPrefix+"address"]
	complete := set(credsVaultPrefix+"address") && set(credsVaultPrefix+"path")
	for _, s := range settings {
		v := l.values[s.Key]
		if !strings.HasPrefix(s.Key, credsVaultPrefix) || !set(s.Key) || hasAddress && v.v == s.DefaultText() {
			continue
		}
		if set(credsPrefix + "file") {
			l.fail(s.Key, v.source, errors.New("cannot be set together with nats.creds.file"))
			return
		}
		if !complete {
			l.fail(s.Key, v.source, errors.New("needs nats.creds.vault.address and nats.creds.vault.path from the same source"))
			return
		}
	}
}

// check adds an error for each value that its setting cannot have, whatever
// the other settings are, and drops the values that failed.
func (l *layer) check() {
	l.checkSchema()
	l.checkCreds()
	for _, s := range settings {
		v, ok := l.values[s.Key]
		if !ok || l.failed[s.Key] {
			continue
		}
		for _, err := range s.checkFormat(v.v, l.values) {
			l.fail(s.Key, v.source, err)
		}
	}
	for key := range l.failed {
		delete(l.values, key)
	}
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
