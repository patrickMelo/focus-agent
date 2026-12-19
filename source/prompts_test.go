package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPromptOverrides(test *testing.T) {
	directory := test.TempDir()
	agent := NewAgent(nil, directory, "built-in system prompt", nil, nil, func(Event) {})
	research := newProfileAgent(researchProfile, nil, directory, nil, nil, func(Event) {})

	saveOverride := func(name, content string) {
		test.Helper()

		if err := savePromptOverride(directory, name, content); err != nil {
			test.Fatalf("save %s: %v", name, err)
		}
	}

	saveOverride("system", "Custom prompt for {{dir}}.")
	saveOverride("research", "Research prompt.")
	saveOverride("compaction", "Summarise in French.")

	// An untrusted folder ignores the overrides: they come with the
	// repository.
	agent.SetTrusted(false)
	research.SetTrusted(false)

	if strings.Contains(agent.systemPrompt, "Custom prompt") || agent.promptText("compaction") != summaryInstruction {
		test.Errorf("an untrusted folder used an override: %q", agent.systemPrompt)
	}

	if strings.Contains(research.systemPrompt, "Research prompt.") {
		test.Errorf("an untrusted folder used the research override: %q", research.systemPrompt)
	}

	agent.SetTrusted(true)
	research.SetTrusted(true)

	if !strings.HasPrefix(agent.systemPrompt, "Custom prompt for "+directory+".") || agent.promptText("compaction") != "Summarise in French." {
		test.Errorf("trusted prompts: %q, %q", agent.systemPrompt, agent.promptText("compaction"))
	}

	if !strings.HasPrefix(research.systemPrompt, "Research prompt.") || strings.Contains(research.systemPrompt, "Custom prompt") {
		test.Errorf("trusted research prompt: %q", research.systemPrompt)
	}

	if agent.promptText("subagent") != subagentInstruction {
		test.Error("the subagent prompt is not the built-in one")
	}

	if !hasPromptOverride(directory) {
		test.Error("the overrides are not seen")
	}

	// A file edited by hand may start or end with blank lines.
	if err := os.WriteFile(promptOverridePath(directory, "subagent.md"), []byte("\n  Be brief.\n\n"), 0o644); err != nil {
		test.Fatal(err)
	}

	if text := agent.promptText("subagent"); text != "Be brief." {
		test.Errorf("hand-written override: %q", text)
	}

	// Saving the built-in text, or nothing, removes the override.
	saveOverride("compaction", summaryInstruction)
	saveOverride("system", "  ")
	saveOverride("research", "")
	saveOverride("subagent", "")
	agent.TryLoadProjectInstructions()

	if hasPromptOverride(directory) || agent.systemPrompt != "built-in system prompt" {
		test.Errorf("overrides left after removing them: %q", agent.systemPrompt)
	}

	if _, err := os.Stat(promptOverridePath(directory, "compact.md")); !os.IsNotExist(err) {
		test.Errorf("the compaction override file is still there: %v", err)
	}

	if err := savePromptOverride(directory, "unknown", "text"); err == nil || err.Error() != "name must be system, research, compaction or subagent" {
		test.Errorf("an unknown prompt: %v", err)
	}
}

// The model is told the system and shell its commands run on.
func TestFillPrompt(test *testing.T) {
	filled := fillPrompt("In {{dir}}, on {{os}}.", "/project")

	if strings.Contains(filled, "{{") || !strings.HasPrefix(filled, "In /project, on ") || !strings.HasSuffix(filled, ", with "+shellName()+".") {
		test.Errorf("filled %q", filled)
	}
}

// An override that is a link or a pipe, as a cloned repository may bring,
// is not read: /dev/zero would fill memory and a pipe would block, and a
// link to a private file would become the prompt. Saving through a linked
// prompts folder is refused.
func TestPromptOverrideLinksAndPipesRefused(test *testing.T) {
	directory := test.TempDir()
	promptsFolder := filepath.Join(directory, focusDirectoryName, promptsDirectoryName)

	if err := os.MkdirAll(promptsFolder, 0o755); err != nil {
		test.Fatal(err)
	}

	if err := os.Symlink("/dev/zero", filepath.Join(promptsFolder, "compact.md")); err != nil {
		test.Fatal(err)
	}

	if err := syscall.Mkfifo(filepath.Join(promptsFolder, "prompt.md"), 0o644); err != nil {
		test.Fatal(err)
	}

	done := make(chan []Prompt, 1)
	go func() { done <- listPrompts(directory) }()

	select {
	case prompts := <-done:
		for _, prompt := range prompts {
			if prompt.Override != "" {
				test.Errorf("%s has the override %.40q", prompt.Name, prompt.Override)
			}
		}

	case <-time.After(5 * time.Second):
		test.Fatal("listing the prompts hung on a link or pipe")
	}

	// A prompts folder that leads elsewhere is not written through.
	linkedDirectory := test.TempDir()
	outside := test.TempDir()

	if err := os.MkdirAll(filepath.Join(linkedDirectory, focusDirectoryName), 0o755); err != nil {
		test.Fatal(err)
	}

	if err := os.Symlink(outside, filepath.Join(linkedDirectory, focusDirectoryName, promptsDirectoryName)); err != nil {
		test.Fatal(err)
	}

	if err := savePromptOverride(linkedDirectory, "research", "Look around."); err == nil {
		test.Error("a save through the linked prompts folder was not refused")
	}

	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		test.Errorf("a save wrote outside the project: %v", entries)
	}
}
