package config

import (
	"io"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// redacted stands in for a value that may hold a password.
const redacted = "<redacted>"

// urlPassword matches what can be the user name and password in a URL. A
// password can hold a slash that should have been encoded.
var urlPassword = regexp.MustCompile(`://[^@]*:[^@]*@`)

// mayHoldPassword tells whether text may hold a URL with a password. The @ of
// a valid URL that names no user, such as http://localhost:23232/@org, is part
// of its path.
func mayHoldPassword(text string) bool {
	if !urlPassword.MatchString(text) {
		return false
	}
	u, err := url.Parse(text)
	if err != nil || u.Host == "" || u.User != nil {
		return true
	}
	// Another URL can follow, as in a list with commas.
	_, rest, _ := strings.Cut(text, "://")
	return urlPassword.MatchString(rest)
}

// Show writes the settings in effect as a configuration file, with the source
// of each one in a comment. It prints the values the server uses, such as an
// absolute path where the source gives a relative one, and hides those that
// may hold a password.
func (c *Config) Show(w io.Writer) error {
	inEffect := reflect.ValueOf(c).Elem()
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

		got := inEffect.FieldByIndex(s.index).Interface()
		if d, ok := got.(time.Duration); ok {
			got = formatDuration(d)
		}
		source := "default"
		v, set := c.set[s.Key]
		if set {
			source = v.source
		}
		if list, ok := got.([]string); ok {
			list = slices.Clone(list)
			for i, item := range list {
				if mayHoldPassword(item) {
					list[i] = redacted
				}
			}
			got = list
		} else if set && s.Schema.Secret || mayHoldPassword(formatText(got)) {
			got = redacted
		}

		key, val := scalar(parts[len(parts)-1]), &yaml.Node{}
		if err := val.Encode(got); err != nil {
			return err
		}
		if val.Kind == yaml.SequenceNode && len(val.Content) > 0 {
			key.LineComment = source
			if s.Key == "http.cors.allowed-origins" && c.addedOrigin {
				val.Content[0].LineComment = "http.public-url"
			}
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

// formatDuration writes d without the zero units that its String method adds,
// as in 10m0s.
func formatDuration(d time.Duration) string {
	text := d.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}

func scalar(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Value: s}
}
