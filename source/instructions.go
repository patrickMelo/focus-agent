package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	instructionsFileName = "AGENTS.md"
	maxInstructionsBytes = 16 * 1024
	instructionsHeading  = "\n\n## Project instructions (AGENTS.md)\n\nThe owner of this project wrote these instructions. Follow them; where they differ from your own habits, they win.\n\n"
	instructionsCutNote  = "\n\n[AGENTS.md is longer than this. Read the file for the rest.]"
	untrustedNote        = "\n\n## This folder is not trusted yet\n\nThe user has not trusted this folder, so you can only read, list and search its files: you cannot run commands, change files, use the web or use skills, and the project's AGENTS.md and skills are not loaded. When a task needs more, say what you would do and that the user can trust the folder with Review in the banner above the input."

	// How often AGENTS.md, the skills and the prompt overrides are checked
	// for changes made outside the page.
	projectFilesCheckPeriod = 5 * time.Second
)

// writeProjectText writes a text file of the project's that the user edits
// on the page or accepts from the model: AGENTS.md, a skill or a prompt. An
// empty text removes the file. A file that is a link, as a cloned
// repository may bring, is never written through: it could point anywhere.
func writeProjectText(path, content string) error {
	// A linked folder above it, such as .focus/skills or a skill's own
	// folder, would send the text out of the project as surely as a linked
	// file.
	if link := linkInPath("", absolutePath(path), false); link != "" {
		return fmt.Errorf("%s goes through the symbolic link %s, which Focus does not write through; replace the link with a plain folder first", path, link)
	}

	// A link would send the text elsewhere, and a pipe would block the save.
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is a link or not a regular file, which Focus does not write to; replace it with a plain file first", path)
	}

	if content == "" {
		err := os.Remove(path)

		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	return os.WriteFile(path, []byte(content), 0o644)
}

// absolutePath is the path from the root, for linkInPath, which walks it
// from there.
func absolutePath(path string) string {
	if absolute, err := filepath.Abs(path); err == nil {
		return absolute
	}

	return path
}

// readRegularFile reads at most limit bytes, and only from a regular file
// reached through no link: AGENTS.md, a skill or a prompt that a repository
// links to /dev/zero, a pipe or a file outside the project would otherwise
// hang Focus or leak into the prompt, even before the folder is trusted.
func readRegularFile(path string, limit int64) ([]byte, error) {
	if link := linkInPath("", absolutePath(path), false); link != "" {
		return nil, fmt.Errorf("%s is in the linked folder %s, which Focus does not read through; make it a plain folder", filepath.Base(path), link)
	}

	info, err := os.Lstat(path)

	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is a link or not a regular file; make it a plain file", filepath.Base(path))
	}

	file, err := os.Open(path)

	if err != nil {
		return nil, err
	}

	defer file.Close()

	return io.ReadAll(io.LimitReader(file, limit))
}

// readProjectInstructions returns the content of the project's AGENTS.md,
// or an empty string when there is none or it cannot be read. Twice the
// limit is read, so that the cut note shows even after leading blank
// lines are trimmed.
func readProjectInstructions(directory string) string {
	data, err := readRegularFile(filepath.Join(directory, instructionsFileName), 2*maxInstructionsBytes)

	if err != nil {
		return ""
	}

	instructions := strings.TrimSpace(strings.ToValidUTF8(string(data), "?"))

	if len(instructions) > maxInstructionsBytes {
		instructions = strings.ToValidUTF8(instructions[:maxInstructionsBytes], "") + instructionsCutNote
	}

	return instructions
}

// loadProjectInstructions makes AGENTS.md and the list of skills part of
// the system prompt, on the built-in prompt or its override. It runs before
// every turn, but only a change to one of them, or to the folder's trust,
// changes the prompt: the model server keeps what it has read of an
// unchanged prompt, and a prompt that changed at its start must be read
// again in full.
func (agent *Agent) loadProjectInstructions() {
	instructions := readProjectInstructions(agent.directory)
	skillsSection := skillStore.promptSection()

	// Without focus__skill the model could not load one anyway.
	if agent.isToolDisabled("focus__skill") {
		skillsSection = ""
	}

	instructionsChanged := instructions != agent.projectInstructions
	skillsChanged := skillsSection != agent.skillsSection
	trustChanged := agent.isTrusted != agent.promptIsTrusted || !agent.isPromptBuilt
	basePrompt := agent.defaultPrompt

	// An override is the developer's own system prompt; it comes with the
	// repository, so promptText uses it only in a trusted folder.
	prompt, _ := findPrompt(profileOf(agent.profile).prompt)

	if text := agent.promptText(prompt.Name); text != prompt.Default {
		basePrompt = fillPrompt(text, agent.directory)
	}

	baseChanged := basePrompt != agent.basePrompt

	if !instructionsChanged && !skillsChanged && !trustChanged && !baseChanged {
		return
	}

	agent.basePrompt = basePrompt

	agent.projectInstructions = instructions
	agent.skillsSection = skillsSection
	agent.promptIsTrusted = agent.isTrusted
	agent.isPromptBuilt = true
	agent.systemPrompt = agent.basePrompt

	// Both come with the repository, so they wait for the user's trust.
	switch {
	case !agent.isTrusted:
		agent.systemPrompt += untrustedNote

	case instructions != "":
		agent.systemPrompt += instructionsHeading + instructions + skillsSection

	default:
		agent.systemPrompt += skillsSection
	}
}

// promptSkillsSection is the part of the system prompt that lists skills:
// none while the folder is not trusted.
func (agent *Agent) promptSkillsSection() string {
	if !agent.isTrusted {
		return ""
	}

	return agent.skillsSection
}

// SetTrusted changes what the model is offered from the next turn. The
// caller makes sure no turn is running.
func (agent *Agent) SetTrusted(isTrusted bool) {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	agent.isTrusted = isTrusted
	agent.loadProjectInstructions()
	agent.tools = agent.availableTools()

	// At start-up the count from the session file was measured against the
	// prompt and tools of no trust yet.
	if agent.loadedCountRecord >= 0 {
		agent.measureLoadedCount()
	}

	if contextEvent := agent.contextEvent(); contextEvent != nil {
		agent.emit(*contextEvent)
	}
}

// TryLoadProjectInstructions runs loadProjectInstructions between turns,
// sends the pages the context breakdown that follows, and reports whether
// it could: during a turn, the next one picks up the change. The breakdown
// is made while the lock is still held, so that it never has to wait for a
// turn.
func (agent *Agent) TryLoadProjectInstructions() bool {
	if !agent.mutex.TryLock() {
		return false
	}

	defer agent.mutex.Unlock()

	agent.loadProjectInstructions()

	if contextEvent := agent.contextEvent(); contextEvent != nil {
		agent.emit(*contextEvent)
	}

	return true
}

// projectFilesSignature describes AGENTS.md, the prompt overrides and the
// skills by names, sizes and modification times, which is enough to notice
// a change without reading the files.
func projectFilesSignature(directory string) string {
	var signature strings.Builder

	describeFile := func(path string) {
		if info, err := os.Stat(path); err == nil {
			fmt.Fprintf(&signature, "%s %d %d\n", path, info.Size(), info.ModTime().UnixNano())
		}
	}

	describeFile(filepath.Join(directory, instructionsFileName))

	for _, prompt := range builtInPrompts() {
		describeFile(promptOverridePath(directory, prompt.FileName))
	}

	skillsDirectory := filepath.Join(directory, focusDirectoryName, skillsDirectoryName)
	entries, _ := os.ReadDir(skillsDirectory)

	for _, entry := range entries {
		signature.WriteString(entry.Name() + "\n")
		describeFile(filepath.Join(skillsDirectory, entry.Name(), skillFileName))
	}

	return signature.String()
}

// watchProjectFiles notices AGENTS.md, the prompt overrides and the skills
// changed outside the page, by an editor or by hand, so the page shows them
// without waiting for a turn. Turns read them all anyway; between them the
// check runs every period.
func (app *App) watchProjectFiles(ctx context.Context, period time.Duration) {
	lastSignature := projectFilesSignature(app.directory)
	ticker := time.NewTicker(period)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		signature := projectFilesSignature(app.directory)

		if signature == lastSignature {
			continue
		}

		// During a turn, the next check tries again.
		isLoaded := true

		app.eachAgent(func(agent *Agent) {
			isLoaded = agent.TryLoadProjectInstructions() && isLoaded
		})

		if !isLoaded {
			continue
		}

		// Any change to a skill shows on the Skills page, even one that
		// leaves the prompt as it was, such as a new body or a fixed
		// problem: a form opened on a stale list would save the old text.
		app.hub.Emit(app.promptsEvent())
		app.hub.Emit(skillStore.StatusEvent())
		lastSignature = signature
	}
}

// The most of AGENTS.md the page edits. A larger file would come back cut,
// and saving it would lose the rest.
const maxEditedInstructionsBytes = 1024 * 1024

// readInstructions is the project's AGENTS.md as it is on disk; an empty
// text when there is none.
func readInstructions(directory string) (string, error) {
	data, err := readRegularFile(filepath.Join(directory, instructionsFileName), maxEditedInstructionsBytes+1)

	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", nil

	case err != nil:
		return "", err

	case len(data) > maxEditedInstructionsBytes:
		return "", fmt.Errorf("%s is larger than %d MB, too large to edit here; edit it in an editor", instructionsFileName, maxEditedInstructionsBytes/1024/1024)
	}

	return string(data), nil
}
