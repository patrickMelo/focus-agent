package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tools "github.com/patrickMelo/focus-tools/package"
)

// The test program doubles as an MCP server: started with this variable
// set, it answers on its input and output instead of running the tests.
const fakeServerVariable = "FOCUS_FAKE_MCP_SERVER"

// With this variable set, the fake server's tool list changes after the
// first tools/list: "lazy" sends a change notice before its first answer,
// as a server that registers tools late does, and "slow-second" takes a
// second over the second answer, which still gives the old list.
const fakeListsVariable = "FOCUS_FAKE_MCP_LISTS"

// The tools the fake server adds after its first list.
const lateToolJSON = `,{"name":"late","description":"Added after the first list"}`

func TestMain(main *testing.M) {
	if os.Getenv(fakeServerVariable) == "1" {
		runFakeMCPServer(os.Stdin, os.Stdout)
		os.Exit(0)
	}

	os.Exit(main.Run())
}

func runFakeMCPServer(input io.Reader, output io.Writer) {
	var writeMutex sync.Mutex
	var listCount atomic.Int32
	listsMode := os.Getenv(fakeListsVariable)
	lineScanner := bufio.NewScanner(input)

	for lineScanner.Scan() {
		var message rpcMessage

		if json.Unmarshal(lineScanner.Bytes(), &message) != nil {
			continue
		}

		// Each request is answered on its own, so a slow one holds up no
		// other.
		go func() {
			reply := fakeMCPReply(message)

			if reply == nil {
				return
			}

			notice := ""

			if message.Method == "tools/list" && listsMode != "" {
				listNumber := listCount.Add(1)

				switch {
				case listNumber == 1 && listsMode == "lazy":
					notice = `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}` + "\n"

				case listNumber == 2 && listsMode == "slow-second":
					time.Sleep(time.Second)

				case listNumber > 1:
					reply.Result = json.RawMessage(strings.Replace(string(reply.Result), `]}`, lateToolJSON+`]}`, 1))
				}
			}

			data, _ := json.Marshal(reply)

			writeMutex.Lock()
			fmt.Fprintf(output, "%s%s\n", notice, data)
			writeMutex.Unlock()
		}()
	}
}

// serveFakeMCP answers over HTTP as fakeMCPReply does, without a session.
func serveFakeMCP(response http.ResponseWriter, request *http.Request) {
	var message rpcMessage
	json.NewDecoder(request.Body).Decode(&message)

	reply := fakeMCPReply(message)

	if reply == nil {
		response.WriteHeader(http.StatusAccepted)
		return
	}

	data, _ := json.Marshal(reply)
	response.Header().Set("Content-Type", "application/json")
	response.Write(data)
}

// fakeMCPReply answers as a server with three tools: echo, fail and slow.
func fakeMCPReply(request rpcMessage) *rpcMessage {
	if !request.isRequest() {
		return nil
	}

	reply := &rpcMessage{JSONRPC: "2.0", ID: request.ID}

	switch request.Method {
	case "initialize":
		reply.Result = json.RawMessage(`{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"fake","version":"1"}}`)

	case "tools/list":
		reply.Result = json.RawMessage(`{"tools":[
			{"name":"echo","description":"Repeats the text","inputSchema":{"type":"object","properties":{"text":{"type":"string"}}}},
			{"name":"fail","description":"Always fails"},
			{"name":"slow","description":"Takes a minute"}]}`)

	case "tools/call":
		var params struct {
			Name      string `json:"name"`
			Arguments struct {
				Text string `json:"text"`
			} `json:"arguments"`
		}

		json.Unmarshal(request.Params, &params)

		switch params.Name {
		case "echo":
			result, _ := json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": "echo: " + params.Arguments.Text}}})
			reply.Result = result

		case "fail":
			reply.Result = json.RawMessage(`{"content":[{"type":"text","text":"it broke"}],"isError":true}`)

		case "slow":
			time.Sleep(time.Minute)
			reply.Result = json.RawMessage(`{"content":[]}`)
		}

	default:
		reply.Error = &rpcError{Code: -32601, Message: "unknown method"}
	}

	return reply
}

func waitForState(test *testing.T, manager *MCPManager, serverName, wantedState string) MCPServerStatus {
	test.Helper()

	deadline := time.Now().Add(20 * time.Second)

	for time.Now().Before(deadline) {
		for _, status := range manager.Status() {
			if status.Name == serverName && status.State == wantedState {
				return status
			}
		}

		time.Sleep(50 * time.Millisecond)
	}

	test.Fatalf("server %s never became %s: %+v", serverName, wantedState, manager.Status())

	return MCPServerStatus{}
}

func hasSchema(manager *MCPManager, toolName string) bool {
	for _, schema := range manager.Schemas() {
		if strings.Contains(string(schema), `"name":"`+toolName+`"`) {
			return true
		}
	}

	return false
}

func TestStdioServer(test *testing.T) {
	projectDirectory := test.TempDir()
	test.Setenv("FAKE_SWITCH", "1")

	manager := NewMCPManager(context.Background(), projectDirectory, nil)
	defer manager.Close()

	config := MCPServerConfig{Command: testExecutable(test), Env: map[string]string{fakeServerVariable: "$FAKE_SWITCH"}}
	manager.Apply(map[string]MCPServerConfig{"fake": config, "spare": {Command: "true", Enabled: new(bool)}})

	// Nothing starts until the user connects.
	waiting := manager.Status()

	if waiting[0].Name != "fake" || waiting[0].State != mcpStateWaiting || waiting[1].State != mcpStateOff || hasSchema(manager, "fake__echo") {
		test.Fatalf("before Connect: %+v", waiting)
	}

	manager.Connect()
	status := waitForState(test, manager, "fake", mcpStateConnected)

	if len(status.Tools) != 3 || !hasSchema(manager, "fake__echo") || !manager.NeedsApproval("fake__echo") {
		test.Fatalf("status %+v, schemas %s", status, manager.Schemas())
	}

	result, err := manager.Call(context.Background(), "fake__echo", json.RawMessage(`{"text":"hi"}`))

	if result != "echo: hi" || err != nil {
		test.Errorf("echo: %q, %v", result, err)
	}

	if _, err := manager.Call(context.Background(), "fake__fail", nil); err == nil || err.Error() != "it broke" {
		test.Errorf("fail: %v", err)
	}

	// A server running beside them does not stand in the way of commands.
	if output, err := shellOutput(context.Background(), projectDirectory, "echo still works", 10*time.Second); output != "still works" || err != nil {
		test.Errorf("shell command beside the server: %q, %v", output, err)
	}

	// Starting it again replaces the program.
	manager.Apply(map[string]MCPServerConfig{"fake": config}, "fake")
	waitForState(test, manager, "fake", mcpStateConnected)

	if result, err := manager.Call(context.Background(), "fake__echo", json.RawMessage(`{"text":"again"}`)); result != "echo: again" || err != nil {
		test.Errorf("echo after restart: %q, %v", result, err)
	}

	// Stopping a call ends it at once.
	stopCtx, stop := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, stop)
	startedAt := time.Now()

	if result, _ := manager.Call(stopCtx, "fake__slow", nil); result != stoppedResult || time.Since(startedAt) > 5*time.Second {
		test.Errorf("slow call after stop: %q after %s", result, time.Since(startedAt))
	}

	// Turning a tool off, or approval, needs no restart.
	manager.mutex.Lock()
	runningServer := manager.servers["fake"]
	manager.mutex.Unlock()

	approve := false
	config.DisabledTools = []string{"fail"}
	config.Approve = &approve
	manager.Apply(map[string]MCPServerConfig{"fake": config})

	manager.mutex.Lock()
	isSameServer := manager.servers["fake"] == runningServer
	manager.mutex.Unlock()

	if !isSameServer || hasSchema(manager, "fake__fail") || !hasSchema(manager, "fake__echo") || manager.NeedsApproval("fake__echo") {
		test.Errorf("after turning fail off: same server %v, schemas %s", isSameServer, manager.Schemas())
	}

	// Turning the server off stops it and takes its tools away.
	enabled := false
	config.Enabled = &enabled
	manager.Apply(map[string]MCPServerConfig{"fake": config})

	if status := waitForState(test, manager, "fake", mcpStateOff); len(manager.Schemas()) != 0 || len(status.Tools) != 0 {
		test.Errorf("server off: %+v, schemas %s", status, manager.Schemas())
	}
}

// testExecutable is the running test program's absolute path. os.Args[0]
// may be relative, and a server starts in the project folder.
func testExecutable(test *testing.T) string {
	path, err := os.Executable()

	if err != nil {
		test.Fatal(err)
	}

	return path
}

// startListsServer connects the fake stdio server in a lists mode and
// returns it once connected.
func startListsServer(test *testing.T, listsMode string) (*MCPManager, *mcpServer) {
	manager := NewMCPManager(context.Background(), test.TempDir(), nil)
	test.Cleanup(manager.Close)

	config := MCPServerConfig{Command: testExecutable(test), Env: map[string]string{fakeServerVariable: "1", fakeListsVariable: listsMode}}
	manager.Apply(map[string]MCPServerConfig{"fake": config})
	manager.Connect()
	waitForState(test, manager, "fake", mcpStateConnected)

	manager.mutex.Lock()
	defer manager.mutex.Unlock()

	return manager, manager.servers["fake"]
}

// A change notice that comes while the server starts, before Focus has a
// connection to ask over, is not lost: the tools are listed again.
func TestToolsChangedDuringStart(test *testing.T) {
	manager, _ := startListsServer(test, "lazy")
	deadline := time.Now().Add(10 * time.Second)

	for !hasSchema(manager, "fake__late") {
		if time.Now().After(deadline) {
			test.Fatalf("the late tool never appeared: %s", manager.Schemas())
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// Refreshes run one at a time, so an older list that comes back last does
// not replace the newer one.
func TestToolRefreshesInOrder(test *testing.T) {
	manager, server := startListsServer(test, "slow-second")

	var waitGroup sync.WaitGroup
	waitGroup.Go(func() { manager.refreshTools(server) })

	time.Sleep(200 * time.Millisecond)
	manager.refreshTools(server)
	waitGroup.Wait()

	if !hasSchema(manager, "fake__late") {
		test.Errorf("the older list won: %s", manager.Schemas())
	}
}

func TestFailingServer(test *testing.T) {
	manager := NewMCPManager(context.Background(), test.TempDir(), nil)
	defer manager.Close()

	manager.Connect()
	manager.Apply(map[string]MCPServerConfig{"broken": {Command: "sh", Args: []string{"-c", "echo no such thing >&2; exit 3"}}})
	status := waitForState(test, manager, "broken", mcpStateFailed)

	if !strings.Contains(status.Problem, "no such thing") {
		test.Errorf("problem: %q", status.Problem)
	}
}

func TestHTTPServer(test *testing.T) {
	var requestMutex sync.Mutex
	var sessionClosed bool
	var seenAuthorization string

	fakeServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requestMutex.Lock()
		defer requestMutex.Unlock()

		if request.Method == http.MethodDelete {
			sessionClosed = request.Header.Get("Mcp-Session-Id") == "session-1"
			return
		}

		var message rpcMessage
		json.NewDecoder(request.Body).Decode(&message)
		seenAuthorization = request.Header.Get("Authorization")

		if message.Method != "initialize" && request.Header.Get("Mcp-Session-Id") != "session-1" {
			http.Error(response, "no session", http.StatusBadRequest)
			return
		}

		reply := fakeMCPReply(message)

		if reply == nil {
			response.WriteHeader(http.StatusAccepted)
			return
		}

		data, _ := json.Marshal(reply)

		// A tool's result comes as a stream of events, after a request of
		// the server's own.
		if message.Method == "tools/call" {
			response.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(response, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"s1\",\"method\":\"ping\"}\n\n")
			fmt.Fprintf(response, "event: message\ndata: %s\n\n", data)
			return
		}

		response.Header().Set("Mcp-Session-Id", "session-1")
		response.Header().Set("Content-Type", "application/json")
		response.Write(data)
	}))

	defer fakeServer.Close()

	test.Setenv("FAKE_TOKEN", "secret")

	manager := NewMCPManager(context.Background(), test.TempDir(), nil)
	defer manager.Close()

	manager.Connect()
	config := MCPServerConfig{URL: fakeServer.URL, Headers: map[string]string{"Authorization": "Bearer $FAKE_TOKEN"}}

	manager.Apply(map[string]MCPServerConfig{"remote": config})
	waitForState(test, manager, "remote", mcpStateConnected)

	result, err := manager.Call(context.Background(), "remote__echo", json.RawMessage(`{"text":"over http"}`))

	if result != "echo: over http" || err != nil {
		test.Errorf("echo: %q, %v", result, err)
	}

	manager.Close()

	requestMutex.Lock()
	defer requestMutex.Unlock()

	if !sessionClosed || seenAuthorization != "Bearer secret" {
		test.Errorf("session closed %v, authorization %q", sessionClosed, seenAuthorization)
	}
}

func TestFormatToolResult(test *testing.T) {
	resultData := json.RawMessage(`{"content":[
		{"type":"text","text":"first"},
		{"type":"image","data":"AAAA","mimeType":"image/png"},
		{"type":"resource","resource":{"uri":"file:///notes.txt","text":"the notes"}}]}`)

	text, err := formatToolResult(resultData)
	expected := "first\n[image omitted: image/png]\n[file:///notes.txt]\nthe notes"

	if text != expected || err != nil {
		test.Errorf("got %q, %v", text, err)
	}

	// A failure that gives no reason still tells the model what to do.
	if _, err := formatToolResult(json.RawMessage(`{"isError":true,"content":[]}`)); err == nil || !strings.Contains(err.Error(), "without saying why") {
		test.Errorf("a failure without text gave %v", err)
	}
}

func TestValidateMCPServer(test *testing.T) {
	cases := map[string]struct {
		name    string
		config  MCPServerConfig
		isValid bool
	}{
		"command":          {"github", MCPServerConfig{Command: "npx"}, true},
		"address":          {"docs", MCPServerConfig{URL: "http://127.0.0.1:9000/mcp"}, true},
		"neither":          {"empty", MCPServerConfig{}, false},
		"both":             {"both", MCPServerConfig{Command: "npx", URL: "http://x"}, false},
		"bad name":         {"has space", MCPServerConfig{Command: "npx"}, false},
		"separator":        {"git__hub", MCPServerConfig{Command: "npx"}, false},
		"one underscore":   {"git_hub", MCPServerConfig{Command: "npx"}, true},
		"ends with _":      {"gh_", MCPServerConfig{Command: "npx"}, false},
		"focus_":           {"focus_", MCPServerConfig{Command: "npx"}, false},
		"not http address": {"files", MCPServerConfig{URL: "file:///tmp/x"}, false},
		"built-in name":    {"focus", MCPServerConfig{Command: "npx"}, false},
		"built-in, cased":  {"Focus", MCPServerConfig{Command: "npx"}, false},
		"start too soon":   {"slow", MCPServerConfig{Command: "npx", StartTimeout: 4}, false},
		"start timeout":    {"slow", MCPServerConfig{Command: "npx", StartTimeout: 5}, true},
	}

	for caseName, testCase := range cases {
		err := validateMCPServer(testCase.name, testCase.config)

		if (err == nil) != testCase.isValid {
			test.Errorf("%s: error %v", caseName, err)
		}
	}
}

// managerWithTools makes a manager whose servers look connected with the
// given tools, without running anything.
func managerWithTools(toolsByServer map[string][]string) *MCPManager {
	manager := NewMCPManager(context.Background(), "", nil)
	manager.isConnected = true
	approve := false

	for serverName, toolNames := range toolsByServer {
		server := newMCPServer(serverName, MCPServerConfig{Command: "unused", Approve: &approve}, nil)
		server.state = mcpStateConnected
		server.connection = &mcpConnection{}

		for _, toolName := range toolNames {
			server.tools = append(server.tools, mcpTool{Name: toolName})
		}

		manager.servers[serverName] = server
	}

	return manager
}

func TestCallWithStoppedServer(test *testing.T) {
	manager := managerWithTools(map[string][]string{"gone": {"echo"}})

	// As serverEnded leaves it, seen by a call that already found the tool.
	manager.servers["gone"].connection = nil

	_, err := manager.Call(context.Background(), "gone__echo", nil)

	if err == nil || !strings.Contains(err.Error(), "stopped") {
		test.Errorf("call to a stopped server: %v", err)
	}
}

func TestNeedsApproval(test *testing.T) {
	manager := managerWithTools(map[string][]string{"quiet": {"echo"}})

	if manager.NeedsApproval("quiet__echo") {
		test.Error("a tool of a server that asks nothing needs approval")
	}

	if !manager.NeedsApproval("quiet__later") {
		test.Error("a tool no server offers yet runs without approval")
	}

	var noServers *MCPManager

	if noServers.NeedsApproval("quiet__echo") {
		test.Error("without servers, an unknown tool needs approval")
	}
}

func TestToolNameCollisions(test *testing.T) {
	manager := managerWithTools(map[string][]string{
		"a":  {"get.item", "get_item", "__b"},
		"a_": {"_b"},
	})

	var exposedNames []string

	for _, schema := range manager.Schemas() {
		var parsed struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}

		json.Unmarshal(schema, &parsed)
		exposedNames = append(exposedNames, parsed.Function.Name)
	}

	if strings.Join(exposedNames, " ") != "a__get_item a____b" {
		test.Errorf("exposed names: %v", exposedNames)
	}

	// Each name stands for the one tool offered under it.
	if server, tool, found := manager.findTool("a____b"); !found || server.name != "a" || tool.Name != "__b" {
		test.Errorf("a____b is %v %+v", found, tool)
	}

	if _, tool, found := manager.findTool("a__get_item"); !found || tool.Name != "get.item" {
		test.Errorf("a__get_item is %v %+v", found, tool)
	}
}

func TestReadLimitedLine(test *testing.T) {
	lineReader := bufio.NewReaderSize(strings.NewReader("short\n"+strings.Repeat("x", 100)+"\n"), 16)

	if line, err := readLimitedLine(lineReader, 50); string(line) != "short\n" || err != nil {
		test.Errorf("short line: %q, %v", line, err)
	}

	if _, err := readLimitedLine(lineReader, 50); !errors.Is(err, errMCPMessageTooLarge) {
		test.Errorf("long line: %v", err)
	}
}

func TestHTTPAnswerLimits(test *testing.T) {
	oversized := strings.Repeat("x", maxMCPMessageBytes)

	fakeServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/large":
			response.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(response, `{"jsonrpc":"2.0","id":1,"result":{"text":"%s"}}`, oversized)

		case "/many-lines":
			// No line is too long, but together they are.
			response.Header().Set("Content-Type", "text/event-stream")
			line := "data: " + strings.Repeat("x", 1<<20) + "\n"

			for range 17 {
				fmt.Fprint(response, line)
			}

			fmt.Fprint(response, "\n")

		case "/other-id":
			response.Header().Set("Content-Type", "application/json")
			fmt.Fprint(response, `{"jsonrpc":"2.0","id":7,"result":{}}`)
		}
	}))

	defer fakeServer.Close()

	request := rpcMessage{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "tools/list"}

	for _, path := range []string{"/large", "/many-lines"} {
		transport := &httpTransport{address: fakeServer.URL + path, client: &http.Client{}}

		if _, err := transport.roundTrip(context.Background(), request); !errors.Is(err, errMCPMessageTooLarge) {
			test.Errorf("%s: %v", path, err)
		}
	}

	transport := &httpTransport{address: fakeServer.URL + "/other-id", client: &http.Client{}}

	if _, err := transport.roundTrip(context.Background(), request); err == nil {
		test.Error("an answer to another request was taken")
	}
}

// startTestProgram runs a shell command as a stdio server.
func startTestProgram(test *testing.T, script string) *stdioTransport {
	test.Helper()

	program := tools.Program{Name: "sh", Arguments: []string{"-c", script}, Folder: test.TempDir()}
	transport, err := startStdioTransport(context.Background(), program, nil, nil)

	if err != nil {
		test.Fatal(err)
	}

	test.Cleanup(transport.close)

	return transport
}

func TestStdioMessageLimit(test *testing.T) {
	transport := startTestProgram(test, "head -c 17000000 /dev/zero | tr '\\0' x; sleep 30")

	callCtx, cancelCall := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelCall()

	request := rpcMessage{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "tools/list"}

	if _, err := transport.roundTrip(callCtx, request); err == nil || !strings.Contains(err.Error(), "larger than") {
		test.Errorf("oversized message: %v", err)
	}
}

func TestStdioWriteGivesUp(test *testing.T) {
	// The program never reads, so its input fills up.
	transport := startTestProgram(test, "sleep 30")

	sendCtx, cancelSend := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancelSend()

	largeMessage := rpcMessage{JSONRPC: "2.0", Method: "notifications/large", Params: json.RawMessage(`"` + strings.Repeat("x", 1<<20) + `"`)}
	startedAt := time.Now()

	if err := transport.send(sendCtx, largeMessage); err == nil || time.Since(startedAt) > 5*time.Second {
		test.Fatalf("send to a program that does not read: %v after %s", err, time.Since(startedAt))
	}

	// Half a message went out, so the program was ended.
	select {
	case <-transport.ended:
	case <-time.After(5 * time.Second):
		test.Error("the program still runs after a half-written message")
	}
}

func TestDisconnect(test *testing.T) {
	var eventMutex sync.Mutex
	eventCount := 0

	countEvents := func(Event) {
		eventMutex.Lock()
		eventCount++
		eventMutex.Unlock()
	}

	// Nothing connected yet.
	idle := NewMCPManager(context.Background(), test.TempDir(), countEvents)
	idle.Apply(map[string]MCPServerConfig{"remote": {URL: "http://127.0.0.1:1/mcp"}})
	idle.Disconnect()

	if idle.IsConnected() || idle.Status()[0].State != mcpStateWaiting {
		test.Errorf("disconnect before connecting: %+v", idle.Status())
	}

	fakeServer := httptest.NewServer(http.HandlerFunc(serveFakeMCP))
	defer fakeServer.Close()

	manager := NewMCPManager(context.Background(), test.TempDir(), countEvents)
	defer manager.Close()

	manager.Apply(map[string]MCPServerConfig{"remote": {URL: fakeServer.URL}})
	manager.Connect()
	manager.SetTrusted(true)
	waitForState(test, manager, "remote", mcpStateConnected)

	eventMutex.Lock()
	eventsBefore := eventCount
	eventMutex.Unlock()

	manager.Disconnect()

	manager.mutex.Lock()
	isTrusted := manager.isTrusted
	manager.mutex.Unlock()

	eventMutex.Lock()
	eventsAfter := eventCount
	eventMutex.Unlock()

	if manager.IsConnected() || isTrusted || manager.Status()[0].State != mcpStateWaiting || len(manager.Schemas()) != 0 || eventsAfter == eventsBefore {
		test.Errorf("after Disconnect: connected %v, trusted %v, %+v, events %d", manager.IsConnected(), isTrusted, manager.Status(), eventsAfter-eventsBefore)
	}

	if _, err := manager.Call(context.Background(), "remote__echo", nil); err == nil {
		test.Error("a tool runs after Disconnect")
	}

	// Connecting again starts the server again.
	manager.Connect()
	waitForState(test, manager, "remote", mcpStateConnected)
}

// A server that ends by itself, as one asked to stop does, takes what it
// started with it.
func TestStdioEndsWhatTheServerLeft(test *testing.T) {
	directory := test.TempDir()
	program := tools.Program{Name: "sh", Arguments: []string{"-c", "sleep 300 </dev/null >/dev/null 2>&1 & echo $! > child.pid"}, Folder: directory}
	transport, err := startStdioTransport(context.Background(), program, nil, nil)

	if err != nil {
		test.Fatal(err)
	}

	childID := childPid(test, directory)

	select {
	case <-transport.ended:
	case <-time.After(5 * time.Second):
		test.Fatal("the server did not end")
	}

	expectEnded(test, childID)
}

// Ending the server's context stops it.
func TestStdioStopsWithItsContext(test *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	program := tools.Program{Name: "sh", Arguments: []string{"-c", "echo starting >&2; sleep 300"}, Folder: test.TempDir()}
	transport, err := startStdioTransport(ctx, program, nil, nil)

	if err != nil {
		test.Fatal(err)
	}

	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(transport.process.Recent(), "starting"); {
		if time.Now().After(deadline) {
			test.Fatal("the server wrote nothing")
		}

		time.Sleep(20 * time.Millisecond)
	}

	cancel()

	select {
	case <-transport.ended:
	case <-time.After(5 * time.Second):
		test.Fatal("the server still runs after its context ended")
	}

	if !strings.Contains(transport.endProblem, "starting") {
		test.Errorf("the reason leaves out what the server wrote: %q", transport.endProblem)
	}
}
