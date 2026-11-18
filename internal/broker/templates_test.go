package broker

import (
	"aigate/internal/registrymsg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aigate/internal/config"
)

func TestTemplatesParseWithGateConfig(t *testing.T) {
	for _, tpl := range []string{"basic", "go", "python", "node", "expo"} {
		files := TemplateFiles(tpl, "my-app")
		if len(files) == 0 || files[0].Path != "README.md" {
			t.Fatalf("%s: README.md must come first: %v", tpl, files)
		}
		var yml string
		for _, f := range files {
			if f.Path == ".aigate.yml" {
				yml = f.Content
			}
		}
		cfg, err := config.Parse([]byte(yml))
		if err != nil {
			t.Fatalf("%s: .aigate.yml does not parse: %v", tpl, err)
		}
		hasProtected := false
		for _, p := range cfg.Protected {
			hasProtected = hasProtected || p == ".aigate.yml"
		}
		if !hasProtected {
			t.Fatalf("%s: .aigate.yml must protect itself: %v", tpl, cfg.Protected)
		}
		if tpl == "go" {
			ids := map[string]config.Check{}
			for _, c := range cfg.Checks {
				ids[c.ID] = c
			}
			for _, id := range []string{"unit", "vet", "build"} {
				if c, ok := ids[id]; !ok || !c.Required {
					t.Fatalf("go: check %s missing or not required: %+v", id, cfg.Checks)
				}
			}
			if ids["unit"].Preset != "go" {
				t.Fatal("unit must use the go preset")
			}
			for _, want := range []string{"**/*_test.go", "go.mod", ".aigate.yml"} {
				found := false
				for _, p := range cfg.Protected {
					found = found || p == want
				}
				if !found {
					t.Fatalf("go: %s not protected: %v", want, cfg.Protected)
				}
			}
		}
	}
}

func TestGoTemplateVetsAndTests(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go tool")
	}
	dir := t.TempDir()
	for _, f := range TemplateFiles("go", "my-app") {
		p := filepath.Join(dir, f.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.Content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"vet", "./..."}, {"test", "./..."}, {"build", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GOTOOLCHAIN=local")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
}

func TestTemplateContentFixed(t *testing.T) {
	// only the validated name is substituted: two different names yield the
	// same files except where the name stands
	const a, b = "alpha-one", "beta-two-xx"
	for _, tpl := range []string{"basic", "go", "python", "node", "expo"} {
		fa, fb := TemplateFiles(tpl, a), TemplateFiles(tpl, b)
		if len(fa) != len(fb) {
			t.Fatalf("%s: file sets differ", tpl)
		}
		for i := range fa {
			if fa[i].Path != fb[i].Path || strings.Contains(fa[i].Path, a) {
				t.Fatalf("%s: path depends on the name: %s", tpl, fa[i].Path)
			}
			if strings.ReplaceAll(fa[i].Content, a, "NAME") != strings.ReplaceAll(fb[i].Content, b, "NAME") {
				t.Fatalf("%s %s: content differs beyond the name", tpl, fa[i].Path)
			}
		}
	}
	// an unsafe or unknown input yields nothing (no file text from a request)
	for _, bad := range []string{"", "A", "a", "x\nmodule evil", "../x", "a b", "a\"b", "a;b", strings.Repeat("a", 41)} {
		if TemplateFiles("go", bad) != nil || TemplateFiles("basic", bad) != nil {
			t.Fatalf("name %q accepted", bad)
		}
	}
	if TemplateFiles("rust", "ok-name") != nil || TemplateFiles("", "ok-name") != nil {
		t.Fatal("unknown template accepted")
	}
	// every file passes the GitLab client's own file rules (<= 20 files, paths, size, text)
	for _, tpl := range []string{"basic", "go", "python", "node", "expo"} {
		var cf []CommitFile
		for _, f := range TemplateFiles(tpl, "ok-name") {
			cf = append(cf, f)
		}
		if !validCommitFiles(cf) {
			t.Fatalf("%s: files rejected by the client rules", tpl)
		}
	}
	// the template text is a code constant: it never reads the environment or request text
	t.Setenv("USER_TEXT", "injected")
	for _, f := range TemplateFiles("go", "ok-name") {
		if strings.Contains(f.Content, "injected") {
			t.Fatal("environment text in template")
		}
	}
}

// A project made from any template must give the gate at least one required
// check, or its first task ends in verification_incomplete (seen on the real
// server with W3d-1 task 49).
func TestEveryTemplateHasARequiredCheck(t *testing.T) {
	for _, tpl := range registrymsg.Templates {
		var yml string
		for _, f := range TemplateFiles(tpl, "demo-app") {
			if f.Path == ".aigate.yml" {
				yml = f.Content
			}
		}
		if strings.Contains(yml, "checks: []") || !strings.Contains(yml, "required: true") {
			t.Errorf("%s: .aigate.yml has no required check:\n%s", tpl, yml)
		}
	}
}

// The gate leaves .aigate/ (its reports) in the clone after a task. Without an
// ignore rule that makes every project "dirty" and blocks the repository sync.
func TestEveryTemplateIgnoresTheGateReportFolder(t *testing.T) {
	for _, tpl := range registrymsg.Templates {
		found := false
		for _, f := range TemplateFiles(tpl, "demo-app") {
			if f.Path == ".gitignore" && strings.Contains("\n"+f.Content, "\n.aigate/\n") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: .gitignore does not list .aigate/", tpl)
		}
	}
}

// The expo template: embedded files, a lockfile larger than the usual file cap,
// secrets only in the workflow that never runs on pull requests.
func TestExpoTemplate(t *testing.T) {
	files := TemplateFiles("expo", "my-app")
	if len(files) != len(expoPaths) || files[0].Path != "README.md" {
		t.Fatalf("unexpected file set: %d files, first %q", len(files), files[0].Path)
	}
	got := map[string]string{}
	for _, f := range files {
		got[f.Path] = f.Content
		if strings.Contains(f.Content, nameMarker) {
			t.Fatalf("%s: name marker left in the content", f.Path)
		}
	}
	for _, p := range []string{"package.json", "package-lock.json", "app.json"} {
		if !strings.Contains(got[p], "my-app") {
			t.Fatalf("%s does not carry the project name", p)
		}
	}
	lock := got["package-lock.json"]
	if len(lock) <= maxFileBytes || len(lock) > maxLockfileBytes {
		t.Fatalf("lockfile size %d should be above the normal cap and within the lockfile cap", len(lock))
	}
	var cf []CommitFile
	for _, f := range files {
		cf = append(cf, f)
	}
	if !validCommitFiles(cf) {
		t.Fatal("expo files rejected by the client rules")
	}
	// the lockfile cap is for that one path only
	if validCommitFiles([]CommitFile{{Path: "big.txt", Content: lock}}) {
		t.Fatal("a big file other than the lockfile was accepted")
	}
	cfg, err := config.Parse([]byte(got[".aigate.yml"]))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".github/**", "package.json", "package-lock.json", "eas.json", "app.json", "**/*.test.ts", ".aigate.yml"} {
		found := false
		for _, p := range cfg.Protected {
			found = found || p == want
		}
		if !found {
			t.Fatalf("%s is not protected: %v", want, cfg.Protected)
		}
	}
	// the secret is read only by the workflow that does not run on pull requests
	if strings.Contains(got[".github/workflows/check.yml"], "secrets.") {
		t.Fatal("the pull request workflow reads a secret")
	}
	eas := got[".github/workflows/eas-build.yml"]
	if strings.Contains(eas, "pull_request") || !strings.Contains(eas, "secrets.EXPO_TOKEN") || !strings.Contains(eas, "workflow_dispatch") {
		t.Fatalf("eas-build.yml triggers or secret use are wrong:\n%s", eas)
	}
	if !strings.Contains(got[".github/workflows/check.yml"], "pull_request") {
		t.Fatal("check.yml does not run on pull requests")
	}
}

// expo has GitHub Actions files only: GitLab refuses it before any ID is burnt.
func TestExpoTemplateRefusedOnGitLab(t *testing.T) {
	if code := createProviderRules(createProjectArgs{Template: "expo", GroupPath: "grp"}, Provider{Kind: "gitlab"}); code != "not_supported_for_provider" {
		t.Fatalf("gitlab + expo: %q", code)
	}
	if code := createProviderRules(createProjectArgs{Template: "node", GroupPath: "grp"}, Provider{Kind: "gitlab"}); code != "" {
		t.Fatalf("gitlab + node: %q", code)
	}
}
