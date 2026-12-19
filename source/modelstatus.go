package main

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"
)

// How often the model server is asked whether it is up: often while it is
// not, so the page follows it starting, and seldom once it is.
const (
	modelCheckPeriodWaiting = 2 * time.Second
	modelCheckPeriodReady   = 5 * time.Second
	modelCheckTimeout       = 3 * time.Second
)

// ModelStatus says whether the model server can take a message.
type ModelStatus struct {
	State     string `json:"state"`            // checking, ready, loading, unreachable or failing
	Detail    string `json:"detail,omitempty"` // what the server answered, when it is failing
	ServerURL string `json:"server_url"`

	// What a ready server says of its model, for the model tag and its
	// popup.
	Model *ModelDetails `json:"model,omitempty"`
}

type ModelDetails struct {
	ServerInfo

	// Whether the server keeps a slot's cache in a file, as Focus does
	// around a subagent on a server with one slot. Absent while unknown.
	CanSaveSlots *bool `json:"slot_save,omitempty"`
}

// Health asks the model server whether it is ready. llama.cpp answers
// /health with 503 while it loads the model; a server without /health that
// answers at all is taken as ready.
func (client *Client) Health(ctx context.Context) ModelStatus {
	status := ModelStatus{ServerURL: client.address()}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, status.ServerURL+"/health", nil)

	if err != nil {
		status.State, status.Detail = "failing", err.Error()
		return status
	}

	response, err := http.DefaultClient.Do(request)

	if err != nil {
		status.State = "unreachable"
		return status
	}

	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))

	switch {
	case response.StatusCode == http.StatusOK || response.StatusCode == http.StatusNotFound:
		status.State = "ready"

	case response.StatusCode == http.StatusServiceUnavailable && strings.Contains(strings.ToLower(string(body)), "loading"):
		status.State = "loading"

	default:
		status.State, status.Detail = "failing", response.Status
	}

	return status
}

// watchModelServer keeps the model server's status current for the pages:
// whether it is up, and once it is, which model it runs, whether that model
// sleeps and whether it can use tools. /props answers without waking a
// sleeping model.
func (app *App) watchModelServer(ctx context.Context) {
	modelName := ""
	serverURL := ""

	// The server is asked about slot saving once each time it becomes ready,
	// changes model or address, as only a restart or another server changes
	// it.
	var canSaveSlots *bool

	for {
		checkCtx, cancel := context.WithTimeout(ctx, modelCheckTimeout)
		status := app.client.Health(checkCtx)

		// Another server may run a model of the same name with other options.
		if status.ServerURL != serverURL {
			canSaveSlots = nil
			serverURL = status.ServerURL
		}

		if status.State == "ready" {
			if info, err := app.client.ServerInfo(checkCtx); err == nil {
				status.Model = &ModelDetails{ServerInfo: info}

				// Another model means the server was restarted, perhaps
				// between two checks, with other options.
				if info.ModelName != modelName {
					canSaveSlots = nil
					modelName = info.ModelName
					app.hub.Emit(Event{Type: "model", Text: modelName})
				}

				if canSaveSlots == nil {
					if canSave, isKnown := app.client.CanSaveSlots(checkCtx); isKnown {
						canSaveSlots = &canSave
					}
				}

				status.Model.CanSaveSlots = canSaveSlots
			}
		}

		cancel()

		if status.State != "ready" {
			canSaveSlots = nil
		}

		app.mutex.Lock()
		isChanged := !reflect.DeepEqual(status, app.modelStatus)
		app.modelStatus = status
		app.mutex.Unlock()

		if isChanged {
			app.hub.Emit(Event{Type: "model_status", ModelStatus: &status})
		}

		period := modelCheckPeriodWaiting

		if status.State == "ready" {
			period = modelCheckPeriodReady
		}

		select {
		case <-ctx.Done():
			return
		case <-app.modelCheckNudge:
		case <-time.After(period):
		}
	}
}

// checkModelSoon makes the watcher ask the model server at once, after its
// address changed. It never blocks.
func (app *App) checkModelSoon() {
	select {
	case app.modelCheckNudge <- struct{}{}:
	default:
	}
}
