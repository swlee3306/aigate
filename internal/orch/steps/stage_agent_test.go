package steps

// The streaming join of stage-build and stage-store with the REAL vm.AgentVM and the real agent-runner (run
// locally through the vm package's fake ssh), the producer being a fake builder: ssh, pipes and processes are
// real, so a leaked process or goroutine would show.

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aigate/internal/orch/store"
	"aigate/internal/orch/vm"
)

type realAgent struct {
	vm    *vm.AgentVM
	cache string
}

func newRealAgent(t *testing.T, conf string) *realAgent {
	t.Helper()
	sb, _ := filepath.EvalSymlinks(t.TempDir())
	wrapper, _ := filepath.Abs("../../../infra/agent-runner/agent-runner")
	src, err := os.ReadFile("../vm/testdata/fakessh.sh")
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(sb, "cache", "npm")
	confPath := filepath.Join(sb, "agent-runner.conf")
	writeFile(t, sb, "agent-runner.conf", fmt.Sprintf("ROOT=%s/work\nCACHE_ROOT=%s\nSTAGE_MIN_FREE_KB=1\n%s\n", sb, cache, conf))
	hdr := fmt.Sprintf("#!/bin/sh\nAGENT_RUNNER=%s\nAGENT_RUNNER_CONF=%s\nexport AGENT_RUNNER AGENT_RUNNER_CONF\n", wrapper, confPath)
	writeFile(t, sb, "fakessh.sh", hdr+strings.TrimPrefix(string(src), "#!/bin/sh\n"))
	if err := os.Chmod(filepath.Join(sb, "fakessh.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, sb, "known_hosts", "agent-vm ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest\n")
	return &realAgent{cache: cache, vm: &vm.AgentVM{Host: "agent-vm", KeyPath: filepath.Join(sb, "id"), KnownHosts: filepath.Join(sb, "known_hosts"),
		SSHBin: filepath.Join(sb, "fakessh.sh"), ConnectTimeout: 5 * time.Second, Grace: 10 * time.Second}}
}

func cacheTar(t *testing.T, bodySize int) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	add := func(name string, typ byte, body []byte) {
		h := &tar.Header{Name: name, Typeflag: typ, Mode: 0o644, ModTime: time.Unix(1700000000, 0)}
		if typ == tar.TypeDir {
			h.Mode = 0o755
		} else {
			h.Size = int64(len(body))
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			w.Write(body)
		}
	}
	add("./", tar.TypeDir, nil)
	add("./_cacache/", tar.TypeDir, nil)
	big := make([]byte, bodySize)
	for i := range big {
		big[i] = byte(i * 7)
	}
	add("./_cacache/content-v2/blob", tar.TypeReg, big)
	add("./_cacache/index-v5/entry", tar.TypeReg, []byte("index"))
	w.Close()
	return b.Bytes()
}

func provider(t *testing.T) *Provider {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "o.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := DefaultConfig()
	cfg.Agent, cfg.Test, cfg.ReportDir, cfg.AgentStage = &fakeAgent{}, &fakeTest{}, t.TempDir(), StageOff
	p, err := NewProvider(st, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func settledGoroutines(base int) bool {
	for i := 0; i < 100; i++ {
		if runtime.NumGoroutine() <= base {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func TestStreamWithTheRealAgentStoresTheExactBytes(t *testing.T) {
	ra := newRealAgent(t, "")
	tb := cacheTar(t, 3<<20)
	sx := newStageExec(0)
	sx.data = tb
	h := sum("lock for the stream test")
	p := provider(t)
	if res := p.stream(context.Background(), ra.vm, sx, strings.Repeat("a", 40), h); res != "" {
		t.Fatalf("result %q", res)
	}
	got, err := os.ReadFile(filepath.Join(ra.cache, h, "_cacache", "content-v2", "blob"))
	if err != nil || len(got) != 3<<20 {
		t.Fatalf("stored blob: %d bytes, %v", len(got), err)
	}
	sh := sha256.Sum256(got)
	exp := make([]byte, 3<<20)
	for i := range exp {
		exp[i] = byte(i * 7)
	}
	if sh != sha256.Sum256(exp) {
		t.Fatal("the stored content differs from what was streamed")
	}
	if have, err := ra.vm.StageHave(context.Background(), h); err != nil || !have {
		t.Fatalf("have: %v %v", have, err)
	}
}

func TestStreamWhenTheAgentRefusesStopsTheProducerAndLeaksNothing(t *testing.T) {
	// the agent VM has no room: stage-store exits 6 at once while the builder still has megabytes to send
	ra := newRealAgent(t, "STAGE_MIN_FREE_KB=100\nSTAGE_FREE_KB_OVERRIDE=10\n")
	sx := newStageExec(0)
	sx.data = cacheTar(t, 8<<20)
	h := sum("disk")
	p := provider(t)
	base := runtime.NumGoroutine()
	res := p.stream(context.Background(), ra.vm, sx, strings.Repeat("a", 40), h)
	if res != "skipped:disk" {
		t.Fatalf("result %q", res)
	}
	select {
	case <-sx.returned:
	default:
		t.Fatal("the producer was still running when stream returned")
	}
	sx.mu.Lock()
	werr := sx.writeErr
	sx.mu.Unlock()
	if werr == nil {
		t.Fatal("the producer was never stopped by the failing consumer (its writes all succeeded)")
	}
	if !settledGoroutines(base) {
		buf := make([]byte, 1<<16)
		t.Fatalf("goroutines: %d now, %d before\n%s", runtime.NumGoroutine(), base, buf[:runtime.Stack(buf, true)])
	}
	if _, err := os.Stat(filepath.Join(ra.cache, h)); err == nil {
		t.Fatal("something was stored")
	}
}

func TestStreamWhenTheProducerDiesMidTarStoresNothing(t *testing.T) {
	ra := newRealAgent(t, "")
	sx := newStageExec(0)
	sx.data = cacheTar(t, 4<<20)
	sx.buildErr, sx.failAfter = errors.New("ssh: connection reset"), 1<<20 // cut in the middle of a member
	h := sum("cut")
	p := provider(t)
	base := runtime.NumGoroutine()
	res := p.stream(context.Background(), ra.vm, sx, strings.Repeat("a", 40), h)
	if res != "failed:transfer_failed" {
		t.Fatalf("result %q", res)
	}
	if have, _ := ra.vm.StageHave(context.Background(), h); have {
		t.Fatal("a tar cut mid-member was stored as complete")
	}
	if !settledGoroutines(base) {
		t.Fatalf("goroutines: %d now, %d before", runtime.NumGoroutine(), base)
	}
}

func TestStreamContextCancelWithTheRealAgent(t *testing.T) {
	ra := newRealAgent(t, "")
	sx := newStageExec(0)
	sx.data = cacheTar(t, 4<<20)
	sx.buildErr, sx.failAfter, sx.block = errors.New("unused"), 1<<20, true // stalls after 1 MiB
	h := sum("cancel")
	p := provider(t)
	base := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan string, 1)
	go func() { done <- p.stream(ctx, ra.vm, sx, strings.Repeat("a", 40), h) }()
	select {
	case <-sx.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the build never started")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("stream did not return after the cancellation")
	}
	if have, _ := ra.vm.StageHave(context.Background(), h); have {
		t.Fatal("a cancelled transfer was stored")
	}
	if !settledGoroutines(base) {
		t.Fatalf("goroutines: %d now, %d before", runtime.NumGoroutine(), base)
	}
}
