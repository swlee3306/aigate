package steps

import (
	"os"
	"testing"
)

func TestAutoSuccessorReadsTheParentsNextRecord(t *testing.T) {
	dir := t.TempDir()
	if _, ok := AutoSuccessor(dir, 5); ok {
		t.Fatal("a successor without a record")
	}
	if err := os.WriteFile(autoNextPath(dir, 5), []byte(`{"child":9}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, ok := AutoSuccessor(dir, 5); !ok || c != 9 {
		t.Fatalf("successor = %d %v", c, ok)
	}
}

func TestAutoSuccessorIgnoresUnreadableOrSelfRecords(t *testing.T) {
	dir := t.TempDir()
	for body, id := range map[string]int64{`not json`: 1, `{"child":0}`: 2, `{"child":3}`: 3, `{"child":4,"x":1}`: 4} {
		if err := os.WriteFile(autoNextPath(dir, id), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if c, ok := AutoSuccessor(dir, id); ok {
			t.Fatalf("%s accepted as %d", body, c)
		}
	}
}
