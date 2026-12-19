package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// A skill is a folder in .focus/skills holding a SKILL.md, in the format
// other agents use: a short frontmatter with a name and a description, then
// instructions for one kind of task. The model sees only the names and
// descriptions, and loads a skill's instructions with focus__skill when a
// task matches one.

const (
	skillsDirectoryName   = "skills"
	skillFileName         = "SKILL.md"
	maxSkillBytes         = 64 * 1024
	maxDescriptionBytes   = 1024
	skillInstructionBytes = skillOutputBytes - 400
	skillsHeading         = "\n\n## Skills\n\nBefore a task, check whether one of these skills matches it. If one does, load it with focus__skill first and follow it.\n\n"
)

// The format allows lowercase letters, digits and hyphens.
var skillNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Skill is one skill as found on disk, and as the page shows it.
type Skill struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	Instructions string `json:"instructions"`
	Enabled      bool   `json:"enabled"`
	Problem      string `json:"problem,omitempty"` // why it cannot be used; empty when it can

	folderName       string   // the folder in .focus/skills, which may differ from a broken skill's name
	otherFields      []string // frontmatter lines Focus does not use, kept when saving
	instructionsLine int      // the line of SKILL.md the instructions start on
	isUnreadable     bool     // SKILL.md is there but could not be read or parsed, so its text is not known
}

// SkillsConfig is the skills key of the config file.
type SkillsConfig struct {
	Disabled []string `json:"disabled"`
}

// SkillStore reads and writes the project's skills.
type SkillStore struct {
	directory string // the project directory

	mutex    sync.Mutex
	disabled []string
}

// The project's skills. It is nil when there are none to offer, as in most
// tests.
var skillStore *SkillStore

func NewSkillStore(projectDirectory string, config SkillsConfig) *SkillStore {
	return &SkillStore{directory: projectDirectory, disabled: config.Disabled}
}

func (store *SkillStore) skillsDirectory() string {
	return filepath.Join(store.directory, focusDirectoryName, skillsDirectoryName)
}

// checkSkillsDirectory refuses a skills folder that is a link, as a cloned
// repository may bring: its skills would be read from, and saved to,
// wherever it leads. A missing folder is fine; the first save makes it.
func (store *SkillStore) checkSkillsDirectory() error {
	info, err := os.Lstat(store.skillsDirectory())

	if err == nil && !info.IsDir() {
		return fmt.Errorf("%s is a link or not a folder, which Focus does not use; replace it with a plain folder", filepath.Join(focusDirectoryName, skillsDirectoryName))
	}

	return nil
}

// List returns every skill folder, usable or not, in name order.
func (store *SkillStore) List() []Skill {
	if store == nil {
		return nil
	}

	if store.checkSkillsDirectory() != nil {
		return []Skill{}
	}

	entries, _ := os.ReadDir(store.skillsDirectory())

	store.mutex.Lock()
	disabled := store.disabled
	store.mutex.Unlock()

	skills := []Skill{}

	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		skill := store.readSkill(entry.Name())
		skill.folderName = entry.Name()
		skill.Enabled = !slices.Contains(disabled, entry.Name())
		skills = append(skills, skill)
	}

	return skills
}

// Usable returns the skills the model is offered: enabled, and without a
// problem.
func (store *SkillStore) Usable() []Skill {
	var usableSkills []Skill

	for _, skill := range store.List() {
		if skill.Enabled && skill.Problem == "" {
			usableSkills = append(usableSkills, skill)
		}
	}

	return usableSkills
}

func (store *SkillStore) readSkill(folderName string) Skill {
	skill := Skill{Name: folderName}
	data, err := readRegularFile(filepath.Join(store.skillsDirectory(), folderName, skillFileName), maxSkillBytes+1)

	switch {
	case errors.Is(err, os.ErrNotExist):
		skill.Problem = "The folder has no " + skillFileName + "."
		return skill

	case err != nil:
		skill.Problem = err.Error()
		skill.isUnreadable = true
		return skill

	case len(data) > maxSkillBytes:
		skill.Problem = fmt.Sprintf("%s is larger than %d KB.", skillFileName, maxSkillBytes/1024)
		skill.isUnreadable = true
		return skill
	}

	parsedSkill, err := parseSkill(string(data))

	if err != nil {
		skill.Problem = err.Error()
		skill.isUnreadable = true
		return skill
	}

	switch {
	case parsedSkill.Name != folderName:
		parsedSkill.Problem = fmt.Sprintf("The name in %s, %q, is not the folder's name.", skillFileName, parsedSkill.Name)

	case parsedSkill.Description == "":
		parsedSkill.Problem = "It has no description, so the model cannot tell when to use it."
	}

	// The folder is what the page edits and removes, whatever the file says.
	parsedSkill.Name = folderName

	return parsedSkill
}

// parseSkill reads a SKILL.md: a frontmatter between two --- lines, then
// the instructions. Only the simple forms of YAML that frontmatters use are
// understood: plain, quoted and block values.
func parseSkill(content string) (Skill, error) {
	// Editors on Windows may start the file with a byte order mark, which
	// TrimSpace does not remove.
	content = strings.TrimPrefix(content, "\uFEFF")
	lines := strings.Split(unixLineEnds(content), "\n")

	if strings.TrimSpace(lines[0]) != "---" {
		return Skill{}, errors.New("SKILL.md does not start with a frontmatter: a --- line, name: and description:, and another --- line.")
	}

	closingLine := slices.IndexFunc(lines[1:], func(line string) bool {
		return strings.TrimSpace(line) == "---"
	})

	if closingLine < 0 {
		return Skill{}, errors.New("The frontmatter of SKILL.md has no closing --- line.")
	}

	closingLine++
	fields, otherFields := parseFrontmatter(lines[1:closingLine])
	instructionsStart := closingLine + 1

	// The blank lines after the frontmatter belong to neither part.
	for instructionsStart < len(lines) && strings.TrimSpace(lines[instructionsStart]) == "" {
		instructionsStart++
	}

	skill := Skill{
		Name:             fields["name"],
		Description:      fields["description"],
		Instructions:     strings.TrimRight(strings.Join(lines[instructionsStart:], "\n"), "\n "),
		otherFields:      otherFields,
		instructionsLine: instructionsStart + 1,
	}

	if len(skill.Description) > maxDescriptionBytes {
		skill.Description = strings.ToValidUTF8(skill.Description[:maxDescriptionBytes], "")
	}

	return skill, nil
}

// lineEndPattern is a line's end with any carriage returns before it. One
// replacement of \r\n is not enough: \r\r\n would become \r\n.
var lineEndPattern = regexp.MustCompile(`\r+\n`)

func unixLineEnds(text string) string {
	return lineEndPattern.ReplaceAllString(text, "\n")
}

// parseFrontmatter returns the name and description fields, and the lines
// of every other field as they are.
func parseFrontmatter(lines []string) (map[string]string, []string) {
	fields := map[string]string{}
	var otherFields []string

	for position := 0; position < len(lines); position++ {
		line := lines[position]
		key, value, hasKey := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		isTopLevel := hasKey && line != "" && line[0] != ' ' && line[0] != '\t'

		// The lines that continue a field are indented.
		continuationEnd := position + 1

		for continuationEnd < len(lines) && (strings.TrimSpace(lines[continuationEnd]) == "" || lines[continuationEnd][0] == ' ' || lines[continuationEnd][0] == '\t') {
			continuationEnd++
		}

		if !isTopLevel || (key != "name" && key != "description") {
			otherFields = append(otherFields, lines[position:continuationEnd]...)
			position = continuationEnd - 1

			continue
		}

		fields[key] = yamlValue(strings.TrimSpace(value), lines[position+1:continuationEnd])
		position = continuationEnd - 1
	}

	return fields, otherFields
}

// yamlValue reads a value that starts on the key's line and may continue on
// the indented lines after it.
func yamlValue(firstPart string, continuation []string) string {
	var continuedLines []string

	for _, line := range continuation {
		continuedLines = append(continuedLines, strings.TrimSpace(line))
	}

	switch {
	case strings.HasPrefix(firstPart, "|"):
		return strings.TrimSpace(strings.Join(continuedLines, "\n"))

	case strings.HasPrefix(firstPart, ">"):
		return strings.TrimSpace(strings.Join(continuedLines, " "))

	case strings.HasPrefix(firstPart, `"`):
		var value string
		quotedText := strings.Join(append([]string{firstPart}, continuedLines...), " ")

		if json.Unmarshal([]byte(strings.TrimSpace(quotedText)), &value) == nil {
			return value
		}

		return strings.Trim(quotedText, `" `)

	case strings.HasPrefix(firstPart, "'"):
		quotedText := strings.TrimSpace(strings.Join(append([]string{firstPart}, continuedLines...), " "))

		return strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(quotedText, "'"), "'"), "''", "'")

	default:
		return strings.TrimSpace(strings.Join(append([]string{firstPart}, continuedLines...), " "))
	}
}

// yamlText writes a value so that YAML reads it back as it is: plain when
// that is safe, as a quoted string otherwise. YAML reads JSON strings.
func yamlText(value string) string {
	isPlainSafe := value != "" &&
		!strings.ContainsAny(value[:1], "-?:,[]{}#&*!|>'\"%@` ") &&
		!strings.ContainsAny(value, "\n\t") &&
		!strings.Contains(value, ": ") &&
		!strings.Contains(value, " #") &&
		!strings.HasSuffix(value, " ") &&
		!strings.HasSuffix(value, ":")

	if isPlainSafe {
		return value
	}

	quoted, _ := json.Marshal(value)

	return string(quoted)
}

// checkSkillFields checks a skill before it is saved, and returns its name
// and description cleaned up.
func checkSkillFields(name, description, instructions string) (string, string, error) {
	name = strings.TrimSpace(name)
	description = strings.Join(strings.Fields(description), " ")

	switch {
	case !skillNamePattern.MatchString(name):
		return name, description, fmt.Errorf("%q is not a usable skill name: use up to 64 lowercase letters, digits and hyphens", name)

	case description == "":
		return name, description, errors.New("a skill needs a description: say what it does and when to use it")

	// SKILL.md is read back as UTF-8; other bytes would come back changed.
	case !utf8.ValidString(description) || !utf8.ValidString(instructions):
		return name, description, errors.New("the description and instructions must be UTF-8 text")

	case len(description) > maxDescriptionBytes:
		return name, description, fmt.Errorf("the description is longer than %d bytes: shorten it to what the skill does and when to use it", maxDescriptionBytes)
	}

	return name, description, nil
}

// Save writes a skill the user made or changed on the page. A skill that is
// renamed keeps its folder, and with it its other files.
func (store *SkillStore) Save(originalName, name, description, instructions string) error {
	name, description, err := checkSkillFields(name, description, instructions)

	if err != nil {
		return err
	}

	if originalName != "" && !isFolderName(originalName) {
		return fmt.Errorf("%q is not a skill", originalName)
	}

	if err := store.checkSkillsDirectory(); err != nil {
		return err
	}

	skillsDirectory := store.skillsDirectory()
	folder := filepath.Join(skillsDirectory, name)
	var otherFields []string

	if originalName != "" {
		// A linked folder is not listed, and writing into it would write
		// outside the project.
		if info, err := os.Lstat(filepath.Join(skillsDirectory, originalName)); err != nil || !info.IsDir() {
			return fmt.Errorf("there is no skill folder called %s", originalName)
		}

		originalSkill := store.readSkill(originalName)

		// The page's form holds no instructions for such a file, so saving
		// it would lose them. This also stops a rename before a SKILL.md
		// that is a link or a pipe refuses the write.
		if originalSkill.isUnreadable {
			return fmt.Errorf("%s of %s could not be read (%s); fix it by hand first, so that saving does not overwrite it", skillFileName, originalName, originalSkill.Problem)
		}

		otherFields = originalSkill.otherFields
	}

	// A new name, for a new skill or a renamed one, must be free. Lstat, so
	// that a hidden link of that name counts as taken too.
	if _, err := os.Lstat(folder); originalName != name && err == nil {
		return fmt.Errorf("there is already a skill called %s", name)
	}

	var content strings.Builder

	content.WriteString("---\n")
	content.WriteString("name: " + name + "\n")
	content.WriteString("description: " + yamlText(description) + "\n")

	for _, line := range otherFields {
		content.WriteString(line + "\n")
	}

	content.WriteString("---\n\n")
	content.WriteString(strings.TrimRight(unixLineEnds(instructions), "\r\n ") + "\n")

	if content.Len() > maxSkillBytes {
		return fmt.Errorf("the skill is larger than %d KB; shorten its instructions, or move parts into files of its folder", maxSkillBytes/1024)
	}

	// An off setting left by a folder deleted outside Focus must not turn
	// off the skill that now takes its name. The name's folder is free, so
	// nothing else uses that setting.
	if originalName != name {
		store.renameDisabled(name, "")
	}

	// Renamed only once the content is known to fit, so a refused save
	// leaves the skill as it was.
	if originalName != "" && originalName != name {
		if err := os.Rename(filepath.Join(skillsDirectory, originalName), folder); err != nil {
			return fmt.Errorf("the skill could not be renamed: %v", err)
		}

		store.renameDisabled(originalName, name)
	}

	return writeProjectText(filepath.Join(folder, skillFileName), content.String())
}

// isFolderName reports whether name names a folder directly inside the
// skills folder, and nothing that leads out of it. Folders made by hand may
// have names a new skill could not be given, so this is looser than
// skillNamePattern.
func isFolderName(name string) bool {
	return name != "" && name != "." && name != ".." && name == filepath.Base(name)
}

// Remove moves a skill's folder to .focus/archive, so that nothing is lost.
func (store *SkillStore) Remove(name string) error {
	if !isFolderName(name) {
		return fmt.Errorf("%q is not a skill", name)
	}

	if err := store.checkSkillsDirectory(); err != nil {
		return err
	}

	folder := filepath.Join(store.skillsDirectory(), name)

	if _, err := os.Stat(folder); err != nil {
		return fmt.Errorf("there is no skill called %s", name)
	}

	archivedFolder, err := newArchivePath(store.directory, "skill-"+name+"-", "")

	if err != nil {
		return err
	}

	if err := os.Rename(folder, archivedFolder); err != nil {
		return err
	}

	store.renameDisabled(name, "")

	return nil
}

// SetEnabled turns a skill on or off. The configuration to save is Config.
func (store *SkillStore) SetEnabled(name string, isEnabled bool) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	store.disabled = slices.DeleteFunc(slices.Clone(store.disabled), func(disabledName string) bool {
		return disabledName == name
	})

	if !isEnabled {
		store.disabled = append(store.disabled, name)
		slices.Sort(store.disabled)
	}
}

// Config returns what is saved under the skills key.
func (store *SkillStore) Config() SkillsConfig {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	return SkillsConfig{Disabled: append([]string{}, store.disabled...)}
}

// renameDisabled carries a skill's off setting over to its new name; an
// empty new name forgets it.
func (store *SkillStore) renameDisabled(oldName, newName string) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	position := slices.Index(store.disabled, oldName)

	if position < 0 {
		return
	}

	if newName == "" {
		store.disabled = slices.Delete(slices.Clone(store.disabled), position, position+1)
	} else {
		store.disabled = slices.Clone(store.disabled)
		store.disabled[position] = newName
	}
}

func (store *SkillStore) StatusEvent() Event {
	return Event{Type: "skills", Skills: store.List()}
}

// promptSection lists the usable skills for the system prompt; it is empty
// when there are none.
func (store *SkillStore) promptSection() string {
	usableSkills := store.Usable()

	if len(usableSkills) == 0 {
		return ""
	}

	var section strings.Builder

	section.WriteString(skillsHeading)

	for _, skill := range usableSkills {
		fmt.Fprintf(&section, "- %s: %s\n", skill.Name, skill.Description)
	}

	return strings.TrimRight(section.String(), "\n")
}

// runSkill returns a skill's instructions to the model.
func runSkill(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error) {
	var arguments struct {
		Name string `json:"name"`
	}

	if err := decodeArguments(rawArguments, &arguments); err != nil {
		return "", err
	}

	usableSkills := skillStore.Usable()
	position := slices.IndexFunc(usableSkills, func(skill Skill) bool {
		return skill.Name == strings.TrimSpace(arguments.Name)
	})

	if position < 0 {
		var names []string

		for _, skill := range usableSkills {
			names = append(names, skill.Name)
		}

		if len(names) == 0 {
			return "", fmt.Errorf("there is no skill called %q, and no skills are available.", arguments.Name)
		}

		return "", fmt.Errorf("there is no skill called %q. The available skills are: %s.", arguments.Name, strings.Join(names, ", "))
	}

	skill := usableSkills[position]
	folder := filepath.ToSlash(filepath.Join(focusDirectoryName, skillsDirectoryName, skill.Name))
	instructions := skill.Instructions
	var endNote string

	// Too long for one result: the model reads the rest itself.
	if len(instructions) > skillInstructionBytes {
		cutAt := strings.LastIndex(instructions[:skillInstructionBytes], "\n")
		nextLine := skill.instructionsLine + strings.Count(instructions[:max(cutAt, 0)], "\n") + 1

		// One line longer than the limit is cut inside it, on a character
		// boundary, and the rest is read from that same line.
		if cutAt <= 0 {
			cutAt = len(strings.ToValidUTF8(instructions[:skillInstructionBytes], ""))
			nextLine = skill.instructionsLine
		}

		instructions = instructions[:cutAt]
		endNote = fmt.Sprintf("\n\n[The instructions continue. Read %s/%s with offset %d for the rest.]", folder, skillFileName, nextLine)
	}

	header := fmt.Sprintf("Skill %s. Its folder is %s; paths in these instructions are relative to it.\n\n", skill.Name, folder)

	return header + instructions + endNote, nil
}

var skillTool = Tool{
	Summary:  "Loads a skill's instructions. Off, the skills list leaves the prompt too.",
	Approval: "Runs without asking.",
	Name:     "focus__skill",
	Run:      runSkill,
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__skill",
		"description":"Load a skill's instructions, before a task it matches.",
		"parameters":{"type":"object","properties":{
			"name":{"type":"string","description":"For example: release-notes"}
		},"required":["name"]}}}`),
}
