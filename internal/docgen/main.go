// Command docgen generates Gelato's reference pages and the published copies
// of its message definitions in docs/user/reference/. It reads the command
// and message definitions in the source, and the configuration schema in
// docs/specifications/ that the server itself reads, so the reference cannot
// describe anything the code does not define.
//
// Run it from the repository root:
//
//	go run ./internal/docgen          # write docs/user/reference/
//	go run ./internal/docgen -check   # fail when docs/user/reference/ differs
//
// docgen owns docs/user/reference/: it writes every file there and removes
// any file it did not generate. It fails, writing nothing, when a public
// command, flag, setting, admin action, event type or message field has no
// description, when two settings share a name, or when a configuration
// example in docs/user/ does not match the schema.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wyrd-company/gelato/pkg/config"
)

// outDir is the folder docgen owns, relative to the repository root.
const outDir = "docs/user/reference"

// product is the wyrd.foo product key every generated page belongs to.
const product = "gelato"

func main() {
	root := flag.String("root", ".", "path of the repository root")
	check := flag.Bool("check", false, "compare the generated files with "+outDir+" instead of writing them")
	flag.Parse()

	if err := run(*root, *check, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "docgen:", err)
		os.Exit(1)
	}
}

func run(root string, check bool, out io.Writer) error {
	generated, err := generate(root)
	if err != nil {
		return err
	}
	dir := filepath.Join(root, filepath.FromSlash(outDir))
	if check {
		problems, err := compare(dir, generated)
		if err != nil {
			return err
		}
		if len(problems) > 0 {
			for _, p := range problems {
				fmt.Fprintln(out, p)
			}
			return fmt.Errorf("%s is out of date with the source (%s); run task docs:generate and commit the result", outDir, files(len(problems)))
		}
		fmt.Fprintf(out, "%s matches the source (%s)\n", outDir, files(len(generated)))
		return nil
	}
	if err := write(dir, generated); err != nil {
		return err
	}
	fmt.Fprintf(out, "wrote %s to %s\n", files(len(generated)), outDir)
	return nil
}

func files(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// generate returns every file docgen owns, keyed by its slash-separated path
// relative to outDir.
func generate(root string) (map[string][]byte, error) {
	clearEnvironment()

	files := map[string][]byte{}
	add := func(more map[string][]byte, err error) error {
		if err != nil {
			return err
		}
		for name, data := range more {
			if _, ok := files[name]; ok {
				return fmt.Errorf("two generators write %s", name)
			}
			files[name] = data
		}
		return nil
	}

	if err := checkExamples(root); err != nil {
		return nil, err
	}

	cfg, err := loadConfigReference()
	if err != nil {
		return nil, err
	}
	if err := add(cfg.pages()); err != nil {
		return nil, err
	}
	if err := add(commandLinePages(cfg)); err != nil {
		return nil, err
	}
	if err := add(messagePages(root, cfg)); err != nil {
		return nil, err
	}
	return files, nil
}

// clearEnvironment removes the variables Gelato reads, so that defaults in
// the reference do not depend on the environment that runs docgen.
func clearEnvironment() {
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, config.EnvPrefix) || strings.HasPrefix(name, config.CompatEnvPrefix) {
			os.Unsetenv(name) //nolint:errcheck
		}
	}
}

// compare lists each file in dir that is missing, differs from what docgen
// generates, or is not generated at all.
func compare(dir string, files map[string][]byte) ([]string, error) {
	existing, err := listFiles(dir)
	if err != nil {
		return nil, err
	}

	var problems []string
	for _, name := range sortedKeys(files) {
		data, ok := existing[name]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("missing: %s/%s", outDir, name))
		case !bytes.Equal(data, files[name]):
			problems = append(problems, fmt.Sprintf("changed: %s/%s: %s", outDir, name, firstDifference(data, files[name])))
		}
	}
	for _, name := range sortedKeys(existing) {
		if _, ok := files[name]; !ok {
			problems = append(problems, fmt.Sprintf("obsolete: %s/%s", outDir, name))
		}
	}
	return problems, nil
}

// firstDifference describes the first line where the committed file differs
// from the generated one.
func firstDifference(committed, generated []byte) string {
	a := strings.Split(string(committed), "\n")
	b := strings.Split(string(generated), "\n")
	for i := 0; i < len(a) || i < len(b); i++ {
		var got, want string
		if i < len(a) {
			got = a[i]
		}
		if i < len(b) {
			want = b[i]
		}
		if got != want || i >= len(a) || i >= len(b) {
			return fmt.Sprintf("line %d is %q, generated %q", i+1, got, want)
		}
	}
	return "files differ"
}

// write replaces the contents of dir with files.
func write(dir string, files map[string][]byte) error {
	existing, err := listFiles(dir)
	if err != nil {
		return err
	}
	for name := range existing {
		if _, ok := files[name]; !ok {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
				return err
			}
		}
	}
	for _, name := range sortedKeys(files) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, files[name], 0o644); err != nil { //nolint:gosec
			return err
		}
	}
	return nil
}

// listFiles reads every regular file under dir, keyed by its slash-separated
// path relative to dir. A missing dir holds no files.
func listFiles(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == dir {
				return filepath.SkipDir
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	return files, err
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// page starts a generated Markdown page with the front matter wyrd.foo
// reads.
func page(title, source string) *bytes.Buffer {
	var b bytes.Buffer
	fmt.Fprintf(&b, "---\n# Generated by internal/docgen from %s. Do not edit: run task docs:generate.\ntitle: %s\nproduct: %s\n---\n", source, title, product)
	return &b
}
