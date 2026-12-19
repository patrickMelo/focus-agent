package main

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// The developer can replace any of the built-in prompts with a file
// of the same name in .focus/prompts. Like AGENTS.md, an override comes
// with the repository, so it is used only in a trusted folder.

const promptsDirectoryName = "prompts"

type Prompt struct {
	Name     string `json:"name"`     // system (Build's), research, compaction or subagent
	Title    string `json:"title"`    // as the page shows it
	FileName string `json:"file"`     // in source/prompts and .focus/prompts
	Default  string `json:"default"`  // the built-in text
	Override string `json:"override"` // the file's text; empty without one
}

func builtInPrompts() []Prompt {
	return []Prompt{
		{Name: "system", Title: "Build", FileName: "prompt.md", Default: promptTemplate},
		{Name: "research", Title: "Research", FileName: "research.md", Default: researchInstruction},
		{Name: "compaction", Title: "Compaction", FileName: "compact.md", Default: summaryInstruction},
		{Name: "subagent", Title: "Subagent", FileName: "subagent.md", Default: subagentInstruction},
	}
}

func findPrompt(name string) (Prompt, bool) {
	for _, prompt := range builtInPrompts() {
		if prompt.Name == name {
			return prompt, true
		}
	}

	return Prompt{}, false
}

func promptOverridePath(directory, fileName string) string {
	return filepath.Join(directory, focusDirectoryName, promptsDirectoryName, fileName)
}

// The largest override used. A larger one is left out whole: a system
// prompt cut short would mislead the model.
const maxPromptOverrideBytes = 256 * 1024

// readPromptOverride returns the override's text, or an empty string when
// there is none, or when it is a link, not a regular file, or too large.
func readPromptOverride(directory, fileName string) string {
	data, err := readRegularFile(promptOverridePath(directory, fileName), maxPromptOverrideBytes+1)

	if err != nil || len(data) > maxPromptOverrideBytes {
		return ""
	}

	return strings.TrimSpace(strings.ToValidUTF8(string(data), "?"))
}

// listPrompts returns the prompts with their overrides, used or not.
func listPrompts(directory string) []Prompt {
	prompts := builtInPrompts()

	for position := range prompts {
		prompts[position].Override = readPromptOverride(directory, prompts[position].FileName)
	}

	return prompts
}

func hasPromptOverride(directory string) bool {
	for _, prompt := range listPrompts(directory) {
		if prompt.Override != "" {
			return true
		}
	}

	return false
}

// savePromptOverride writes the override, or removes it when the text is
// empty or the same as the built-in one.
func savePromptOverride(directory, name, content string) error {
	prompt, isKnown := findPrompt(name)

	if !isKnown {
		var names []string

		for _, builtIn := range builtInPrompts() {
			names = append(names, builtIn.Name)
		}

		last := len(names) - 1

		return fmt.Errorf("name must be %s or %s", strings.Join(names[:last], ", "), names[last])
	}

	path := promptOverridePath(directory, prompt.FileName)
	content = strings.TrimSpace(content)

	// The built-in text needs no file of its own.
	if content == "" || content == strings.TrimSpace(prompt.Default) {
		return writeProjectText(path, "")
	}

	return writeProjectText(path, content+"\n")
}

// promptText is the prompt the agent uses: the override in a trusted
// folder that has one, otherwise the built-in text.
func (agent *Agent) promptText(name string) string {
	prompt, _ := findPrompt(name)

	if agent.isTrusted {
		if override := readPromptOverride(agent.directory, prompt.FileName); override != "" {
			return override
		}
	}

	return prompt.Default
}

// fillPrompt puts the project's directory, and the system and shell the
// commands run on, in a prompt: a model that knows them writes commands
// that work there.
func fillPrompt(text, directory string) string {
	systemNames := map[string]string{"linux": "Linux", "darwin": "macOS", "windows": "Windows", "freebsd": "FreeBSD"}
	systemName := systemNames[runtime.GOOS]

	if systemName == "" {
		systemName = runtime.GOOS
	}

	return strings.NewReplacer("{{dir}}", directory, "{{os}}", systemName+", with "+shellName()).Replace(text)
}
