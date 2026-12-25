package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A repository can commit links inside .focus. Focus never reads, writes
// or deletes through them: Wipe would otherwise empty the folder a linked
// images folder points to.
func TestFocusLinksAreRefused(test *testing.T) {
	root := test.TempDir()
	outside := filepath.Join(root, "outside")
	project := filepath.Join(root, "project")
	focusDirectory := filepath.Join(project, focusDirectoryName)

	for _, folder := range []string{outside, filepath.Join(focusDirectory, archiveDirectory)} {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			test.Fatal(err)
		}
	}

	writeTestFile(test, outside, "precious.txt", "keep me")
	writeTestFile(test, focusDirectory, filepath.Join(archiveDirectory, "session-20260101-000000.000.jsonl"), "")

	if err := os.Symlink(outside, filepath.Join(focusDirectory, imagesDirectory)); err != nil {
		test.Fatal(err)
	}

	session := &Session{path: filepath.Join(focusDirectory, "session.jsonl"), name: "session"}

	if _, err := session.WipeArchive(); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		test.Errorf("a wipe through a linked images folder: %v", err)
	}

	if _, err := os.Stat(filepath.Join(outside, "precious.txt")); err != nil {
		test.Fatalf("the wipe deleted outside the project: %v", err)
	}

	// A linked archive, and a linked session file.
	os.Remove(filepath.Join(focusDirectory, imagesDirectory))
	os.RemoveAll(filepath.Join(focusDirectory, archiveDirectory))
	os.Symlink(outside, filepath.Join(focusDirectory, archiveDirectory))

	if _, err := newArchivePath(project, "session-", ".jsonl"); err == nil {
		test.Error("a linked archive was used")
	}

	os.Symlink(filepath.Join(outside, "precious.txt"), filepath.Join(focusDirectory, "research.jsonl"))

	if _, _, err := OpenNamedSession(project, "research"); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		test.Errorf("a linked session was opened: %v", err)
	}

	if data, _ := os.ReadFile(filepath.Join(outside, "precious.txt")); string(data) != "keep me" {
		test.Errorf("the file behind the link changed: %q", data)
	}
}

// A config.json holding null is read as no settings, and a save then adds
// to it instead of panicking with the app's lock held.
func TestSaveIntoNullConfig(test *testing.T) {
	project := test.TempDir()
	os.Mkdir(filepath.Join(project, focusDirectoryName), 0o755)
	writeTestFile(test, project, filepath.Join(focusDirectoryName, "config.json"), "null")

	if err := saveConfigKey(project, "listen", "127.0.0.1:7879"); err != nil {
		test.Fatal(err)
	}

	config, err := loadConfig(project)

	if err != nil || config.Listen != "127.0.0.1:7879" {
		test.Errorf("after the save: %+v, %v", config.Listen, err)
	}
}

// An edit puts a file of its own at the path, so a hard link to a file
// elsewhere, such as a hook in .git, keeps that file as it was.
func TestEditLeavesHardLinkAlone(test *testing.T) {
	project := test.TempDir()
	writeTestFile(test, project, "hook", "old\n")

	if err := os.Link(filepath.Join(project, "hook"), filepath.Join(project, "notes.txt")); err != nil {
		test.Skip("no hard links here:", err)
	}

	if err := os.Chmod(filepath.Join(project, "notes.txt"), 0o640); err != nil {
		test.Fatal(err)
	}

	callTool(test, project, "focus__read", map[string]any{"path": "notes.txt"})

	if result := callTool(test, project, "focus__edit", map[string]any{"path": "notes.txt", "old_string": "old", "new_string": "new"}); strings.HasPrefix(result, "Error:") {
		test.Fatal(result)
	}

	hook, _ := os.ReadFile(filepath.Join(project, "hook"))
	notes, _ := os.ReadFile(filepath.Join(project, "notes.txt"))
	info, _ := os.Stat(filepath.Join(project, "notes.txt"))

	if string(hook) != "old\n" || string(notes) != "new\n" || info.Mode().Perm() != 0o640 {
		test.Errorf("hook %q, notes %q, mode %v", hook, notes, info.Mode().Perm())
	}
}

// An answer is sent to every page, so a page opened while the approved
// call still runs does not offer to answer it again.
func TestApprovalAnswerIsSent(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	test.Cleanup(session.Close)

	var agent *Agent
	var answers []Event

	agent = newProfileAgent(buildProfile, nil, directory, session, nil, func(event Event) {
		switch event.Type {
		case "approval_request":
			// Approve drops an answer that comes before ask waits for it.
			go func() {
				time.Sleep(50 * time.Millisecond)
				agent.Approve(event.ID, true)
			}()

		case "approval_answered":
			answers = append(answers, event)
		}
	})

	if result := agent.ask(test.Context(), ToolCall{ID: "call_1", Name: "focus__shell"}, "", ""); result != "" {
		test.Fatalf("the approved call got %q", result)
	}

	if len(answers) != 1 || answers[0].ID != "call_1" || !answers[0].Enabled {
		test.Errorf("answers sent: %+v", answers)
	}
}
