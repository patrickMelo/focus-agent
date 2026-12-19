package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A cloned repository brings files Focus acts on: AGENTS.md, skills, MCP
// servers and settings. Until the user trusts the folder, the model may only
// use the tools that look, and none of those are used. MCP servers need a
// trust of their own on top, for exactly the list the user connected.
//
// Like ssh's known_hosts, each machine leaves one entry in project_trusted
// and one in mcp_trusted. Every entry is made with a key of the folder's
// own, itself a keyed hash of the folder's path with the machine's secret,
// so a repository's author cannot write an entry that matches another
// person's machine, and an entry copied into another folder matches nothing.

// The machine's random id, made when the system was installed. Its man page
// asks never to publish it, only keyed hashes of it, as here.
var machineIDPaths = []string{"/etc/machine-id", "/var/lib/dbus/machine-id"}

// The length of an entry's name: enough to tell a few machines apart.
const trustEntryNameLength = 12

type machineTrust struct {
	secret    []byte // empty when the machine has no id: nothing is trusted then
	directory string
}

func newMachineTrust(directory string) machineTrust {
	for _, path := range machineIDPaths {
		data, err := os.ReadFile(path)
		data = bytes.TrimSpace(data)

		if err == nil && len(data) > 0 {
			return machineTrust{secret: data, directory: directory}
		}
	}

	return machineTrust{directory: directory}
}

func (trust machineTrust) isAvailable() bool {
	return len(trust.secret) > 0
}

// sign hashes the parts with the key, each part ended by a zero byte so
// that two lists of parts never hash alike.
func sign(key []byte, parts ...string) []byte {
	mac := hmac.New(sha256.New, key)

	for _, part := range parts {
		mac.Write([]byte(part))
		mac.Write([]byte{0})
	}

	return mac.Sum(nil)
}

// folderKey is the key every entry of this folder is made with. It is never
// written anywhere, and the machine's secret is used for nothing else.
func (trust machineTrust) folderKey() []byte {
	return sign(trust.secret, "focus folder", trust.directory)
}

// entry returns an entry's name and value. Each kind of trust has prefixes
// of its own, so no entry of one kind ever matches another. The names
// differ from folder to folder, so they cannot be used to follow a machine
// across projects.
func (trust machineTrust) entry(kind string, content string) (string, string) {
	folderKey := trust.folderKey()
	name := hex.EncodeToString(sign(folderKey, "focus "+kind+" entry"))[:trustEntryNameLength]
	value := hex.EncodeToString(sign(folderKey, "focus "+kind+" trust", content))

	return name, value
}

func (trust machineTrust) projectEntry() (string, string) {
	return trust.entry("project", "")
}

// serversEntry covers the whole list: any change to it made elsewhere asks
// again.
func (trust machineTrust) serversEntry(servers map[string]MCPServerConfig) (string, string) {
	if servers == nil {
		servers = map[string]MCPServerConfig{}
	}

	// Turning a server on or off is the user's switch on the page, and
	// does not ask again.
	servers = maps.Clone(servers)

	for name, server := range servers {
		server.Enabled = nil
		servers[name] = server
	}

	// A map is written with its keys in order, so the text is stable.
	data, _ := json.Marshal(servers)

	return trust.entry("mcp", string(data))
}

// matches reports whether the entries hold this machine's entry.
func (trust machineTrust) matches(entries map[string]string, name, value string) bool {
	if !trust.isAvailable() {
		return false
	}

	storedValue, isStored := entries[name]

	return isStored && hmac.Equal([]byte(storedValue), []byte(value))
}

// withEntry returns the entries with this machine's set, leaving the
// others' alone.
func withEntry(entries map[string]string, name, value string) map[string]string {
	updated := withoutEntry(entries, name)
	updated[name] = value

	return updated
}

func withoutEntry(entries map[string]string, name string) map[string]string {
	updated := maps.Clone(entries)

	if updated == nil {
		updated = map[string]string{}
	}

	delete(updated, name)

	return updated
}

// --------------------------------------------------------------- Audit

// TrustAudit is everything trusting the folder turns on, for the user to
// look at first.
type TrustAudit struct {
	IsTrusted    bool          `json:"trusted"`
	CanRemember  bool          `json:"can_remember"` // false without a machine id: the trust lasts one run
	Instructions string        `json:"instructions"` // AGENTS.md, as the model would read it
	Skills       []AuditSkill  `json:"skills"`
	MCPServers   []AuditServer `json:"mcp_servers"`
	Prompts      []Prompt      `json:"prompts"`              // the overridden ones only
	AllowRules   []string      `json:"allow_rules"`          // approval.allow: calls that run without asking
	ServerURL    string        `json:"server_url,omitempty"` // the config's model server, when not the default
}

type AuditSkill struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Files       []string `json:"files"` // besides SKILL.md, such as scripts
	Problem     string   `json:"problem,omitempty"`
}

// AuditServer leaves out the values of env and headers: they may be
// secrets, and their names say enough.
type AuditServer struct {
	Name        string   `json:"name"`
	Command     []string `json:"command,omitempty"`
	URL         string   `json:"url,omitempty"`
	EnvNames    []string `json:"env_names,omitempty"`
	HeaderNames []string `json:"header_names,omitempty"`
	IsEnabled   bool     `json:"enabled"`
	IsAsking    bool     `json:"asks"` // false: its calls run without asking
}

func buildTrustAudit(directory string, config Config, isTrusted, canRemember bool) TrustAudit {
	audit := TrustAudit{
		IsTrusted:    isTrusted,
		CanRemember:  canRemember,
		Instructions: readProjectInstructions(directory),
		Skills:       []AuditSkill{},
		MCPServers:   []AuditServer{},
		Prompts:      []Prompt{},
		AllowRules:   append([]string{}, config.Approval.Allow...),
	}

	for _, prompt := range listPrompts(directory) {
		if prompt.Override != "" {
			prompt.Default = ""
			audit.Prompts = append(audit.Prompts, prompt)
		}
	}

	if config.ServerURL != defaultServerURL {
		audit.ServerURL = config.ServerURL
	}

	for _, skill := range skillStore.List() {
		audit.Skills = append(audit.Skills, AuditSkill{
			Name:        skill.Name,
			Description: skill.Description,
			Files:       skillFiles(filepath.Join(skillStore.skillsDirectory(), skill.folderName)),
			Problem:     skill.Problem,
		})
	}

	for name, server := range config.MCPServers {
		auditServer := AuditServer{Name: name, URL: server.URL, IsEnabled: server.isEnabled(), IsAsking: server.asksApproval()}

		if server.Command != "" {
			auditServer.Command = append([]string{server.Command}, server.Args...)
		}

		for envName := range server.Env {
			auditServer.EnvNames = append(auditServer.EnvNames, envName)
		}

		for headerName := range server.Headers {
			auditServer.HeaderNames = append(auditServer.HeaderNames, headerName)
		}

		slices.Sort(auditServer.EnvNames)
		slices.Sort(auditServer.HeaderNames)
		audit.MCPServers = append(audit.MCPServers, auditServer)
	}

	slices.SortFunc(audit.MCPServers, func(first, second AuditServer) int {
		return strings.Compare(first.Name, second.Name)
	})

	return audit
}

// skillFiles lists a skill's files besides SKILL.md, relative to its folder.
func skillFiles(folder string) []string {
	files := []string{}

	filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}

		relativePath, _ := filepath.Rel(folder, path)

		if relativePath != skillFileName {
			files = append(files, relativePath)
		}

		return nil
	})

	return files
}
