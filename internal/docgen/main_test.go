package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/messages"
)

const repoRoot = "../.."

func TestGenerateCoversEverySetting(t *testing.T) {
	files, err := generate(repoRoot)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	page := string(files[configPage])
	settings := config.Settings()
	if len(settings) < 40 {
		t.Fatalf("only %d settings", len(settings))
	}
	for _, s := range settings {
		for _, want := range []string{"# `" + s.Key + "`\n", "`" + s.EnvVar() + "`", "`" + s.CompatEnvVar() + "`"} {
			if !strings.Contains(page, want) {
				t.Errorf("the configuration reference does not list %q", want)
			}
		}
		if flag := s.Flag(); flag != "" && (!strings.Contains(page, "- Flag: `--"+flag+"`\n") || !strings.Contains(string(files[commandLinePage]), "| `--"+flag+"` |")) {
			t.Errorf("the reference does not list --%s", flag)
		}
	}
}

func TestGenerateWritesEachPageWithFrontMatter(t *testing.T) {
	files, err := generate(repoRoot)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	for _, name := range []string{commandLinePage, sshCommandsPage, configPage, messagesPage} {
		data, ok := files[name]
		if !ok {
			t.Fatalf("no page %s", name)
		}
		if !strings.HasPrefix(string(data), "---\n") || !strings.Contains(string(data), "\nproduct: "+product+"\n---\n") {
			t.Errorf("%s has no wyrd.foo front matter:\n%s", name, data[:min(len(data), 200)])
		}
	}
	for _, name := range []string{goDefinition, tsDefinition} {
		if !strings.Contains(string(files[name]), "DO NOT EDIT") {
			t.Errorf("%s is not marked as generated", name)
		}
	}
}

func TestSSHAvailabilityNamesTheOpenBaoCommands(t *testing.T) {
	cfg, err := loadConfigReference()
	if err != nil {
		t.Fatal(err)
	}
	availability, _, err := sshAvailability(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"user", "user create", "pubkey", "set-username", "jwt", "token"} {
		if !strings.Contains(availability[path], "openbao.enabled") || !strings.Contains(availability[path], "`false`") {
			t.Errorf("%q: availability %q, want it to need openbao.enabled false", path, availability[path])
		}
	}
	for _, path := range []string{"repo", "repo create", "settings", "info"} {
		if a, ok := availability[path]; ok {
			t.Errorf("%q is always available, got %q", path, a)
		}
	}
}

func TestEventFieldsMarkedLeftOutAreMissingFromAnEncodedEvent(t *testing.T) {
	files, err := generate(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	page := string(files[messagesPage])
	_, fields, ok := strings.Cut(page, "### Repository event fields\n")
	if !ok {
		t.Fatal("no repository event fields table")
	}

	// A repository.added event for a plain repository, encoded as Gelato
	// encodes it.
	data, err := messages.Marshal(messages.RepositoryEvent{
		ID: "id", Type: messages.EventRepositoryAdded, Repository: "platform/api", Timestamp: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := messages.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}

	var rows int
	for _, line := range strings.Split(fields, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		key := strings.Trim(strings.Split(line, "|")[1], " `")
		_, present := decoded[key]
		leftOut := strings.Contains(line, "Left out when")
		if present == leftOut {
			t.Errorf("%s: present on the wire %t, but the reference says left out %t", key, present, leftOut)
		}
		rows++
	}
	if rows != len(decoded)+11 {
		t.Fatalf("checked %d rows; the event has %d keys set and 11 left out", rows, len(decoded))
	}
}

func TestCompareReportsMissingChangedAndObsoleteFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "same.md", "same\n")
	writeFile(t, dir, "changed.md", "one\nold\n")
	writeFile(t, dir, "definitions/obsolete.ts", "x\n")

	problems, err := compare(dir, map[string][]byte{
		"same.md":    []byte("same\n"),
		"changed.md": []byte("one\nnew\n"),
		"missing.md": []byte("m\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`changed: docs/user/reference/changed.md: line 2 is "old", generated "new"`,
		"missing: docs/user/reference/missing.md",
		"obsolete: docs/user/reference/definitions/obsolete.ts",
	}
	if strings.Join(problems, "\n") != strings.Join(want, "\n") {
		t.Fatalf("problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(want, "\n"))
	}
}

func TestCompareAcceptsMatchingFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.md", "a\n")
	problems, err := compare(dir, map[string][]byte{"a.md": []byte("a\n")})
	if err != nil || len(problems) != 0 {
		t.Fatalf("problems %v, err %v", problems, err)
	}
}

func TestWriteReplacesTheFolder(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "obsolete.md", "x\n")
	writeFile(t, dir, "kept.md", "old\n")

	if err := write(dir, map[string][]byte{"kept.md": []byte("new\n"), "definitions/new.go": []byte("n\n")}); err != nil {
		t.Fatal(err)
	}
	problems, err := compare(dir, map[string][]byte{"kept.md": []byte("new\n"), "definitions/new.go": []byte("n\n")})
	if err != nil || len(problems) != 0 {
		t.Fatalf("after write: problems %v, err %v", problems, err)
	}
}

func TestGenerationFailsOnAMissingDescription(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "pkg/messages/messages.go", `package messages

// Documented has a doc comment.
type Documented struct {
	// Kept has a doc comment.
	Kept string `+"`json:\"kept\"`"+`

	Bare string `+"`json:\"bare\"`"+`
}
`)
	pkg, err := loadPackage(root, "pkg/messages")
	if err != nil {
		t.Fatal(err)
	}
	_, err = loadMessage(pkg, "Documented")
	if err == nil || !strings.Contains(err.Error(), "Documented.Bare has no doc comment") {
		t.Fatalf("err = %v, want a missing doc comment on Documented.Bare", err)
	}
}

func TestPublicCommandsNeedADescription(t *testing.T) {
	run := func(*cobra.Command, []string) {}
	for name, tree := range map[string]func() *cobra.Command{
		"runnable root": func() *cobra.Command {
			return &cobra.Command{Use: "tool", Run: run}
		},
		"subcommand": func() *cobra.Command {
			root := &cobra.Command{Use: "tool", Short: "A tool"}
			root.AddCommand(&cobra.Command{Use: "sub", Run: run})
			return root
		},
	} {
		if _, err := publicCommands(tree()); err == nil || !strings.Contains(err.Error(), "has no Short description") {
			t.Errorf("%s: err = %v, want a missing description", name, err)
		}
	}

	// A root that only holds commands, like the SSH root, needs none.
	root := &cobra.Command{}
	root.AddCommand(&cobra.Command{Use: "sub", Short: "A command", Run: run})
	if _, err := publicCommands(root); err != nil {
		t.Errorf("non-runnable root: %v", err)
	}
}

func TestCheckNamesRejectsSharedAndReservedNames(t *testing.T) {
	setting := func(key string) config.Setting {
		return config.Setting{Key: key, Schema: config.SettingSchema{Description: "A setting."}}
	}
	for _, tt := range []struct {
		keys []string
		want string
	}{
		{[]string{"server.listen-addr", "server-listen.addr"}, "GELATO_SERVER_LISTEN_ADDR"},
		{[]string{"config"}, "GELATO_CONFIG"},
		{[]string{"config.location"}, "GELATO_CONFIG_LOCATION"},
		{[]string{"help"}, "--help"},
		{[]string{"version"}, "--version"},
	} {
		var settings []config.Setting
		for _, key := range tt.keys {
			settings = append(settings, setting(key))
		}
		if err := checkNames(settings); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: err = %v, want a shared %s", tt.keys, err, tt.want)
		}
	}
	if err := checkNames([]config.Setting{{Key: "bare"}}); err == nil || !strings.Contains(err.Error(), "no description") {
		t.Errorf("err = %v, want a missing description", err)
	}
}

func TestCheckCommandFlagsRejectsAHiddenConfigurationFlag(t *testing.T) {
	tool := func(flag string) *cobra.Command {
		root := &cobra.Command{Use: "tool"}
		root.PersistentFlags().String("name", "", "the name")
		sub := &cobra.Command{Use: "sub", Short: "A command", Run: func(*cobra.Command, []string) {}}
		sub.Flags().String(flag, "", "a flag of its own")
		root.AddCommand(sub)
		return root
	}
	if err := checkCommandFlags(tool("other")); err != nil {
		t.Errorf("err = %v, want none", err)
	}
	if err := checkCommandFlags(tool("name")); err == nil || !strings.Contains(err.Error(), "--name") {
		t.Errorf("err = %v, want a hidden --name", err)
	}
}

func TestCheckExamplesChecksPagesAndFiles(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "docs/user/good.md", "# Page\n\n```yaml\nssh:\n  listen-addr: \":22\"\n```\n\n```bash\nnot: checked\n```\n")
	writeFile(t, root, "docs/user/examples/good.yml", "name: Gelato\n")
	if err := checkExamples(root); err != nil {
		t.Fatalf("err = %v, want none", err)
	}
	writeFile(t, root, "docs/user/bad.md", "# Page\n\n1. Step:\n\n   ```yaml\n   ssh:\n     listen_addr: \":22\"\n   ```\n")
	writeFile(t, root, "docs/user/examples/bad.yml", "colour-scheme: Gelato\n")
	writeFile(t, root, "docs/user/examples/null.yml", "ssh: {enabled: null}\n")
	err := checkExamples(root)
	if err == nil {
		t.Fatal("no error for two invalid examples")
	}
	for _, want := range []string{"bad.md", "ssh.listen_addr", "bad.yml", `unknown key "colour-scheme"`, "null.yml", "ssh.enabled"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
	}
}

func TestDescribeDropsTheGoName(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"ListenAddr", "ListenAddr is the address\non which it listens.\n", "The address on which it listens."},
		{"Enabled", "Enabled turns it on.", "Turns it on."},
		{"TimeFormat", "Time format for the log.", "Time format for the log."},
	} {
		if got := describe(c.name, c.text); got != c.want {
			t.Errorf("describe(%q, %q) = %q, want %q", c.name, c.text, got, c.want)
		}
	}
}

func TestMarkdownKeepsCodeSpansAndLists(t *testing.T) {
	got := markdown("Read `a_b` first:\n\n  1. one\n     more\n  2. two\n\n# Heading\n\nText.\n", 2)
	want := "Read `a_b` first:\n\n1. one more\n2. two\n\n## Heading\n\nText.\n"
	if got != want {
		t.Fatalf("markdown:\n%q\nwant:\n%q", got, want)
	}
}

func writeFile(t *testing.T, dir, name, data string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}
