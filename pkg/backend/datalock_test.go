package backend

import (
	"strings"
	"testing"
)

// A second server on a data path another server is using is refused, with
// an error naming the data path, and the first keeps its lock; once the
// first lets go, a server can start there.
func TestLockDataPathRefusesASecondServer(t *testing.T) {
	s := newTestServer(t)
	release, err := s.be.LockDataPath()
	if err != nil {
		t.Fatalf("LockDataPath = %v", err)
	}

	second := s.another(t)
	if _, err := second.be.LockDataPath(); err == nil || !strings.Contains(err.Error(), s.cfg.DataPath) {
		t.Errorf("LockDataPath on a data path in use = %v, want an error naming %s", err, s.cfg.DataPath)
	}
	if _, err := second.be.LockDataPath(); err == nil {
		t.Error("the first server lost its lock to a refused second server")
	}

	release()
	again, err := second.be.LockDataPath()
	if err != nil {
		t.Fatalf("LockDataPath once the first server let go = %v", err)
	}
	again()
}
