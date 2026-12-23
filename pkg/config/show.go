package config

import (
	"io"
	"reflect"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// redacted stands in for a value that may hold a password.
const redacted = "<redacted>"

// urlPassword matches the user name and password in a URL.
var urlPassword = regexp.MustCompile(`://[^/@]*:[^/@]*@`)

// Show writes the settings that Load read as a configuration file, with the
// source of each one in a comment. It prints values as their source gives
// them, and hides those that may hold a password.
func (c *Config) Show(w io.Writer) error {
	defaults := reflect.ValueOf(DefaultConfig()).Elem()
	root := &yaml.Node{Kind: yaml.MappingNode}
	sections := map[string]*yaml.Node{"": root}
	for _, s := range settings {
		parent := root
		parts := strings.Split(s.Key, ".")
		for i := range parts[:len(parts)-1] {
			path := strings.Join(parts[:i+1], ".")
			if sections[path] == nil {
				sections[path] = &yaml.Node{Kind: yaml.MappingNode}
				parent.Content = append(parent.Content, scalar(parts[i]), sections[path])
			}
			parent = sections[path]
		}

		var got any
		source := "default"
		if v, ok := c.set[s.Key]; ok {
			got, source = v.v, v.source
			if s.Schema.Secret || urlPassword.MatchString(formatText(got)) {
				got = redacted
			}
		} else {
			got = defaults.FieldByIndex(s.index).Interface()
			if s.Type == durationType {
				got = s.DefaultText()
			}
		}

		key, val := scalar(parts[len(parts)-1]), &yaml.Node{}
		if err := val.Encode(got); err != nil {
			return err
		}
		if val.Kind == yaml.SequenceNode && len(val.Content) > 0 {
			key.LineComment = source
		} else {
			val.LineComment = source
		}
		parent.Content = append(parent.Content, key, val)
	}

	e := yaml.NewEncoder(w)
	e.SetIndent(2)
	if err := e.Encode(root); err != nil {
		return err
	}
	return e.Close()
}

func scalar(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Value: s}
}
