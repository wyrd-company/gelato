package webhook

import (
	"context"
	"testing"

	"github.com/wyrd-company/gelato/pkg/proto"
)

// ownerlessRepo is a repository with no owning user, as a user authenticated
// with an OpenBao SSH certificate creates.
type ownerlessRepo struct {
	proto.Repository
}

func (ownerlessRepo) UserID() int64 { return 0 }

func TestRepositoryOwnerWithoutOwner(t *testing.T) {
	// The context has no database: a repository with no owner must not be
	// looked up.
	owner, err := repositoryOwner(context.Background(), ownerlessRepo{})
	if err != nil {
		t.Fatalf("repositoryOwner() => %v, want nil error", err)
	}
	if owner != (User{}) {
		t.Errorf("repositoryOwner() = %+v, want an empty owner", owner)
	}
}
