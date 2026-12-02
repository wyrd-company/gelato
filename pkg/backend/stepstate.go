package backend

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/hooks"
)

// leftOnlyBy returns nil when dir holds nothing but what the unfinished
// change can have written there, so that removing dir finishes or undoes
// that change and nothing else, and otherwise an error naming the first
// path the change does not write. It is the one test of a change's
// directory for every path that removes it: recovery (see
// RecoverRepositoryChanges) and a delete that takes the change over.
//
//   - A delete removes whatever is at its path: that is its remaining step.
//   - A create writes what git init writes, and the description, the git
//     daemon's export file and the hooks of registering the repository.
//   - An import that recorded no repository writes what a create writes,
//     and what its clone writes (see cloneWrote).
//
// Any other change, such as an import that recorded its repository, leaves
// no directory of its own to remove.
func leftOnlyBy(change models.RepositoryChange, dir string) error {
	switch {
	case change.Kind == changeDelete:
		return nil
	case change.RepoID.Valid || change.Kind != changeCreate && change.Kind != changeImport:
		return fmt.Errorf("a %s that recorded its repository leaves no directory of its own", change.Kind)
	}
	written, err := initPaths()
	if err != nil {
		return fmt.Errorf("list what git init writes: %w", err)
	}
	created := createWrote(written)
	allowed := func(rel string, isDir bool, _ string) bool { return created(rel, isDir) }
	if change.Kind == changeImport {
		allowed = func(rel string, isDir bool, path string) bool {
			return created(rel, isDir) || cloneWrote(rel, isDir, path)
		}
	}
	stray, err := firstStray(dir, allowed)
	if err != nil {
		return err
	}
	if stray != "" {
		return fmt.Errorf("%s holds %s, which the %s does not write", dir, stray, change.Kind)
	}
	return nil
}

// initPaths returns what git init --bare writes with this server's git and
// its configuration, templates included: each path, relative to the
// repository and separated by slashes, with whether it is a directory. It
// runs git init in a temporary directory to find out.
func initPaths() (map[string]bool, error) {
	tmp, err := os.MkdirTemp("", "gelato-init-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp) //nolint:errcheck
	dir := filepath.Join(tmp, "new.git")
	if _, err := git.Init(dir, true); err != nil {
		return nil, err
	}
	paths := make(map[string]bool)
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		paths[filepath.ToSlash(rel)] = e.IsDir()
		return nil
	})
	return paths, err
}

// createWrote returns the test for a path a create writes before it has
// recorded its repository: what git init writes (written, see initPaths),
// and the description, the git daemon's export file and the hooks that
// registering the repository writes.
func createWrote(written map[string]bool) func(rel string, isDir bool) bool {
	registered := map[string]bool{
		"description":          false,
		"git-daemon-export-ok": false,
		"hooks":                true,
	}
	for _, hook := range []string{hooks.PreReceiveHook, hooks.UpdateHook, hooks.PostReceiveHook, hooks.PostUpdateHook} {
		registered["hooks/"+hook] = false
		registered["hooks/"+hook+".d"] = true
		registered["hooks/"+hook+".d/soft-serve"] = false
	}
	return func(rel string, isDir bool) bool {
		if dir, ok := written[rel]; ok && dir == isDir {
			return true
		}
		dir, ok := registered[rel]
		return ok && dir == isDir
	}
}

var (
	hexID       = `(?:[0-9a-f]{40}|[0-9a-f]{64})`
	objectDir   = regexp.MustCompile(`^[0-9a-f]{2}$`)
	looseObject = regexp.MustCompile(`^(?:[0-9a-f]{38}|[0-9a-f]{62})$`)
	looseTemp   = regexp.MustCompile(`^tmp_obj_[A-Za-z0-9]{6}$`)
	packFile    = regexp.MustCompile(`^pack-` + hexID + `\.(pack|idx|rev|bitmap|mtimes|keep|promisor)$`)
	packTemp    = regexp.MustCompile(`^tmp_(pack|idx|rev|bitmap|mtimes)_[A-Za-z0-9]{6}$`)
	refValue    = regexp.MustCompile(`^(?:` + hexID + `|ref: refs/[^\s]+)\n?$`)
	packedLine  = regexp.MustCompile(`^(?:# pack-refs with:.*|` + hexID + ` refs/[^\s]+|\^` + hexID + `)$`)
	fetchLine   = regexp.MustCompile(`^` + hexID + `\t(?:not-for-merge)?\t.*$`)
	shallowLine = regexp.MustCompile(`^` + hexID + `$`)
	reflogLine  = regexp.MustCompile(`^` + hexID + ` ` + hexID + ` .* \d+ [+-]\d{4}(?:\t.*)?$`)
	packsLine   = regexp.MustCompile(`^(?:P pack-` + hexID + `\.pack)?$`)
)

// The first bytes of the pack files git writes, by extension.
var packMagic = map[string]string{
	"pack":   "PACK",
	"idx":    "\xfftOc",
	"rev":    "RIDX",
	"bitmap": "BITM",
	"mtimes": "MTME",
}

// cloneWrote reports whether rel, at path, is one a clone writes into a
// bare repository beside what git init writes: loose objects and their
// temporary files, pack files and theirs, the pack list and commit graph
// under objects/info, refs with valid names holding an object ID or a
// symbolic ref, and their locks, ref logs, packed-refs, FETCH_HEAD and
// shallow, each in the form git writes it, and the locks of HEAD and the
// config.
func cloneWrote(rel string, isDir bool, path string) bool {
	if !isDir && !regularFile(path) {
		return false
	}
	top, rest, nested := strings.Cut(rel, "/")
	if !nested {
		switch rel {
		case "objects", "refs", "logs":
			return isDir
		case "packed-refs", "packed-refs.lock":
			return !isDir && everyLine(path, packedLine)
		case "FETCH_HEAD":
			return !isDir && everyLine(path, fetchLine)
		case "shallow", "shallow.lock":
			return !isDir && everyLine(path, shallowLine)
		case "HEAD.lock":
			return !isDir && holdsRef(path, true)
		case "config.lock":
			return !isDir
		}
		return false
	}
	switch top {
	case "objects":
		return clonedObject(rest, isDir, path)
	case "refs":
		return clonedRef("refs/"+rest, isDir, path)
	case "logs":
		if rest == "HEAD" {
			return !isDir && everyLine(path, reflogLine)
		}
		if rest == "refs" || strings.HasPrefix(rest, "refs/") {
			if isDir {
				return rest == "refs" || validRefName(context.Background(), rest+"/x")
			}
			return validRefName(context.Background(), rest) && everyLine(path, reflogLine)
		}
	}
	return false
}

// clonedObject reports whether rel, under objects/, is a path a clone
// writes there.
func clonedObject(rel string, isDir bool, path string) bool {
	dir, file, nested := strings.Cut(rel, "/")
	if !nested {
		return isDir && (dir == "pack" || dir == "info" || objectDir.MatchString(dir))
	}
	if isDir || strings.Contains(file, "/") {
		return false
	}
	switch {
	case dir == "pack":
		if m := packFile.FindStringSubmatch(file); m != nil {
			if magic, ok := packMagic[m[1]]; ok {
				return startsWith(path, magic, false)
			}
			return smallText(path)
		}
		if m := packTemp.FindStringSubmatch(file); m != nil {
			return startsWith(path, packMagic[m[1]], true)
		}
		return false
	case dir == "info":
		switch file {
		case "packs":
			return everyLine(path, packsLine)
		case "commit-graph":
			return startsWith(path, "CGPH", false)
		}
		return false
	case objectDir.MatchString(dir):
		if looseTemp.MatchString(file) {
			return true
		}
		return looseObject.MatchString(file) && zlibStream(path)
	}
	return false
}

// clonedRef reports whether name, a path under refs/, is one a clone
// writes: a directory, or a ref holding an object ID or a symbolic ref,
// with a name git accepts (see validRefName), or the lock of one.
func clonedRef(name string, isDir bool, path string) bool {
	if isDir {
		return validRefName(context.Background(), name+"/x")
	}
	if base, ok := strings.CutSuffix(name, ".lock"); ok {
		return validRefName(context.Background(), base) && holdsRef(path, true)
	}
	return validRefName(context.Background(), name) && holdsRef(path, false)
}

// holdsRef reports whether the file at path holds what a ref file holds: an
// object ID or a symbolic ref. A lock file may also be empty.
func holdsRef(path string, emptyOK bool) bool {
	data, ok := readSmall(path, 4096)
	if !ok {
		return false
	}
	return emptyOK && len(data) == 0 || refValue.Match(data)
}

// everyLine reports whether every line of the file at path matches line.
func everyLine(path string, line *regexp.Regexp) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close() //nolint:errcheck
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64*1024), 1024*1024)
	for s.Scan() {
		if !line.Match(s.Bytes()) {
			return false
		}
	}
	return s.Err() == nil
}

// startsWith reports whether the file at path begins with magic, or, when
// partial is true, holds no more than a beginning of it or is empty, as a
// temporary file git is still writing can.
func startsWith(path, magic string, partial bool) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close() //nolint:errcheck
	head := make([]byte, len(magic))
	n, err := io.ReadFull(f, head)
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return partial && bytes.HasPrefix([]byte(magic), head[:n])
	}
	return err == nil && string(head) == magic
}

// zlibStream reports whether the file at path begins with a zlib header,
// as every loose object does.
func zlibStream(path string) bool {
	data, ok := readPrefix(path, 2)
	return ok && len(data) == 2 && data[0]&0x0f == 8 && (uint16(data[0])<<8|uint16(data[1]))%31 == 0
}

// smallText reports whether the file at path is a short line of text, as a
// pack's .keep or .promisor file is.
func smallText(path string) bool {
	data, ok := readSmall(path, 4096)
	return ok && !bytes.ContainsAny(data, "\x00")
}

// readSmall returns the content of the file at path, if it is no larger
// than limit.
func readSmall(path string, limit int64) ([]byte, bool) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > limit {
		return nil, false
	}
	data, err := os.ReadFile(path)
	return data, err == nil
}

// regularFile reports whether path is a regular file, not a symbolic link.
func regularFile(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

// readPrefix returns up to n bytes from the start of the file at path.
func readPrefix(path string, n int) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close() //nolint:errcheck
	buf := make([]byte, n)
	m, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, false
	}
	return buf[:m], true
}

// firstStray returns the first path in dir, relative to it, that allowed
// does not accept, or "" if it accepts every one. A symbolic link counts as
// a file, and is not accepted where a file's content is checked.
func firstStray(dir string, allowed func(rel string, isDir bool, path string) bool) (string, error) {
	var stray string
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		if !allowed(filepath.ToSlash(rel), e.IsDir(), p) {
			stray = filepath.ToSlash(rel)
			return filepath.SkipAll
		}
		return nil
	})
	return stray, err
}
