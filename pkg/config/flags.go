package config

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/pflag"
)

// Flags holds the configuration given on the command line.
type Flags struct {
	// File is the configuration file to read, or "" to find it.
	File string

	// config is the flag that sets File.
	config *pflag.Flag

	given *layer
}

// file returns the configuration file the command line names, and whether it
// names one, which can be the empty string.
func (f *Flags) file() (string, bool) {
	return f.File, f.File != "" || f.config != nil && f.config.Changed
}

// layer returns the settings that the command line gives.
func (f *Flags) layer() *layer {
	l := newLayer()
	if f.given != nil {
		maps.Copy(l.values, f.given.values)
		maps.Copy(l.failed, f.given.failed)
		l.errs = slices.Clone(f.given.errs)
	}
	return l
}

// Register adds the flag that names the configuration file and a flag for
// each setting that has one.
func (f *Flags) Register(flags *pflag.FlagSet) {
	f.given = newLayer()
	flags.StringVarP(&f.File, "config", "c", "", "read the configuration from this file (default "+FileName+" in the data path)")
	f.config = flags.Lookup("config")
	for _, s := range settings {
		name := s.Flag()
		if name == "" {
			continue
		}
		// pflag reads a word in backquotes as the name of the flag's value.
		usage := strings.ReplaceAll(s.Summary(), "`", "")
		flag := flags.VarPF(&flagValue{setting: s, flags: f}, name, "", usage)
		if s.Type.Kind() == reflect.Bool {
			flag.NoOptDefVal = "true"
		}
	}
}

// Summary is the first sentence of the setting's description, without its
// full stop.
func (s Setting) Summary() string {
	text, _, _ := strings.Cut(s.Schema.Description, "\n")
	text, _, _ = strings.Cut(text, ". ")
	return strings.TrimSuffix(text, ".")
}

// flagValue is the flag of one setting. It records only a value that the
// command line gives, so that a flag left out changes nothing. It also
// records a mistake, for Load to report with every other one.
type flagValue struct {
	setting Setting
	flags   *Flags
}

func (f *flagValue) Set(text string) error {
	name := "--" + f.setting.Flag()
	v, _, err := f.setting.parseText(text, false)
	if err != nil {
		f.flags.given.fail(f.setting.Key, name, err)
		return nil
	}
	f.flags.given.values[f.setting.Key] = value{v, name}
	return nil
}

// String returns the default, which is what pflag shows in help.
func (f *flagValue) String() string {
	if f.setting.Key == "" {
		return "" // pflag compares defaults with a zero flagValue
	}
	if v, ok := f.flags.given.values[f.setting.Key]; ok {
		return formatText(v.v)
	}
	return f.setting.DefaultText()
}

func (f *flagValue) Type() string {
	switch {
	case f.setting.Type == durationType:
		return "duration"
	case f.setting.Type.Kind() == reflect.Slice:
		return "json"
	case f.setting.Type.Kind() == reflect.Int64:
		return "int"
	default:
		return f.setting.Type.Kind().String()
	}
}

// DefaultText returns the setting's default as an environment variable or a
// flag would hold it.
func (s Setting) DefaultText() string {
	items, ok := s.Schema.Default.([]any)
	if !ok {
		return fmt.Sprint(s.Schema.Default)
	}
	list := make([]string, len(items))
	for i, item := range items {
		list[i] = fmt.Sprint(item)
	}
	return formatText(list)
}
