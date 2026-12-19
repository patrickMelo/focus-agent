package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProjectInstructions(test *testing.T) {
	directory := test.TempDir()
	agent := NewAgent(&Client{}, directory, "base prompt", nil, nil, func(Event) {})
	agent.isTrusted = true

	agent.loadProjectInstructions()

	if agent.systemPrompt != "base prompt" {
		test.Errorf("without the file: prompt %q", agent.systemPrompt)
	}

	writeTestFile(test, directory, instructionsFileName, "Use tabs.\n")
	agent.loadProjectInstructions()

	if !strings.HasPrefix(agent.systemPrompt, "base prompt\n\n## Project instructions") || !strings.HasSuffix(agent.systemPrompt, "\n\nUse tabs.") {
		test.Errorf("prompt with the file: %q", agent.systemPrompt)
	}

	longText := strings.Repeat("rule ", 5_000)
	writeTestFile(test, directory, instructionsFileName, longText)
	agent.loadProjectInstructions()

	if want := strings.TrimSpace(longText)[:maxInstructionsBytes] + instructionsCutNote; agent.projectInstructions != want || !strings.HasSuffix(agent.systemPrompt, want) {
		test.Errorf("a long file was cut to %d bytes, want %d", len(agent.projectInstructions), len(want))
	}

	// The cut falls inside the last é, which is left out whole.
	writeTestFile(test, directory, instructionsFileName, "x"+strings.Repeat("é", 10_000))
	agent.loadProjectInstructions()

	if want := "x" + strings.Repeat("é", (maxInstructionsBytes-1)/2) + instructionsCutNote; agent.projectInstructions != want {
		test.Errorf("a cut through a character ends with %q", agent.projectInstructions[len(agent.projectInstructions)-len(instructionsCutNote)-4:])
	}

	os.Remove(filepath.Join(directory, instructionsFileName))
	agent.loadProjectInstructions()

	if agent.systemPrompt != "base prompt" || agent.projectInstructions != "" {
		test.Errorf("after removing the file: prompt %q", agent.systemPrompt)
	}
}

// A link, as a cloned repository may bring, is never written through, and
// a pipe would block the save: both are refused and the target is left as
// it was.
func TestWriteProjectTextRefusesLinksAndPipes(test *testing.T) {
	directory := test.TempDir()
	outside := test.TempDir()

	writeTestFile(test, outside, "target.md", "kept")

	if err := os.Symlink(filepath.Join(outside, "target.md"), filepath.Join(directory, "link.md")); err != nil {
		test.Fatal(err)
	}

	if err := syscall.Mkfifo(filepath.Join(directory, "pipe.md"), 0o644); err != nil {
		test.Fatal(err)
	}

	for _, name := range []string{"link.md", "pipe.md"} {
		for _, content := range []string{"changed", ""} {
			done := make(chan error, 1)
			go func() { done <- writeProjectText(filepath.Join(directory, name), content) }()

			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "not a regular file") {
					test.Errorf("writing %q to %s: %v", content, name, err)
				}

			case <-time.After(5 * time.Second):
				test.Fatalf("writing %q to %s blocks", content, name)
			}
		}

		if _, err := os.Lstat(filepath.Join(directory, name)); err != nil {
			test.Errorf("%s is gone: %v", name, err)
		}
	}

	if kept := readTestFile(test, outside, "target.md"); kept != "kept" {
		test.Errorf("the link's target holds %q", kept)
	}
}

// AGENTS.md changed outside the page reaches the prompt between turns, and
// the pages are told; during a turn, the next check tries again.
func TestWatchProjectFiles(test *testing.T) {
	directory := test.TempDir()
	agent := NewAgent(&Client{}, directory, "base prompt", nil, nil, func(Event) {})
	agent.isTrusted = true
	app := &App{directory: directory, hub: NewHub(""), agent: agent, agents: map[string]*Agent{buildProfile: agent}}

	// A running turn holds the agent's lock.
	agent.mutex.Lock()
	go app.watchProjectFiles(test.Context(), time.Millisecond)

	// The watcher first takes the files as they are, before the change.
	time.Sleep(100 * time.Millisecond)
	writeTestFile(test, directory, instructionsFileName, "Use tabs.")
	time.Sleep(100 * time.Millisecond)
	isLoadedDuringTurn := strings.Contains(agent.systemPrompt, "Use tabs.")
	agent.mutex.Unlock()

	if isLoadedDuringTurn {
		test.Error("the change was loaded during a turn")
	}

	deadline := time.Now().Add(5 * time.Second)

	for time.Now().Before(deadline) {
		events, _, _, _ := app.hub.Next(0, 0)
		isTold := slices.ContainsFunc(events, func(event Event) bool { return event.Type == "prompts" })

		agent.mutex.Lock()
		isLoaded := strings.Contains(agent.systemPrompt, "Use tabs.")
		agent.mutex.Unlock()

		if isTold && isLoaded {
			return
		}

		time.Sleep(5 * time.Millisecond)
	}

	test.Error("the change never reached the prompt and the pages")
}

// AGENTS.md that is a link to /dev/zero or a pipe is not read: the prompt
// and the page's editor would otherwise hang or fill memory.
func TestProjectInstructionsRefuseLinksAndPipes(test *testing.T) {
	for _, makeFile := range []func(string) error{
		func(path string) error { return os.Symlink("/dev/zero", path) },
		func(path string) error { return syscall.Mkfifo(path, 0o644) },
	} {
		directory := test.TempDir()

		if err := makeFile(filepath.Join(directory, instructionsFileName)); err != nil {
			test.Fatal(err)
		}

		done := make(chan string, 1)

		go func() {
			_, err := readInstructions(directory)
			done <- readProjectInstructions(directory) + fmt.Sprint(err == nil)
		}()

		select {
		case result := <-done:
			if result != "false" {
				test.Errorf("read %.40q", result)
			}

		case <-time.After(5 * time.Second):
			test.Fatal("reading AGENTS.md hung")
		}
	}
}

// A skill changed by hand reaches the Skills page even when the prompt's
// list stays the same, as with a new body.
func TestWatchProjectFilesSendsSkills(test *testing.T) {
	directory := test.TempDir()
	writeSkillFile(test, directory, "notes", "---\nname: notes\ndescription: Takes notes.\n---\nOld body.")

	savedStore := skillStore
	skillStore = NewSkillStore(directory, SkillsConfig{})
	defer func() { skillStore = savedStore }()

	agent := NewAgent(&Client{}, directory, "base prompt", nil, nil, func(Event) {})
	agent.SetTrusted(true)
	app := &App{directory: directory, hub: NewHub(""), agent: agent, agents: map[string]*Agent{buildProfile: agent}}

	go app.watchProjectFiles(test.Context(), time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	writeSkillFile(test, directory, "notes", "---\nname: notes\ndescription: Takes notes.\n---\nA new, longer body.")

	deadline := time.Now().Add(5 * time.Second)

	for time.Now().Before(deadline) {
		events, _, _, _ := app.hub.Next(0, 0)
		isSent := slices.ContainsFunc(events, func(event Event) bool {
			return event.Type == "skills" && len(event.Skills) == 1 && event.Skills[0].Instructions == "A new, longer body."
		})

		if isSent {
			return
		}

		time.Sleep(5 * time.Millisecond)
	}

	test.Error("the changed skill never reached the pages")
}
