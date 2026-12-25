package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tools "github.com/patrickMelo/focus-tools/package"
)

// Focus is a client of MCP (Model Context Protocol) servers: programs that
// offer the model more tools. A server is either a command, which Focus
// starts in the project directory, as focus__shell runs commands, and
// talks to over its input and output, or an address, which Focus reaches
// over HTTP. Only the part of the protocol that tools need is spoken.

const (
	mcpProtocolVersion = "2025-06-18"
	mcpStopTimeout     = 2 * time.Second
	mcpReplyTimeout    = 10 * time.Second
	mcpToolSeparator   = "__"
	builtInNamespace   = "focus" // the built-in tools are focus__read and so on
	maxMCPProblemBytes = 1500

	// A server could otherwise fill Focus's memory with one message.
	maxMCPMessageBytes = 16 << 20
)

var errMCPMessageTooLarge = fmt.Errorf("the server's answer is larger than %d MiB. Ask the tool for less at a time", maxMCPMessageBytes>>20)

// The states a server can be in, as the page shows them.
const (
	mcpStateOff       = "off"
	mcpStateWaiting   = "waiting" // until the user connects, once per start
	mcpStateStarting  = "starting"
	mcpStateConnected = "connected"
	mcpStateFailed    = "failed"
)

var mcpServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// MCPServerConfig is one entry of mcp_servers in the config file. Values in
// Env and Headers may name variables of Focus's own environment, as in
// $GITHUB_TOKEN, so that secrets need not be written into the file.
type MCPServerConfig struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`

	Enabled       *bool    `json:"enabled,omitempty"` // on when left out
	Approve       *bool    `json:"approve,omitempty"` // on when left out: every call asks
	DisabledTools []string `json:"disabled_tools,omitempty"`

	// Seconds; zero, or left out, takes the limits setting's default.
	StartTimeout int `json:"start_timeout,omitempty"`
	CallTimeout  int `json:"call_timeout,omitempty"`
}

// startTimeout is how long the server has to start and list its tools.
func (config MCPServerConfig) startTimeout() time.Duration {
	if config.StartTimeout > 0 {
		return time.Duration(config.StartTimeout) * time.Second
	}

	return time.Duration(currentLimits().MCPStartTimeout) * time.Second
}

// callTimeout is how long one of its tool calls may take.
func (config MCPServerConfig) callTimeout() time.Duration {
	if config.CallTimeout > 0 {
		return time.Duration(config.CallTimeout) * time.Second
	}

	return time.Duration(currentLimits().MCPCallTimeout) * time.Second
}

func (config MCPServerConfig) isEnabled() bool {
	return config.Enabled == nil || *config.Enabled
}

func (config MCPServerConfig) asksApproval() bool {
	return config.Approve == nil || *config.Approve
}

// connectionKey is what a running server was started with. When it
// changes, the server has to be started again; the other settings apply to
// a running server as they are.
func (config MCPServerConfig) connectionKey() string {
	key, _ := json.Marshal([]any{config.Command, config.Args, config.Env, config.URL, config.Headers, config.isEnabled()})

	return string(key)
}

func validateMCPServer(name string, config MCPServerConfig) error {
	// Two underscores part the server's name from the tool's in the names
	// the model sees, so a server name with them could pass for another's.
	// One at the end could too: gh_ with the tool x and gh with the tool _x
	// would both be gh___x, and a call approved for one could run the other.
	if !mcpServerNamePattern.MatchString(name) || strings.Contains(name, mcpToolSeparator) || strings.HasSuffix(name, "_") {
		return fmt.Errorf("%q is not a usable server name: use up to 32 letters, digits, - and _, with no two _ in a row and no _ at the end", name)
	}

	// Built-in tools are named focus__…, so a server named focus could
	// offer a tool that passes for one of them.
	if strings.EqualFold(name, builtInNamespace) {
		return fmt.Errorf("%q is the name of Focus's own tools; choose another server name", name)
	}

	hasCommand := strings.TrimSpace(config.Command) != ""
	hasAddress := strings.TrimSpace(config.URL) != ""

	if hasCommand == hasAddress {
		return fmt.Errorf("server %s needs either a command or a URL", name)
	}

	// The same ranges as the defaults in the limits setting.
	if config.StartTimeout != 0 && (config.StartTimeout < 5 || config.StartTimeout > 600) {
		return fmt.Errorf("server %s: the start time limit must be between 5 and 600 seconds, or left empty for the default", name)
	}

	if config.CallTimeout != 0 && (config.CallTimeout < 5 || config.CallTimeout > 3600) {
		return fmt.Errorf("server %s: the call time limit must be between 5 and 3600 seconds, or left empty for the default", name)
	}

	if hasAddress {
		address, err := url.Parse(config.URL)

		if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Host == "" {
			return fmt.Errorf("server %s: %q is not an http or https address", name, config.URL)
		}
	}

	return nil
}

// ----------------------------------------------------------- JSON-RPC

// rpcMessage is any JSON-RPC message: a request has an id and a method, a
// notification only a method, and a response an id and a result or error.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (message rpcMessage) isResponse() bool {
	return message.Method == "" && len(message.ID) > 0
}

func (message rpcMessage) isRequest() bool {
	return message.Method != "" && len(message.ID) > 0
}

// replyToServer answers a request the server sent. Focus offers the server
// nothing but an answer to ping.
func replyToServer(request rpcMessage) rpcMessage {
	reply := rpcMessage{JSONRPC: "2.0", ID: request.ID}

	if request.Method == "ping" {
		reply.Result = json.RawMessage(`{}`)
	} else {
		reply.Error = &rpcError{Code: -32601, Message: "Focus does not support " + request.Method}
	}

	return reply
}

// mcpTransport carries messages to one server and back.
type mcpTransport interface {
	// roundTrip sends a request and returns its response.
	roundTrip(ctx context.Context, request rpcMessage) (rpcMessage, error)

	// send delivers a notification, or a reply to the server's request.
	send(ctx context.Context, message rpcMessage) error

	close()
}

// mcpConnection numbers the requests of one server.
type mcpConnection struct {
	transport mcpTransport
	lastID    atomic.Int64
}

func (connection *mcpConnection) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	paramsData, err := json.Marshal(params)

	if err != nil {
		return nil, err
	}

	requestID := connection.lastID.Add(1)
	request := rpcMessage{JSONRPC: "2.0", ID: json.RawMessage(strconv.FormatInt(requestID, 10)), Method: method, Params: paramsData}
	response, err := connection.transport.roundTrip(ctx, request)

	// The server may still be working on it; it is told not to bother.
	if err != nil && ctx.Err() != nil {
		cancelCtx, cancelNotice := context.WithTimeout(context.Background(), mcpStopTimeout)
		defer cancelNotice()

		connection.notify(cancelCtx, "notifications/cancelled", map[string]any{"requestId": requestID, "reason": "Focus stopped waiting"})
	}

	if err != nil {
		return nil, err
	}

	if response.Error != nil {
		return nil, fmt.Errorf("%s (error %d)", response.Error.Message, response.Error.Code)
	}

	return response.Result, nil
}

func (connection *mcpConnection) notify(ctx context.Context, method string, params any) error {
	notification := rpcMessage{JSONRPC: "2.0", Method: method}

	if params != nil {
		paramsData, err := json.Marshal(params)

		if err != nil {
			return err
		}

		notification.Params = paramsData
	}

	return connection.transport.send(ctx, notification)
}

// ------------------------------------------------------ Standard input

// stdioTransport talks to a server program over its standard input and
// output, one JSON message per line.
type stdioTransport struct {
	process *tools.Process
	input   *os.File // a pipe of Focus's own, so that a write can be given up

	// Holds a token while a message is being written. A channel rather than
	// a mutex, so that waiting for a stuck write gives up with the context.
	writeSlot chan struct{}

	pendingMutex sync.Mutex
	pending      map[string]chan rpcMessage // request id -> where its response goes

	ended      chan struct{} // closed when the program's output ends
	endProblem string        // why it ended, once ended is closed

	onNotification func(method string)
	onEnd          func(problem string)
}

// startStdioTransport starts the program and reads its output until it ends.
// What it writes to its errors is kept to say why it ended. A context that
// ends stops it, and with it everything it started.
func startStdioTransport(ctx context.Context, program tools.Program, onNotification func(string), onEnd func(string)) (*stdioTransport, error) {
	transport := &stdioTransport{
		writeSlot:      make(chan struct{}, 1),
		pending:        map[string]chan rpcMessage{},
		ended:          make(chan struct{}),
		onNotification: onNotification,
		onEnd:          onEnd,
	}

	// Unlike io.Pipe, this one takes write deadlines.
	inputReader, inputWriter, err := os.Pipe()

	if err != nil {
		return nil, err
	}

	outputReader, outputWriter := io.Pipe()

	program.Input = inputReader
	program.Output = outputWriter
	program.MaxOutput = 2 * maxMCPProblemBytes

	process, err := program.Start()

	if err != nil {
		inputReader.Close()
		inputWriter.Close()

		return nil, err
	}

	transport.process = process
	transport.input = inputWriter

	stopWithContext := context.AfterFunc(ctx, func() { process.Stop() })

	// The library writes the output into the pipe and leaves it open, so
	// the reading below ends only once this closes it.
	go func() {
		<-process.Done()
		stopWithContext()
		outputWriter.Close()
		inputReader.Close()
	}()

	go transport.readMessages(outputReader)

	return transport, nil
}

func (transport *stdioTransport) readMessages(output io.Reader) {
	lineReader := bufio.NewReader(output)
	isMessageTooLarge := false

	for {
		line, err := readLimitedLine(lineReader, maxMCPMessageBytes)

		// The rest of the message could not be told from the next one, so
		// the server cannot be listened to any more.
		if errors.Is(err, errMCPMessageTooLarge) {
			isMessageTooLarge = true
			transport.kill()

			break
		}

		if len(bytes.TrimSpace(line)) > 0 {
			transport.handleLine(line)
		}

		if err != nil {
			break
		}
	}

	// What is left must still be read, or the library could not finish
	// writing it, and the program would never be done.
	io.Copy(io.Discard, lineReader)

	ended := transport.process.Ended()

	// A server that ended by itself would otherwise keep Focus's end of
	// its input open until the collector found it. close does it again,
	// which is harmless.
	transport.input.Close()
	transport.endProblem = describeEnd(ended)

	if isMessageTooLarge {
		transport.endProblem = fmt.Sprintf("the server sent a message larger than %d MiB and was stopped. Ask its tools for less at a time once it runs again", maxMCPMessageBytes>>20)
	}

	close(transport.ended)

	if transport.onEnd != nil {
		transport.onEnd(transport.endProblem)
	}
}

func (transport *stdioTransport) handleLine(line []byte) {
	var message rpcMessage

	// A program may print other things; they are not for Focus.
	if err := json.Unmarshal(line, &message); err != nil {
		return
	}

	switch {
	case message.isResponse():
		transport.pendingMutex.Lock()
		responseQueue := transport.pending[string(message.ID)]
		delete(transport.pending, string(message.ID))
		transport.pendingMutex.Unlock()

		if responseQueue != nil {
			responseQueue <- message
		}

	default:
		handleServerMessage(message, transport.send, transport.onNotification)
	}
}

// readLimitedLine reads up to and including the next newline. A line longer
// than limit is given up rather than kept whole.
func readLimitedLine(reader *bufio.Reader, limit int) ([]byte, error) {
	var line []byte

	for {
		fragment, err := reader.ReadSlice('\n')

		if len(line)+len(fragment) > limit {
			return nil, errMCPMessageTooLarge
		}

		line = append(line, fragment...)

		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

// handleServerMessage deals with what a server sends on its own, in either
// transport: a request is answered, a notification passed on.
func handleServerMessage(message rpcMessage, send func(context.Context, rpcMessage) error, onNotification func(method string)) {
	switch {
	case message.isRequest():
		// Nobody waits for the reply, so a server that does not take it
		// must not keep it going for ever.
		go func() {
			replyCtx, cancelReply := context.WithTimeout(context.Background(), mcpReplyTimeout)
			defer cancelReply()

			send(replyCtx, replyToServer(message))
		}()

	case message.Method != "" && onNotification != nil:
		onNotification(message.Method)
	}
}

func describeEnd(ended tools.Ended) string {
	problem := "the server stopped"

	switch {
	case ended.Signal != "":
		problem += " (" + ended.Signal + ")"
	case ended.ExitCode > 0:
		problem += fmt.Sprintf(" (exit status %d)", ended.ExitCode)
	}

	// The end of the errors says why, more often than their start.
	errorOutput := strings.TrimSpace(ended.Output)

	if len(errorOutput) > maxMCPProblemBytes {
		errorOutput = strings.ToValidUTF8(errorOutput[len(errorOutput)-maxMCPProblemBytes:], "")
	}

	if errorOutput != "" {
		problem += ":\n" + errorOutput
	}

	return problem
}

func (transport *stdioTransport) roundTrip(ctx context.Context, request rpcMessage) (rpcMessage, error) {
	responseQueue := make(chan rpcMessage, 1)

	transport.pendingMutex.Lock()
	transport.pending[string(request.ID)] = responseQueue
	transport.pendingMutex.Unlock()

	defer func() {
		transport.pendingMutex.Lock()
		delete(transport.pending, string(request.ID))
		transport.pendingMutex.Unlock()
	}()

	if err := transport.send(ctx, request); err != nil {
		return rpcMessage{}, err
	}

	select {
	case response := <-responseQueue:
		return response, nil

	// A server that answers and then ends makes both ready at once, and
	// select picks either: the answer comes first.
	case <-transport.ended:
		select {
		case response := <-responseQueue:
			return response, nil

		default:
			return rpcMessage{}, errors.New(transport.endProblem)
		}

	case <-ctx.Done():
		return rpcMessage{}, ctx.Err()
	}
}

func (transport *stdioTransport) send(ctx context.Context, message rpcMessage) error {
	data, err := json.Marshal(message)

	if err != nil {
		return err
	}

	select {
	case transport.writeSlot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}

	defer func() {
		<-transport.writeSlot
	}()

	writtenBytes, err := transport.writeLine(ctx, append(data, '\n'))

	if err == nil {
		return nil
	}

	// A program that ended closes the input before its end is told;
	// waiting a moment for that gives its own reason, not the pipe's.
	endWait := time.Duration(0)

	if errors.Is(err, os.ErrClosed) {
		endWait = time.Second
	}

	endTimer := time.NewTimer(endWait)
	defer endTimer.Stop()

	select {
	case <-transport.ended:
		return errors.New(transport.endProblem)
	default:
		select {
		case <-transport.ended:
			return errors.New(transport.endProblem)
		case <-endTimer.C:
		}
	}

	if errors.Is(err, os.ErrDeadlineExceeded) {
		// Half a message would garble the next one, so the server cannot
		// be talked to any more.
		if writtenBytes > 0 {
			transport.kill()
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		return context.DeadlineExceeded
	}

	return fmt.Errorf("the server cannot be reached: %v", err)
}

// writeLine writes to a server that may have stopped reading, and gives up
// when the context ends.
func (transport *stdioTransport) writeLine(ctx context.Context, line []byte) (int, error) {
	deadline, _ := ctx.Deadline()
	transport.input.SetWriteDeadline(deadline)

	watcherDone := make(chan struct{})

	stopWatching := context.AfterFunc(ctx, func() {
		defer close(watcherDone)

		transport.input.SetWriteDeadline(time.Now())
	})

	writtenBytes, err := transport.input.Write(line)

	// A watcher still running could cut short the next message's write.
	if !stopWatching() {
		<-watcherDone
	}

	return writtenBytes, err
}

// kill ends the program and everything it started at once: a server that
// broke the protocol cannot be asked politely. The reading of its output
// says when it is gone.
func (transport *stdioTransport) kill() {
	transport.process.Kill()
}

// close asks the program to end by closing its input, as the protocol
// says, and ends it after a short wait.
func (transport *stdioTransport) close() {
	transport.input.Close()

	select {
	case <-transport.ended:
	case <-time.After(mcpStopTimeout):
		transport.kill()
		<-transport.ended
	}
}

// ---------------------------------------------------------------- HTTP

// httpTransport talks to a server over HTTP: every message is a POST, and
// the server answers with the response or with a stream of events that
// ends with it. Focus does not open the optional stream for messages the
// server starts on its own.
type httpTransport struct {
	address string
	headers map[string]string
	client  *http.Client

	mutex           sync.Mutex
	sessionID       string
	protocolVersion string

	onNotification func(method string)
}

func (transport *httpTransport) post(ctx context.Context, message rpcMessage) (*http.Response, error) {
	data, err := json.Marshal(message)

	if err != nil {
		return nil, err
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, transport.address, bytes.NewReader(data))

	if err != nil {
		return nil, err
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	transport.addHeaders(request)

	response, err := transport.client.Do(request)

	if err != nil {
		return nil, fmt.Errorf("the server cannot be reached: %v", err)
	}

	if sessionID := response.Header.Get("Mcp-Session-Id"); sessionID != "" {
		transport.mutex.Lock()
		transport.sessionID = sessionID
		transport.mutex.Unlock()
	}

	if response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, maxMCPProblemBytes))
		response.Body.Close()

		return nil, fmt.Errorf("the server answered %s: %s", response.Status, strings.TrimSpace(string(body)))
	}

	return response, nil
}

// addHeaders adds the configured headers and the session's own.
func (transport *httpTransport) addHeaders(request *http.Request) {
	for name, value := range transport.headers {
		request.Header.Set(name, os.ExpandEnv(value))
	}

	transport.mutex.Lock()
	defer transport.mutex.Unlock()

	if transport.sessionID != "" {
		request.Header.Set("Mcp-Session-Id", transport.sessionID)
	}

	if transport.protocolVersion != "" {
		request.Header.Set("MCP-Protocol-Version", transport.protocolVersion)
	}
}

func (transport *httpTransport) roundTrip(ctx context.Context, request rpcMessage) (rpcMessage, error) {
	response, err := transport.post(ctx, request)

	if err != nil {
		return rpcMessage{}, err
	}

	defer response.Body.Close()

	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		body, err := io.ReadAll(io.LimitReader(response.Body, maxMCPMessageBytes+1))

		if err != nil {
			return rpcMessage{}, fmt.Errorf("the server's answer could not be read: %v", err)
		}

		if len(body) > maxMCPMessageBytes {
			return rpcMessage{}, errMCPMessageTooLarge
		}

		var reply rpcMessage

		if err := json.Unmarshal(body, &reply); err != nil {
			return rpcMessage{}, fmt.Errorf("the server's answer is not JSON-RPC: %v", err)
		}

		if !reply.isResponse() || string(reply.ID) != string(request.ID) {
			return rpcMessage{}, fmt.Errorf("the server answered request %s with something else (id %s)", request.ID, reply.ID)
		}

		return reply, nil
	}

	// The response comes as one of the events, perhaps after requests and
	// notifications of the server's own.
	eventReader := bufio.NewReader(response.Body)

	for {
		eventData, err := readEventData(eventReader)

		if errors.Is(err, errMCPMessageTooLarge) {
			return rpcMessage{}, err
		}

		if err != nil {
			return rpcMessage{}, fmt.Errorf("the server's event stream ended without an answer: %v", err)
		}

		var message rpcMessage

		if json.Unmarshal(eventData, &message) != nil {
			continue
		}

		switch {
		case message.isResponse() && string(message.ID) == string(request.ID):
			return message, nil

		default:
			handleServerMessage(message, transport.send, transport.onNotification)
		}
	}
}

// readEventData returns the data of the next server-sent event.
func readEventData(eventReader *bufio.Reader) ([]byte, error) {
	var dataLines [][]byte
	dataBytes := 0

	for {
		line, err := readLimitedLine(eventReader, maxMCPMessageBytes)

		if errors.Is(err, errMCPMessageTooLarge) {
			return nil, err
		}

		line = bytes.TrimRight(line, "\r\n")

		if data, isData := bytes.CutPrefix(line, []byte("data:")); isData {
			data = bytes.TrimPrefix(data, []byte(" "))

			// An event's data may come in many lines, which add up.
			if dataBytes += len(data) + 1; dataBytes > maxMCPMessageBytes {
				return nil, errMCPMessageTooLarge
			}

			dataLines = append(dataLines, data)
		}

		if len(line) == 0 && len(dataLines) > 0 {
			return bytes.Join(dataLines, []byte("\n")), nil
		}

		if err != nil {
			return nil, err
		}
	}
}

func (transport *httpTransport) send(ctx context.Context, message rpcMessage) error {
	response, err := transport.post(ctx, message)

	if err != nil {
		return err
	}

	io.Copy(io.Discard, io.LimitReader(response.Body, 64*1024))
	response.Body.Close()

	return nil
}

// close ends the session on the server, when it keeps one.
func (transport *httpTransport) close() {
	transport.mutex.Lock()
	sessionID := transport.sessionID
	transport.mutex.Unlock()

	if sessionID == "" {
		return
	}

	closeCtx, cancelClose := context.WithTimeout(context.Background(), mcpStopTimeout)
	defer cancelClose()

	request, err := http.NewRequestWithContext(closeCtx, http.MethodDelete, transport.address, nil)

	if err != nil {
		return
	}

	transport.addHeaders(request)

	if response, err := transport.client.Do(request); err == nil {
		response.Body.Close()
	}
}

// ------------------------------------------------------------- Servers

type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// mcpServer is one configured server. A new one is made every time the
// configuration of a server changes, so work still going on for an old one
// can tell that its results are no longer wanted.
type mcpServer struct {
	name       string
	config     MCPServerConfig
	state      string
	problem    string
	tools      []mcpTool
	connection *mcpConnection
	stop       context.CancelFunc

	// A change notice that came while the server was starting, when there
	// was no connection to ask, so start asks once it has one.
	toolsChanged bool

	// Refreshes of the tools run one at a time, so an older list that is
	// slow to come back never replaces a newer one.
	refreshMutex sync.Mutex

	// A server that replaces another under the same name starts only once
	// the other's program has ended, so that two never run at once.
	previous  *mcpServer
	ended     chan struct{}
	markEnded sync.Once
}

func newMCPServer(name string, config MCPServerConfig, previous *mcpServer) *mcpServer {
	return &mcpServer{name: name, config: config, state: mcpStateOff, previous: previous, ended: make(chan struct{})}
}

// setEnded records that the server's program, if it had one, is gone.
func (server *mcpServer) setEnded() {
	server.markEnded.Do(func() {
		close(server.ended)
	})
}

// MCPServerStatus is what the page shows of a server, and edits.
type MCPServerStatus struct {
	Name    string          `json:"name"`
	Config  MCPServerConfig `json:"config"`
	State   string          `json:"state"`
	Problem string          `json:"problem,omitempty"`
	Tools   []MCPToolStatus `json:"tools,omitempty"`
}

type MCPToolStatus struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Enabled     bool   `json:"enabled"`
}

// MCPManager runs the configured servers and offers their tools.
type MCPManager struct {
	directory string
	parentCtx context.Context // ends every server when it is cancelled
	emit      func(Event)

	mutex   sync.Mutex
	servers map[string]*mcpServer

	// No server starts until the user has looked at the list and pressed
	// Connect, once each time Focus starts. The config comes with the
	// project, so a cloned repository could otherwise run its own servers.
	// The answer is kept nowhere, since anything in the project could come
	// with the clone too.
	isConnected bool

	// Whether this machine trusts the current list, so that it connects
	// when Focus starts. Only shown; the app keeps the entries.
	isTrusted bool
}

// The servers whose tools the agent offers. It is nil when there are none,
// as in most tests.
var mcpServers *MCPManager

func NewMCPManager(parentCtx context.Context, directory string, emit func(Event)) *MCPManager {
	return &MCPManager{directory: directory, parentCtx: parentCtx, emit: emit, servers: map[string]*mcpServer{}}
}

// Apply makes the running servers match the configuration: servers that
// are gone or changed are stopped, new and changed ones are started, and
// the others only take the settings that need no restart. The servers
// named in restart start again in any case.
func (manager *MCPManager) Apply(configs map[string]MCPServerConfig, restart ...string) {
	manager.mutex.Lock()

	// Nothing runs yet, so the list is only shown as it is configured.
	if !manager.isConnected {
		manager.servers = waitingServers(configs)
		manager.mutex.Unlock()
		manager.emitStatus()

		return
	}

	var stoppedServers []*mcpServer
	previousServers := map[string]*mcpServer{}

	for name, server := range manager.servers {
		config, isConfigured := configs[name]
		isChanged := config.connectionKey() != server.config.connectionKey()

		if !isConfigured || isChanged || slices.Contains(restart, name) {
			stoppedServers = append(stoppedServers, server)
			previousServers[name] = server
			delete(manager.servers, name)
		}
	}

	for name, config := range configs {
		if server, isRunning := manager.servers[name]; isRunning {
			server.config = config
			continue
		}

		server := newMCPServer(name, config, previousServers[name])
		manager.servers[name] = server

		if config.isEnabled() {
			server.state = mcpStateStarting
			go manager.start(server)
		} else {
			server.setEnded()
		}
	}

	manager.mutex.Unlock()
	manager.stopServers(stoppedServers)
	manager.emitStatus()
}

// waitingServers is the configured list as it is shown before the user
// connects: none of it runs.
func waitingServers(configs map[string]MCPServerConfig) map[string]*mcpServer {
	servers := map[string]*mcpServer{}

	for name, config := range configs {
		server := newMCPServer(name, config, nil)
		server.setEnded()

		if config.isEnabled() {
			server.state = mcpStateWaiting
		}

		servers[name] = server
	}

	return servers
}

// Configs returns the configured servers, running or not.
func (manager *MCPManager) Configs() map[string]MCPServerConfig {
	manager.mutex.Lock()
	defer manager.mutex.Unlock()

	return manager.configs()
}

// configs is Configs for a caller that holds the mutex.
func (manager *MCPManager) configs() map[string]MCPServerConfig {
	configs := map[string]MCPServerConfig{}

	for name, server := range manager.servers {
		configs[name] = server.config
	}

	return configs
}

func (manager *MCPManager) IsConnected() bool {
	manager.mutex.Lock()
	defer manager.mutex.Unlock()

	return manager.isConnected
}

func (manager *MCPManager) SetTrusted(isTrusted bool) {
	manager.mutex.Lock()
	manager.isTrusted = isTrusted
	manager.mutex.Unlock()

	manager.emitStatus()
}

// Connect starts the configured servers, and from then on every change
// applies at once. Called again, it changes nothing.
func (manager *MCPManager) Connect() {
	manager.mutex.Lock()

	if manager.isConnected {
		manager.mutex.Unlock()
		return
	}

	manager.isConnected = true
	configs := manager.configs()

	// None of them ran, so there is nothing to stop.
	manager.servers = map[string]*mcpServer{}
	manager.mutex.Unlock()

	manager.Apply(configs)
}

// Disconnect stops every server and, as when Focus starts, waits for the
// user to connect again. It is for when the folder is no longer trusted, so
// the list of servers is no longer trusted either.
func (manager *MCPManager) Disconnect() {
	manager.stopAll(func() map[string]*mcpServer {
		manager.isConnected = false
		manager.isTrusted = false

		return waitingServers(manager.configs())
	})
}

// Close stops every server and waits until their programs have ended.
func (manager *MCPManager) Close() {
	manager.stopAll(func() map[string]*mcpServer { return map[string]*mcpServer{} })
}

// stopAll puts what replace returns, under the manager's lock, in place of
// the servers, then stops those and waits until their programs have ended.
func (manager *MCPManager) stopAll(replace func() map[string]*mcpServer) {
	manager.mutex.Lock()
	runningServers := slices.Collect(maps.Values(manager.servers))
	manager.servers = replace()
	manager.mutex.Unlock()

	manager.stopServers(runningServers)
	manager.emitStatus()
	waitForEnd(runningServers)
}

// stopServers stops the servers side by side, since each may take a while
// to end.
func (manager *MCPManager) stopServers(servers []*mcpServer) {
	var waitGroup sync.WaitGroup

	for _, server := range servers {
		waitGroup.Go(func() {
			manager.stopServer(server)
		})
	}

	waitGroup.Wait()
}

// waitForEnd waits until the servers' programs have ended, but no longer
// than ending them should take.
func waitForEnd(servers []*mcpServer) {
	deadline := time.After(2 * mcpStopTimeout)

	for _, server := range servers {
		select {
		case <-server.ended:
		case <-deadline:
			return
		}
	}
}

// stopServer ends a server that a new list leaves out, changes or
// restarts, or any server when Focus disconnects them all or stops. One
// that is still starting notices by itself, and ends.
func (manager *MCPManager) stopServer(server *mcpServer) {
	manager.mutex.Lock()
	connection := server.connection
	stop := server.stop
	manager.mutex.Unlock()

	// A connected server is first asked to end, as the protocol says.
	if connection != nil {
		connection.transport.close()
		server.setEnded()
	}

	if stop != nil {
		stop()
	}
}

// isCurrent reports whether the server is still the one configured under
// its name. The caller holds the mutex.
func (manager *MCPManager) isCurrent(server *mcpServer) bool {
	return manager.servers[server.name] == server
}

func (manager *MCPManager) start(server *mcpServer) {
	if server.previous != nil {
		<-server.previous.ended
		server.previous = nil
	}

	serverCtx, stop := context.WithCancel(manager.parentCtx)

	// Apply may change the config meanwhile, so the start works from a copy.
	manager.mutex.Lock()
	server.stop = stop
	isCurrent := manager.isCurrent(server)
	config := server.config
	manager.mutex.Unlock()

	if !isCurrent {
		stop()
		server.setEnded()

		return
	}

	connection, tools, err := manager.connect(serverCtx, server, config)

	manager.mutex.Lock()

	switch {
	case !manager.isCurrent(server):
		manager.mutex.Unlock()

		if connection != nil {
			connection.transport.close()
		}

		stop()
		server.setEnded()

		return

	case err != nil:
		server.state = mcpStateFailed
		server.problem = err.Error()

	// The program ended between learning its tools and now: serverEnded
	// has already said why, and the connection leads nowhere.
	case server.state == mcpStateFailed:
		err = errors.New(server.problem)

	default:
		server.state = mcpStateConnected
		server.connection = connection
		server.tools = tools
	}

	isRefreshDue := err == nil && server.toolsChanged
	server.toolsChanged = false
	manager.mutex.Unlock()

	if isRefreshDue {
		go manager.refreshTools(server)
	}

	// A failed start has already closed what it opened.
	if err != nil {
		stop()
		server.setEnded()
	}

	manager.emitStatus()
}

// connect starts the server, or reaches it, and learns its tools.
func (manager *MCPManager) connect(serverCtx context.Context, server *mcpServer, config MCPServerConfig) (*mcpConnection, []mcpTool, error) {
	connection := &mcpConnection{}

	onNotification := func(method string) {
		if method == "notifications/tools/list_changed" {
			go manager.refreshTools(server)
		}
	}

	if config.URL != "" {
		connection.transport = &httpTransport{
			address:        config.URL,
			headers:        config.Headers,
			client:         &http.Client{},
			onNotification: onNotification,
		}
	} else {
		transport, err := startStdioTransport(serverCtx, manager.serverProgram(config), onNotification, func(problem string) {
			manager.serverEnded(server, problem)
		})

		if err != nil {
			return nil, nil, err
		}

		connection.transport = transport
	}

	startCtx, cancelStart := context.WithTimeout(serverCtx, config.startTimeout())
	defer cancelStart()

	tools, err := initialize(startCtx, connection)

	if err != nil {
		connection.transport.close()

		if startCtx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("the server did not answer within %s", config.startTimeout())
		}

		return nil, nil, err
	}

	return connection, tools, nil
}

// serverProgram is a server's command, to run in the project directory
// with the environment it is configured with.
func (manager *MCPManager) serverProgram(config MCPServerConfig) tools.Program {
	program := tools.Program{Name: config.Command, Arguments: config.Args, Folder: manager.directory}

	for name, value := range config.Env {
		program.Environment = append(program.Environment, name+"="+os.ExpandEnv(value))
	}

	return program
}

func initialize(ctx context.Context, connection *mcpConnection) ([]mcpTool, error) {
	initializeParams := map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "focus", "version": "1.0"},
	}

	resultData, err := connection.call(ctx, "initialize", initializeParams)

	if err != nil {
		return nil, err
	}

	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}

	if err := json.Unmarshal(resultData, &result); err != nil {
		return nil, fmt.Errorf("the server's answer to initialize is not understood: %v", err)
	}

	if httpConnection, isHTTP := connection.transport.(*httpTransport); isHTTP {
		httpConnection.mutex.Lock()
		httpConnection.protocolVersion = result.ProtocolVersion
		httpConnection.mutex.Unlock()
	}

	if err := connection.notify(ctx, "notifications/initialized", nil); err != nil {
		return nil, err
	}

	return listTools(ctx, connection)
}

func listTools(ctx context.Context, connection *mcpConnection) ([]mcpTool, error) {
	var tools []mcpTool
	cursor := ""

	// The list may come in pages.
	for range 100 {
		params := map[string]any{}

		if cursor != "" {
			params["cursor"] = cursor
		}

		resultData, err := connection.call(ctx, "tools/list", params)

		if err != nil {
			return nil, fmt.Errorf("the server's tools could not be listed: %v", err)
		}

		var page struct {
			Tools      []mcpTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}

		if err := json.Unmarshal(resultData, &page); err != nil {
			return nil, fmt.Errorf("the server's list of tools is not understood: %v", err)
		}

		tools = append(tools, page.Tools...)
		cursor = page.NextCursor

		if cursor == "" {
			break
		}
	}

	return tools, nil
}

// refreshTools learns the tools again, after the server said they changed.
func (manager *MCPManager) refreshTools(server *mcpServer) {
	server.refreshMutex.Lock()
	defer server.refreshMutex.Unlock()

	manager.mutex.Lock()
	connection := server.connection
	config := server.config

	if connection == nil {
		server.toolsChanged = true
	}

	manager.mutex.Unlock()

	if connection == nil {
		return
	}

	listCtx, cancelList := context.WithTimeout(manager.parentCtx, config.startTimeout())
	defer cancelList()

	tools, err := listTools(listCtx, connection)

	if err != nil {
		return
	}

	manager.mutex.Lock()

	// The server may have ended while its tools were asked for.
	if manager.isCurrent(server) && server.connection == connection {
		server.tools = tools
	}

	manager.mutex.Unlock()
	manager.emitStatus()
}

// serverEnded marks a server whose program stopped on its own as failed.
func (manager *MCPManager) serverEnded(server *mcpServer, problem string) {
	server.setEnded()
	manager.mutex.Lock()

	if !manager.isCurrent(server) || server.state == mcpStateFailed {
		manager.mutex.Unlock()
		return
	}

	server.state = mcpStateFailed
	server.problem = problem
	server.connection = nil
	server.tools = nil
	manager.mutex.Unlock()

	manager.emitStatus()
}

// ------------------------------------------------------------- Tools

// exposedToolName is the name the model knows a server's tool by: the
// server's name, two underscores and the tool's name, in the characters
// tool names may have.
func exposedToolName(serverName, toolName string) string {
	safeToolName := strings.Map(func(character rune) rune {
		isLetter := character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z'
		isDigit := character >= '0' && character <= '9'

		if isLetter || isDigit || character == '_' || character == '-' {
			return character
		}

		return '_'
	}, toolName)

	return serverName + mcpToolSeparator + safeToolName
}

// offeredTools calls visit for every tool the model is offered, with the name
// the model knows it by: those of connected, enabled servers that are not
// turned off. Different tools can come out under the same name, as get.item
// and get_item do; the model could not tell them apart, so only the first is
// offered. The caller holds the mutex.
func (manager *MCPManager) offeredTools(visit func(server *mcpServer, tool mcpTool, exposedName string)) {
	serverNames := slices.Sorted(maps.Keys(manager.servers))
	takenNames := map[string]bool{}

	for _, name := range serverNames {
		server := manager.servers[name]

		if server.state != mcpStateConnected {
			continue
		}

		for _, tool := range server.tools {
			if slices.Contains(server.config.DisabledTools, tool.Name) {
				continue
			}

			exposedName := exposedToolName(server.name, tool.Name)

			if takenNames[exposedName] {
				continue
			}

			takenNames[exposedName] = true
			visit(server, tool, exposedName)
		}
	}
}

// findTool returns the server and tool a name the model used stands for.
func (manager *MCPManager) findTool(exposedName string) (*mcpServer, mcpTool, bool) {
	if manager == nil {
		return nil, mcpTool{}, false
	}

	manager.mutex.Lock()
	defer manager.mutex.Unlock()

	return manager.lookUpTool(exposedName)
}

// lookUpTool is findTool for a caller that holds the mutex.
func (manager *MCPManager) lookUpTool(exposedName string) (*mcpServer, mcpTool, bool) {
	var foundServer *mcpServer
	var foundTool mcpTool

	manager.offeredTools(func(server *mcpServer, tool mcpTool, offeredName string) {
		if offeredName == exposedName {
			foundServer, foundTool = server, tool
		}
	})

	return foundServer, foundTool, foundServer != nil
}

// Schemas describes the offered tools in the form the model server takes.
func (manager *MCPManager) Schemas() []json.RawMessage {
	if manager == nil {
		return nil
	}

	manager.mutex.Lock()
	defer manager.mutex.Unlock()

	var schemas []json.RawMessage

	manager.offeredTools(func(server *mcpServer, tool mcpTool, exposedName string) {
		parameters := tool.InputSchema

		if len(parameters) == 0 || string(parameters) == "null" {
			parameters = json.RawMessage(`{"type":"object","properties":{}}`)
		}

		schema := map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        exposedName,
				"description": tool.Description,
				"parameters":  parameters,
			},
		}

		if data, err := json.Marshal(schema); err == nil {
			schemas = append(schemas, data)
		}
	})

	return schemas
}

// NeedsApproval reports whether a call must be approved by the user. A name
// no server offers needs it too: a server could offer it by the time the
// call runs. Without servers nothing can appear, and the call only fails.
func (manager *MCPManager) NeedsApproval(exposedName string) bool {
	if manager == nil {
		return false
	}

	manager.mutex.Lock()
	defer manager.mutex.Unlock()

	server, _, found := manager.lookUpTool(exposedName)

	return !found || server.config.asksApproval()
}

// Call runs a server's tool. A result the server marks as an error is
// returned as one.
func (manager *MCPManager) Call(ctx context.Context, exposedName string, rawArguments json.RawMessage) (string, error) {
	// The server can stop at any moment, so what is called is settled at
	// once.
	manager.mutex.Lock()
	server, tool, found := manager.lookUpTool(exposedName)
	var connection *mcpConnection
	var config MCPServerConfig

	if found {
		connection = server.connection
		config = server.config
	}

	manager.mutex.Unlock()

	if !found {
		return "", fmt.Errorf("the tool %s is no longer offered.", exposedName)
	}

	if connection == nil {
		return "", fmt.Errorf("the MCP server %s stopped; do without its tools until the user starts it again.", server.name)
	}

	if len(bytes.TrimSpace(rawArguments)) == 0 {
		rawArguments = json.RawMessage(`{}`)
	}

	if !json.Valid(rawArguments) {
		return "", errors.New("the arguments are not valid JSON. Call the tool again with the documented parameters.")
	}

	callTimeout := config.callTimeout()
	callCtx, cancelCall := context.WithTimeout(ctx, callTimeout)
	defer cancelCall()

	resultData, err := connection.call(callCtx, "tools/call", map[string]any{"name": tool.Name, "arguments": rawArguments})

	// A result that came just as the call was stopped or timed out is
	// still the result.
	switch {
	case err == nil:

	case ctx.Err() != nil:
		return stoppedResult, nil

	case callCtx.Err() != nil:
		return "", fmt.Errorf("no result from %s after %s.", exposedName, callTimeout)

	default:
		return "", fmt.Errorf("the MCP server %s: %v", server.name, err)
	}

	return formatToolResult(resultData)
}

// formatToolResult turns a tool's result into text for the model. Text is
// kept; images and other binary content are only mentioned.
func formatToolResult(resultData json.RawMessage) (string, error) {
	var result struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			MimeType string `json:"mimeType"`
			URI      string `json:"uri"`
			Resource *struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"resource"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}

	if err := json.Unmarshal(resultData, &result); err != nil {
		return "", fmt.Errorf("the server's result is not understood: %v", err)
	}

	var parts []string

	for _, item := range result.Content {
		switch {
		case item.Type == "text":
			parts = append(parts, item.Text)

		case item.Type == "resource" && item.Resource != nil && item.Resource.Text != "":
			parts = append(parts, fmt.Sprintf("[%s]\n%s", item.Resource.URI, item.Resource.Text))

		case item.Type == "resource_link":
			parts = append(parts, fmt.Sprintf("[resource: %s]", item.URI))

		default:
			parts = append(parts, fmt.Sprintf("[%s omitted: %s]", item.Type, item.MimeType))
		}
	}

	if len(parts) == 0 && len(result.StructuredContent) > 0 {
		parts = append(parts, string(result.StructuredContent))
	}

	text := strings.Join(parts, "\n")

	if result.IsError && strings.TrimSpace(text) == "" {
		return "", errors.New("the tool failed without saying why. Try other arguments, or do without it.")
	}

	if result.IsError {
		return "", errors.New(text)
	}

	if text == "" {
		text = "[no output]"
	}

	return text, nil
}

// ------------------------------------------------------------- Status

func (manager *MCPManager) Status() []MCPServerStatus {
	if manager == nil {
		return nil
	}

	manager.mutex.Lock()
	defer manager.mutex.Unlock()

	statuses := []MCPServerStatus{}

	for _, server := range manager.servers {
		status := MCPServerStatus{Name: server.name, Config: server.config, State: server.state, Problem: server.problem}

		for _, tool := range server.tools {
			isEnabled := !slices.Contains(server.config.DisabledTools, tool.Name)
			status.Tools = append(status.Tools, MCPToolStatus{Name: tool.Name, Description: tool.Description, Enabled: isEnabled})
		}

		statuses = append(statuses, status)
	}

	slices.SortFunc(statuses, func(first, second MCPServerStatus) int {
		return strings.Compare(first.Name, second.Name)
	})

	return statuses
}

func (manager *MCPManager) StatusEvent() Event {
	event := Event{Type: "mcp", MCP: manager.Status()}

	if manager != nil {
		manager.mutex.Lock()
		event.MCPTrusted = manager.isTrusted
		manager.mutex.Unlock()
	}

	return event
}

func (manager *MCPManager) emitStatus() {
	if manager.emit != nil {
		manager.emit(manager.StatusEvent())
	}
}
