package cmd

import (
	"errors"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/proto"
)

func TestRepositoryInfoUsesRepositoryAccessLevel(t *testing.T) {
	h := newCollabHarness(t, false)
	plainKey := collaboratorCaller(access.NoAccess)(t, h)
	certificate := certificateCaller("access-level:read", "repo:shared:none")(t, h)
	for _, name := range []string{"shared", "shared.git", "//shared//", "shared/.git", "shared/..git"} {
		t.Run(name, func(t *testing.T) {
			if _, err := runRepo(plainKey, "info", name); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("plain key: got %v, want repository not found", err)
			}
			if _, err := runRepo(certificate, "info", name); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("certificate: got %v, want repository not found", err)
			}
		})
	}
}
