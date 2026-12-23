package config

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/spf13/pflag"
)

// Flags holds the configuration given on the command line.
type Flags struct {
	// File is the configuration file to read, or "" to find it.
	File string

	values map[string]value
}

// Register adds the flag that names the configuration file and a flag for
// each setting that has one.
func (f *Flags) Register(flags *pflag.FlagSet) {
	f.values = map[string]value{}
	flags.StringVarP(&f.File, "config", "c", "", "read the configuration from this file (default "+FileName+" in the data path)")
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
// command line gives, so that a flag left out changes nothing.
type flagValue struct {
	setting Setting
	flags   *Flags
}

func (f *flagValue) Set(text string) error {
	v, _, err := f.setting.parseText(text, false)
	if err != nil {
		return err
	}
	f.flags.values[f.setting.Key] = value{v, "--" + f.setting.Flag()}
	return nil
}

// String returns the default, which is what pflag shows in help.
func (f *flagValue) String() string {
	if f.setting.Key == "" {
		return "" // pflag compares defaults with a zero flagValue
	}
	if v, ok := f.flags.values[f.setting.Key]; ok {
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
