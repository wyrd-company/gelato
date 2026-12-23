package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/messages"
)

const (
	messagesPage = "nats-message-reference.md"

	messagesDir    = "pkg/messages"
	messagesSource = "pkg/messages/messages.go"
	tsPackageDir   = "packages/gelato-messages"
	tsSource       = "packages/gelato-messages/src/index.ts"

	goDefinition = "definitions/messages.go"
	tsDefinition = "definitions/gelato-messages.ts"
)

// message is a struct type in the messages package and how it is encoded.
type message struct {
	name     string
	doc      string
	result   string // the doc comment after its synopsis
	encoding string // "MessagePack" or "JSON"
	fields   []messageField
}

type messageField struct {
	key       string
	goType    string
	typ       string // the type on the wire
	doc       string
	omitEmpty bool // the encoder leaves the field out when it is empty
}

func messagePages(root string, cfg *configReference) (map[string][]byte, error) {
	pkg, err := loadPackage(root, messagesDir)
	if err != nil {
		return nil, err
	}

	actions, err := pkg.constants("Action")
	if err != nil {
		return nil, err
	}
	events, err := pkg.constants("Event")
	if err != nil {
		return nil, err
	}
	for _, c := range append(append([]constant{}, actions...), events...) {
		if strings.TrimSpace(c.doc) == "" {
			return nil, fmt.Errorf("%s: constant %s has no doc comment", messagesDir, c.name)
		}
	}

	load := func(name string) (*message, error) { return loadMessage(pkg, name) }
	envelope, err := load("AdminEnvelope")
	if err != nil {
		return nil, err
	}
	signature, err := load("SSHSignature")
	if err != nil {
		return nil, err
	}
	response, err := load("AdminResponse")
	if err != nil {
		return nil, err
	}
	event, err := load("RepositoryEvent")
	if err != nil {
		return nil, err
	}

	// Each action has a request type named after it: ActionRepoCreate is
	// sent as a RepoCreateRequest.
	requests := map[string]*message{}
	for _, a := range actions {
		name := strings.TrimPrefix(a.name, "Action") + "Request"
		req, err := load(name)
		if err != nil {
			return nil, fmt.Errorf("%s: action %s needs a request type %s: %w", messagesDir, a.name, name, err)
		}
		if strings.TrimSpace(req.result) == "" {
			return nil, fmt.Errorf("%s: %s needs a second paragraph that says what the result holds", messagesDir, name)
		}
		requests[a.name] = req
	}
	for _, t := range pkg.doc.Types {
		if strings.HasSuffix(t.Name, "Request") && !isRequestOf(t.Name, actions) {
			return nil, fmt.Errorf("%s: request type %s has no action constant", messagesDir, t.Name)
		}
	}

	defaults := config.DefaultConfig().NATS
	prefix := defaults.SubjectPrefix
	prefixSetting, err := cfg.link("nats.subject-prefix")
	if err != nil {
		return nil, err
	}
	queueSetting, err := cfg.link("nats.admin-queue")
	if err != nil {
		return nil, err
	}

	b := page("NATS message reference", messagesDir)
	b.WriteString("\n")
	b.WriteString(markdown(body(pkg.doc.Doc), 2))
	fmt.Fprintf(b, "\nEvery message carries the NATS header `%s: %s`. The examples below use the default subject prefix `%s`, which the setting %s changes.\n",
		messages.HeaderContentType, messages.MediaTypeMessagePack, prefix, prefixSetting)

	// Subjects, built by the functions Gelato uses.
	b.WriteString("\n## Subjects\n\n")
	b.WriteString("| Messages | Subject | Example |\n| --- | --- | --- |\n")
	fmt.Fprintf(b, "| Admin command | `%s` | `%s` |\n",
		pattern(messages.AdminSubject("PREFIX", "ACTION")),
		messages.AdminSubject(prefix, actions[0].value))
	fmt.Fprintf(b, "| Admin commands Gelato receives, in the queue group set by %s (default `%s`) | `%s` | `%s` |\n",
		queueSetting, defaults.AdminQueue,
		pattern(messages.AdminWildcardSubject("PREFIX")),
		messages.AdminWildcardSubject(prefix))
	byRepo := messages.EventSubjects("PREFIX", "TYPE", "REPO")
	example := messages.EventSubjects(prefix, events[0].value, "platform/api")
	fmt.Fprintf(b, "| Repository event, by repository | `%s` | `%s` |\n", pattern(byRepo[0]), example[0])
	fmt.Fprintf(b, "| Repository event, by type | `%s` | `%s` |\n", pattern(byRepo[1]), example[1])

	tokens, err := pkg.funcDoc("RepoSubjectTokens")
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(b, "\n%s\n", markdown(body(tokens), 3))
	b.WriteString("| Repository path | Repository tokens |\n| --- | --- |\n")
	for _, repo := range []string{"platform/api", "platform/web.app", "docs", "team/café"} {
		fmt.Fprintf(b, "| `%s` | `%s` |\n", repo, strings.Join(messages.RepoSubjectTokens(repo), "."))
	}

	// Admin commands.
	b.WriteString("\n## Admin commands\n\nGelato runs these actions:\n")
	b.WriteString("\n| Action | Subject | Description |\n| --- | --- | --- |\n")
	for _, a := range actions {
		fmt.Fprintf(b, "| [`%s`](#%s) | `%s` | %s |\n", a.value, anchor(a.value), messages.AdminSubject(prefix, a.value), cell(firstSentence(describe(a.name, a.doc))))
	}

	fmt.Fprintf(b, "\n### Admin envelope\n\n%s\nIt is encoded as a %s map:\n", envelope.doc, envelope.encoding)
	writeMessageFields(b, envelope)
	fmt.Fprintf(b, "\n### SSH signature\n\n%s\nIt is encoded as a %s map:\n", signature.doc, signature.encoding)
	writeMessageFields(b, signature)

	for _, a := range actions {
		req := requests[a.name]
		fmt.Fprintf(b, "\n### %s\n\n%s\n\n", a.value, describe(a.name, a.doc))
		fmt.Fprintf(b, "Subject: `%s`. The signed payload is a %s object:\n", messages.AdminSubject(prefix, a.value), req.encoding)
		writeMessageFields(b, req)
		fmt.Fprintf(b, "\n%s", req.result)
	}

	fmt.Fprintf(b, "\n### Admin response\n\n%s\nIt is encoded as a %s map:\n", response.doc, response.encoding)
	writeMessageFields(b, response)

	// Repository events.
	b.WriteString("\n## Repository events\n")
	fmt.Fprintf(b, "\n%s\nIt is encoded as a %s map. Gelato publishes each event on both of its subjects.\n", event.doc, event.encoding)
	b.WriteString("\n| Type | Published when |\n| --- | --- |\n")
	for _, e := range events {
		fmt.Fprintf(b, "| `%s` | %s |\n", e.value, cell(describe(e.name, e.doc)))
	}
	b.WriteString("\n### Repository event fields\n")
	writeMessageFields(b, event)

	// Definitions.
	tsName, err := npmName(root)
	if err != nil {
		return nil, err
	}
	b.WriteString("\n## Definitions\n\n")
	b.WriteString("Gelato publishes the definitions above in two packages. Download the copies to read them or build against them:\n\n")
	fmt.Fprintf(b, "- Go: package `github.com/wyrd-company/gelato/%s`, [messages.go](%s).\n", messagesDir, goDefinition)
	fmt.Fprintf(b, "- TypeScript: npm package `%s`, [gelato-messages.ts](%s).\n", tsName, tsDefinition)

	goCopy, err := copyDefinition(root, messagesSource, "// ")
	if err != nil {
		return nil, err
	}
	tsCopy, err := copyDefinition(root, tsSource, "// ")
	if err != nil {
		return nil, err
	}

	return map[string][]byte{
		messagesPage: b.Bytes(),
		goDefinition: goCopy,
		tsDefinition: tsCopy,
	}, nil
}

func isRequestOf(typeName string, actions []constant) bool {
	for _, a := range actions {
		if strings.TrimPrefix(a.name, "Action")+"Request" == typeName {
			return true
		}
	}
	return false
}

// loadMessage reads a struct type of the messages package, with the fields
// of embedded structs in place.
func loadMessage(pkg *goPackage, name string) (*message, error) {
	t, err := pkg.typ(name)
	if err != nil {
		return nil, err
	}
	m := &message{name: name, doc: describeMarkdown(name, t.Doc, 3), result: markdown(body(t.Doc), 3), encoding: "JSON"}
	fields, err := pkg.fields(name)
	if err != nil {
		return nil, err
	}
	for _, f := range fields {
		if f.embedded {
			inner, err := loadMessage(pkg, f.name)
			if err != nil {
				return nil, err
			}
			m.fields = append(m.fields, inner.fields...)
			if inner.encoding != "JSON" {
				m.encoding = inner.encoding
			}
			continue
		}
		tag := reflect.StructTag(f.tag)
		key, options, _ := strings.Cut(tag.Get("json"), ",")
		if mp, ok := tag.Lookup("msgpack"); ok {
			m.encoding = "MessagePack"
			key, options, _ = strings.Cut(mp, ",")
		}
		if key == "" || key == "-" {
			return nil, fmt.Errorf("%s: %s.%s has no json or msgpack key", messagesDir, name, f.name)
		}
		doc := describe(f.name, f.doc)
		if doc == "" {
			return nil, fmt.Errorf("%s: %s.%s has no doc comment", messagesDir, name, f.name)
		}
		m.fields = append(m.fields, messageField{
			key:       key,
			doc:       doc,
			goType:    exprName(f.expr),
			omitEmpty: slices.Contains(strings.Split(options, ","), "omitempty"),
		})
	}
	for i := range m.fields {
		typ, err := wireType(m.fields[i].goType, m.encoding)
		if err != nil {
			return nil, fmt.Errorf("%s: %s.%s: %w", messagesDir, name, m.fields[i].key, err)
		}
		m.fields[i].typ = typ
	}
	if m.doc == "" {
		return nil, fmt.Errorf("%s: type %s has no doc comment", messagesDir, name)
	}
	return m, nil
}

func exprName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprName(x.X) + "." + x.Sel.Name
	case *ast.ArrayType:
		return "[]" + exprName(x.Elt)
	case *ast.InterfaceType:
		return "any"
	default:
		return fmt.Sprintf("%T", e)
	}
}

// wireType names a Go field type as it appears on the wire.
func wireType(goType, encoding string) (string, error) {
	switch goType {
	case "string":
		return "string", nil
	case "bool":
		return "boolean", nil
	case "[]byte":
		if encoding == "MessagePack" {
			return "binary", nil
		}
		return "string (base64)", nil
	case "time.Time":
		if encoding == "MessagePack" {
			return "timestamp (MessagePack timestamp extension)", nil
		}
		return "string (RFC 3339 date and time)", nil
	case "any":
		return "any", nil
	case "SSHSignature":
		return "[SSH signature](#ssh-signature) map", nil
	default:
		return "", fmt.Errorf("unsupported field type %s", goType)
	}
}

func writeMessageFields(b *bytes.Buffer, m *message) {
	b.WriteString("\n| Field | Type | Description |\n| --- | --- | --- |\n")
	for _, f := range m.fields {
		doc := f.doc
		// A MessagePack message is encoded by Gelato or the Go package, so
		// omitempty says when the field is missing from the map. A JSON
		// request's doc comments say which of its fields are required.
		if f.omitEmpty && m.encoding == "MessagePack" {
			if f.goType == "bool" {
				doc += " Left out when false."
			} else {
				doc += " Left out when empty."
			}
		}
		fmt.Fprintf(b, "| `%s` | %s | %s |\n", f.key, f.typ, cell(doc))
	}
}

// pattern turns a subject built from placeholder tokens into its pattern.
func pattern(subject string) string {
	names := map[string]string{
		"PREFIX": "<prefix>",
		"ACTION": "<action>",
		"TYPE":   "<event-type>",
		"REPO":   "<repository-tokens>",
	}
	tokens := strings.Split(subject, ".")
	for i, t := range tokens {
		if n, ok := names[t]; ok {
			tokens[i] = n
		}
	}
	return strings.Join(tokens, ".")
}

// anchor is the fragment of a heading in the published page.
func anchor(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	return b.String()
}

func firstSentence(text string) string {
	if i := strings.Index(text, ". "); i >= 0 {
		return text[:i+1]
	}
	return text
}

func npmName(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, tsPackageDir, "package.json"))
	if err != nil {
		return "", err
	}
	var pkg struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return "", err
	}
	if pkg.Name == "" {
		return "", fmt.Errorf("%s/package.json has no name", tsPackageDir)
	}
	return pkg.Name, nil
}

// copyDefinition returns the source file at path with a first line saying
// it is generated.
func copyDefinition(root, path, comment string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		return nil, err
	}
	header := fmt.Sprintf("%sCode generated by internal/docgen from %s. DO NOT EDIT.\n\n", comment, path)
	return append([]byte(header), data...), nil
}
