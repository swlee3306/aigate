package broker

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// rollbackV6Script is the docs/10 20장 registry edit for a rollback to a
// broker before docs/42 (kept in sync by hand): drop the four switch fields of
// every project and set version 5, atomically, keeping owner and mode.
const rollbackV6Script = `import json, os, sys
p = sys.argv[1]
with open(p, encoding="utf-8") as f:
    r = json.load(f)
if r.get("version") != 6:
    sys.exit("not a version 6 registry: nothing changed")
n = 0
for x in r["projects"]:
    for k in ("pr", "review_openai", "review_claude", "review_codex"):
        if k in x:
            del x[k]
            n += 1
r["version"] = 5
st = os.stat(p)
tmp = p + ".rollback-tmp"
fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
with os.fdopen(fd, "w", encoding="utf-8") as f:
    json.dump(r, f, ensure_ascii=False, separators=(",", ":"))
    f.write("\n")
    f.flush()
    os.fsync(f.fileno())
os.chown(tmp, st.st_uid, st.st_gid)
os.replace(tmp, p)
dfd = os.open(os.path.dirname(p) or ".", os.O_RDONLY)
os.fsync(dfd)
os.close(dfd)
print("removed", n, "switch fields; version 5")
`

// The runbook edit turns a v6 registry with switches into one the W3h strict
// loader (registryV5) accepts, with every other member unchanged; a second run
// refuses; the current broker migrates the result to v6 again (switches gone:
// all on).
func TestRunbookRollbackV6ToV5(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	// the docs carry the same script
	doc, err := os.ReadFile("../../docs/10-OPERATIONS-orchestrator.md")
	if err != nil || !strings.Contains(string(doc), strings.TrimSuffix(rollbackV6Script, "\n")) {
		t.Fatalf("docs/10 20장 does not carry the tested script (%v)", err)
	}
	dir := stateDirFor(t)
	writeRegFile(t, dir, v5Of(v4Rich), 0o600)
	st := mustOpen(t, dir, LegacySource{})
	off, on := false, true
	if err := st.Update(func(r *Registry) error {
		r.Projects[0].PR, r.Projects[0].ReviewOpenAI = &off, &on
		r.Projects[2].ReviewCodex = &off
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// docs/52: the live file is v8; a rollback to the docs/42 broker restores
	// registry.json.v6.bak, which (with no group record) is this file with
	// version 6. The docs/10 edit then works on that v6 file.
	before := bytes.Replace(mustMarshalRegistry(st.Snapshot()), []byte(`"version":10`), []byte(`"version":6`), 1)
	reg := writeRegFile(t, stateDirFor(t), string(before), 0o600)
	run := func() (string, error) {
		cmd := exec.Command(py, "-I", "-", reg)
		cmd.Stdin = strings.NewReader(rollbackV6Script)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(); err != nil || !strings.Contains(out, "removed 3 switch fields; version 5") {
		t.Fatalf("script: %v %q", err, out)
	}
	after := readFile(t, reg)
	if fi, _ := os.Stat(reg); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	dec := json.NewDecoder(bytes.NewReader(after))
	dec.DisallowUnknownFields()
	var old registryV5
	if dec.Decode(&old) != nil || old.Version != 5 {
		t.Fatalf("not a W3h registry: %s", after)
	}
	var a, b map[string]any
	json.Unmarshal(before, &b)
	json.Unmarshal(after, &a)
	for _, row := range b["projects"].([]any) {
		for _, k := range []string{"pr", "review_openai", "review_claude", "review_codex"} {
			delete(row.(map[string]any), k)
		}
	}
	b["version"] = float64(5)
	if jsonOf(t, a) != jsonOf(t, b) {
		t.Fatalf("the edit changed more than the switches and the version:\n%s\n%s", before, after)
	}
	if out, err := run(); err == nil || !strings.Contains(out, "nothing changed") || !bytes.Equal(after, readFile(t, reg)) {
		t.Fatalf("second run: %v %q", err, out)
	}
}
