package main

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every template parses, is named after its folder, and stays usable as a
// skill: a broken one would be left out of the list without a word.
func TestSkillTemplates(test *testing.T) {
	folders, _ := fs.ReadDir(skillTemplateFiles, "templates/skills")
	templates := skillTemplates()

	if len(templates) != len(folders) || len(templates) < 9 {
		test.Fatalf("%d templates from %d folders", len(templates), len(folders))
	}

	for position, template := range templates {
		if template.Name != folders[position].Name() {
			test.Errorf("template %q is in folder %q", template.Name, folders[position].Name())
		}

		if !skillNamePattern.MatchString(template.Name) {
			test.Errorf("template %q is not a usable skill name", template.Name)
		}

		// The shape small models follow best: when to use it in the
		// description, and where to stop at the end. The length is well
		// under maxDescriptionBytes.
		if !strings.Contains(template.Description, "Use when:") || len(template.Description) > 130 || !strings.Contains(template.Instructions, "\nDone when: ") {
			test.Errorf("template %q lacks a short \"Use when:\" description or a \"Done when:\" line", template.Name)
		}

		// Templates are for any project, so they name nothing of this one,
		// nor assume the default branch is main.
		for _, projectWord := range []string{"main...", "gofmt", "go test", "go vet", "go build", "package main", "source/", "llama"} {
			if strings.Contains(template.Instructions+template.Description, projectWord) {
				test.Errorf("template %q names %q", template.Name, projectWord)
			}
		}
	}
}

func TestAddSkillTemplate(test *testing.T) {
	projectDirectory := test.TempDir()
	skillStore = NewSkillStore(projectDirectory, SkillsConfig{})
	defer func() { skillStore = nil }()

	if err := addSkillTemplate("debug"); err != nil {
		test.Fatal(err)
	}

	if content := readTestFile(test, skillsPath(projectDirectory, "debug"), skillFileName); !strings.Contains(content, "name: debug") {
		test.Fatalf("SKILL.md %q", content)
	}

	// A skill of the same name is never replaced.
	if addSkillTemplate("debug") == nil {
		test.Error("the template replaced the project's skill")
	}

	if addSkillTemplate("no-such-template") == nil {
		test.Error("an unknown template was added")
	}
}

// The viewer reads text files of the project and nothing else.
func TestViewFile(test *testing.T) {
	projectDirectory := test.TempDir()
	outsideDirectory := test.TempDir()
	app := &App{directory: projectDirectory}

	if err := os.MkdirAll(filepath.Join(projectDirectory, "src"), 0o755); err != nil {
		test.Fatal(err)
	}

	writeTestFile(test, projectDirectory, "src/main.go", "package main\n")
	writeTestFile(test, projectDirectory, "image.bin", "\x01\x00\x02")
	writeTestFile(test, outsideDirectory, "secret.txt", "secret")
	writeTestFile(test, projectDirectory, "large.txt", strings.Repeat("\x00", maxViewedFileBytes+1))

	if err := os.Symlink(filepath.Join(outsideDirectory, "secret.txt"), filepath.Join(projectDirectory, "link.txt")); err != nil {
		test.Fatal(err)
	}

	cases := []struct {
		path       string
		wantStatus int
	}{
		{"src/main.go", http.StatusOK},
		{filepath.Join(projectDirectory, "src", "main.go"), http.StatusOK},
		{"image.bin", http.StatusUnsupportedMediaType},
		{"src", http.StatusBadRequest},
		{"missing.go", http.StatusNotFound},
		{"../" + filepath.Base(outsideDirectory) + "/secret.txt", http.StatusForbidden},
		{filepath.Join(outsideDirectory, "secret.txt"), http.StatusForbidden},
		{"link.txt", http.StatusForbidden},
		{"large.txt", http.StatusRequestEntityTooLarge},
		{"", http.StatusBadRequest},
	}

	for _, testCase := range cases {
		recorder := httptest.NewRecorder()
		app.handleViewFile(recorder, httptest.NewRequest("GET", "/file?path="+url.QueryEscape(testCase.path), nil))

		if recorder.Code != testCase.wantStatus {
			test.Errorf("%q: status %d, want %d (%s)", testCase.path, recorder.Code, testCase.wantStatus, recorder.Body.String())
		}

		if testCase.wantStatus == http.StatusOK && recorder.Body.String() != "package main\n" {
			test.Errorf("%q: body %q", testCase.path, recorder.Body.String())
		}
	}

	// HEAD says whether a bare name is a file, without sending it.
	for path, wantStatus := range map[string]int{"src/main.go": http.StatusOK, "Node.js": http.StatusNotFound} {
		recorder := httptest.NewRecorder()
		app.handleViewFile(recorder, httptest.NewRequest("HEAD", "/file?path="+url.QueryEscape(path), nil))

		if recorder.Code != wantStatus || (wantStatus == http.StatusOK && recorder.Body.Len() != 0) {
			test.Errorf("HEAD %q: status %d, %d bytes", path, recorder.Code, recorder.Body.Len())
		}
	}
}
