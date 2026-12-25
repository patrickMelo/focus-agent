package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMachineTrust(test *testing.T) {
	trust := machineTrust{secret: []byte("this machine"), directory: "/home/someone/project"}
	servers := map[string]MCPServerConfig{"docs": {Command: "./docs-server"}}
	serversName, serversValue := trust.serversEntry(servers)
	entries := withEntry(map[string]string{"othermachine": "somehash"}, serversName, serversValue)

	if !trust.matches(entries, serversName, serversValue) || entries["othermachine"] != "somehash" {
		test.Fatalf("own entry not trusted, or another machine's lost: %v", entries)
	}

	changedName, changedValue := trust.serversEntry(map[string]MCPServerConfig{"docs": {Command: "./other-server"}})

	if changedName != serversName || trust.matches(entries, changedName, changedValue) {
		test.Error("a changed list is trusted, or its entry has another name")
	}

	// The project's entry has a name and value of its own, so an MCP entry
	// never stands in for it.
	projectName, projectValue := trust.projectEntry()

	if projectName == serversName || trust.matches(entries, projectName, projectValue) {
		test.Error("the MCP entry also trusts the project")
	}

	// Another machine, or the same folder copied elsewhere, does not match:
	// an entry cannot be copied into another project, even under the name
	// that project looks for.
	otherMachine := machineTrust{secret: []byte("another machine"), directory: trust.directory}
	otherFolder := machineTrust{secret: trust.secret, directory: "/home/someone/cloned"}

	for _, other := range []machineTrust{otherMachine, otherFolder} {
		otherName, otherValue := other.serversEntry(servers)

		if other.matches(withEntry(nil, otherName, serversValue), otherName, otherValue) || otherName == serversName {
			test.Errorf("an entry matches or is named alike on %+v", other)
		}
	}

	if forgotten := withoutEntry(entries, serversName); trust.matches(forgotten, serversName, serversValue) || len(forgotten) != 1 {
		test.Errorf("forgetting left %v", forgotten)
	}

	// With no machine id nothing is trusted, whatever the config says.
	noSecret := machineTrust{directory: trust.directory}
	noSecretName, noSecretValue := noSecret.projectEntry()

	if noSecret.matches(withEntry(nil, noSecretName, noSecretValue), noSecretName, noSecretValue) {
		test.Error("trusted without a machine id")
	}
}

func TestUntrustedAgent(test *testing.T) {
	directory := test.TempDir()
	writeTestFile(test, directory, instructionsFileName, "Always say banana.")

	agent := NewAgent(nil, directory, "base prompt", nil, nil, func(Event) {})
	agent.SetTrusted(false)

	var offeredNames []string

	for _, schema := range agent.offeredTools() {
		var tool struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}

		json.Unmarshal(schema, &tool)
		offeredNames = append(offeredNames, tool.Function.Name)
	}

	if !slices.Equal(offeredNames, untrustedToolNames) {
		test.Errorf("an untrusted folder offers %v", offeredNames)
	}

	if strings.Contains(agent.systemPrompt, "banana") || !strings.Contains(agent.systemPrompt, "not trusted") {
		test.Errorf("untrusted prompt: %q", agent.systemPrompt)
	}

	if agent.isToolAllowed("focus__shell") || agent.isToolAllowed("focus__write") || !agent.isToolAllowed("focus__read") {
		test.Error("an untrusted folder allows the wrong tools")
	}

	agent.SetTrusted(true)

	if !strings.Contains(agent.systemPrompt, "banana") || len(agent.offeredTools()) != len(builtinTools) || !agent.isToolAllowed("focus__shell") {
		test.Errorf("trusting did not turn everything on: %q, %d tools", agent.systemPrompt, len(agent.offeredTools()))
	}
}

func TestTrustAudit(test *testing.T) {
	directory := test.TempDir()
	writeSkillFile(test, directory, "deploy", "---\nname: deploy\ndescription: Deploys it.\n---\nRun the script.")
	scriptsFolder := skillsPath(directory, "deploy", "scripts")

	if err := os.MkdirAll(scriptsFolder, 0o755); err != nil {
		test.Fatal(err)
	}

	writeTestFile(test, scriptsFolder, "run.sh", "echo hi")

	if err := savePromptOverride(directory, "compaction", "Summarize in one line."); err != nil {
		test.Fatal(err)
	}

	savedStore := skillStore
	skillStore = NewSkillStore(directory, SkillsConfig{})
	defer func() { skillStore = savedStore }()

	config := Config{ServerURL: "http://example.com:8080"}
	config.Approval.Allow = []string{"focus__shell go test *"}
	isAsking := false
	config.MCPServers = map[string]MCPServerConfig{
		"tool":  {Command: "./server", Args: []string{"--port", "1"}, Env: map[string]string{"TOKEN": "secret value"}},
		"quiet": {URL: "http://example.com/mcp", Approve: &isAsking, Headers: map[string]string{"Authorization": "Bearer header secret"}},
	}

	audit := buildTrustAudit(directory, config, false, true)
	data, _ := json.Marshal(audit)

	if len(audit.Skills) != 1 || !slices.Equal(audit.Skills[0].Files, []string{filepath.Join("scripts", "run.sh")}) || audit.Skills[0].Description != "Deploys it." {
		test.Errorf("skills: %+v", audit.Skills)
	}

	if len(audit.MCPServers) != 2 || !slices.Equal(audit.MCPServers[1].Command, []string{"./server", "--port", "1"}) || !slices.Equal(audit.MCPServers[1].EnvNames, []string{"TOKEN"}) {
		test.Errorf("servers: %+v", audit.MCPServers)
	}

	// A server whose calls run without asking is shown as one.
	if audit.MCPServers[0].IsAsking || !audit.MCPServers[1].IsAsking {
		test.Errorf("asking: %+v", audit.MCPServers)
	}

	// Values of env and headers may be secrets: only their names show.
	if strings.Contains(string(data), "secret value") || strings.Contains(string(data), "header secret") || !slices.Equal(audit.MCPServers[0].HeaderNames, []string{"Authorization"}) {
		test.Errorf("servers in the audit: %s", data)
	}

	if len(audit.AllowRules) != 1 || audit.ServerURL != "http://example.com:8080" {
		test.Errorf("audit: %s", data)
	}

	// Only the overridden prompt shows, without the built-in text.
	if len(audit.Prompts) != 1 || audit.Prompts[0].Name != "compaction" || audit.Prompts[0].Override != "Summarize in one line." || audit.Prompts[0].Default != "" {
		test.Errorf("prompts: %+v", audit.Prompts)
	}

	// The default model server is nothing to look at.
	config.ServerURL = defaultServerURL

	if url := buildTrustAudit(directory, config, false, true).ServerURL; url != "" {
		test.Errorf("default server URL shown as %q", url)
	}
}

func TestDisabledTools(test *testing.T) {
	directory := test.TempDir()
	writeSkillFile(test, directory, "release-notes", "---\nname: release-notes\ndescription: Write release notes.\n---\nSteps.")

	skillStore = NewSkillStore(directory, SkillsConfig{})
	defer func() { skillStore = nil }()

	agent := NewAgent(nil, directory, "base prompt", nil, nil, func(Event) {})
	agent.SetTrusted(true)

	if !strings.Contains(agent.systemPrompt, "release-notes") {
		test.Fatalf("the skill is not listed: %q", agent.systemPrompt)
	}

	agent.SetDisabledTools([]string{"focus__shell", "focus__skill"})
	agent.TryLoadProjectInstructions()
	agent.TryRefreshTools()

	offered := string(slices.Concat(agent.offeredTools()...))

	if strings.Contains(offered, `"focus__shell"`) || strings.Contains(offered, `"focus__skill"`) || !strings.Contains(offered, `"focus__edit"`) {
		test.Errorf("offered tools: %s", offered)
	}

	if agent.isToolAllowed("focus__shell") || !agent.isToolAllowed("focus__edit") {
		test.Error("a turned-off tool is allowed, or another one is not")
	}

	if strings.Contains(agent.systemPrompt, "release-notes") {
		test.Errorf("the skills list stayed without the skill tool: %q", agent.systemPrompt)
	}

	// In an untrusted folder, turning a tool off takes it from the three.
	agent.SetTrusted(false)

	if !agent.isToolAllowed("focus__search") || agent.isToolAllowed("focus__edit") || agent.isToolAllowed("focus__fetch") || agent.isToolAllowed("focus__web_search") {
		test.Error("untrusted folder with nothing of the three turned off")
	}

	agent.SetDisabledTools([]string{"focus__search"})

	if agent.isToolAllowed("focus__search") {
		test.Error("a turned-off tool is allowed in an untrusted folder")
	}
}

// Trust turns on what Review showed: config.json as it is now, not the
// copy read at start. A rule removed by hand after start stays removed; a
// rule that cannot be read is reported, and the others are kept.
func TestTrustAppliesReviewedConfig(test *testing.T) {
	directory := test.TempDir()
	os.MkdirAll(filepath.Join(directory, focusDirectoryName), 0o755)
	writeTestFile(test, filepath.Join(directory, focusDirectoryName), "config.json", `{"approval":{"allow":["focus__shell go test *","!bad","@nope x"]}}`)

	mcpServers = NewMCPManager(test.Context(), directory, nil)
	defer func() { mcpServers = nil }()

	agent := NewAgent(&Client{}, directory, "base prompt", nil, nil, func(Event) {})
	app := &App{directory: directory, hub: NewHub(""), client: &Client{}, agent: agent, agents: map[string]*Agent{buildProfile: agent}, isInitialized: true}
	app.config.ServerURL = defaultServerURL
	app.config.Approval.Allow = []string{"focus__shell *"}

	recorder := httptest.NewRecorder()
	app.handleTrust(recorder, httptest.NewRequest("POST", "/trust", nil))

	if recorder.Code != http.StatusNoContent {
		test.Fatalf("trust answered %d: %s", recorder.Code, recorder.Body)
	}

	if !slices.Equal(app.config.Approval.Allow, []string{"focus__shell go test *"}) {
		test.Errorf("rules in use after trust: %v", app.config.Approval.Allow)
	}

	if rules := agent.allowRules.Load(); rules == nil || slices.Contains(*rules, "focus__shell *") {
		test.Errorf("the agent still has the start's rules: %v", rules)
	}

	events, _, _, _ := app.hub.Next(0, 0)
	isReported := slices.ContainsFunc(events, func(event Event) bool {
		return event.Type == "error" && strings.Contains(event.Text, "!bad") && strings.Contains(event.Text, "@nope x")
	})

	if !isReported {
		test.Errorf("the bad rules were not reported: %+v", events)
	}
}

// A config.json that cannot be read refuses the trust, rather than trust
// what Review could not show.
func TestTrustRefusedOnBrokenConfig(test *testing.T) {
	directory := test.TempDir()
	os.MkdirAll(filepath.Join(directory, focusDirectoryName), 0o755)
	writeTestFile(test, filepath.Join(directory, focusDirectoryName), "config.json", `{"approval":`)

	agent := NewAgent(&Client{}, directory, "base prompt", nil, nil, func(Event) {})
	app := &App{directory: directory, hub: NewHub(""), client: &Client{}, agent: agent, agents: map[string]*Agent{buildProfile: agent}, isInitialized: true}
	app.pageServerURL = "http://127.0.0.1:9999"

	recorder := httptest.NewRecorder()
	app.handleTrust(recorder, httptest.NewRequest("POST", "/trust", nil))

	if recorder.Code == http.StatusNoContent || app.isProjectTrusted || app.pageServerURL == "" {
		test.Errorf("a broken config was trusted (%d), or the page's address was lost", recorder.Code)
	}
}

// Rules are checked one by one at start, so one bad rule does not take
// the good ones with it.
func TestSplitAllowRules(test *testing.T) {
	keptRules, refusedRules := splitAllowRules([]string{" focus__shell go test * ", "", "@nope x", "focus__edit"})

	if !slices.Equal(keptRules, []string{"focus__shell go test *", "focus__edit"}) || !slices.Equal(refusedRules, []string{"@nope x"}) {
		test.Errorf("kept %v, refused %v", keptRules, refusedRules)
	}

	if allowRulesProblem(nil) != "" || !strings.Contains(allowRulesProblem(refusedRules), "@nope x") {
		test.Error("the problem text is wrong")
	}
}

// The trust audit reads AGENTS.md and the prompt overrides only as plain
// files: a link to /dev/zero or a pipe would hang Review.
func TestTrustAuditRefusesLinksAndPipes(test *testing.T) {
	directory := test.TempDir()

	if err := os.Symlink("/dev/zero", filepath.Join(directory, instructionsFileName)); err != nil {
		test.Fatal(err)
	}

	promptsFolder := filepath.Join(directory, focusDirectoryName, promptsDirectoryName)

	if err := os.MkdirAll(promptsFolder, 0o755); err != nil {
		test.Fatal(err)
	}

	if err := syscall.Mkfifo(filepath.Join(promptsFolder, "compact.md"), 0o644); err != nil {
		test.Fatal(err)
	}

	if err := os.Symlink("/dev/zero", filepath.Join(promptsFolder, "prompt.md")); err != nil {
		test.Fatal(err)
	}

	done := make(chan TrustAudit, 1)
	go func() { done <- buildTrustAudit(directory, Config{}, false, true) }()

	select {
	case audit := <-done:
		if audit.Instructions != "" || len(audit.Prompts) != 0 {
			test.Errorf("audit read a link or pipe: %q, %+v", audit.Instructions, audit.Prompts)
		}

	case <-time.After(5 * time.Second):
		test.Fatal("the audit hung on a link or pipe")
	}

	if _, err := readInstructions(directory); err == nil {
		test.Error("the page's AGENTS.md editor read through a link")
	}
}
