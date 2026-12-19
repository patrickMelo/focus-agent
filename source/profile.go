package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Focus has two built-in profiles: Build, which changes the project, and
// Research, which explores a question with the user. Each has its own
// session and system prompt; every setting is shared. One agent runs each,
// and one turn runs at a time across both. focus__switch carries a brief
// to Research and its findings back.

const (
	buildProfile    = "build"
	researchProfile = "research"

	switchToolName = "focus__switch"
)

var profileNames = []string{buildProfile, researchProfile}

// profile is what sets a built-in profile apart.
type profile struct {
	title   string // as the page and the approval notes name it
	prompt  string // the prompt its system prompt starts from
	session string // its session file's name
	lead    string // what its message starts with in the other profile
}

var builtInProfiles = map[string]profile{
	buildProfile:    {title: "Build", prompt: "system", session: buildSessionName, lead: "Brief from the Build session. Research this with the user:"},
	researchProfile: {title: "Research", prompt: "research", session: researchSessionName, lead: "Findings from the Research session:"},
}

// profileOf gives an unknown name, such as an agent's that a test made
// without one, Build's.
func profileOf(name string) profile {
	if builtIn, isKnown := builtInProfiles[name]; isKnown {
		return builtIn
	}

	return builtInProfiles[buildProfile]
}

// openProfileSessions opens every profile's session, before any is given
// to its agent: a failure leaves no profile with a session and another
// without.
func openProfileSessions(directory string) (map[string]*Session, map[string][]Record, error) {
	sessions := map[string]*Session{}
	sessionRecords := map[string][]Record{}

	for _, name := range profileNames {
		session, records, err := OpenNamedSession(directory, profileOf(name).session)

		if err != nil {
			for _, opened := range sessions {
				opened.Close()
			}

			return nil, nil, err
		}

		sessions[name], sessionRecords[name] = session, records
	}

	return sessions, sessionRecords, nil
}

//go:embed prompts/research.md
var researchInstruction string

// ProfilesConfig is the profiles key of the config file.
type ProfilesConfig struct {
	Active string `json:"active"` // the profile the page opens on
}

// withDefaults makes an unknown active profile Build.
func (profiles ProfilesConfig) withDefaults() ProfilesConfig {
	if !slices.Contains(profileNames, profiles.Active) {
		profiles.Active = buildProfile
	}

	return profiles
}

func otherProfile(profile string) string {
	if profile == researchProfile {
		return buildProfile
	}

	return researchProfile
}

var switchTool = Tool{
	Summary:  "Switches to the other profile, Build or Research, carrying a message.",
	Approval: "Asks first when it starts or goes back to Research, or starts a new session.",
	Name:     switchToolName,
	Run: func(context.Context, string, json.RawMessage) (string, error) {
		return "", errors.New("focus__switch runs only from a turn")
	},
	Schema: switchSchema(buildProfile),
}

// switchSchema is focus__switch as each profile offers it: the message
// is a brief on the way to Research and findings on the way back.
func switchSchema(profile string) json.RawMessage {
	description := "Switch to the Research profile: a session of its own where the user researches a question with you, before you build. Only when the user asks for a research session or agrees to one; for a lookup you can finish alone, use focus__subagent. The user is asked first."
	messageDescription := "The brief for Research: the question, what is known, what the user asked for"
	newDescription := "true starts a new Research session, archiving the last one; false goes on with it"

	if profile == researchProfile {
		description = "Switch back to the Build profile, with your findings. Only when the user asks you to send them, or says the research is done."
		messageDescription = "The findings: what you learned, with paths and links, open questions, and what you recommend"
		newDescription = "true starts a new Build session, archiving the current one; leave it out to go on with it"
	}

	schema, _ := json.Marshal(map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        switchToolName,
			"description": description,
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"message": map[string]string{"type": "string", "description": messageDescription},
					"new":     map[string]string{"type": "boolean", "description": newDescription},
				},
				"required": []string{"message"},
			},
		},
	})

	return schema
}

type switchArguments struct {
	Message string `json:"message"`
	New     bool   `json:"new"`
}

// switchRequest is a switch the model made, for the app to carry out once
// the turn has returned.
type switchRequest struct {
	from    string
	message string
	isNew   bool
}

// deniedSwitchResult stands in for deniedResult after a denied switch, and
// is counted as a denied call as that is.
const deniedSwitchResult = "The user did not switch. If you meant to look something up, use focus__subagent; otherwise ask the user what they want."

// runSwitch handles a focus__switch call: it asks first where the switch
// starts or goes back to Research, or archives a session, and leaves the
// switch for the app. The turn ends after it.
func (agent *Agent) runSwitch(ctx context.Context, call ToolCall, parent string) string {
	if parent != "" {
		return "Error: a subagent cannot switch profiles. Answer the main conversation instead."
	}

	var arguments switchArguments

	if err := decodeArguments(json.RawMessage(call.Arguments), &arguments); err != nil {
		return "Error: " + err.Error()
	}

	if strings.TrimSpace(arguments.Message) == "" {
		return "Error: message is required: the brief or the findings the other profile starts from."
	}

	target := otherProfile(agent.profile)

	// Allow rules do not cover it: starting a research session, or
	// archiving one, is the user's call each time.
	if target == researchProfile || arguments.New {
		if endResult := agent.ask(ctx, call, parent, agent.switchNote(target, arguments.New)); endResult == deniedResult {
			return deniedSwitchResult
		} else if endResult != "" {
			return endResult
		}
	}

	agent.pendingSwitch.Store(&switchRequest{from: agent.profile, message: arguments.Message, isNew: arguments.New})

	return fmt.Sprintf("Switched to %s, which goes on from your message. Stop here: this turn is over.", profileOf(target).title)
}

// switchNote tells the user, on the approval card, what the switch does to
// the other profile's session.
func (agent *Agent) switchNote(target string, isNew bool) string {
	title := profileOf(target).title
	messageCount := 0
	var lastUsed time.Time

	if agent.other != nil {
		messageCount = int(agent.other.messageCount.Load())
		lastUsed = time.UnixMilli(agent.other.lastRecordTime.Load())
	}

	if messageCount == 0 {
		return fmt.Sprintf("Switches to %s, which starts from this message.", title)
	}

	session := fmt.Sprintf("%s session (%d messages, last used %s)", title, messageCount, describeAge(time.Since(lastUsed)))

	if isNew {
		return fmt.Sprintf("Starts a new %s session from this message. The %s moves to the archive.", title, session)
	}

	return fmt.Sprintf("Goes on with the %s, from this message.", session)
}

// handoffRecord is how a switch's message starts the other profile's
// turn: a user message the page shows as a card from the profile it came
// from.
func handoffRecord(request switchRequest) Record {
	return Record{Message: Message{Role: "user", Content: profileOf(request.from).lead + "\n\n" + request.message}, Handoff: request.from}
}

// Receive runs a turn that a switch from the other profile started, with
// the handoff record as its first message.
func (agent *Agent) Receive(ctx context.Context, handoff Record, toggles Toggles) error {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	return agent.reportTurn(ctx, agent.runTurn(ctx, handoff, toggles))
}

// newProfileAgent starts the agent of a profile, with its own prompt.
func newProfileAgent(profileName string, client *Client, directory string, session *Session, records []Record, emit func(Event)) *Agent {
	prompt, _ := findPrompt(profileOf(profileName).prompt)
	agent := NewAgent(client, directory, fillPrompt(prompt.Default, directory), session, records, emit)
	agent.profile = profileName

	return agent
}

// conversationSlot is the server slot the profile's conversation keeps its
// cache in: Build the first; Research a third when the server has one,
// else the one subagents use, which leaves Build's cache as it is.
func (agent *Agent) conversationSlot() int {
	if agent.profile != researchProfile || agent.slotCount < 2 {
		return mainSlot
	}

	if agent.slotCount >= 3 {
		return researchSlot
	}

	// With two slots, Research and its subagents take turns in the second,
	// so a subagent's task makes the server read Research's conversation
	// again; Build's cache stays whole, which matters more.
	return subagentSlot
}

// profilesEvent tells the pages which profile is active. The caller holds
// app.mutex.
func (app *App) profilesEvent() Event {
	profiles := app.config.Profiles

	return Event{Type: "profiles", Profiles: &profiles}
}

// eachAgent runs change on both profiles' agents, for what they share.
func (app *App) eachAgent(change func(*Agent)) {
	for _, agent := range app.agents {
		change(agent)
	}
}

// activate shows a profile's conversation on every page, as the agent
// that runs the next turn. The caller holds app.mutex, between turns.
func (app *App) activate(profile string) error {
	profiles := app.config.Profiles
	profiles.Active = profile

	if err := app.saveProfiles(profiles); err != nil {
		return err
	}

	app.agent = app.agents[profile]
	app.active.Store(&profile)
	app.showConversation(app.agent.Records())

	return nil
}

// saveProfiles writes the profiles key once the folder has a .focus, and
// keeps it; before that, they live only for this run, as nothing is
// written to a folder not yet chosen. The caller holds app.mutex.
func (app *App) saveProfiles(profiles ProfilesConfig) error {
	if app.isInitialized {
		if err := saveConfigKey(app.directory, "profiles", profiles); err != nil {
			return err
		}
	}

	app.config.Profiles = profiles

	return nil
}

// handleProfile switches the profile the user works in, between turns.
func (app *App) handleProfile(response http.ResponseWriter, request *http.Request) {
	var body struct {
		Name string `json:"name"`
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil || !slices.Contains(profileNames, body.Name) {
		http.Error(response, "name must be build or research", http.StatusBadRequest)
		return
	}

	if !app.lockBetweenTurns(response) {
		return
	}

	defer app.mutex.Unlock()

	if err := app.activate(body.Name); err != nil {
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	response.WriteHeader(http.StatusNoContent)
}

// runTurns runs a turn and, while it ends in a switch, the turn the switch
// starts in the other profile, all as one turn for the pages: Stop ends
// the chain, and done goes out after the last.
func (app *App) runTurns(turnCtx context.Context, toggles Toggles, run func(context.Context, Toggles)) {
	run(turnCtx, toggles)

	for {
		// Taken even when the turn was stopped, so it cannot fire after a
		// later run, such as a compaction, that does not clear it.
		request := app.agent.pendingSwitch.Swap(nil)

		if request == nil || turnCtx.Err() != nil {
			return
		}

		target := otherProfile(request.from)

		app.mutex.Lock()

		if request.isNew {
			if err := app.agents[target].Reset(); err != nil {
				app.mutex.Unlock()
				app.hub.Emit(Event{Type: "error", Text: "The switch failed: " + err.Error()})
				return
			}
		}

		err := app.activate(target)
		app.mutex.Unlock()

		if err != nil {
			app.hub.Emit(Event{Type: "error", Text: "The switch failed: " + err.Error()})
			return
		}

		handoff := handoffRecord(*request)
		app.hub.Emit(Event{Type: "handoff", Text: handoff.Content, Profile: request.from})
		app.agent.Receive(turnCtx, handoff, toggles)
	}
}
