package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

//go:embed web
var webFiles embed.FS

//go:embed prompts/prompt.md
var promptTemplate string

type Config struct {
	ServerURL string `json:"server_url"`
	Listen    string `json:"listen"`

	Appearance Appearance `json:"appearance"`
	Toggles    Toggles    `json:"toggles"`

	MCPServers map[string]MCPServerConfig `json:"mcp_servers"`
	MCPTrusted map[string]string          `json:"mcp_trusted"` // one entry per machine; see trust.go

	// The machines that trust this folder, one entry each; see trust.go.
	ProjectTrusted map[string]string `json:"project_trusted"`
	Skills         SkillsConfig      `json:"skills"`
	Tools          ToolsConfig       `json:"tools"`
	Fetch          FetchConfig       `json:"fetch"`
	Approval       ApprovalConfig    `json:"approval"`
	Images         ImagesConfig      `json:"images"`
	Limits         LimitsConfig      `json:"limits"`
	Profiles       ProfilesConfig    `json:"profiles"`
}

// Toggles are the switches beside the input. They are kept in the config
// file, so that the next start of Focus picks up where the last one ended.
type Toggles struct {
	Thinking bool `json:"thinking"`

	// The level given to a chat template that takes one, such as low or
	// high. A template that does not list it gets the first level it lists.
	ReasoningEffort string `json:"reasoning_effort"`
}

var reasoningEffortPattern = regexp.MustCompile(`^[a-z]{0,16}$`)

// Appearance is how the page looks. It is chosen on the page and kept in
// the config file, so the project looks the same wherever it is opened.
type Appearance struct {
	Mode   string `json:"mode"`   // light, dark or system
	Accent string `json:"accent"` // one of accentNames
}

var modeNames = []string{"system", "light", "dark"}

// The page's stylesheet has a colour for each of these.
var accentNames = []string{"indigo", "blue", "teal", "green", "orange", "rose", "violet"}

// withDefaults replaces what is missing or unknown by the default.
func (appearance Appearance) withDefaults() Appearance {
	if !slices.Contains(modeNames, appearance.Mode) {
		appearance.Mode = modeNames[0]
	}

	if !slices.Contains(accentNames, appearance.Accent) {
		appearance.Accent = accentNames[0]
	}

	return appearance
}

func (appearance Appearance) isValid() bool {
	return appearance == appearance.withDefaults()
}

func configPathIn(projectDirectory string) string {
	return filepath.Join(projectDirectory, focusDirectoryName, "config.json")
}

// saveConfigKey writes one key of the config file and leaves the file's
// other keys as they are, the ones Focus does not know included.
func saveConfigKey(projectDirectory, key string, value any) error {
	configPath := configPathIn(projectDirectory)

	if err := focusLinkError(configPath); err != nil {
		return err
	}

	storedKeys := map[string]json.RawMessage{}
	data, err := os.ReadFile(configPath)

	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if err == nil {
		if err := json.Unmarshal(data, &storedKeys); err != nil {
			return fmt.Errorf("parse %s: %w", configPath, err)
		}
	}

	// A file holding null leaves no map to add to.
	if storedKeys == nil {
		storedKeys = map[string]json.RawMessage{}
	}

	valueData, err := json.Marshal(value)

	if err != nil {
		return err
	}

	storedKeys[key] = valueData
	data, err = json.MarshalIndent(storedKeys, "", "  ")

	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		return err
	}

	// The file holds the trust and every setting: a write cut short would
	// lose them all and stop the next start.
	if info, err := os.Stat(configPath); err == nil {
		return replaceFile(configPath, append(data, '\n'), info.Mode().Perm())
	}

	return os.WriteFile(configPath, append(data, '\n'), 0o644)
}

// version is Focus's own version, shown on the page and at start.
const version = "v1.1.1"

const defaultServerURL = "http://127.0.0.1:8080"

// loadConfig reads .focus/config.json from the project directory. The file
// is optional; a key it leaves out keeps its default.
func loadConfig(projectDirectory string) (Config, error) {
	config := Config{ServerURL: defaultServerURL, Listen: "127.0.0.1:7878", Fetch: FetchConfig{CacheMegabytes: defaultCacheMegabytes}, Images: ImagesConfig{MaxSide: defaultImageMaxSide}, Limits: defaultLimits()}
	config.Appearance = config.Appearance.withDefaults()
	configPath := configPathIn(projectDirectory)

	if err := focusLinkError(configPath); err != nil {
		return config, err
	}

	data, err := os.ReadFile(configPath)

	if errors.Is(err, os.ErrNotExist) {
		config.Profiles = config.Profiles.withDefaults()
		return config, nil
	}

	if err != nil {
		return config, fmt.Errorf("read %s: %w", configPath, err)
	}

	if err := json.Unmarshal(data, &config); err != nil {
		return config, fmt.Errorf("parse %s: %w", configPath, err)
	}

	config.Appearance = config.Appearance.withDefaults()
	config.Profiles = config.Profiles.withDefaults()

	return config, nil
}

// Hub keeps the events of the conversation and hands them to every connected
// page. A page that connects late, or reloads, gets them all again.
type Hub struct {
	mutex      sync.Mutex
	events     []Event
	generation int           // incremented by Reset
	changed    chan struct{} // closed and replaced on every change
	pageBuild  string        // names the page files this program serves
}

func NewHub(pageBuild string) *Hub {
	return &Hub{changed: make(chan struct{}), pageBuild: pageBuild}
}

// pageBuild returns a short name for the content of the page's files. A
// page that was left open while Focus was rebuilt and started again sees a
// name it does not know, and loads itself anew.
func pageBuild(pages fs.FS) string {
	contentHash := sha256.New()

	fs.WalkDir(pages, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		content, err := fs.ReadFile(pages, path)

		if err != nil {
			return err
		}

		contentHash.Write([]byte(path))
		contentHash.Write(content)

		return nil
	})

	return hex.EncodeToString(contentHash.Sum(nil))[:12]
}

// alwaysFresh makes the browser ask for the page's files every time, so a
// reload after a rebuild cannot show old ones.
func alwaysFresh(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Cache-Control", "no-cache")
		next.ServeHTTP(response, request)
	})
}

// Emit stamps the event with the time, so that a page which reads it later,
// in a burst, still learns how long each step took.
func (hub *Hub) Emit(event Event) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()

	if event.Time == 0 {
		event.Time = time.Now().UnixMilli()
	}

	hub.events = append(hub.events, event)
	hub.notify()
}

// Reset forgets the conversation and starts again with the given events.
func (hub *Hub) Reset(firstEvents []Event) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()

	hub.events = firstEvents
	hub.generation++
	hub.notify()
}

func (hub *Hub) notify() {
	close(hub.changed)
	hub.changed = make(chan struct{})
}

// Next returns the events a reader at (generation, cursor) has not seen, its
// new position, and a channel that closes when there is more to read. A
// reader from another generation first gets a reset event, which tells the
// page to clear what it shows, and then everything from the start.
func (hub *Hub) Next(generation, cursor int) ([]Event, int, int, <-chan struct{}) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()

	var unseenEvents []Event

	if generation != hub.generation {
		unseenEvents = append(unseenEvents, Event{Type: "reset", Text: hub.pageBuild})
		cursor = 0
	}

	unseenEvents = append(unseenEvents, mergeStreamedText(hub.events[cursor:])...)

	return unseenEvents, hub.generation, len(hub.events), hub.changed
}

// mergeStreamedText joins neighbouring pieces of streamed text of the same
// kind into one event. A model streams an answer a few characters at a
// time; a page that connects after it, or reloads, gets it in one piece
// instead of thousands. The stored events stay as they are, so readers in
// the middle of a stream are not affected.
//
// The pieces of a run are gathered in a builder, as adding each to a string
// would copy all that came before it.
func mergeStreamedText(events []Event) []Event {
	var merged []Event
	var runText strings.Builder
	isInRun := false

	endRun := func() {
		if isInRun {
			merged[len(merged)-1].Text = runText.String()
			runText.Reset()
			isInRun = false
		}
	}

	for _, event := range events {
		isStreamed := event.Type == "text" || event.Type == "reasoning" || event.Type == "summary"

		if lastEvent := len(merged) - 1; isStreamed && lastEvent >= 0 && merged[lastEvent].Type == event.Type {
			if !isInRun {
				runText.WriteString(merged[lastEvent].Text)
				isInRun = true
			}

			runText.WriteString(event.Text)
			continue
		}

		endRun()
		merged = append(merged, event)
	}

	endRun()

	return merged
}

type App struct {
	agent       *Agent            // the active profile's, which pages show and turns run in; changed under mutex
	agents      map[string]*Agent // one per profile
	active      atomic.Pointer[string]
	hub         *Hub
	shutdownCtx context.Context // cancelled when the program shuts down
	directory   string          // the project directory

	mutex           sync.Mutex
	isInitialized   bool // the folder has a .focus; until then nothing is written
	modelStatus     ModelStatus
	modelCheckNudge chan struct{}
	cancelTurn      context.CancelFunc // stops the running turn; nil when idle

	// The settings as saved, kept up to date as the page changes them. Some
	// wait for the folder's trust (server_url, approval.allow), and listen
	// applies from the next start. MCP servers, skills and tools are kept by
	// their own managers, and are not read from here. Guarded by mutex.
	config Config

	// Held while MCP servers are changed, from saving the config to
	// starting and stopping servers, so that two changes apply in the order
	// they were saved. Stopping a server can take seconds, so this is not
	// app.mutex: sending a message must not wait for it. Taken before
	// app.mutex, never after.
	mcpMutex sync.Mutex

	// This machine's secret to check and sign trust entries with, and
	// whether the user trusts this folder. Guarded by mutex.
	trust            machineTrust
	isProjectTrusted bool

	// Where the model server address comes from besides the config.
	// Guarded by mutex.
	pageServerURL        string // an address chosen on the page before the folder is trusted, saved once it is
	argumentServerURL    string // the model server Focus was started with, if any
	isServerFromArgument bool   // the argument wins over the config and over trust
	client               *Client
}

// ConnectionSettings are server_url and listen as the page shows them, with
// what is in use now.
type ConnectionSettings struct {
	ServerURL            string `json:"server_url"`           // as saved
	ServerURLInUse       string `json:"server_url_in_use"`    // the default in an untrusted folder, or the argument
	IsServerFromArgument bool   `json:"server_from_argument"` // the argument wins until Focus is started without one
	Listen               string `json:"listen"`               // as saved; used from the next start
	IsTrusted            bool   `json:"trusted"`
}

// connectionEvent describes the settings for the pages. The caller holds
// app.mutex.
func (app *App) connectionEvent() Event {
	settings := ConnectionSettings{
		ServerURL:            app.config.ServerURL,
		ServerURLInUse:       app.client.address(),
		IsServerFromArgument: app.isServerFromArgument,
		Listen:               app.config.Listen,
		IsTrusted:            app.isProjectTrusted,
	}

	return Event{Type: "connection", Connection: &settings}
}

// handleConnection takes the model server and the page's address as the
// page changed them. Each is checked as at
// start-up; the server's address applies at once, the page's address from
// the next start.
func (app *App) handleConnection(response http.ResponseWriter, request *http.Request) {
	var body struct {
		ServerURL *string `json:"server_url"`
		Listen    *string `json:"listen"`
		UseNow    bool    `json:"use_now"` // the waiting card's Connect: use the address in an untrusted folder too
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		http.Error(response, "server_url or listen is required", http.StatusBadRequest)
		return
	}

	if body.ServerURL != nil {
		if err := checkServerURL(*body.ServerURL); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
	}

	if body.Listen != nil {
		if err := checkLoopback(*body.Listen); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
	}

	app.mutex.Lock()

	// Without .focus there is nowhere to save the address Focus listens on.
	if body.Listen != nil && !app.isInitialized {
		app.mutex.Unlock()
		http.Error(response, "this folder has no .focus yet: press Use Focus Here first", http.StatusConflict)
		return
	}

	// A turn cannot go on while its model server is not ready, so a new
	// address stops it rather than wait for it: it may be stuck on a
	// server that went away.
	if body.ServerURL != nil && app.cancelTurn != nil && app.modelStatus.State != "ready" {
		app.cancelTurn()

		for attempt := 0; attempt < 50 && app.cancelTurn != nil; attempt++ {
			app.mutex.Unlock()
			time.Sleep(100 * time.Millisecond)
			app.mutex.Lock()
		}
	}

	// A new model server mid-turn would answer with a cache of nothing.
	if body.ServerURL != nil && app.cancelTurn != nil {
		app.mutex.Unlock()
		http.Error(response, "the model server cannot be changed while a turn is running; press Stop first", http.StatusConflict)
		return
	}

	err := error(nil)

	if body.ServerURL != nil && app.isInitialized {
		err = saveConfigKey(app.directory, "server_url", *body.ServerURL)
	}

	if err == nil && body.Listen != nil {
		err = saveConfigKey(app.directory, "listen", *body.Listen)
	}

	if err != nil {
		app.mutex.Unlock()
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	// Saved even when an argument wins for this run, so the page sees its
	// change kept and the next run without an argument uses it.
	if body.ServerURL != nil && app.isInitialized {
		app.config.ServerURL = *body.ServerURL
	}

	if body.ServerURL != nil && app.isProjectTrusted {
		app.pageServerURL = ""
	}

	// An untrusted folder's saved server_url waits for trust, as its config
	// came with it; one typed on the waiting card is the user's own choice,
	// so it is used now. A new folder has no config to save it in until Use
	// Focus Here, which saves it. Once one is in use, an address saved in
	// Settings is the user's too and replaces it, so that trusting, which
	// saves the address in use, keeps the latest choice. Only set once
	// saved: a failed save changes nothing.
	if body.ServerURL != nil && !app.isProjectTrusted && (body.UseNow || app.pageServerURL != "") {
		app.pageServerURL = *body.ServerURL
	}

	if body.Listen != nil {
		app.config.Listen = *body.Listen
	}

	app.applyTrustedSettings()
	event := app.connectionEvent()
	app.mutex.Unlock()

	app.hub.Emit(event)
	response.WriteHeader(http.StatusNoContent)
}

// checkServerURL accepts an http or https address with a host.
func checkServerURL(address string) error {
	serverURL, err := url.Parse(address)

	if err != nil || (serverURL.Scheme != "http" && serverURL.Scheme != "https") || serverURL.Host == "" {
		return fmt.Errorf("%q is not a model server URL; use one such as http://127.0.0.1:8080", address)
	}

	return nil
}

func (app *App) handleEvents(response http.ResponseWriter, request *http.Request) {
	flusher, canFlush := response.(http.Flusher)

	if !canFlush {
		http.Error(response, "streaming is not supported", http.StatusInternalServerError)
		return
	}

	response.Header().Set("Content-Type", "text/event-stream")
	response.Header().Set("Cache-Control", "no-store")

	// Generation -1 never matches, so every connection starts with a reset
	// event followed by the whole conversation. This matters when the
	// browser reconnects to a page that already shows part of it.
	generation, cursor := -1, 0

	for {
		var unseenEvents []Event
		var changed <-chan struct{}
		unseenEvents, generation, cursor, changed = app.hub.Next(generation, cursor)

		for _, event := range unseenEvents {
			data, err := json.Marshal(event)

			if err != nil {
				continue
			}

			if _, err := fmt.Fprintf(response, "data: %s\n\n", data); err != nil {
				return
			}
		}

		flusher.Flush()

		select {
		case <-changed:
		case <-request.Context().Done():
			return
		case <-app.shutdownCtx.Done():
			return
		}
	}
}

func (app *App) handleSend(response http.ResponseWriter, request *http.Request) {
	var body struct {
		Text   string   `json:"text"`
		Images []string `json:"images"` // data: URLs, as the page scaled them
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil || (strings.TrimSpace(body.Text) == "" && len(body.Images) == 0) {
		http.Error(response, "text or images are required", http.StatusBadRequest)
		return
	}

	var images []ImageRef

	for _, dataURL := range body.Images {
		data, err := decodeDataURL(dataURL)

		if err == nil {
			var ref ImageRef
			ref, err = saveImage(app.directory, data)
			images = append(images, ref)
		}

		if err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
	}

	// The saved toggles decide, so that every page and the config agree.
	app.startTurn(response, Event{Type: "user", Text: body.Text, Images: images}, func(turnCtx context.Context, toggles Toggles) {
		// Send reports its own errors as events.
		app.agent.Send(turnCtx, body.Text, images, toggles)
	})
}

// handleContinue runs a turn again after it was cut off, without a new
// message from the user.
func (app *App) handleContinue(response http.ResponseWriter, request *http.Request) {
	app.startTurn(response, Event{Type: "continue"}, func(turnCtx context.Context, toggles Toggles) {
		app.agent.Continue(turnCtx, toggles)
	})
}

// startTurn marks a turn or a compaction as running, unless
// one already is, tells the pages with the given event, and runs it in the
// background. The run gets the turn's context and the toggles as they were
// when it started; once it returns, the turn is finished here.
func (app *App) startTurn(response http.ResponseWriter, firstEvent Event, run func(context.Context, Toggles)) {
	if !app.lockBetweenTurns(response) {
		return
	}

	turnCtx, cancelTurn := context.WithCancel(app.shutdownCtx)
	app.cancelTurn = cancelTurn
	toggles := app.config.Toggles
	app.mutex.Unlock()

	app.hub.Emit(firstEvent)

	go func() {
		app.runTurns(turnCtx, toggles, run)
		app.finishTurn()
	}()

	response.WriteHeader(http.StatusNoContent)
}

// lockBetweenTurns takes app.mutex for what must wait until no turn runs,
// and answers the request itself when one does. On true the caller holds
// the mutex.
func (app *App) lockBetweenTurns(response http.ResponseWriter) bool {
	app.mutex.Lock()

	if app.cancelTurn != nil {
		app.mutex.Unlock()
		http.Error(response, errBusy.Error(), http.StatusConflict)
		return false
	}

	return true
}

// emitFrom forwards a profile's agent's events while that profile is
// active: the pages show only its conversation. It must not take
// app.mutex: the agent calls it while holding its own lock, and the locks
// are only ever taken in the order app, then agent.
func (app *App) emitFrom(profile string) func(Event) {
	return func(event Event) {
		if active := app.active.Load(); active != nil && *active == profile {
			app.hub.Emit(event)
		}
	}
}

// finishTurn ends a turn or a compaction once the agent has returned. The
// turn is marked finished before done goes out, so a page can send again as
// soon as it sees done.
func (app *App) finishTurn() {
	app.mutex.Lock()

	if app.cancelTurn != nil {
		app.cancelTurn()
		app.cancelTurn = nil
	}

	app.mutex.Unlock()
	app.hub.Emit(Event{Type: "done"})
}

func (app *App) handleStop(response http.ResponseWriter, request *http.Request) {
	app.mutex.Lock()

	if app.cancelTurn != nil {
		app.cancelTurn()
	}

	app.mutex.Unlock()

	response.WriteHeader(http.StatusNoContent)
}

func (app *App) handleApprove(response http.ResponseWriter, request *http.Request) {
	var body struct {
		ID    string `json:"id"` // the tool call the answer is for
		Allow bool   `json:"allow"`
		Rule  string `json:"rule"` // Always Allow: the rule to add as well
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil || body.ID == "" {
		http.Error(response, "id and allow are required", http.StatusBadRequest)
		return
	}

	if body.Allow && body.Rule != "" {
		if _, err := parseApprovalRule(body.Rule); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}

		// The call is approved only once its rule is saved, so a failure
		// leaves it waiting for an answer.
		if err := app.addAllowRule(body.Rule); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
	}

	// A switch changes the active agent in the middle of a turn.
	app.mutex.Lock()
	agent := app.agent
	app.mutex.Unlock()

	agent.Approve(body.ID, body.Allow)
	response.WriteHeader(http.StatusNoContent)
}

func (app *App) handleReset(response http.ResponseWriter, request *http.Request) {
	app.clearConversation(response, func() ([]Record, error) {
		return nil, app.agent.Reset()
	})
}

// handleWipe deletes the archived sessions and says how many, for the page
// to tell. The conversation stays, so the pages are left as they are. It
// is refused while a turn runs.
func (app *App) handleWipe(response http.ResponseWriter, request *http.Request) {
	if !app.lockBetweenTurns(response) {
		return
	}

	defer app.mutex.Unlock()

	deletedSessions, err := app.agent.WipeArchive()

	if err != nil {
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	app.hub.Emit(Event{Type: "archive", Enabled: false})

	response.Header().Set("Content-Type", "application/json")
	json.NewEncoder(response).Encode(map[string]int{"deleted_sessions": deletedSessions})
}

// clearConversation runs Archive or Rewind between turns, shows the pages
// the records that are left, and answers the request.
func (app *App) clearConversation(response http.ResponseWriter, clear func() ([]Record, error)) {
	if !app.lockBetweenTurns(response) {
		return
	}

	defer app.mutex.Unlock()

	records, err := clear()

	if errors.Is(err, errNoSuchMessage) {
		http.Error(response, err.Error(), http.StatusBadRequest)
		return
	}

	if err != nil {
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	app.showConversation(records)
	response.WriteHeader(http.StatusNoContent)
}

// showConversation starts the pages again from the settings and the given
// records, as after Archive, Rewind or a switch of profile. The caller holds
// app.mutex.
func (app *App) showConversation(records []Record) {
	app.hub.Reset(append(app.settingEvents(), eventsFromRecords(records)...))
}

func (app *App) handleRewind(response http.ResponseWriter, request *http.Request) {
	var body struct {
		Message *int `json:"message"`
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil || body.Message == nil {
		http.Error(response, "message is required", http.StatusBadRequest)
		return
	}

	app.clearConversation(response, func() ([]Record, error) {
		return app.agent.Rewind(*body.Message)
	})
}

// handleCompact starts a compaction the user asked for. It runs like a
// turn: nothing else can start until it is done, and Stop ends it.
func (app *App) handleCompact(response http.ResponseWriter, request *http.Request) {
	app.startTurn(response, Event{Type: "compacting"}, func(compactionCtx context.Context, _ Toggles) {
		// Compact reports its own errors as events.
		_ = app.agent.Compact(compactionCtx)
	})
}

// handleCompactArchive is Compact followed by Archive, the new session
// starting from the summary. The pages are cleared, as for Archive, once the
// agent has returned and before done goes out.
func (app *App) handleCompactArchive(response http.ResponseWriter, request *http.Request) {
	app.startTurn(response, Event{Type: "compacting"}, func(turnCtx context.Context, _ Toggles) {
		// CompactAndArchive reports its own errors as events.
		records, err := app.agent.CompactAndArchive(turnCtx)

		if err == nil {
			app.mutex.Lock()
			app.showConversation(records)
			app.mutex.Unlock()
		}
	})
}

// shortenHome writes a path in the home directory as ~/..., as a shell
// prompt does.
func shortenHome(path string) string {
	home, err := os.UserHomeDir()

	if err != nil || home == "" {
		return path
	}

	if path == home {
		return "~"
	}

	if relative, isInside := strings.CutPrefix(path, home+string(filepath.Separator)); isInside {
		return "~" + string(filepath.Separator) + relative
	}

	return path
}

// settingEvents describes what a page shows besides the conversation, for
// a page that has just been cleared. The caller holds app.mutex: Archive
// and Rewind clear the pages while they hold it.
func (app *App) settingEvents() []Event {
	appearance := app.config.Appearance
	toggles := app.config.Toggles
	fetchConfig := app.config.Fetch
	imagesConfig := app.config.Images
	limits := app.config.Limits
	approvalConfig := ApprovalConfig{Allow: slices.Clone(app.config.Approval.Allow)}

	events := []Event{{Type: "version", Text: version}, {Type: "project", Text: shortenHome(app.directory)}, {Type: "folder", Enabled: app.isInitialized}, app.profilesEvent(), app.modelStatusEvent(), {Type: "trust", Enabled: app.isProjectTrusted}, app.promptsEvent(), app.agent.ToolsEvent(), {Type: "fetch", Fetch: &fetchConfig}, {Type: "images", ImagesConfig: &imagesConfig}, {Type: "limits", Limits: &limits}, app.connectionEvent(), {Type: "appearance", Appearance: &appearance}, {Type: "toggles", Toggles: &toggles}, {Type: "approval", Approval: &approvalConfig}, mcpServers.StatusEvent(), skillStore.StatusEvent()}

	return append(events, app.agent.SettingEvents()...)
}

// handleInstructions returns the project's AGENTS.md as it is on disk, for
// the page to edit; an empty text when there is none.
func (app *App) handleInstructions(response http.ResponseWriter, request *http.Request) {
	instructions, err := readInstructions(app.directory)

	// An empty text in its place would let a save overwrite the file.
	if err != nil {
		http.Error(response, err.Error(), http.StatusConflict)
		return
	}

	response.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(response, instructions)
}

// handleTools takes the built-in tools the user turned off, in both
// profiles. They leave the offered tools from the next turn, so that a
// running turn's prompt stays as the model server cached it; a call to one
// is refused at once.
func (app *App) handleTools(response http.ResponseWriter, request *http.Request) {
	var toolsConfig ToolsConfig

	if err := json.NewDecoder(request.Body).Decode(&toolsConfig); err != nil {
		http.Error(response, "disabled is required", http.StatusBadRequest)
		return
	}

	toolsConfig.Disabled = slices.DeleteFunc(slices.Clone(toolsConfig.Disabled), func(name string) bool {
		return findTool(name) == nil
	})

	// Applied under app.mutex, as saved: two saves at once then apply in
	// the order they were written.
	err := app.updateConfig("tools", func() (any, func(), error) {
		return toolsConfig, func() {
			app.config.Tools = toolsConfig
			app.eachAgent(func(agent *Agent) { agent.SetDisabledTools(toolsConfig.Disabled) })
		}, nil
	})

	if err != nil {
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	// Turning focus__skill off also takes the skills list out of the prompt.
	app.eachAgent(func(agent *Agent) {
		agent.TryLoadProjectInstructions()
		agent.TryRefreshTools()
	})

	app.mutex.Lock()
	event := app.agent.ToolsEvent()
	app.mutex.Unlock()

	app.hub.Emit(event)
	response.WriteHeader(http.StatusNoContent)
}

// FetchConfig is the fetch key of the config file.
type FetchConfig struct {
	Contact        string `json:"contact"`  // a URL or address for sites that ask clients to name themselves
	CacheMegabytes int    `json:"cache_mb"` // memory for fetched pages and searches; zero turns the cache off
}

// check says what is wrong with the settings, as the page shows it.
func (fetchConfig FetchConfig) check() error {
	if err := checkContact(fetchConfig.Contact); err != nil {
		return err
	}

	if fetchConfig.CacheMegabytes < 0 || fetchConfig.CacheMegabytes > maxCacheMegabytes {
		return fmt.Errorf("the cache size must be between 0 and %d MB", maxCacheMegabytes)
	}

	return nil
}

// applyFetchConfig hands the settings to the code that uses them. Settings
// the file holds but no page could save are left out, not fatal.
func applyFetchConfig(fetchConfig FetchConfig) {
	if fetchConfig.check() == nil {
		setFetchContact(fetchConfig.Contact)
		pageCache.SetCapacity(fetchConfig.CacheMegabytes * 1024 * 1024)
	}
}

// handleFetch takes the fetch settings the page changed: the contact for
// Wikimedia sites, the cache's memory, or both.
func (app *App) handleFetch(response http.ResponseWriter, request *http.Request) {
	var body struct {
		Contact        *string `json:"contact"`
		CacheMegabytes *int    `json:"cache_mb"`
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		http.Error(response, "contact or cache_mb is required", http.StatusBadRequest)
		return
	}

	var fetchConfig FetchConfig

	// Only what the page sent changes; the rest stays as saved.
	err := app.updateConfig("fetch", func() (any, func(), error) {
		fetchConfig = app.config.Fetch

		if body.Contact != nil {
			fetchConfig.Contact = strings.TrimSpace(*body.Contact)
		}

		if body.CacheMegabytes != nil {
			fetchConfig.CacheMegabytes = *body.CacheMegabytes
		}

		if err := fetchConfig.check(); err != nil {
			return nil, nil, err
		}

		// Applied under app.mutex, as saved: two saves at once then apply
		// in the order they were written.
		return fetchConfig, func() {
			app.config.Fetch = fetchConfig
			applyFetchConfig(fetchConfig)
		}, nil
	})

	if err != nil {
		http.Error(response, err.Error(), configErrorStatus(err))
		return
	}

	app.hub.Emit(Event{Type: "fetch", Fetch: &fetchConfig})
	response.WriteHeader(http.StatusNoContent)
}

// handlePrompts returns the prompts, each with its built-in text and
// its override, if any, and whether the overrides are used.
func (app *App) handlePrompts(response http.ResponseWriter, request *http.Request) {
	app.mutex.Lock()
	isTrusted := app.isProjectTrusted
	app.mutex.Unlock()

	response.Header().Set("Content-Type", "application/json")
	json.NewEncoder(response).Encode(map[string]any{"trusted": isTrusted, "prompts": listPrompts(app.directory)})
}

// handleSavePrompt writes or removes one override. Like an edit to
// AGENTS.md, it applies from the next turn.
func (app *App) handleSavePrompt(response http.ResponseWriter, request *http.Request) {
	var body struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		http.Error(response, "name and content are required", http.StatusBadRequest)
		return
	}

	if err := savePromptOverride(app.directory, body.Name, body.Content); err != nil {
		http.Error(response, err.Error(), http.StatusBadRequest)
		return
	}

	app.eachAgent(func(agent *Agent) { agent.TryLoadProjectInstructions() })
	app.hub.Emit(app.promptsEvent())
	response.WriteHeader(http.StatusNoContent)
}

// promptsEvent tells the pages whether any prompt is overridden, for the
// Prompts tag.
func (app *App) promptsEvent() Event {
	return Event{Type: "prompts", Enabled: hasPromptOverride(app.directory)}
}

// handleSaveInstructions writes AGENTS.md as the user edited it on the
// page. An empty text removes the file. The model sees the change from the
// next turn, or at once between turns.
func (app *App) handleSaveInstructions(response http.ResponseWriter, request *http.Request) {
	var body struct {
		Content string `json:"content"`
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		http.Error(response, "content is required", http.StatusBadRequest)
		return
	}

	content := ""

	if strings.TrimSpace(body.Content) != "" {
		content = strings.TrimRight(body.Content, "\n ") + "\n"
	}

	if err := writeProjectText(filepath.Join(app.directory, instructionsFileName), content); err != nil {
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	app.eachAgent(func(agent *Agent) { agent.TryLoadProjectInstructions() })

	response.WriteHeader(http.StatusNoContent)
}

// handleSkill adds, changes, turns on or off, or removes one skill, as
// the user did on the page. The model sees the change from the next turn.
func (app *App) handleSkill(response http.ResponseWriter, request *http.Request) {
	var body struct {
		Action       string `json:"action"`        // save, enable, disable, remove, or template to add a built-in one
		OriginalName string `json:"original_name"` // the skill being changed; empty for a new one
		Name         string `json:"name"`
		Description  string `json:"description"`
		Instructions string `json:"instructions"`
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		http.Error(response, "an action is required", http.StatusBadRequest)
		return
	}

	err := app.changeSkills(func() error {
		switch body.Action {
		case "save":
			return skillStore.Save(body.OriginalName, body.Name, body.Description, body.Instructions)

		case "enable", "disable":
			skillStore.SetEnabled(body.Name, body.Action == "enable")
			return nil

		case "remove":
			return skillStore.Remove(body.Name)

		case "template":
			return addSkillTemplate(body.Name)
		}

		return fmt.Errorf("unknown action %q", body.Action)
	})

	if err != nil {
		http.Error(response, err.Error(), http.StatusBadRequest)
		return
	}

	response.WriteHeader(http.StatusNoContent)
}

// changeSkills makes a change to the skills from the Skills page, and saves which are off, which saving and removing
// may change too. The pages hear of it, and between turns the prompt
// follows at once, so the context breakdown shows the change; during one,
// the next turn picks it up.
func (app *App) changeSkills(change func() error) error {
	app.mutex.Lock()
	err := change()

	if err == nil {
		err = saveConfigKey(app.directory, "skills", skillStore.Config())
	}

	app.mutex.Unlock()

	if err != nil {
		return err
	}

	app.hub.Emit(skillStore.StatusEvent())
	app.eachAgent(func(agent *Agent) { agent.TryLoadProjectInstructions() })

	return nil
}

// handleMCPConnect starts the configured MCP servers, which wait for this
// each time Focus starts.
func (app *App) handleMCPConnect(response http.ResponseWriter, request *http.Request) {
	app.mcpMutex.Lock()
	defer app.mcpMutex.Unlock()

	app.mutex.Lock()
	isProjectTrusted := app.isProjectTrusted
	app.mutex.Unlock()

	if !isProjectTrusted {
		http.Error(response, errUntrusted.Error(), http.StatusConflict)
		return
	}

	mcpServers.Connect()

	// Like a change to the list: the servers' tools are taken by the next
	// turn, as they finish starting.
	app.eachAgent((*Agent).TryRefreshTools)

	if err := app.trustServers(mcpServers.Configs()); err != nil {
		http.Error(response, "connected, but this machine could not be remembered: "+err.Error(), http.StatusInternalServerError)
		return
	}

	response.WriteHeader(http.StatusNoContent)
}

// trustServers remembers that this machine trusts these servers, so they
// connect by themselves when Focus starts.
func (app *App) trustServers(servers map[string]MCPServerConfig) error {
	if !app.trust.isAvailable() {
		return nil
	}

	return app.updateConfig("mcp_trusted", func() (any, func(), error) {
		entryName, entryValue := app.trust.serversEntry(servers)
		entries := withEntry(app.config.MCPTrusted, entryName, entryValue)

		return entries, func() {
			app.config.MCPTrusted = entries
			mcpServers.SetTrusted(true)
		}, nil
	})
}

// handleMCPForget drops this machine's entry and stops the servers, which
// then wait for Connect, as on a start with a list this machine does not
// trust.
func (app *App) handleMCPForget(response http.ResponseWriter, request *http.Request) {
	app.mcpMutex.Lock()
	defer app.mcpMutex.Unlock()

	// Stopping the servers would end their calls in the middle of a turn.
	if !app.lockBetweenTurns(response) {
		return
	}

	entryName, _ := app.trust.serversEntry(nil)
	entries := withoutEntry(app.config.MCPTrusted, entryName)
	err := saveConfigKey(app.directory, "mcp_trusted", entries)

	if err == nil {
		app.config.MCPTrusted = entries
	}

	app.mutex.Unlock()

	if err != nil {
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	mcpServers.Disconnect()
	app.eachAgent((*Agent).TryRefreshTools)
	response.WriteHeader(http.StatusNoContent)
}

// handleTrust trusts this folder on this machine: from the next turn the
// model has every tool, AGENTS.md and the skills, and MCP servers this
// machine trusted before connect by themselves.
func (app *App) handleTrust(response http.ResponseWriter, request *http.Request) {
	app.setProjectTrust(response, true)
}

// handleInit starts using Focus in a folder that has no .focus yet: it
// makes the folder and the session, and trusts the folder, since whatever
// is in it now was not brought by a repository's .focus.
func (app *App) handleInit(response http.ResponseWriter, request *http.Request) {
	app.mutex.Lock()

	// The page offers to start only once the model can answer; this holds
	// for any other caller too.
	if !app.isInitialized && app.modelStatus.State != "ready" {
		app.mutex.Unlock()
		http.Error(response, "the model server is not ready yet; start it, or wait until it has loaded the model", http.StatusConflict)
		return
	}

	// A .focus that appeared since Focus started, from a pull say, came
	// with the folder: it is reviewed before it is trusted, not trusted here.
	if !app.isInitialized {
		if _, err := os.Stat(filepath.Join(app.directory, ".focus")); err == nil {
			app.mutex.Unlock()
			http.Error(response, "this folder has a .focus folder now that it did not have when Focus started; restart Focus to review its settings before trusting them", http.StatusConflict)
			return
		}
	}

	if !app.isInitialized {
		sessions, sessionRecords, err := openProfileSessions(app.directory)

		if err != nil {
			app.mutex.Unlock()
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}

		for name, agent := range app.agents {
			agent.SetSession(sessions[name], sessionRecords[name])
		}

		// The profiles chosen so far are written with the new .focus.
		app.isInitialized = true

		if err := app.saveProfiles(app.config.Profiles); err != nil {
			app.mutex.Unlock()
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	app.mutex.Unlock()
	app.hub.Emit(Event{Type: "folder", Enabled: true})
	app.setProjectTrust(response, true)
}

// modelStatusEvent describes the model server as last checked; the caller
// holds app.mutex.
func (app *App) modelStatusEvent() Event {
	status := app.modelStatus

	if status.ServerURL == "" && app.client != nil {
		status.ServerURL = app.client.address()
	}

	return Event{Type: "model_status", ModelStatus: &status}
}

// requireInitialized refuses every change until the folder has a .focus,
// so nothing is written to a folder the user has not chosen.
func (app *App) requireInitialized(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		app.mutex.Lock()
		isInitialized := app.isInitialized
		app.mutex.Unlock()

		// The waiting card's address field works before Use Focus Here: the
		// model server must answer for the welcome card to start.
		if !isInitialized && request.Method != http.MethodGet && request.URL.Path != "/init" && request.URL.Path != "/connection" {
			http.Error(response, "this folder has no .focus yet: press Use Focus Here first", http.StatusConflict)
			return
		}

		next.ServeHTTP(response, request)
	})
}

// handleUntrust takes the trust back: the model may only read, list and
// search again, and the MCP servers stop until the folder is trusted.
func (app *App) handleUntrust(response http.ResponseWriter, request *http.Request) {
	app.setProjectTrust(response, false)
}

func (app *App) setProjectTrust(response http.ResponseWriter, isTrusted bool) {
	app.mcpMutex.Lock()
	defer app.mcpMutex.Unlock()

	// What the model is offered must not change in the middle of a turn.
	if !app.lockBetweenTurns(response) {
		return
	}

	entryName, entryValue := app.trust.projectEntry()
	entries := withoutEntry(app.config.ProjectTrusted, entryName)

	if isTrusted {
		entries = withEntry(app.config.ProjectTrusted, entryName, entryValue)
	}

	// Review shows config.json as it is now, which may differ from the copy
	// read at start, after a hand edit or a pull. Trust turns on what Review
	// showed: the file is read again, and its allow rules, model server and
	// MCP servers replace those of the start. A folder trusted already has
	// had its changes since applied.
	var reviewedConfig Config
	isTrusting := isTrusted && !app.isProjectTrusted

	if isTrusting {
		var err error
		reviewedConfig, err = loadConfig(app.directory)

		if err != nil {
			app.mutex.Unlock()
			http.Error(response, err.Error()+"; fix .focus/config.json, then review the folder again", http.StatusConflict)
			return
		}
	}

	// The address chosen on the page while the folder was untrusted becomes
	// the saved one, so trusting it does not switch back to another server.
	// It is saved first: if it cannot be, nothing changes.
	if isTrusting && app.pageServerURL != "" {
		if err := saveConfigKey(app.directory, "server_url", app.pageServerURL); err != nil {
			app.mutex.Unlock()
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}

		reviewedConfig.ServerURL = app.pageServerURL
	}

	// Without a machine id the trust lasts until Focus stops.
	if app.trust.isAvailable() {
		if err := saveConfigKey(app.directory, "project_trusted", entries); err != nil {
			app.mutex.Unlock()
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	// Changed in memory only once both saves worked, so a refused trust
	// leaves everything as it was.
	var refusedRulesNote string

	if isTrusting {
		var refusedRules []string
		app.config.Approval.Allow, refusedRules = splitAllowRules(reviewedConfig.Approval.Allow)
		refusedRulesNote = allowRulesProblem(refusedRules)
		app.config.ServerURL = reviewedConfig.ServerURL
		app.config.MCPServers = reviewedConfig.MCPServers
		app.pageServerURL = ""
	}

	app.config.ProjectTrusted = entries
	app.isProjectTrusted = isTrusted

	app.eachAgent(func(agent *Agent) { agent.SetTrusted(isTrusted) })
	app.applyTrustedSettings()

	// Forgetting puts back what an untrusted start has: every call that
	// needs approval asks (the config keeps its rules) and no MCP servers.
	app.applyAllowRules()

	connection := app.connectionEvent()
	rulesInUse := app.config.Approval.Allow
	app.mutex.Unlock()

	// Outside app.mutex: Apply may stop servers, which takes seconds. Not
	// connected yet, it only changes the list the page shows.
	if isTrusting {
		mcpServers.Apply(reviewedConfig.MCPServers)
	}

	app.mutex.Lock()
	areServersTrusted := app.areServersTrusted(mcpServers.Configs())
	app.mutex.Unlock()

	if isTrusted && connectsByItself(areServersTrusted, mcpServers.Configs()) {
		mcpServers.Connect()
		mcpServers.SetTrusted(areServersTrusted)
		app.eachAgent((*Agent).TryRefreshTools)
	}

	if !isTrusted {
		mcpServers.Disconnect()
		app.eachAgent((*Agent).TryRefreshTools)
	}

	app.hub.Emit(connection)
	app.hub.Emit(Event{Type: "trust", Enabled: isTrusted})

	if isTrusting {
		approvalConfig := ApprovalConfig{Allow: slices.Clone(rulesInUse)}
		app.hub.Emit(Event{Type: "approval", Approval: &approvalConfig})
	}

	if refusedRulesNote != "" {
		app.hub.Emit(Event{Type: "error", Text: refusedRulesNote})
	}

	response.WriteHeader(http.StatusNoContent)
}

// handleTrustAudit describes what trusting this folder would turn on, from
// the files as they are now, so the user can look before trusting.
func (app *App) handleTrustAudit(response http.ResponseWriter, request *http.Request) {
	config, err := loadConfig(app.directory)

	if err != nil {
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	app.mutex.Lock()
	audit := buildTrustAudit(app.directory, config, app.isProjectTrusted, app.trust.isAvailable())
	app.mutex.Unlock()

	response.Header().Set("Content-Type", "application/json")
	json.NewEncoder(response).Encode(audit)
}

// handleMCPServers takes the whole list of MCP servers as the page edited
// it, stores it in the config file and starts or stops servers to match.
// The offered tools must not change in the middle of a turn.
func (app *App) handleMCPServers(response http.ResponseWriter, request *http.Request) {
	var body struct {
		Servers map[string]MCPServerConfig `json:"servers"`
		Restart []string                   `json:"restart"` // servers to start again, as after a failure
	}

	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		http.Error(response, "servers is required", http.StatusBadRequest)
		return
	}

	for name, config := range body.Servers {
		if err := validateMCPServer(name, config); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
	}

	app.mcpMutex.Lock()
	defer app.mcpMutex.Unlock()

	app.mutex.Lock()

	// Servers never start in an untrusted folder, not even ones added here.
	// A change may stop servers, whose calls a running turn may be making.
	var err error

	switch {
	case !app.isProjectTrusted:
		err = errUntrusted
	case app.cancelTurn != nil:
		err = errBusy
	default:
		err = saveConfigKey(app.directory, "mcp_servers", body.Servers)
	}

	app.mutex.Unlock()

	switch {
	case errors.Is(err, errBusy) || errors.Is(err, errUntrusted):
		http.Error(response, err.Error(), http.StatusConflict)
		return
	case err != nil:
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	mcpServers.Apply(body.Servers, body.Restart...)

	// The offered tools may have changed, and with them the context. A turn
	// that started meanwhile took the new tools itself.
	app.eachAgent((*Agent).TryRefreshTools)

	// The list the user saved is trusted on this machine once its servers
	// are connected.
	if mcpServers.IsConnected() {
		if err := app.trustServers(body.Servers); err != nil {
			http.Error(response, fmt.Sprintf("saved, but this machine could not be remembered: %v", err), http.StatusInternalServerError)
			return
		}
	}

	response.WriteHeader(http.StatusNoContent)
}

// errUntrusted refuses what only a trusted folder may do, such as starting
// MCP servers, which come with a cloned repository.
var errUntrusted = errors.New("trust this folder first, with Review in the banner above the input")

// areServersTrusted reports whether this machine trusts the list as it is.
// The caller holds app.mutex, or nothing runs yet.
func (app *App) areServersTrusted(servers map[string]MCPServerConfig) bool {
	entryName, entryValue := app.trust.serversEntry(servers)

	return app.isProjectTrusted && app.trust.matches(app.config.MCPTrusted, entryName, entryValue)
}

// connectsByItself says whether the servers start without Connect: those
// this machine trusts, or an empty list, where a server added on the page
// starts at once.
func connectsByItself(areServersTrusted bool, servers map[string]MCPServerConfig) bool {
	return areServersTrusted || len(servers) == 0
}

// handleAppearance takes the look the user chose on the page, stores it in
// the config file and tells every page.
func (app *App) handleAppearance(response http.ResponseWriter, request *http.Request) {
	var appearance Appearance

	if err := json.NewDecoder(request.Body).Decode(&appearance); err != nil || !appearance.isValid() {
		http.Error(response, "a known mode and accent are required", http.StatusBadRequest)
		return
	}

	app.saveSetting(response, "appearance", appearance, Event{Type: "appearance", Appearance: &appearance}, func() {
		app.config.Appearance = appearance
	})
}

// saveSetting writes one setting to the config file and, when that worked,
// applies it and tells every page. It answers the request either way.
func (app *App) saveSetting(response http.ResponseWriter, key string, value any, event Event, apply func()) {
	err := app.updateConfig(key, func() (any, func(), error) { return value, apply, nil })

	if err != nil {
		http.Error(response, err.Error(), configErrorStatus(err))
		return
	}

	app.hub.Emit(event)
	response.WriteHeader(http.StatusNoContent)
}

// updateConfig changes one key of the config file, the way every setting
// is saved. change runs under app.mutex, so it can build the new value from
// the current state; it returns the value, what applies it once it is
// saved, or why the change cannot be made, which is wrapped as a
// settingError.
func (app *App) updateConfig(key string, change func() (value any, apply func(), err error)) error {
	app.mutex.Lock()
	defer app.mutex.Unlock()

	value, apply, err := change()

	if err != nil {
		return settingError{err}
	}

	if err := saveConfigKey(app.directory, key, value); err != nil {
		return err
	}

	if apply != nil {
		apply()
	}

	return nil
}

// settingError is a change refused as it was asked for, rather than one
// the config file could not take.
type settingError struct{ error }

func (refusal settingError) Unwrap() error { return refusal.error }

// configErrorStatus is the answer for an error of updateConfig: the request
// was wrong, or the file could not be written.
func configErrorStatus(err error) int {
	if errors.As(err, new(settingError)) {
		return http.StatusBadRequest
	}

	return http.StatusInternalServerError
}

// handleToggles takes the switches as the page set them, stores them in the
// config file and tells every page.
func (app *App) handleToggles(response http.ResponseWriter, request *http.Request) {
	var toggles Toggles

	if err := json.NewDecoder(request.Body).Decode(&toggles); err != nil {
		http.Error(response, "thinking is required", http.StatusBadRequest)
		return
	}

	// The level goes into the request to the model server as it is, so it
	// is kept to a plain word.
	if !reasoningEffortPattern.MatchString(toggles.ReasoningEffort) {
		http.Error(response, "reasoning_effort must be empty or a word such as low or high", http.StatusBadRequest)
		return
	}

	app.saveSetting(response, "toggles", toggles, Event{Type: "toggles", Toggles: &toggles}, func() {
		app.config.Toggles = toggles
	})
}

// handleApproval takes the rules for calls that run without asking, as the
// Approvals page lists them.
func (app *App) handleApproval(response http.ResponseWriter, request *http.Request) {
	var approvalConfig ApprovalConfig

	if err := json.NewDecoder(request.Body).Decode(&approvalConfig); err != nil {
		http.Error(response, "allow is required", http.StatusBadRequest)
		return
	}

	rules, err := checkApprovalRules(approvalConfig.Allow)

	if err != nil {
		http.Error(response, err.Error(), http.StatusBadRequest)
		return
	}

	approvalConfig = ApprovalConfig{Allow: rules}

	app.saveSetting(response, "approval", approvalConfig, Event{Type: "approval", Approval: &approvalConfig}, func() {
		app.config.Approval.Allow = rules
		app.applyAllowRules()
	})
}

// addAllowRule adds one rule, as Always Allow does, unless it is there
// already, saves the rules and tells every page.
func (app *App) addAllowRule(rule string) error {
	var approvalConfig ApprovalConfig

	err := app.updateConfig("approval", func() (any, func(), error) {
		if !app.isProjectTrusted {
			return nil, nil, errors.New("rules apply only once the folder is trusted; approve this call on its own")
		}

		rules := slices.Clone(app.config.Approval.Allow)

		if !slices.Contains(rules, rule) {
			rules = append(rules, rule)
		}

		approvalConfig = ApprovalConfig{Allow: rules}

		return approvalConfig, func() {
			app.config.Approval.Allow = rules
			app.applyAllowRules()
		}, nil
	})

	if err == nil {
		app.hub.Emit(Event{Type: "approval", Approval: &approvalConfig})
	}

	return err
}

// splitAllowRules keeps the rules that can be read and returns the others
// apart, so that one bad rule, made by hand or by another version of
// Focus, does not take the good ones with it.
func splitAllowRules(rules []string) ([]string, []string) {
	keptRules := []string{}
	var refusedRules []string

	for _, rule := range rules {
		checkedRules, err := checkApprovalRules([]string{rule})

		if err != nil {
			refusedRules = append(refusedRules, rule)
			continue
		}

		keptRules = append(keptRules, checkedRules...)
	}

	return keptRules, refusedRules
}

// allowRulesProblem tells the user which rules of config.json are not
// used; empty when every rule is.
func allowRulesProblem(refusedRules []string) string {
	if len(refusedRules) == 0 {
		return ""
	}

	var quotedRules []string

	for _, rule := range refusedRules {
		quotedRules = append(quotedRules, strconv.Quote(rule))
	}

	return fmt.Sprintf("These approval rules in .focus/config.json could not be read and are not used: %s. Add them again, fixed, on the Approvals page.", strings.Join(quotedRules, ", "))
}

// applyAllowRules hands the agent the rules, or none while the folder is
// untrusted: the config comes with the folder. The caller holds app.mutex.
func (app *App) applyAllowRules() {
	if app.isProjectTrusted {
		app.eachAgent(func(agent *Agent) { agent.SetAllowRules(slices.Clone(app.config.Approval.Allow)) })
	} else {
		app.eachAgent(func(agent *Agent) { agent.SetAllowRules(nil) })
	}
}

// applyTrustedSettings applies the config's settings that wait for trust:
// the model server it names, unless Focus was given one. The caller holds
// app.mutex, or nothing runs yet.
func (app *App) applyTrustedSettings() {
	serverURL := app.config.ServerURL

	if !app.isProjectTrusted {
		serverURL = defaultServerURL

		if app.pageServerURL != "" {
			serverURL = app.pageServerURL
		}
	}

	if app.isServerFromArgument {
		serverURL = app.argumentServerURL
	}

	if strings.TrimRight(serverURL, "/") != app.client.address() {
		app.client.SetAddress(serverURL)
		app.checkModelSoon()

		// The next turn asks the new server for its model and context.
		app.eachAgent((*Agent).ForgetServerInfo)
	}
}

// checkLoopback refuses a listen address other machines could reach. The
// config file is committed with the project, so a cloned project could
// otherwise open Focus, and with it the model's tools, to the network.
func checkLoopback(listenAddress string) error {
	host, _, err := net.SplitHostPort(listenAddress)

	if err != nil {
		return fmt.Errorf("listen %q: %w", listenAddress, err)
	}

	if parsedHost, err := netip.ParseAddr(host); host == "localhost" || err == nil && parsedHost.IsLoopback() {
		return nil
	}

	return fmt.Errorf("listen %q: Focus only listens on this machine. Use an address such as 127.0.0.1:7878.", listenAddress)
}

func run() error {
	directory, err := os.Getwd()

	if err != nil {
		return fmt.Errorf("working directory: %w", err)
	}

	// The one link Focus follows: a project reached through a link, as
	// ~/code -> /mnt/code, works from where it really is, and every path
	// the tools are given is then checked against that.
	directory, err = filepath.EvalSymlinks(directory)

	if err != nil {
		return fmt.Errorf("working directory: %w", err)
	}

	config, err := loadConfig(directory)

	if err != nil {
		return err
	}

	isServerFromArgument := false
	argumentServerURL := ""

	// One optional argument: the model server's address, for this run. It
	// wins over server_url in the config file, which it leaves as it is.
	switch arguments := os.Args[1:]; {
	case len(arguments) > 1:
		return errors.New("too many arguments. Usage: focus [model server URL], for example focus http://127.0.0.1:8080")

	case len(arguments) == 1:
		if err := checkServerURL(arguments[0]); err != nil {
			return fmt.Errorf("%w. Usage: focus [model server URL]", err)
		}

		argumentServerURL = arguments[0]
		isServerFromArgument = true
	}

	if err := checkLoopback(config.Listen); err != nil {
		return err
	}

	pages, err := fs.Sub(webFiles, "web")

	if err != nil {
		return fmt.Errorf("embedded page: %w", err)
	}

	shutdownCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	// Listen before touching the session: when the address is taken, another
	// Focus is running, and it may be using this very session file.
	listener, err := net.Listen("tcp", config.Listen)

	if err != nil {
		return fmt.Errorf("%w\nFocus works on one project at a time. Close the Focus that is already running, then start this one.", err)
	}

	// A folder without .focus is left as it is until the user chooses to
	// use Focus there: starting it in the wrong folder leaves nothing behind.
	var sessions map[string]*Session
	var sessionRecords map[string][]Record
	_, statErr := os.Stat(filepath.Join(directory, focusDirectoryName))
	isInitialized := statErr == nil

	if isInitialized {
		sessions, sessionRecords, err = openProfileSessions(directory)

		if err != nil {
			return err
		}
	}

	app := &App{isInitialized: isInitialized, modelCheckNudge: make(chan struct{}, 1), modelStatus: ModelStatus{State: "checking"}, hub: NewHub(pageBuild(pages)), shutdownCtx: shutdownCtx, directory: directory}
	skillStore = NewSkillStore(directory, config.Skills)

	// The servers start in the background: one that takes long, or fails,
	// does not hold up the page.
	mcpServers = NewMCPManager(shutdownCtx, directory, app.hub.Emit)
	app.trust = newMachineTrust(directory)
	app.config = config
	var refusedRules []string
	app.config.Approval.Allow, refusedRules = splitAllowRules(config.Approval.Allow)
	app.config.Images = config.Images.withDefaults()
	app.config.Limits = config.Limits.withDefaults()
	app.isServerFromArgument = isServerFromArgument
	app.argumentServerURL = argumentServerURL
	projectEntryName, projectEntryValue := app.trust.projectEntry()
	app.isProjectTrusted = app.trust.matches(config.ProjectTrusted, projectEntryName, projectEntryValue)
	areServersTrusted := app.areServersTrusted(config.MCPServers)

	if app.isProjectTrusted && connectsByItself(areServersTrusted, config.MCPServers) {
		mcpServers.Connect()
	}

	mcpServers.SetTrusted(areServersTrusted)
	mcpServers.Apply(config.MCPServers)
	defer mcpServers.Close()
	client := &Client{}
	app.client = client
	app.agents = map[string]*Agent{}

	for _, profile := range profileNames {
		app.agents[profile] = newProfileAgent(profile, client, directory, sessions[profile], sessionRecords[profile], app.emitFrom(profile))
	}

	app.agents[buildProfile].other = app.agents[researchProfile]
	app.agents[researchProfile].other = app.agents[buildProfile]
	app.agent = app.agents[app.config.Profiles.Active]
	app.active.Store(&app.config.Profiles.Active)
	app.applyTrustedSettings()
	app.applyAllowRules()

	setLimits(app.config.Limits)
	applyFetchConfig(config.Fetch)

	// Done before serving, so no turn can be running. The short limit keeps
	// a model server that does not answer from holding up the start.
	serverInfoCtx, cancelServerInfo := context.WithTimeout(shutdownCtx, 2*time.Second)

	for _, agent := range app.agents {
		agent.SetDisabledTools(config.Tools.Disabled)
		agent.SetImageMaxSide(app.config.Images.MaxSide)
		agent.SetTrusted(app.isProjectTrusted)
		agent.LoadServerInfo(serverInfoCtx)
	}

	cancelServerInfo()

	// The pages start from the settings and the conversation, as after a
	// rewind.
	app.mutex.Lock()
	app.showConversation(app.agent.Records())
	app.mutex.Unlock()

	if problem := allowRulesProblem(refusedRules); problem != "" {
		fmt.Fprintln(os.Stderr, "focus:", problem)
		app.hub.Emit(Event{Type: "error", Text: problem})
	}

	go app.watchProjectFiles(shutdownCtx, projectFilesCheckPeriod)
	go app.watchModelServer(shutdownCtx)

	router := http.NewServeMux()
	router.Handle("GET /", alwaysFresh(http.FileServerFS(pages)))
	router.HandleFunc("GET /events", app.handleEvents)
	router.HandleFunc("POST /send", app.handleSend)
	router.HandleFunc("POST /continue", app.handleContinue)
	router.HandleFunc("POST /stop", app.handleStop)
	router.HandleFunc("POST /approve", app.handleApprove)
	router.HandleFunc("POST /toggles", app.handleToggles)
	router.HandleFunc("POST /approval", app.handleApproval)
	router.HandleFunc("POST /reset", app.handleReset)
	router.HandleFunc("POST /wipe", app.handleWipe)
	router.HandleFunc("POST /rewind", app.handleRewind)
	router.HandleFunc("POST /compact", app.handleCompact)
	router.HandleFunc("POST /compact-archive", app.handleCompactArchive)
	router.HandleFunc("POST /appearance", app.handleAppearance)
	router.HandleFunc("POST /mcp-servers", app.handleMCPServers)
	router.HandleFunc("POST /mcp-connect", app.handleMCPConnect)
	router.HandleFunc("POST /mcp-forget", app.handleMCPForget)
	router.HandleFunc("GET /trust", app.handleTrustAudit)
	router.HandleFunc("POST /trust", app.handleTrust)
	router.HandleFunc("POST /init", app.handleInit)
	router.HandleFunc("POST /untrust", app.handleUntrust)
	router.HandleFunc("POST /skill", app.handleSkill)
	router.HandleFunc("GET /skill-templates", app.handleSkillTemplates)
	router.HandleFunc("GET /instructions", app.handleInstructions)
	router.HandleFunc("POST /instructions", app.handleSaveInstructions)
	router.HandleFunc("POST /profile", app.handleProfile)
	router.HandleFunc("POST /tools", app.handleTools)
	router.HandleFunc("POST /fetch", app.handleFetch)
	router.HandleFunc("GET /images/{name}", app.handleImage)
	router.HandleFunc("GET /file", app.handleViewFile)
	router.HandleFunc("POST /images", app.handleImagesConfig)
	router.HandleFunc("POST /limits", app.handleLimits)
	router.HandleFunc("POST /connection", app.handleConnection)
	router.HandleFunc("GET /prompts", app.handlePrompts)
	router.HandleFunc("POST /prompts", app.handleSavePrompt)

	access, err := newPageAccess(directory, pageAddress(config.Listen, listener.Addr()))

	if err != nil {
		return err
	}

	server := &http.Server{Handler: access.guard(app.requireInitialized(router))}

	go func() {
		<-shutdownCtx.Done()
		server.Close()
	}()

	// The link holds the secret that lets a browser in; once in, the page
	// can be reopened at its plain address until the next reboot.
	fmt.Printf("Focus %s is working in %s\nOpen %s\n", version, directory, access.link())

	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	return nil
}

// main starts Focus in the current directory and exits with an error message
// when run fails.
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "focus:", err)
		os.Exit(1)
	}
}
