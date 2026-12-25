package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// skillsPath joins names onto the project's skills folder.
func skillsPath(projectDirectory string, names ...string) string {
	return filepath.Join(append([]string{projectDirectory, focusDirectoryName, skillsDirectoryName}, names...)...)
}

func writeSkillFile(test *testing.T, projectDirectory, folderName, content string) {
	test.Helper()

	folder := skillsPath(projectDirectory, folderName)

	if err := os.MkdirAll(folder, 0o755); err != nil {
		test.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(folder, skillFileName), []byte(content), 0o644); err != nil {
		test.Fatal(err)
	}
}

func TestParseSkill(test *testing.T) {
	cases := map[string]struct {
		content     string
		description string
	}{
		"plain":         {"---\nname: notes\ndescription: Writes notes. Use when asked.\n---\nBody", "Writes notes. Use when asked."},
		"double quoted": {"---\nname: notes\ndescription: \"Writes: notes \\\"now\\\"\"\n---\nBody", `Writes: notes "now"`},
		"single quoted": {"---\nname: notes\ndescription: 'It''s quick'\n---\nBody", "It's quick"},
		"folded":        {"---\nname: notes\ndescription: >\n  Writes notes,\n  quickly.\n---\nBody", "Writes notes, quickly."},
		"continued":     {"---\nname: notes\ndescription: Writes notes\n  over two lines.\n---\nBody", "Writes notes over two lines."},
	}

	for caseName, testCase := range cases {
		skill, err := parseSkill(testCase.content)

		if err != nil || skill.Name != "notes" || skill.Description != testCase.description || skill.Instructions != "Body" {
			test.Errorf("%s: %+v, %v", caseName, skill, err)
		}
	}

	if _, err := parseSkill("# Just a heading\n"); err == nil {
		test.Error("a file without frontmatter was accepted")
	}

	if _, err := parseSkill("---\nname: notes\n"); err == nil {
		test.Error("a frontmatter without its closing line was accepted")
	}
}

func TestSkillStore(test *testing.T) {
	projectDirectory := test.TempDir()
	store := NewSkillStore(projectDirectory, SkillsConfig{})

	// A skill written by hand, with a field Focus does not use and a file
	// of its own.
	writeSkillFile(test, projectDirectory, "release-notes", "---\nname: release-notes\nlicense: MIT\ndescription: Writes release notes.\n---\n\nRead the log.\n")
	writeTestFile(test, skillsPath(projectDirectory, "release-notes"), "template.md", "template")

	// And three that cannot be used.
	writeSkillFile(test, projectDirectory, "other-name", "---\nname: different\ndescription: x\n---\n")
	writeSkillFile(test, projectDirectory, "no-description", "---\nname: no-description\n---\n")
	if err := os.MkdirAll(skillsPath(projectDirectory, "empty"), 0o755); err != nil {
		test.Fatal(err)
	}

	skills := store.List()

	if len(skills) != 4 || len(store.Usable()) != 1 || store.Usable()[0].Instructions != "Read the log." {
		test.Fatalf("skills %+v", skills)
	}

	if skills[1].Name != "no-description" || skills[2].Name != "other-name" {
		test.Errorf("skills are not named after their folders: %+v", skills)
	}

	for _, skill := range skills {
		if (skill.Problem == "") != (skill.Name == "release-notes") {
			test.Errorf("%s: problem %q", skill.Name, skill.Problem)
		}
	}

	// Renaming keeps the folder's other files, the unknown field, and the
	// skill being off.
	store.SetEnabled("release-notes", false)

	description := "Writes notes: with a colon, and \"quotes\". Use when asked."

	if err := store.Save("release-notes", "changelog", description, "New steps.\n"); err != nil {
		test.Fatal(err)
	}

	renamedFolder := skillsPath(projectDirectory, "changelog")
	content := readTestFile(test, renamedFolder, skillFileName)
	savedSkill := store.readSkill("changelog")

	if _, err := os.Stat(filepath.Join(renamedFolder, "template.md")); err != nil || !strings.Contains(content, "license: MIT") {
		test.Errorf("after renaming: %s, %v", content, err)
	}

	if savedSkill.Description != description || savedSkill.Instructions != "New steps." || savedSkill.Problem != "" {
		test.Errorf("saved skill %+v", savedSkill)
	}

	if config := store.Config(); len(config.Disabled) != 1 || config.Disabled[0] != "changelog" {
		test.Errorf("disabled after renaming: %v", config.Disabled)
	}

	// Names are checked, and taken ones refused.
	for _, badName := range []string{"Has Capitals", "", "../outside"} {
		if err := store.Save("", badName, "x", "y"); err == nil {
			test.Errorf("the name %q was accepted", badName)
		}
	}

	if err := store.Save("", "changelog", "x", "y"); err == nil {
		test.Error("a second skill called changelog was accepted")
	}

	// Removing archives the folder.
	if err := store.Remove("changelog"); err != nil {
		test.Fatal(err)
	}

	archived, _ := filepath.Glob(filepath.Join(projectDirectory, focusDirectoryName, archiveDirectory, "skill-changelog-*", "template.md"))

	if len(archived) != 1 || len(store.Config().Disabled) != 0 {
		test.Errorf("archived %v, disabled %v", archived, store.Config().Disabled)
	}

	if err := store.Remove("../.."); err == nil {
		test.Error("a path outside the skills was accepted for removal")
	}
}

func TestSkillTool(test *testing.T) {
	projectDirectory := test.TempDir()
	skillStore = NewSkillStore(projectDirectory, SkillsConfig{})
	defer func() { skillStore = nil }()

	writeSkillFile(test, projectDirectory, "notes", "---\nname: notes\ndescription: Writes notes.\n---\n\nStep one.\n")

	result := runTool(context.Background(), projectDirectory, ToolCall{Name: "focus__skill", Arguments: `{"name":"notes"}`})

	if !strings.Contains(result, ".focus/skills/notes") || !strings.HasSuffix(result, "Step one.") {
		test.Errorf("result %q", result)
	}

	if result := runTool(context.Background(), projectDirectory, ToolCall{Name: "focus__skill", Arguments: `{"name":"missing"}`}); !strings.Contains(result, "The available skills are: notes.") {
		test.Errorf("missing skill: %q", result)
	}

	// A disabled skill is not offered.
	skillStore.SetEnabled("notes", false)

	if result := runTool(context.Background(), projectDirectory, ToolCall{Name: "focus__skill", Arguments: `{"name":"notes"}`}); !strings.HasPrefix(result, "Error:") {
		test.Errorf("disabled skill: %q", result)
	}

	skillStore.SetEnabled("notes", true)

	// Long instructions come in parts, and the model reads on with
	// focus__read_rest, which needs the conversation of an agent.
	var longInstructions strings.Builder

	for lineNumber := 1; lineNumber <= 400; lineNumber++ {
		longInstructions.WriteString("This is one line of a long set of instructions.\n")
	}

	agent, directory := newCheckedAgent(test)
	skillStore = NewSkillStore(directory, SkillsConfig{})
	writeSkillFile(test, directory, "long", "---\nname: long\ndescription: Long.\n---\n\n"+longInstructions.String())

	results := runCalls(test, agent, ToolCall{Name: "focus__skill", Arguments: `{"name":"long"}`})
	note := results[0][strings.LastIndex(results[0], "[note:"):]
	var resultID string

	if len(results[0]) > skillOutputBytes || !strings.Contains(note, "focus__read_rest") {
		test.Fatalf("long result of %d bytes ends with %q", len(results[0]), note)
	}

	if _, err := fmt.Sscanf(note[strings.Index(note, `id "`)+len(`id "`):], "%s", &resultID); err != nil {
		test.Fatalf("no id in %q: %v", note, err)
	}

	resultID = strings.Trim(resultID, `".,`)
	shownLines := strings.Count(results[0], "This is one line")
	rest := runCalls(test, agent, ToolCall{Name: "focus__read_rest", Arguments: fmt.Sprintf(`{"id":%q,"offset":%d}`, resultID, shownLines+1)})

	if strings.HasPrefix(rest[0], "Error") || !strings.Contains(rest[0], "This is one line") {
		test.Errorf("the rest: %q", rest[0][:min(len(rest[0]), 200)])
	}
}

func TestSkillsInSystemPrompt(test *testing.T) {
	projectDirectory := test.TempDir()
	skillStore = NewSkillStore(projectDirectory, SkillsConfig{})
	defer func() { skillStore = nil }()

	var events []Event
	agent := &Agent{directory: projectDirectory, isTrusted: true, defaultPrompt: "Base.", basePrompt: "Base.", systemPrompt: "Base.", emit: func(event Event) { events = append(events, event) }}

	agent.loadProjectInstructions()

	if agent.systemPrompt != "Base." {
		test.Errorf("prompt without skills: %q", agent.systemPrompt)
	}

	writeSkillFile(test, projectDirectory, "notes", "---\nname: notes\ndescription: Writes notes.\n---\n\nStep one.\n")
	agent.loadProjectInstructions()

	// The pages hear of skills from watchProjectFiles, not from here.
	if !strings.HasSuffix(agent.systemPrompt, "- notes: Writes notes.") || len(events) != 0 {
		test.Errorf("prompt %q, events %+v", agent.systemPrompt, events)
	}

	// Nothing changed: the prompt stays as it is.
	promptWithSkills := agent.systemPrompt
	agent.loadProjectInstructions()

	if len(events) != 0 || agent.systemPrompt != promptWithSkills {
		test.Errorf("prompt %q, events %+v after no change", agent.systemPrompt, events)
	}
}

func TestProjectFilesSignature(test *testing.T) {
	projectDirectory := test.TempDir()
	signatures := []string{projectFilesSignature(projectDirectory)}

	writeSkillFile(test, projectDirectory, "notes", "---\nname: notes\ndescription: Writes notes.\n---\n")
	signatures = append(signatures, projectFilesSignature(projectDirectory))

	writeSkillFile(test, projectDirectory, "notes", "---\nname: notes\ndescription: Writes longer notes.\n---\n")
	signatures = append(signatures, projectFilesSignature(projectDirectory))

	writeTestFile(test, projectDirectory, instructionsFileName, "Be brief.")
	signatures = append(signatures, projectFilesSignature(projectDirectory))

	// A folder without SKILL.md yet still counts, as it shows on the page.
	if err := os.MkdirAll(skillsPath(projectDirectory, "draft"), 0o755); err != nil {
		test.Fatal(err)
	}

	signatures = append(signatures, projectFilesSignature(projectDirectory))

	for position := 1; position < len(signatures); position++ {
		if signatures[position] == signatures[position-1] {
			test.Errorf("change %d was not noticed", position)
		}
	}

	if projectFilesSignature(projectDirectory) != signatures[len(signatures)-1] {
		test.Error("the signature changed with nothing changed")
	}
}

func TestSkillsInContextParts(test *testing.T) {
	skillResult := strings.Repeat("Step.\n", 100)

	history := []Message{
		{Role: "user", Content: "write the notes"},
		{Role: "assistant", ToolCalls: []ToolCall{
			{ID: "call1", Name: "focus__skill", Arguments: `{"name":"notes"}`},
			{ID: "call2", Name: "focus__read", Arguments: `{"path":"main.go"}`},
		}},
		{Role: "tool", ToolCallID: "call1", Content: skillResult},
		{Role: "tool", ToolCallID: "call2", Content: "package main"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "call3", Name: "focus__skill", Arguments: `{"name":"notes"}`}}},
		{Role: "tool", ToolCallID: "call3", Content: skillResult},
	}

	loadedBytes := loadedSkillBytes(history)

	if loadedBytes != 2*len(skillResult) {
		test.Errorf("loaded %d bytes", loadedBytes)
	}

	// One byte per token keeps the arithmetic plain.
	skillsSection := "\n\n## Skills\n\n- notes: Writes notes."
	systemPrompt := "Base." + skillsSection
	agent := &Agent{isTrusted: true, systemPrompt: systemPrompt, skillsSection: skillsSection, history: history}
	agent.count.bytes = promptBytes(systemPrompt, history, agent.offeredTools())
	agent.count.tokens = agent.count.bytes

	parts := agent.contextParts()

	if parts.SystemPrompt != len("Base.") || parts.Skills != len(skillsSection)+loadedBytes {
		test.Errorf("parts %+v", parts)
	}

	if parts.SystemPrompt+parts.Tools+parts.Skills+parts.Conversation != agent.count.tokens {
		test.Errorf("parts %+v do not add up to %d", parts, agent.count.tokens)
	}
}

// A skill a repository links elsewhere is neither read nor written: a link
// to a pipe or /dev/zero would hang Focus, and one to a file outside the
// project would put it in the prompt or let a save write there.
func TestLinkedSkillsRefused(test *testing.T) {
	projectDirectory := test.TempDir()
	outside := test.TempDir()
	skillsFolder := skillsPath(projectDirectory)
	writeSkillFile(test, projectDirectory, "zero", "")

	zeroFile := filepath.Join(skillsFolder, "zero", skillFileName)

	if err := os.Remove(zeroFile); err != nil {
		test.Fatal(err)
	}

	if err := os.Symlink("/dev/zero", zeroFile); err != nil {
		test.Fatal(err)
	}

	if err := os.Symlink(outside, filepath.Join(skillsFolder, "elsewhere")); err != nil {
		test.Fatal(err)
	}

	store := NewSkillStore(projectDirectory, SkillsConfig{})
	skills := store.List()

	if len(skills) != 1 || !strings.Contains(skills[0].Problem, "not a regular file") {
		test.Fatalf("skills %+v, want only zero, with a problem", skills)
	}

	for _, originalName := range []string{"elsewhere", ""} {
		if err := store.Save(originalName, "elsewhere", "Writes outside. Use when: never.", "Text."); err == nil {
			test.Errorf("save over the linked folder from %q was not refused", originalName)
		}
	}

	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		test.Errorf("a save wrote outside the project: %v", entries)
	}
}

// A save that is too large leaves the skill as it was, under its own name.
func TestOversizedSaveKeepsSkill(test *testing.T) {
	projectDirectory := test.TempDir()
	writeSkillFile(test, projectDirectory, "notes", "---\nname: notes\ndescription: Takes notes. Use when: asked.\n---\n\nWrite them.\n")

	store := NewSkillStore(projectDirectory, SkillsConfig{})

	if err := store.Save("notes", "renamed", "Takes notes. Use when: asked.", strings.Repeat("x", maxSkillBytes)); err == nil {
		test.Fatal("an oversized save was not refused")
	}

	skills := store.List()

	if len(skills) != 1 || skills[0].Name != "notes" || skills[0].Problem != "" {
		test.Errorf("skills %+v, want notes as it was", skills)
	}
}

// A SKILL.md saved by a Windows editor may start with a byte order mark.
func TestParseSkillWithByteOrderMark(test *testing.T) {
	skill, err := parseSkill("\uFEFF---\nname: notes\ndescription: Takes notes.\n---\n\nWrite them.")

	if err != nil || skill.Name != "notes" || skill.Instructions != "Write them." {
		test.Errorf("parsed %+v, %v", skill, err)
	}
}

// A SKILL.md that cannot be read or parsed gives the page's form no
// instructions, so a save would lose them: it is refused, before any
// rename, and the file stays as it was.
func TestSaveRefusesUnreadableSkill(test *testing.T) {
	projectDirectory := test.TempDir()
	brokenText := "Just some notes, with no frontmatter."
	writeSkillFile(test, projectDirectory, "broken", brokenText)
	writeSkillFile(test, projectDirectory, "piped", "")

	pipedFile := skillsPath(projectDirectory, "piped", skillFileName)
	os.Remove(pipedFile)

	if err := syscall.Mkfifo(pipedFile, 0o644); err != nil {
		test.Fatal(err)
	}

	store := NewSkillStore(projectDirectory, SkillsConfig{})

	if err := store.Save("broken", "broken", "Takes notes. Use when: asked.", ""); err == nil {
		test.Error("saving over an unparsed SKILL.md was not refused")
	}

	if kept, _ := os.ReadFile(skillsPath(projectDirectory, "broken", skillFileName)); string(kept) != brokenText {
		test.Errorf("SKILL.md became %q", kept)
	}

	if err := store.Save("piped", "renamed", "Takes notes. Use when: asked.", "Text."); err == nil {
		test.Error("saving over a piped SKILL.md was not refused")
	}

	if _, err := os.Lstat(skillsPath(projectDirectory, "piped")); err != nil {
		test.Errorf("the refused save renamed the folder: %v", err)
	}
}

// An off setting left by a folder deleted by hand does not turn off a new
// skill of that name.
func TestNewSkillForgetsStaleOffSetting(test *testing.T) {
	projectDirectory := test.TempDir()
	store := NewSkillStore(projectDirectory, SkillsConfig{Disabled: []string{"notes"}})

	if err := store.Save("", "notes", "Takes notes. Use when: asked.", "Write them."); err != nil {
		test.Fatal(err)
	}

	if skills := store.List(); len(skills) != 1 || !skills[0].Enabled || len(store.Config().Disabled) != 0 {
		test.Errorf("skills %+v, disabled %v", skills, store.Config().Disabled)
	}
}

// A skills folder that is itself a link is neither listed nor written to.
func TestLinkedSkillsFolderRefused(test *testing.T) {
	projectDirectory := test.TempDir()
	outside := test.TempDir()
	writeSkillFile(test, outside, "secret", "---\nname: secret\ndescription: Outside.\n---\nText.")

	if err := os.MkdirAll(filepath.Join(projectDirectory, focusDirectoryName), 0o755); err != nil {
		test.Fatal(err)
	}

	if err := os.Symlink(skillsPath(outside), skillsPath(projectDirectory)); err != nil {
		test.Fatal(err)
	}

	store := NewSkillStore(projectDirectory, SkillsConfig{})

	if skills := store.List(); len(skills) != 0 {
		test.Errorf("skills through a linked folder: %+v", skills)
	}

	if err := store.Save("", "added", "Writes outside. Use when: never.", "Text."); err == nil {
		test.Error("a save through the linked skills folder was not refused")
	}

	if err := store.Remove("secret"); err == nil {
		test.Error("a remove through the linked skills folder was not refused")
	}

	if entries, _ := os.ReadDir(skillsPath(outside)); len(entries) != 1 {
		test.Errorf("the outside folder changed: %v", entries)
	}
}
