package broker

import (
	"embed"
	"strings"

	"aigate/internal/registrymsg"
)

// Project templates (decision D8). The file texts are code constants; the only
// thing substituted is the project name, and only after it passed the name
// rule (^[a-z][a-z0-9-]{1,39}$), so no request text ever becomes file content.
// The description a user types goes to GitLab's project description field,
// never into a file.

// File is one template file (the GitLab client's CommitFile).
type File = CommitFile

const nameMarker = "@@NAME@@"

type tmplFile struct{ path, content string }

// expoFS holds the files of the expo template (the lockfile is too large for a
// string constant). It is part of the binary: no file is read at run time and no
// request text reaches it; only the name marker is replaced.
//
//go:embed all:templatedata/expo
var expoFS embed.FS

// expoPaths is the commit order of the expo template; README.md is first.
var expoPaths = []string{
	"README.md", ".gitignore", "package.json", "package-lock.json", "app.json", "eas.json", "tsconfig.json",
	"index.ts", "App.tsx", "src/greeting.ts", "src/greeting.test.ts", ".aigate.yml",
	".github/workflows/check.yml", ".github/workflows/eas-build.yml",
}

func expoFiles() []tmplFile {
	out := make([]tmplFile, 0, len(expoPaths))
	for _, p := range expoPaths {
		b, err := expoFS.ReadFile("templatedata/expo/" + p)
		if err != nil {
			panic("broker: expo template file missing: " + p) // a build-time embed, never a run-time condition
		}
		out = append(out, tmplFile{p, string(b)})
	}
	return out
}

// Order matters: README.md is first because it creates `main` on the empty
// project (see GitLab.CommitFiles).
var templateSets = map[string][]tmplFile{
	"basic": {
		{"README.md", "# " + nameMarker + "\n\nA project created by aigate.\n\nThis template has one smoke check only (README.md is not empty), so the gate can run.\nIt proves nothing about your code: add real checks to `.aigate.yml` (or use the go template)\nbefore relying on the gate or on automatic merging.\n"},
		{".gitignore", ".aigate/\n.DS_Store\n*.log\n*.tmp\n"},
		{".aigate.yml", "version: 1\nprotected:\n  - \".aigate.yml\"\nchecks:\n  - id: readme\n    adapter: exit-code\n    command: \"test -s README.md\"\n    required: true\n    timeout: 30s\n"},
	},
	"go": {
		{"README.md", "# " + nameMarker + "\n\nA Go project created by aigate.\n\n    go vet ./...\n    go test ./...\n    go build ./...\n"},
		{".gitignore", ".aigate/\n/" + nameMarker + "\n*.test\n*.out\n.DS_Store\n"},
		{"go.mod", "module " + nameMarker + "\n\ngo 1.21\n"},
		{"main.go", "package main\n\nimport \"fmt\"\n\n// Greeting is the text main prints.\nfunc Greeting() string {\n\treturn \"hello\"\n}\n\nfunc main() {\n\tfmt.Println(Greeting())\n}\n"},
		{"main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestGreeting(t *testing.T) {\n\tif Greeting() != \"hello\" {\n\t\tt.Fatal(\"unexpected greeting\")\n\t}\n}\n"},
		{".aigate.yml", "version: 1\nprotected:\n  - \"**/*_test.go\"\n  - \"go.mod\"\n  - \".aigate.yml\"\nchecks:\n" +
			"  - id: unit\n    preset: go\n    required: true\n" +
			"  - id: vet\n    adapter: exit-code\n    command: go vet ./...\n    required: true\n" +
			"  - id: build\n    adapter: exit-code\n    command: go build ./...\n    required: true\n"},
	},
	"python": {
		{"README.md", "# " + nameMarker + "\n\nA Python project created by aigate (standard library and pytest only).\n\n    python -m pytest -q\n\nThe checks run on a machine without secrets. Third-party packages are not installed there\nunless you add an install step to `.aigate.yml`.\n"},
		{".gitignore", ".aigate/\n__pycache__/\n*.pyc\n.pytest_cache/\n.venv/\n.DS_Store\n"},
		{"pytest.ini", "[pytest]\npythonpath = .\ntestpaths = .\n"},
		{"app.py", "def greeting() -> str:\n    \"\"\"The text the program prints.\"\"\"\n    return \"hello\"\n\n\nif __name__ == \"__main__\":\n    print(greeting())\n"},
		{"test_app.py", "from app import greeting\n\n\ndef test_greeting():\n    assert greeting() == \"hello\"\n"},
		{".aigate.yml", "version: 1\nprotected:\n  - \"test_*.py\"\n  - \"**/test_*.py\"\n  - \"pytest.ini\"\n  - \".aigate.yml\"\nchecks:\n" +
			"  - id: unit\n    preset: pytest\n    required: true\n" +
			"  - id: compile\n    adapter: exit-code\n    command: python -m compileall -q .\n    required: true\n"},
	},
	"node": {
		{"README.md", "# " + nameMarker + "\n\nA Node.js project created by aigate (built-in test runner, no dependencies).\n\n    node --test\n\nThe checks run on a machine without secrets. Add `npm ci` as a setup step in `.aigate.yml`\nbefore using third-party packages.\n"},
		{".gitignore", ".aigate/\nnode_modules/\n*.log\n.DS_Store\n"},
		{"package.json", "{\n  \"name\": \"" + nameMarker + "\",\n  \"version\": \"0.0.0\",\n  \"private\": true,\n  \"scripts\": {\n    \"test\": \"node --test\"\n  },\n  \"engines\": {\n    \"node\": \">=22\"\n  }\n}\n"},
		{"index.js", "function greeting() {\n  return 'hello';\n}\n\nmodule.exports = { greeting };\n\nif (require.main === module) {\n  console.log(greeting());\n}\n"},
		{"index.test.js", "const test = require('node:test');\nconst assert = require('node:assert');\nconst { greeting } = require('./index.js');\n\ntest('greeting', () => {\n  assert.strictEqual(greeting(), 'hello');\n});\n"},
		{".aigate.yml", "version: 1\nprotected:\n  - \"**/*.test.js\"\n  - \"package.json\"\n  - \".aigate.yml\"\nchecks:\n" +
			"  - id: unit\n    adapter: junit\n    command: [node, --test, --test-reporter=junit, \"--test-reporter-destination=${AIGATE_JUNIT}\"]\n    required: true\n"},
	},
}

// TemplateFiles returns the files of template for project name, README.md
// first. It returns nil for an unknown template or a name that does not fit
// the name rule.
func TemplateFiles(template, name string) []File {
	set, ok := templateSets[template]
	if template == "expo" {
		set, ok = expoFiles(), true
	}
	if !ok || !registrymsg.ValidName(name) {
		return nil
	}
	out := make([]File, 0, len(set))
	for _, f := range set {
		out = append(out, File{Path: f.path, Content: strings.ReplaceAll(f.content, nameMarker, name)})
	}
	return out
}
