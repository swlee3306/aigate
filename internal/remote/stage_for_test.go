package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

type failingWriter struct{ n int }

func (w *failingWriter) Write(p []byte) (int, error) { w.n++; return 0, errors.New("consumer is gone") }

func TestStageBuildForChecksTheLockBeforeAnyData(t *testing.T) {
	f := newStageFixture(t)
	sha := f.commitProject(t, map[string]string{"package.json": `{"name":"app"}`, "package-lock.json": lockOK})
	sum := sha256.Sum256([]byte(lockOK))
	want := hex.EncodeToString(sum[:])

	var ok bytes.Buffer
	lock, size, err := f.ex.StageBuildFor(context.Background(), sha, want, &ok)
	if err != nil || lock != want || size == 0 || int64(ok.Len()) != size {
		t.Fatalf("matching lock: %q %d %d %v", lock, size, ok.Len(), err)
	}

	var bad bytes.Buffer
	_, _, err = f.ex.StageBuildFor(context.Background(), sha, strings.Repeat("0", 64), &bad)
	if !errors.Is(err, ErrStageLockMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	if bad.Len() != 0 {
		t.Fatalf("%d payload bytes reached the writer despite the mismatch", bad.Len())
	}

	if _, _, err := f.ex.StageBuildFor(context.Background(), sha, "not-a-hash", &bad); err == nil {
		t.Fatal("a malformed expected lock was accepted")
	}
	// the empty expectation is StageBuild
	var plain bytes.Buffer
	if l, _, err := f.ex.StageBuildFor(context.Background(), sha, "", &plain); err != nil || l != want {
		t.Fatalf("no expectation: %q %v", l, err)
	}
	// (after an aborted call the VM-side temp dir may remain: the ssh process is killed, which the wrapper's EXIT
	// trap cannot see; the test VM is restored per job. Not asserted here.)
}

func TestStageBuildStopsWhenTheWriterFails(t *testing.T) {
	f := newStageFixture(t)
	t.Setenv("FAKE_NPM_MODE", "big")
	sha := f.commitProject(t, map[string]string{"package.json": `{"name":"app"}`, "package-lock.json": lockOK})
	w := &failingWriter{}
	done := make(chan error, 1)
	go func() { _, _, err := f.ex.StageBuildFor(context.Background(), sha, "", w); done <- err }()
	select {
	case err := <-done:
		if err == nil || w.n == 0 {
			t.Fatalf("err %v after %d writes", err, w.n)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("StageBuildFor kept running after its writer failed")
	}
}

func TestRemoteExitErrorIsTyped(t *testing.T) {
	f := newStageFixture(t)
	// a commit that is not in the VM's repository is exit 5 (an infrastructure error)
	_, _, err := f.ex.StageBuild(context.Background(), strings.Repeat("a", 40), &bytes.Buffer{})
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != 5 {
		t.Fatalf("want an *ExitError with code 5, got %T %v", err, err)
	}
	if !strings.HasPrefix(ee.Error(), "remote command failed (exit 5): ") {
		t.Fatalf("text changed: %q", ee.Error())
	}
}
