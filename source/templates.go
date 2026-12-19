package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"slices"
)

// Skill templates are skills built into Focus, written for any project: a
// project adds one as its own copy in .focus/skills, to keep or change.
//
//go:embed templates/skills
var skillTemplateFiles embed.FS

// skillTemplates reads the built-in templates, sorted by name: ReadDir sorts
// the folders, which are named after their skills.
func skillTemplates() []Skill {
	var templates []Skill

	entries, _ := fs.ReadDir(skillTemplateFiles, "templates/skills")

	for _, entry := range entries {
		content, err := skillTemplateFiles.ReadFile(path.Join("templates/skills", entry.Name(), "SKILL.md"))

		if err != nil {
			continue
		}

		if skill, err := parseSkill(string(content)); err == nil {
			templates = append(templates, skill)
		}
	}

	return templates
}

// addSkillTemplate copies a template into the project's skills, refusing
// to replace a skill of the same name.
func addSkillTemplate(name string) error {
	templates := skillTemplates()
	position := slices.IndexFunc(templates, func(template Skill) bool { return template.Name == name })

	if position < 0 {
		return fmt.Errorf("there is no skill template named %q", name)
	}

	template := templates[position]

	return skillStore.Save("", template.Name, template.Description, template.Instructions)
}

// handleSkillTemplates lists the templates for the Skills page and the
// welcome card: each name, description and instructions.
func (app *App) handleSkillTemplates(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Content-Type", "application/json")
	json.NewEncoder(response).Encode(skillTemplates())
}
