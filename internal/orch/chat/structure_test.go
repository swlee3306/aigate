package chat

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The prompt-injection guarantee is structural (docs/62): nothing reachable from
// this package can change a task, an approval, the registry, the policy or the
// configuration, write a file, start a process or open a connection. These
// tests pin that by reading the package's own source.

func nonTestFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	fset := token.NewFileSet()
	ents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*ast.File{}
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", n), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		out[n] = f
	}
	if len(out) == 0 {
		t.Fatal("no source files found")
	}
	return out
}

func TestImportsAreAnExactAllowlist(t *testing.T) {
	allowed := map[string]bool{
		"bytes": true, "context": true, "crypto/rand": true, "encoding/hex": true, "encoding/json": true, "errors": true, "fmt": true,
		"io": true, "io/fs": true, "os": true, "path": true, "path/filepath": true, "regexp": true, "strings": true, "sync": true,
		"time": true, "unicode": true, "unicode/utf8": true,
		// the only in-repo packages: the chat tables' types and the shared masking rules
		"aigate/internal/orch/store": true, "aigate/internal/redact": true,
	}
	forbidden := []string{"aigate/internal/orch/broker", "aigate/internal/orch/machine", "aigate/internal/orch/approvals", "aigate/internal/registrymsg",
		"aigate/internal/orch/publish", "aigate/internal/orch/policy", "aigate/internal/orch/keys", "aigate/internal/orch/clone", "aigate/internal/orch/remove",
		"aigate/internal/orch/refine", "aigate/internal/orch/steps", "aigate/internal/ledger", "aigate/internal/gate", "aigate/internal/broker",
		"net", "net/http", "os/exec", "syscall", "plugin", "unsafe", "reflect", "database/sql"}
	for name, f := range nonTestFiles(t) {
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			if !allowed[p] {
				t.Errorf("%s imports %q, which is not on the allowlist", name, p)
			}
			for _, bad := range forbidden {
				if p == bad {
					t.Errorf("%s imports forbidden package %q", name, p)
				}
			}
		}
	}
}

func TestOnlyReadSelectorsOfOsAndFilepath(t *testing.T) {
	okOS := map[string]bool{"Stat": true, "Open": true, "ReadDir": true, "FileInfo": true, "File": true, "SameFile": true}
	okFP := map[string]bool{"Join": true, "EvalSymlinks": true, "Rel": true, "WalkDir": true, "ToSlash": true, "FromSlash": true, "Separator": true, "IsAbs": true}
	for name, f := range nonTestFiles(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			switch id.Name {
			case "os":
				if !okOS[sel.Sel.Name] {
					t.Errorf("%s uses os.%s", name, sel.Sel.Name)
				}
			case "filepath":
				if !okFP[sel.Sel.Name] {
					t.Errorf("%s uses filepath.%s", name, sel.Sel.Name)
				}
			}
			return true
		})
	}
}

func TestNoWriteCapableMethodIsEverCalled(t *testing.T) {
	forbidden := map[string]bool{
		// task, approval, session and registry writes of the store
		"Transition": true, "TransitionWith": true, "CreateTask": true, "CreateTaskLimited": true, "RetryFailed": true,
		"AddApproval": true, "ApproveApproval": true, "RejectApproval": true, "ResolveAndAdvance": true,
		"SetPolicyHash": true, "SetHeadSHA": true, "SetVerdict": true, "CreateSession": true, "DeleteSession": true,
		"PutIdempotent": true, "EnsureMinNextTaskID": true, "ReleaseClaims": true, "PurgeExpired": true,
		// file system and process writes
		"WriteFile": true, "Create": true, "CreateTemp": true, "Remove": true, "RemoveAll": true, "Rename": true, "Mkdir": true,
		"MkdirAll": true, "Chmod": true, "Chown": true, "Truncate": true, "Symlink": true, "Link": true, "OpenFile": true,
		"Command": true, "CommandContext": true, "Exec": true, "Start": true, "Dial": true, "DialContext": true, "ListenAndServe": true,
		"Setenv": true, "Write": true, "WriteString": true,
	}
	// the Store interface of this package is the only door to the database: it names
	// the chat table methods and nothing else
	allowedStore := map[string]bool{"CreateChatConversation": true, "GetChatConversation": true, "ListChatConversations": true,
		"ListChatMessages": true, "AppendChatMessages": true, "DeleteChatConversation": true, "PurgeChatBefore": true}
	allowedReader := map[string]bool{"ListTasks": true, "GetTask": true, "Events": true, "PendingApprovals": true}
	for name, f := range nonTestFiles(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				if forbidden[x.Sel.Name] {
					// strings.Builder.WriteString/WriteByte/Grow build text in memory: allowed only on a Builder
					if (x.Sel.Name == "Write" || x.Sel.Name == "WriteString") && isBuilderCall(x) {
						return true
					}
					t.Errorf("%s calls .%s", name, x.Sel.Name)
				}
			case *ast.InterfaceType:
			}
			return true
		})
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, sp := range gd.Specs {
				ts, ok := sp.(*ast.TypeSpec)
				if !ok {
					continue
				}
				it, ok := ts.Type.(*ast.InterfaceType)
				if !ok {
					continue
				}
				for _, m := range it.Methods.List {
					for _, nm := range m.Names {
						switch ts.Name.Name {
						case "Store":
							if !allowedStore[nm.Name] {
								t.Errorf("Store interface has %s", nm.Name)
							}
						case "Reader":
							if !allowedReader[nm.Name] {
								t.Errorf("Reader interface has %s", nm.Name)
							}
						}
					}
				}
			}
		}
	}
}

// isBuilderCall: b.WriteString(...) where b is a strings.Builder variable named b.
func isBuilderCall(x *ast.SelectorExpr) bool {
	id, ok := x.X.(*ast.Ident)
	return ok && id.Name == "b"
}

func TestBrokerDoorHasNoOpName(t *testing.T) {
	// this package never names a broker op except the two read-class ones
	seen := map[string]bool{}
	for _, f := range nonTestFiles(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Broker" || len(call.Args) < 2 {
				return true
			}
			if lit, ok := call.Args[1].(*ast.BasicLit); ok {
				v, _ := strconv.Unquote(lit.Value)
				seen[v] = true
			} else {
				t.Errorf("a broker call with a non-literal op")
			}
			return true
		})
	}
	var got []string
	for k := range seen {
		got = append(got, k)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "chat_status,chat_turn" {
		t.Fatalf("broker ops named: %v", got)
	}
}
