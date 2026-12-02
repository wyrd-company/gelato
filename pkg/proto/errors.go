package proto

import (
	"errors"
)

var (
	// ErrUnauthorized is returned when the user is not authorized to perform action.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrInvalidRemote is returned when a repository import remote is invalid.
	ErrInvalidRemote = errors.New("remote must be a network URL")
	// ErrImportFailed is returned when a repository import fails after its
	// remote was accepted. It carries no detail: the cause is in the server
	// log.
	ErrImportFailed = errors.New("import failed")
	// ErrImportTimedOut is returned when a repository import does not
	// finish within the server's time limit (remote_fetch.timeout). Nothing
	// of the import is left behind.
	ErrImportTimedOut = errors.New("import timed out")
	// ErrImportsDisabled is returned when the server has turned imports off,
	// which it does when the installed git is too old to apply the checks on
	// remotes. The reason is in the server log.
	ErrImportsDisabled = errors.New("imports are disabled on this server")
	// ErrUnsupportedLFSEndpoint is returned when an import asks for Git LFS
	// objects from an endpoint the server cannot fetch from: only http and
	// https endpoints can be fetched.
	ErrUnsupportedLFSEndpoint = errors.New("LFS objects can be fetched only from http and https endpoints")
	// ErrFileNotFound is returned when the file is not found.
	ErrFileNotFound = errors.New("file not found")
	// ErrRepoNotFound is returned when a repository is not found.
	ErrRepoNotFound = errors.New("repository not found")
	// ErrRepoImporting is returned when a repository cannot be deleted or
	// renamed because it is being imported.
	ErrRepoImporting = errors.New("repository is being imported")
	// ErrRepoChangeUnfinished is returned when a create, import, rename or
	// delete cannot start because an earlier change to the same repository
	// or name has not finished. The server finishes it, or says why it
	// cannot, when it starts again.
	ErrRepoChangeUnfinished = errors.New("an earlier change to this repository has not finished; restart the server to finish it")
	// ErrRepoExist is returned when a repository already exists.
	ErrRepoExist = errors.New("repository already exists")
	// ErrUserNotFound is returned when a user is not found.
	ErrUserNotFound = errors.New("user not found")
	// ErrUserOwnsRepos is returned when a user still owns repositories at deletion.
	ErrUserOwnsRepos = errors.New("user still owns repositories")
	// ErrTokenNotFound is returned when a token is not found.
	ErrTokenNotFound = errors.New("token not found")
	// ErrTokenExpired is returned when a token is expired.
	ErrTokenExpired = errors.New("token expired")
	// ErrCollaboratorNotFound is returned when a collaborator is not found.
	ErrCollaboratorNotFound = errors.New("collaborator not found")
	// ErrCollaboratorExist is returned when a collaborator already exists.
	ErrCollaboratorExist = errors.New("collaborator already exists")
	// ErrExceedsAccessLevel is returned when a change would grant or remove
	// access above the caller's own access level.
	ErrExceedsAccessLevel = errors.New("cannot change access above your own access level")
)
