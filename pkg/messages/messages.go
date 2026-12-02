// Package messages defines the messages Gelato exchanges over NATS.
//
// Gelato receives admin commands, which manage repositories, branches and
// tags, and replies to each with an admin response. It publishes repository
// events, which report completed repository operations.
//
// A client sends an admin command as a NATS request to the subject of its
// action and receives the admin response on the request's reply subject.
// Gelato refuses a command that arrives on any other subject, so NATS subject
// permissions can limit which actions a client may run.
// Gelato publishes each repository event on two subjects, so that a
// subscriber can follow a repository path or an event type with a wildcard:
// `gelato.events.repo.platform.>` receives every event of the repositories
// under `platform/`, and `gelato.events.type.repository.added.>` receives
// every `repository.added` event.
package messages

import (
	"fmt"
	"strings"
	"time"

	"github.com/vmihailenco/msgpack/v5"
)

const (
	// MediaTypeMessagePack is the required NATS payload media type.
	MediaTypeMessagePack = "application/vnd.msgpack"

	// HeaderContentType carries MediaTypeMessagePack on every Gelato NATS message.
	HeaderContentType = "Content-Type"

	// ActionRepoBranch lists a repository's branches, reads or sets its
	// default branch, or creates or deletes a branch, as the request's
	// operation says.
	ActionRepoBranch = "repo.branch"

	// ActionRepoCreate creates a repository, or imports one when the request
	// names a remote.
	ActionRepoCreate = "repo.create"

	// ActionRepoRename renames a repository.
	ActionRepoRename = "repo.rename"

	// ActionRepoTag lists a repository's tags, or creates or deletes a tag,
	// as the request's operation says.
	ActionRepoTag = "repo.tag"

	// EventRepositoryAdded is published when a repository is created or
	// imported. It sets `projectName` when the repository has one, `mirror`
	// when it is a mirror, and `remote` for an import.
	EventRepositoryAdded = "repository.added"

	// EventBranchCreated is published when a push or an admin command
	// creates a branch. It sets `ref` and `branch`, and `oldSha` and `newSha`
	// for a push.
	EventBranchCreated = "branch.created"

	// EventRepositoryRenamed is published when a repository is renamed. It
	// sets `oldName` and `newName`; `repository` holds the new path.
	EventRepositoryRenamed = "repository.renamed"

	// EventRepositoryTagged is published when a push or an admin command
	// creates a tag. It sets `ref` and `tag`, and `oldSha` and `newSha` for a
	// push.
	EventRepositoryTagged = "repository.tagged"

	// EventRepositoryRemotePushed is published when a remote push has sent a
	// ref update to the repository's remote. It sets `ref`, `oldSha`,
	// `newSha` and `remote`, and `mirror` when the repository is a mirror.
	EventRepositoryRemotePushed = "repository.remote.pushed"

	// EventRepositoryRemotePulled is published when a mirror pull has
	// updated a repository from its remote. It sets `remote`, and `mirror`
	// when the repository is a mirror.
	EventRepositoryRemotePulled = "repository.remote.pulled"
)

// SSHSignature is an SSH signature over an admin command's payload, in the
// fields of the SSH signature wire format.
type SSHSignature struct {
	// Format is the signature algorithm, such as `ssh-ed25519`.
	Format string `json:"format" msgpack:"format"`

	// Blob is the signature.
	Blob []byte `json:"blob" msgpack:"blob"`

	// Rest is extra data that some algorithms add, such as the flags and
	// counter of a security key signature.
	Rest []byte `json:"rest,omitempty" msgpack:"rest,omitempty"`
}

// AdminEnvelope is the body of an admin command. It carries the action's
// request as signed JSON, the signature, and the OpenBao-signed SSH
// certificate of the key that made the signature. Admin commands work only
// while `openbao.enabled` is true.
//
// Gelato checks a command in this order, and replies with `ok` false and the
// reason at the first check that fails:
//
//  1. The message has the header `Content-Type: application/vnd.msgpack`.
//  2. The payload has an `action`, a `requestId` and a `timestamp`.
//  3. The timestamp is within `nats.request_max_skew` of the server's clock.
//  4. The certificate is a user certificate, signed by the OpenBao SSH CA
//     Gelato trusts, and valid now.
//  5. A principal of the certificate grants admin access, such as
//     `role:admin`.
//  6. The signature verifies against the payload with the certificate's key.
//  7. No earlier command used the same `requestId` within
//     `nats.request_max_skew`.
//  8. The command arrived on the subject of the action its payload names.
type AdminEnvelope struct {
	// Payload is the action's request as UTF-8 JSON. The signature covers
	// exactly these bytes.
	Payload []byte `json:"payload" msgpack:"payload"`

	// Signature is the signature over the payload, made with the
	// certificate's private key.
	Signature SSHSignature `json:"signature" msgpack:"signature"`

	// Certificate is the OpenBao-signed SSH certificate, in authorized_keys
	// format.
	Certificate string `json:"certificate" msgpack:"certificate"`
}

// AdminRequestBase holds the fields that every admin command's payload has.
type AdminRequestBase struct {
	// RequestID identifies the command. It is required, and must not repeat
	// within `nats.request_max_skew`. The response repeats it.
	RequestID string `json:"requestId,omitempty"`

	// Action is the action to run, such as `repo.create`. It is required.
	// Send the command to this action's subject: Gelato refuses it on any
	// other.
	Action string `json:"action"`

	// Target is reserved. Gelato ignores it.
	Target string `json:"target,omitempty"`

	// Timestamp is when the client made the command. It is required, and
	// must be within `nats.request_max_skew` of the server's clock.
	Timestamp time.Time `json:"timestamp"`
}

// RepoCreateRequest is the payload of a `repo.create` command.
//
// On success, the result holds `repository`, the repository path, and
// `projectName`.
type RepoCreateRequest struct {
	AdminRequestBase

	// Repository is the path of the repository to create. It is required.
	Repository string `json:"repository"`

	// ProjectName is the repository's project name.
	ProjectName string `json:"projectName,omitempty"`

	// Description is the repository's description.
	Description string `json:"description,omitempty"`

	// Private makes the repository private.
	Private bool `json:"private,omitempty"`

	// Hidden hides the repository from the repository list of the terminal
	// interface.
	Hidden bool `json:"hidden,omitempty"`

	// Remote is the URL of a repository to import. When it is set, Gelato
	// imports that repository instead of creating an empty one.
	Remote string `json:"remote,omitempty"`

	// Mirror imports the repository as a mirror, which mirror pulls keep in
	// sync with the remote. It applies only with `remote`.
	Mirror bool `json:"mirror,omitempty"`

	// LFS asks the import to fetch the remote's Git LFS objects. Without
	// `lfsEndpoint`, they come from the LFS endpoint under an `http` or
	// `https` remote, or the `https` one for a `git` remote, and an import
	// with `lfs` and an `ssh` remote is refused. With `lfsEndpoint`, that
	// endpoint is used instead, with any remote. Without `lfs` or
	// `lfsEndpoint`, neither the import nor a mirror's later syncs fetch Git
	// LFS objects. Objects are fetched only while `lfs.enabled` is true; when
	// it is false, the import records the endpoint and a mirror's syncs fetch
	// the objects once it is true.
	LFS bool `json:"lfs,omitempty"`

	// LFSEndpoint is an `http` or `https` URL to fetch the import's Git LFS
	// objects from instead of the remote, with any remote, `ssh` included.
	// It takes precedence over the endpoint `lfs` derives from the remote,
	// and setting it asks for the objects whether or not `lfs` is set.
	LFSEndpoint string `json:"lfsEndpoint,omitempty"`
}

// RepoRenameRequest is the payload of a `repo.rename` command.
//
// On success, the result holds `repository`, the new path, and `oldName`.
type RepoRenameRequest struct {
	AdminRequestBase

	// Repository is the path of the repository to rename. It is required.
	Repository string `json:"repository"`

	// NewName is the repository's new path. It is required.
	NewName string `json:"newName"`
}

// RepoBranchRequest is the payload of a `repo.branch` command.
//
// On success, the result holds `repository` and, by operation: `branches`
// for `list`; `branch` for `default` and `delete`; `branch` and `fromRef`
// for `create`.
type RepoBranchRequest struct {
	AdminRequestBase

	// Repository is the path of the repository. It is required.
	Repository string `json:"repository"`

	// Operation is what to do: `list`, the default, `default`, `create`, or
	// `delete`, also spelled `remove` or `rm`. Letter case does not matter.
	Operation string `json:"operation"`

	// Branch is the branch name. `create` and `delete` require it. With
	// `default`, it sets the default branch; without it, `default` returns
	// the current default branch.
	Branch string `json:"branch,omitempty"`

	// FromRef is the ref at which `create` starts the branch. The default
	// is `HEAD`.
	FromRef string `json:"fromRef,omitempty"`
}

// RepoTagRequest is the payload of a `repo.tag` command.
//
// On success, the result holds `repository` and, by operation: `tags` for
// `list`; `tag` for `delete`; `tag` and `ref` for `create`.
type RepoTagRequest struct {
	AdminRequestBase

	// Repository is the path of the repository. It is required.
	Repository string `json:"repository"`

	// Operation is what to do: `list`, the default, `create`, or `delete`,
	// also spelled `remove` or `rm`. Letter case does not matter.
	Operation string `json:"operation"`

	// Tag is the tag name. `create` and `delete` require it.
	Tag string `json:"tag,omitempty"`

	// Ref is the ref that `create` tags. The default is `HEAD`.
	Ref string `json:"ref,omitempty"`

	// Message is the message of an annotated tag. Without it, `create` makes
	// a lightweight tag.
	Message string `json:"message,omitempty"`
}

// AdminResponse is Gelato's reply to an admin command, sent to the
// command's reply subject. A command sent without a reply subject gets no
// response.
type AdminResponse struct {
	// RequestID is the command's `requestId`, when Gelato could read it.
	RequestID string `json:"requestId,omitempty" msgpack:"requestId,omitempty"`

	// OK is true when the command succeeded.
	OK bool `json:"ok" msgpack:"ok"`

	// Error says why the command failed, when `ok` is false.
	Error string `json:"error,omitempty" msgpack:"error,omitempty"`

	// Result is what the command returns when `ok` is true. Each action's
	// request says what it holds.
	Result interface{} `json:"result,omitempty" msgpack:"result,omitempty"`
}

// RepositoryEvent is the body of a repository event, which reports a
// completed repository operation. Each event type sets the fields its
// description names, besides `id`, `type`, `repository` and `timestamp`.
// The `repository.added`, `repository.renamed`, `branch.created`,
// `repository.tagged` and `repository.remote.pushed` events also set
// `actor` when an authenticated user caused the event. Scheduled mirror
// pulls (`repository.remote.pulled`) have no actor. A field that is empty,
// or false, is left out of the map.
type RepositoryEvent struct {
	// ID identifies the event. It is a UUID.
	ID string `json:"id" msgpack:"id"`

	// Type is the event type, such as `repository.added`.
	Type string `json:"type" msgpack:"type"`

	// Repository is the repository path.
	Repository string `json:"repository" msgpack:"repository"`

	// ProjectName is the repository's project name.
	ProjectName string `json:"projectName,omitempty" msgpack:"projectName,omitempty"`

	// Remote is the repository's remote: the URL it was imported from for
	// `repository.added`, and the remote's name for
	// `repository.remote.pushed` and `repository.remote.pulled`.
	Remote string `json:"remote,omitempty" msgpack:"remote,omitempty"`

	// Mirror is true when the repository is a mirror.
	Mirror bool `json:"mirror,omitempty" msgpack:"mirror,omitempty"`

	// OldName is the repository's previous path.
	OldName string `json:"oldName,omitempty" msgpack:"oldName,omitempty"`

	// NewName is the repository's new path.
	NewName string `json:"newName,omitempty" msgpack:"newName,omitempty"`

	// Ref is the full name of the ref, such as `refs/heads/main`.
	Ref string `json:"ref,omitempty" msgpack:"ref,omitempty"`

	// Branch is the branch name.
	Branch string `json:"branch,omitempty" msgpack:"branch,omitempty"`

	// Tag is the tag name.
	Tag string `json:"tag,omitempty" msgpack:"tag,omitempty"`

	// OldSHA is the object ID the ref pointed to before the update: all
	// zeros for a new ref.
	OldSHA string `json:"oldSha,omitempty" msgpack:"oldSha,omitempty"`

	// NewSHA is the object ID the ref points to after the update: all zeros
	// for a deleted ref.
	NewSHA string `json:"newSha,omitempty" msgpack:"newSha,omitempty"`

	// Actor is the username of the authenticated account or SSH certificate
	// identity that caused the event.
	Actor string `json:"actor,omitempty" msgpack:"actor,omitempty"`

	// Timestamp is when Gelato published the event, in UTC.
	Timestamp time.Time `json:"timestamp" msgpack:"timestamp"`
}

// Marshal encodes v as MessagePack.
func Marshal(v interface{}) ([]byte, error) {
	return msgpack.Marshal(v)
}

// Unmarshal decodes MessagePack data into v.
func Unmarshal(data []byte, v interface{}) error {
	return msgpack.Unmarshal(data, v)
}

// AdminSubject returns the subject of an admin command for action.
func AdminSubject(prefix, action string) string {
	return joinSubject(prefix, "admin", action)
}

// AdminWildcardSubject returns the subject on which Gelato receives admin
// commands.
func AdminWildcardSubject(prefix string) string {
	return joinSubject(prefix, "admin", "repo", "*")
}

// EventSubjects returns the two subjects of a repository event: one by
// repository path, then one by event type.
func EventSubjects(prefix, eventType, repo string) []string {
	eventPart := strings.ReplaceAll(eventType, ".", ".")
	repoPart := strings.Join(RepoSubjectTokens(repo), ".")
	if repoPart == "" {
		repoPart = "_"
	}

	return []string{
		joinSubject(prefix, "events", "repo", repoPart, eventPart),
		joinSubject(prefix, "events", "type", eventPart, repoPart),
	}
}

// RepoSubjectTokens returns the subject tokens of a repository path.
//
// In a subject, each segment of the repository path becomes one token,
// encoded on its own: letters, digits, `-` and `_` are kept, and every other
// byte is written as `%` and two hexadecimal digits. A path with no segments
// has no tokens, and its event subjects use `_` in their place.
func RepoSubjectTokens(repo string) []string {
	repo = strings.Trim(repo, "/")
	if repo == "" {
		return nil
	}

	parts := strings.Split(repo, "/")
	tokens := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		tokens = append(tokens, encodeSubjectToken(part))
	}
	return tokens
}

func joinSubject(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.Trim(part, ".")
		if part != "" {
			out = append(out, part)
		}
	}
	return strings.Join(out, ".")
}

func encodeSubjectToken(token string) string {
	var b strings.Builder
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune(r)
		default:
			for _, by := range []byte(string(r)) {
				b.WriteString(fmt.Sprintf("%%%02X", by))
			}
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}
