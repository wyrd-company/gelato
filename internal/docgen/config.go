package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/wyrd-company/gelato/docs/specifications"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/parser"
)

const (
	configPage = "configuration-reference.md"

	// configDefinition is the published copy of the configuration schema.
	configDefinition = "definitions/configuration.schema.v1.json"
)

// configReference is the configuration as its schema defines it.
type configReference struct {
	schema   *config.SettingSchema
	settings map[string]config.Setting
}

func loadConfigReference() (*configReference, error) {
	r := &configReference{schema: config.Schema(), settings: map[string]config.Setting{}}
	for _, s := range config.Settings() {
		r.settings[s.Key] = s
	}
	return r, checkNames(config.Settings())
}

// reservedNames are the environment variables and flags that Gelato gives
// another meaning, so no setting may take them.
var reservedNames = []string{
	config.EnvPrefix + "CONFIG", config.EnvPrefix + "CONFIG_LOCATION",
	"--config", "--help", "--version",
}

// checkNames fails when two settings share an environment variable or a
// flag, when a setting takes a reserved name, or when one has no
// description.
func checkNames(settings []config.Setting) error {
	seen := map[string]string{}
	for _, name := range reservedNames {
		seen[name] = "Gelato"
	}
	for _, s := range settings {
		if s.Schema.Description == "" {
			return fmt.Errorf("configuration schema: %s has no description", s.Key)
		}
		names := []string{s.EnvVar()}
		if flag := s.Flag(); flag != "" {
			names = append(names, "--"+flag)
		}
		for _, name := range names {
			if other, ok := seen[name]; ok {
				return fmt.Errorf("configuration schema: %s and %s both use the name %s", other, s.Key, name)
			}
			seen[name] = s.Key
		}
	}
	return nil
}

// checkCommandFlags fails when a command under root has a flag of its own
// that hides a flag the root gives every command.
func checkCommandFlags(root *cobra.Command) error {
	cmds, err := publicCommands(root)
	if err != nil {
		return err
	}
	for _, c := range cmds {
		if c == root {
			continue
		}
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			if g := root.PersistentFlags().Lookup(f.Name); g != nil && g != f && err == nil {
				err = fmt.Errorf("flag --%s of %q hides the configuration flag", f.Name, c.CommandPath())
			}
		})
	}
	return err
}

// link returns a Markdown link to the configuration reference entry for key,
// from another page in the reference.
func (r *configReference) link(key string) (string, error) {
	if _, ok := r.settings[key]; !ok {
		return "", fmt.Errorf("the configuration has no setting %s", key)
	}
	return fmt.Sprintf("[`%s`](%s)", key, configPage), nil
}

func (r *configReference) pages() (map[string][]byte, error) {
	b := page("Configuration reference", "docs/specifications/configuration.schema.v1.json")
	fmt.Fprintf(b, "\n%s\n", r.schema.Description)
	fmt.Fprintf(b, "\n## Schema\n\nThe [JSON Schema of the configuration file](%s) lets an editor complete and check the file.\n", configDefinition)

	sections := map[string]bool{}
	for _, s := range config.Settings() {
		parts := strings.Split(s.Key, ".")
		schema := r.schema
		for i, name := range parts[:len(parts)-1] {
			schema = schema.Properties[name]
			path := strings.Join(parts[:i+1], ".")
			if sections[path] {
				continue
			}
			sections[path] = true
			if schema.Description == "" {
				return nil, fmt.Errorf("configuration schema: %s has no description", path)
			}
			fmt.Fprintf(b, "\n%s `%s`\n\n%s\n", heading(i+2), path, schema.Description)
		}
		writeSetting(b, s, len(parts)+1)
	}
	return map[string][]byte{
		configPage:       b.Bytes(),
		configDefinition: specifications.ConfigurationSchema,
	}, nil
}

// heading returns the marker of a heading. Markdown has six levels.
func heading(level int) string {
	return strings.Repeat("#", min(level, 6))
}

func writeSetting(b *bytes.Buffer, s config.Setting, level int) {
	fmt.Fprintf(b, "\n%s `%s`\n\n%s\n\n", heading(level), s.Key, s.Schema.Description)
	fmt.Fprintf(b, "- Type: %s\n", typeName(s))
	if len(s.Schema.Enum) > 0 {
		fmt.Fprintf(b, "- Accepted values: `%s`\n", strings.Join(s.Schema.Enum, "`, `"))
	}
	fmt.Fprintf(b, "- Default: %s\n", defaultText(s))
	fmt.Fprintf(b, "- Environment variable: `%s`. Deprecated: `%s`.\n", s.EnvVar(), s.CompatEnvVar())
	if flag := s.Flag(); flag != "" {
		fmt.Fprintf(b, "- Flag: `--%s`\n", flag)
	} else {
		b.WriteString("- Flag: none, because the setting can hold a password\n")
	}
	if sep := s.Schema.LegacySeparator; sep != "" {
		fmt.Fprintf(b, "- Deprecated form in the environment variables: items separated by %s\n", map[string]string{",": "commas", "\n": "newlines"}[sep])
	}
	if s.Schema.LegacyIgnoreCase {
		b.WriteString("- Deprecated form: an accepted value with upper-case letters\n")
	}
	if s.Schema.LegacyEmpty {
		b.WriteString("- Deprecated form in the configuration file: an empty string, which means the default\n")
	}
	if s.Schema.LegacyBlank {
		b.WriteString("- Deprecated form in the configuration file: a key with no value, which means the empty string\n")
	}
	if s.Schema.LegacySeconds {
		b.WriteString("- Deprecated form: a whole number of seconds, such as `90`\n")
	}
}

func typeName(s config.Setting) string {
	switch {
	case s.Type == reflect.TypeFor[time.Duration]():
		return "duration, such as `90s`, `5m` or `1h30m`"
	case s.Type.Kind() == reflect.Bool:
		return "boolean"
	case s.Type.Kind() == reflect.Slice:
		return "list of strings"
	case s.Type.Kind() == reflect.String:
		return "string"
	default:
		return "integer"
	}
}

func defaultText(s config.Setting) string {
	switch text := s.DefaultText(); text {
	case "", "[]":
		return "empty"
	default:
		return "`" + text + "`"
	}
}

// checkExamples checks each configuration example in the user documentation
// against the schema: every file in docs/user/examples/, and every yaml code
// block of a page.
func checkExamples(root string) error {
	var errs []error
	check := func(name string, data []byte) {
		if err := config.ValidateYAML(data); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	dir := filepath.Join(root, "docs", "user")
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		switch {
		case filepath.Dir(path) == filepath.Join(dir, "examples"):
			check(path, data)
		case filepath.Ext(path) == ".md":
			for _, block := range yamlBlocks(data) {
				check(path, block)
			}
		}
		return nil
	})
	return errors.Join(append(errs, err)...)
}

// yamlBlocks returns the content of each yaml code block in a page.
func yamlBlocks(page []byte) [][]byte {
	var blocks [][]byte
	_ = ast.Walk(parser.New().Parse(page), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if c, ok := n.(*ast.CodeBlock); ok && entering {
			if lang, _ := c.Language(page); lang == "yaml" || lang == "yml" {
				blocks = append(blocks, c.Value.Bytes(page))
			}
		}
		return ast.WalkContinue, nil
	})
	return blocks
}
