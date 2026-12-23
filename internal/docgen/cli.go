package main

import (
	"bytes"
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/wyrd-company/gelato/cmd/soft/root"
	"github.com/wyrd-company/gelato/pkg/config"
	sshcmd "github.com/wyrd-company/gelato/pkg/ssh/cmd"
)

const (
	commandLinePage = "command-line-reference.md"
	sshCommandsPage = "ssh-command-reference.md"
)

// toggle is a setting that adds or removes SSH commands.
type toggle struct {
	key string
	set func(*config.Config, bool)
}

// sshToggles are the settings RootCommand reads to choose its commands.
var sshToggles = []toggle{
	{"openbao.enabled", func(c *config.Config, v bool) { c.OpenBao.Enabled = v }},
	{"lfs.enabled", func(c *config.Config, v bool) { c.LFS.Enabled = v }},
	{"lfs.ssh-enabled", func(c *config.Config, v bool) { c.LFS.SSHEnabled = v }},
}

func commandLinePages(cfg *configReference) (map[string][]byte, error) {
	files := map[string][]byte{}

	gelato, err := gelatoPage()
	if err != nil {
		return nil, err
	}
	files[commandLinePage] = gelato

	ssh, err := sshPage(cfg)
	if err != nil {
		return nil, err
	}
	files[sshCommandsPage] = ssh
	return files, nil
}

func gelatoPage() ([]byte, error) {
	cmd := root.Command
	// The binary sets its version at startup; any value adds the flag.
	if cmd.Version == "" {
		cmd.Version = "docgen"
	}
	cmd.InitDefaultVersionFlag()
	if err := checkCommandFlags(cmd); err != nil {
		return nil, err
	}

	b := page("Command line reference", "cmd/soft")
	fmt.Fprintf(b, "\nRun the `%s` command on the machine that hosts the server. The [SSH command reference](%s) lists the commands users run over SSH. ", cmd.Name(), sshCommandsPage)
	fmt.Fprintf(b, "Every command accepts `-h` or `--help`, which prints its help. `%s help <command>` prints the help of `<command>`.\n", cmd.Name())

	cmds, err := publicCommands(cmd)
	if err != nil {
		return nil, err
	}
	for _, c := range cmds {
		if err := writeCommand(b, c, c.CommandPath(), ""); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

func sshPage(cfg *configReference) ([]byte, error) {
	availability, tree, err := sshAvailability(cfg)
	if err != nil {
		return nil, err
	}

	_, port, err := net.SplitHostPort(config.DefaultConfig().SSH.ListenAddr)
	if err != nil {
		return nil, err
	}

	b := page("SSH command reference", "pkg/ssh/cmd")
	b.WriteString("\nThe Gelato server runs these commands over SSH:\n\n")
	b.WriteString("```bash\nssh -p <port> <host> <command>\n```\n\n")
	fmt.Fprintf(b, "`<host>` is the Gelato server and `<port>` is its SSH port, `%s` unless %s sets another.\n\n", port, mustLink(cfg, "ssh.listen-addr"))
	b.WriteString("The server runs a command only in a session without a terminal, which `ssh` opens when you give it a command. " +
		"A session with a terminal shows the terminal interface instead. Interactive `ssh` with no command requests a terminal by default, `-t` requests one with a command when standard input is a terminal, and `-tt` forces one even when it is not. " +
		"Without a command or a terminal, as with `ssh -T`, the server prints the list of commands.\n\n")
	b.WriteString("Every command accepts `-h` or `--help`, which prints its help. `help <command>` prints the help of `<command>`.\n")

	cmds, err := publicCommands(tree)
	if err != nil {
		return nil, err
	}
	for _, c := range cmds {
		path := commandPath(c)
		if err := writeCommand(b, c, path, availability[path]); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

func mustLink(cfg *configReference, key string) string {
	link, err := cfg.link(key)
	if err != nil {
		panic(err)
	}
	return link
}

// sshAvailability builds the SSH command tree under every combination of
// sshToggles. It returns, for each public command that some combination
// leaves out, a sentence saying when the command is available, and the tree
// that holds every public command.
func sshAvailability(cfg *configReference) (map[string]string, *cobra.Command, error) {
	for _, t := range sshToggles {
		if _, err := cfg.link(t.key); err != nil {
			return nil, nil, err
		}
	}

	combos := 1 << len(sshToggles)
	present := map[string]uint64{}
	var widest *cobra.Command
	widestCount := -1
	for combo := 0; combo < combos; combo++ {
		c := config.DefaultConfig()
		for i, t := range sshToggles {
			t.set(c, combo&(1<<i) != 0)
		}
		tree := sshcmd.RootCommand(c)
		cmds, err := publicCommands(tree)
		if err != nil {
			return nil, nil, err
		}
		for _, cmd := range cmds {
			present[commandPath(cmd)] |= 1 << combo
		}
		if len(cmds) > widestCount {
			widest, widestCount = tree, len(cmds)
		}
	}

	all := uint64(1)<<combos - 1
	availability := map[string]string{}
	for _, path := range sortedKeys(present) {
		mask := present[path]
		if mask == all {
			continue
		}
		var conditions []string
		required := all
		for i, t := range sshToggles {
			for _, v := range []bool{false, true} {
				var when uint64
				for combo := 0; combo < combos; combo++ {
					if (combo&(1<<i) != 0) == v {
						when |= 1 << combo
					}
				}
				if mask&^when == 0 {
					conditions = append(conditions, fmt.Sprintf("%s is `%t`", mustLink(cfg, t.key), v))
					required &= when
				}
			}
		}
		if required != mask {
			return nil, nil, fmt.Errorf("pkg/ssh/cmd: cannot state when %q is available from %v; extend docgen", path, toggleKeys())
		}
		availability[path] = "Available only when " + strings.Join(conditions, " and ") + "."
	}

	widestCmds, err := publicCommands(widest)
	if err != nil {
		return nil, nil, err
	}
	if len(widestCmds) != len(present) {
		return nil, nil, fmt.Errorf("pkg/ssh/cmd: no configuration enables every public command; extend docgen")
	}
	return availability, widest, nil
}

func toggleKeys() []string {
	keys := make([]string, len(sshToggles))
	for i, t := range sshToggles {
		keys[i] = t.key
	}
	return keys
}

// publicCommands returns the commands under c that a user can see in help,
// depth first in help order. It fails when one has no description.
func publicCommands(c *cobra.Command) ([]*cobra.Command, error) {
	var out []*cobra.Command
	var visit func(*cobra.Command) error
	visit = func(c *cobra.Command) error {
		// The root is listed when it runs something itself, like gelato;
		// the SSH root only holds commands.
		public := c.Runnable()
		if c.HasParent() {
			public = !c.Hidden && c.Deprecated == "" && (c.Runnable() || c.HasAvailableSubCommands())
			if !public {
				return nil
			}
		}
		if public {
			if strings.TrimSpace(c.Short) == "" {
				return fmt.Errorf("command %q has no Short description", c.CommandPath())
			}
			out = append(out, c)
		}
		for _, sub := range c.Commands() {
			if err := visit(sub); err != nil {
				return err
			}
		}
		return nil
	}
	err := visit(c)
	return out, err
}

// commandPath is the command's path below its root: "repo create".
func commandPath(c *cobra.Command) string {
	var names []string
	for ; c.HasParent(); c = c.Parent() {
		names = append([]string{c.Name()}, names...)
	}
	return strings.Join(names, " ")
}

func writeCommand(b *bytes.Buffer, c *cobra.Command, heading, availability string) error {
	short := sentence(c.Short)
	long := strings.TrimSpace(c.Long)
	switch {
	case long == "":
		fmt.Fprintf(b, "\n## `%s`\n\n%s\n", heading, short)
	case strings.HasPrefix(long, strings.TrimSuffix(short, ".")):
		fmt.Fprintf(b, "\n## `%s`\n\n%s\n", heading, long)
	default:
		fmt.Fprintf(b, "\n## `%s`\n\n%s\n\n%s\n", heading, short, long)
	}
	if availability != "" {
		fmt.Fprintf(b, "\n%s\n", availability)
	}

	usage := []string{}
	if c.Runnable() {
		line := usageLine(c)
		if c.HasAvailableLocalFlags() || c.HasAvailableInheritedFlags() {
			line += " [flags]"
		}
		usage = append(usage, line)
	}
	if c.HasAvailableSubCommands() {
		usage = append(usage, usagePrefix(c)+" <command>")
	}
	fmt.Fprintf(b, "\n```text\n%s\n```\n", strings.Join(usage, "\n"))

	if len(c.Aliases) > 0 {
		aliases := make([]string, len(c.Aliases))
		for i, a := range c.Aliases {
			aliases[i] = "`" + a + "`"
		}
		fmt.Fprintf(b, "\nAliases: %s.\n", strings.Join(aliases, ", "))
	}

	if c.Example != "" {
		fmt.Fprintf(b, "\nExample:\n\n```bash\n%s\n```\n", strings.TrimSpace(c.Example))
	}

	if c.HasAvailableSubCommands() {
		b.WriteString("\n| Command | Description |\n| --- | --- |\n")
		for _, sub := range c.Commands() {
			if sub.Hidden || sub.Deprecated != "" || !(sub.Runnable() || sub.HasAvailableSubCommands()) {
				continue
			}
			fmt.Fprintf(b, "| `%s` | %s |\n", sub.Name(), cell(sentence(sub.Short)))
		}
	}

	return writeFlags(b, c)
}

func usagePrefix(c *cobra.Command) string {
	if c.HasParent() && !c.Root().HasParent() && c.Root().Use == "" {
		return commandPath(c)
	}
	return c.CommandPath()
}

func usageLine(c *cobra.Command) string {
	_, args, _ := strings.Cut(c.Use, " ")
	line := usagePrefix(c)
	if args != "" {
		line += " " + args
	}
	return line
}

func writeFlags(b *bytes.Buffer, c *cobra.Command) error {
	var flags []*pflag.Flag
	var err error
	c.NonInheritedFlags().VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Name == "help" {
			return
		}
		if strings.TrimSpace(f.Usage) == "" && err == nil {
			err = fmt.Errorf("flag --%s of %q has no description", f.Name, c.CommandPath())
		}
		flags = append(flags, f)
	})
	if err != nil {
		return err
	}
	if len(flags) == 0 {
		return nil
	}
	sort.SliceStable(flags, func(i, j int) bool { return flags[i].Name < flags[j].Name })

	b.WriteString("\n| Flag | Type | Default | Description |\n| --- | --- | --- | --- |\n")
	for _, f := range flags {
		name := "`--" + f.Name + "`"
		if f.Shorthand != "" {
			name = "`-" + f.Shorthand + "`, " + name
		}
		typ, err := flagType(f)
		if err != nil {
			return fmt.Errorf("flag --%s of %q: %w", f.Name, c.CommandPath(), err)
		}
		desc := sentence(f.Usage)
		for _, s := range config.Settings() {
			// Help leaves out the Markdown of the schema.
			if !c.HasParent() && s.Flag() == f.Name {
				desc = sentence(s.Summary())
			}
		}
		if f.Deprecated != "" {
			desc += " Deprecated: " + sentence(f.Deprecated)
		}
		if c.PersistentFlags().Lookup(f.Name) != nil && c.HasAvailableSubCommands() {
			desc += " Applies to the subcommands too."
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s |\n", name, typ, flagDefault(f), cell(desc))
	}
	return nil
}

func flagType(f *pflag.Flag) (string, error) {
	switch f.Value.Type() {
	case "bool":
		return "boolean", nil
	case "string":
		return "string", nil
	case "int", "int64", "uint", "uint64":
		return "integer", nil
	case "duration":
		return "duration", nil
	case "json":
		return "JSON array of strings", nil
	case "stringSlice":
		return "list of strings, separated by commas", nil
	default:
		return "", fmt.Errorf("unsupported flag type %s", f.Value.Type())
	}
}

func flagDefault(f *pflag.Flag) string {
	switch f.DefValue {
	case "", "[]":
		return "none"
	default:
		return "`" + f.DefValue + "`"
	}
}

// sentence capitalizes text and ends it with a full stop.
func sentence(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return text
	}
	text = capitalize(text)
	if !strings.HasSuffix(text, ".") {
		text += "."
	}
	return text
}
