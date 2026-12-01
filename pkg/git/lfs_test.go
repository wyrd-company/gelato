package git

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/git-lfs-transfer/transfer"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/lfs"
)

// malformedOids are object IDs that are not a SHA-256 hex digest.
var malformedOids = []string{
	"",
	"abc",
	"../outside",
	"objects/../../outside",
	"../../../../../../../../outside",
	"/outside",
	strings.Repeat("a", 63),
	strings.Repeat("a", 65),
	strings.ToUpper(strings.Repeat("a", 64)),
	strings.Repeat("a", 62) + "/.",
}

// The SSH transfer backend refuses a malformed object ID before it uses the
// store or storage. The backend has no store or storage, so any use of
// either panics, and the test reports that panic instead of the expected
// error. The caller has admin access, so no access check refuses first.
func TestLFSTransferRefusesMalformedOid(t *testing.T) {
	backend := lfsTransfer{access: access.AdminAccess}
	for _, oid := range malformedOids {
		t.Run(oid, func(t *testing.T) {
			if err := noPanic(func() error { _, _, err := backend.Download(oid, nil); return err }); !errors.Is(err, errInvalidOid) {
				t.Errorf("Download: got %v, want errInvalidOid", err)
			}
			if err := noPanic(func() error { return backend.Upload(oid, 1, strings.NewReader("x"), nil) }); !errors.Is(err, errInvalidOid) {
				t.Errorf("Upload: got %v, want errInvalidOid", err)
			}
			// Verify answers with a status, which keeps the session open.
			var status transfer.Status
			if err := noPanic(func() (err error) { status, err = backend.Verify(oid, 1, nil); return err }); err != nil {
				t.Errorf("Verify: unexpected error %v", err)
			} else if status == nil || status.Code() != transfer.StatusConflict {
				t.Errorf("Verify: got %v, want a conflict status", status)
			}

			items := []transfer.BatchItem{{Pointer: transfer.Pointer{Oid: oid, Size: 1}}}
			if err := noPanic(func() error { _, err := backend.Batch("download", items, nil); return err }); !errors.Is(err, errInvalidOid) {
				t.Errorf("Batch: got %v, want errInvalidOid", err)
			}
		})
	}
}

// noPanic runs f and returns its error, or an error describing its panic.
func noPanic(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return f()
}

// A malformed object ID is a client error: the processor answers 400, not a
// generic internal error.
func TestInvalidOidIsAParseError(t *testing.T) {
	if !errors.Is(errInvalidOid, transfer.ErrParseError) {
		t.Errorf("errInvalidOid does not wrap transfer.ErrParseError")
	}
	if !errors.Is(errInvalidOid, lfs.ErrInvalidOIDFormat) {
		t.Errorf("errInvalidOid does not wrap lfs.ErrInvalidOIDFormat")
	}
}
