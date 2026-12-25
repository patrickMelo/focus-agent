package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	tools "github.com/patrickMelo/focus-tools/package"
)

const (
	focusDirectoryName = ".focus"
	archiveDirectory   = "archive"

	// Each profile keeps its session in .focus/<name>.jsonl, and its
	// archived copies in .focus/archive/<name>-<time>.jsonl. Build's name
	// is the one the session had before there were profiles.
	buildSessionName    = "session"
	researchSessionName = "research"
	interruptedResult   = "Interrupted: Focus was closed before this call finished."
)

// Record is one line of the session file. It is a message plus what the page
// shows but the model never gets back: the reasoning and the usage numbers.
// A record with role "error" is an error shown in the transcript, and one
// with role "continue" marks a Continue that needed no message to the model.
//
// A record with role "compaction" changes what the model is sent from the
// records before it, which themselves stay in the file: tool results at
// positions before PruneBefore are pruned and, when Content holds a summary,
// it replaces the records at positions before KeepFrom. Positions count the
// records from zero. Usage holds the estimated token count afterwards.
type Record struct {
	Message
	Reasoning   string `json:"reasoning,omitempty"`
	Usage       *Usage `json:"usage,omitempty"`
	ContextSize int    `json:"context_size,omitempty"`
	PruneBefore int    `json:"prune_before,omitempty"`
	KeepFrom    int    `json:"keep_from,omitempty"`

	// When the record was written, in Unix milliseconds, and for a reply,
	// how long the model reasoned before it: a reloaded page shows the same
	// durations as the live one did.
	Time       int64 `json:"time,omitempty"`
	ThinkingMs int64 `json:"thinking_ms,omitempty"`

	// How long Focus worked since the record before it, in milliseconds:
	// the model and the tools, without the time an approval waited for the
	// user. The session's working time is the sum.
	WorkMs int64 `json:"work_ms,omitempty"`

	// What a compaction's summary cost the model server, for the stats.
	SummaryUsage *Usage `json:"summary_usage,omitempty"`

	// A user message Focus wrote itself when the user asked to continue a
	// turn that was cut off; the page shows it as a note, not a message.
	Resumed bool `json:"resumed,omitempty"`

	// The profile a user message came from by a switch, which the page
	// shows as a card rather than as the user's own message.
	Handoff string `json:"handoff,omitempty"`

	// The subagent call this record belongs to. Such a record is part of
	// the subagent's own conversation: the page shows it inside the call's
	// card, and the main model never sees it.
	Parent string `json:"parent,omitempty"`

	// What the page shows of a built-in command's result, which the text
	// the model was sent is only a part of.
	Display *tools.Display `json:"display,omitempty"`
}

// historyMessage is the record's message as the model gets it again, with
// the reasoning before it.
func (record Record) historyMessage() Message {
	message := record.Message
	message.Thinking = record.Reasoning

	return message
}

// belongsInHistory reports whether the record is a message the model should
// see again. Errors, compaction and Continue markers, a subagent's own
// records, and a reply stopped before it produced any answer are not.
func (record Record) belongsInHistory() bool {
	if record.Role == "error" || record.Role == "compaction" || record.Role == "continue" || record.Parent != "" {
		return false
	}

	if record.Role == "assistant" && record.Content == "" && len(record.ToolCalls) == 0 {
		return false
	}

	return true
}

var errNoSuchMessage = errors.New("there is no such message in the session")

// Session is one profile's conversation on disk: one record per line,
// appended as it happens. Only a rewind ever shortens it.
type Session struct {
	path string
	name string // the file's name without .jsonl, which its archived copies start with
	file *os.File
}

// focusLinkError refuses a path in .focus that goes through a symbolic
// link, the last part included. A cloned repository can commit one, as
// .gitignore leaves out folders and files of those names but not links, and
// Focus then would read, write or delete where it leads: Wipe would empty
// the folder a linked images folder points to.
func focusLinkError(path string) error {
	if link := linkInPath("", path, true); link != "" {
		return fmt.Errorf("%s is a symbolic link, which Focus does not follow in .focus; make it a plain folder or file", link)
	}

	return nil
}

// OpenNamedSession loads the session of the given name stored in the
// project directory, creating the .focus directory when needed, and
// returns it ready for appending.
func OpenNamedSession(projectDirectory, name string) (*Session, []Record, error) {
	focusDirectory := filepath.Join(projectDirectory, focusDirectoryName)

	if err := os.MkdirAll(focusDirectory, 0o755); err != nil {
		return nil, nil, fmt.Errorf("create %s: %w", focusDirectory, err)
	}

	sessionPath := filepath.Join(focusDirectory, name+".jsonl")

	if err := focusLinkError(sessionPath); err != nil {
		return nil, nil, err
	}

	// A pipe or device would hang the start, or never end.
	if info, err := os.Lstat(sessionPath); err == nil && !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file; move it away", sessionPath)
	}

	data, err := os.ReadFile(sessionPath)

	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("read %s: %w", sessionPath, err)
	}

	// A crash can leave a half-written last line. Drop it, so the next
	// record starts on a line of its own.
	if completeLength := bytes.LastIndexByte(data, '\n') + 1; completeLength < len(data) {
		data = data[:completeLength]

		if err := os.Truncate(sessionPath, int64(completeLength)); err != nil {
			return nil, nil, fmt.Errorf("repair %s: %w", sessionPath, err)
		}
	}

	records, err := parseRecords(data)

	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", sessionPath, err)
	}

	file, err := os.OpenFile(sessionPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)

	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", sessionPath, err)
	}

	session := &Session{path: sessionPath, name: name, file: file}

	// A crash can also happen while a tool runs. The model's reply is only
	// valid with one result per call, so the missing ones are filled in.
	// A subagent's own calls are repaired too, so that the page does not
	// show them running forever; the model never sees them either way.
	for _, call := range unansweredCalls(records) {
		repair := Record{Message: Message{Role: "tool", ToolCallID: call.ID, Content: interruptedResult}, Parent: call.parent}

		if err := session.Append(repair); err != nil {
			session.Close()
			return nil, nil, err
		}

		records = append(records, repair)
	}

	return session, records, nil
}

// Close lets go of the file; the session is not used after it.
func (session *Session) Close() {
	if session != nil && session.file != nil {
		session.file.Close()
	}
}

func (session *Session) Append(record Record) error {
	line, err := json.Marshal(record)

	if err != nil {
		return fmt.Errorf("encode session record: %w", err)
	}

	fileInfo, err := session.file.Stat()

	if err != nil {
		return fmt.Errorf("inspect session: %w", err)
	}

	// A write that fails part way, on a full disk, leaves half a line, and
	// the next record would be glued to it in the middle of the file.
	if _, err := session.file.Write(append(line, '\n')); err != nil {
		session.file.Truncate(fileInfo.Size())

		return fmt.Errorf("write session: %w", err)
	}

	return nil
}

// Reset starts an empty session. The old one is not deleted: it moves to
// .focus/archive, named after the moment it was archived.
func (session *Session) Reset() error {
	fileInfo, err := session.file.Stat()

	if err != nil {
		return fmt.Errorf("inspect session: %w", err)
	}

	if fileInfo.Size() == 0 {
		return nil
	}

	archivePath, err := session.newArchivePath("")

	if err != nil {
		return err
	}

	if err := os.Rename(session.path, archivePath); err != nil {
		return fmt.Errorf("archive session: %w", err)
	}

	newFile, err := os.OpenFile(session.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)

	// The open file is now the archived one. It goes back in place, or, if
	// that fails too, is let go of, so that later records fail loudly
	// rather than land in the archive.
	if err != nil {
		if os.Rename(archivePath, session.path) != nil {
			session.file.Close()
			session.file = nil
		}

		return fmt.Errorf("open %s: %w", session.path, err)
	}

	session.file.Close()
	session.file = newFile

	return nil
}

// Rewind removes the user message with the given number, counting the user's
// messages from zero, and everything after it. It returns the records that
// are left. The session as it was is first copied to .focus/archive.
func (session *Session) Rewind(userMessageNumber int) ([]Record, error) {
	data, err := os.ReadFile(session.path)

	if err != nil {
		return nil, fmt.Errorf("read %s: %w", session.path, err)
	}

	records, err := parseRecords(data)

	if err != nil {
		return nil, fmt.Errorf("%s: %w", session.path, err)
	}

	keptRecords := -1
	userMessagesSeen := 0

	for position, record := range records {
		// The page counts only the messages the user wrote.
		if record.Role != "user" || record.Resumed || record.Handoff != "" || record.Parent != "" {
			continue
		}

		if userMessagesSeen == userMessageNumber {
			keptRecords = position
			break
		}

		userMessagesSeen++
	}

	if keptRecords < 0 {
		return nil, errNoSuchMessage
	}

	// Every record is one line, so the lines to keep are counted off from
	// the start of the file.
	keptLength := 0

	for countedRecords := 0; countedRecords < keptRecords; {
		lineLength := bytes.IndexByte(data[keptLength:], '\n') + 1

		if len(bytes.TrimSpace(data[keptLength:keptLength+lineLength])) > 0 {
			countedRecords++
		}

		keptLength += lineLength
	}

	// The copy's name says it was a rewind, as the same conversation goes
	// on in the session.
	archivePath, err := session.newArchivePath("-rewind")

	if err != nil {
		return nil, err
	}

	if err := os.WriteFile(archivePath, data, 0o644); err != nil {
		return nil, fmt.Errorf("archive session: %w", err)
	}

	if err := os.Truncate(session.path, int64(keptLength)); err != nil {
		return nil, fmt.Errorf("shorten %s: %w", session.path, err)
	}

	return records[:keptRecords], nil
}

// archivedSessions are the paths of this session's archived copies.
func (session *Session) archivedSessions() ([]string, error) {
	if err := focusLinkError(filepath.Join(filepath.Dir(session.path), archiveDirectory)); err != nil {
		return nil, err
	}

	return filepath.Glob(filepath.Join(filepath.Dir(session.path), archiveDirectory, session.name+"-*.jsonl"))
}

// HasArchive tells whether there is an archived session to wipe.
func (session *Session) HasArchive() bool {
	archivedSessions, err := session.archivedSessions()

	return err == nil && len(archivedSessions) > 0
}

// WipeArchive deletes this session's archived copies for good, with the
// images no session left shows, and returns how many it deleted. The
// current session stays as it is, as do the other profile's sessions and
// the images they show.
func (session *Session) WipeArchive() (int, error) {
	focusDirectory := filepath.Dir(session.path)
	archivedSessions, err := session.archivedSessions()

	if err != nil {
		return 0, fmt.Errorf("find archived sessions: %w", err)
	}

	for deletedCount, archivedSession := range archivedSessions {
		if err := os.Remove(archivedSession); err != nil {
			return deletedCount, fmt.Errorf("delete archived session: %w", err)
		}
	}

	if err := focusLinkError(filepath.Join(focusDirectory, imagesDirectory)); err != nil {
		return len(archivedSessions), err
	}

	imageEntries, err := os.ReadDir(filepath.Join(focusDirectory, imagesDirectory))

	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return len(archivedSessions), fmt.Errorf("read images: %w", err)
	}

	keptImages, err := imagesInSessions(focusDirectory)

	if err != nil {
		return len(archivedSessions), err
	}

	for _, imageEntry := range imageEntries {
		if keptImages[imageEntry.Name()] {
			continue
		}

		if err := os.RemoveAll(filepath.Join(focusDirectory, imagesDirectory, imageEntry.Name())); err != nil {
			return len(archivedSessions), fmt.Errorf("delete image: %w", err)
		}
	}

	return len(archivedSessions), nil
}

// newArchivePath returns where to keep a copy of the session, named after
// the present moment and ending with the suffix.
func (session *Session) newArchivePath(suffix string) (string, error) {
	return newArchivePath(filepath.Dir(filepath.Dir(session.path)), session.name+"-", suffix+".jsonl")
}

// imagesInSessions names the images that a session file in .focus or its
// archive still shows. A file that cannot be read stops the wipe, as what
// it shows is not known.
func imagesInSessions(focusDirectory string) (map[string]bool, error) {
	current, _ := filepath.Glob(filepath.Join(focusDirectory, "*.jsonl"))
	archived, _ := filepath.Glob(filepath.Join(focusDirectory, archiveDirectory, "*.jsonl"))
	images := map[string]bool{}

	for _, sessionPath := range append(current, archived...) {
		if err := focusLinkError(sessionPath); err != nil {
			return nil, err
		}

		data, err := os.ReadFile(sessionPath)

		if err != nil {
			return nil, fmt.Errorf("read %s: %w", sessionPath, err)
		}

		records, err := parseRecords(data)

		if err != nil {
			return nil, fmt.Errorf("%s: %w", sessionPath, err)
		}

		for _, record := range records {
			for _, image := range record.Images {
				images[image.Name] = true
			}
		}
	}

	return images, nil
}

// newArchivePath returns a path in the project's .focus/archive, named with
// the prefix, the present moment and the suffix, and makes sure the folder
// exists. Sessions and removed skills are kept there.
func newArchivePath(projectDirectory, prefix, suffix string) (string, error) {
	archivePath := filepath.Join(projectDirectory, focusDirectoryName, archiveDirectory)

	if err := focusLinkError(archivePath); err != nil {
		return "", err
	}

	if err := os.MkdirAll(archivePath, 0o755); err != nil {
		return "", fmt.Errorf("create %s: %w", archivePath, err)
	}

	return filepath.Join(archivePath, prefix+time.Now().Format("20060102-150405.000")+suffix), nil
}

func parseRecords(data []byte) ([]Record, error) {
	var records []Record

	for lineNumber, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}

		var record Record

		if err := json.Unmarshal(line, &record); err != nil {
			return nil, fmt.Errorf("line %d is not a valid session record: %w", lineNumber+1, err)
		}

		records = append(records, record)
	}

	return records, nil
}

type unansweredCall struct {
	ToolCall
	parent string
}

// unansweredCalls returns the calls of each conversation's last reply that
// have no result yet: each subagent's, by its parent, and then the main
// one's, as a subagent's calls are answered before the call that started
// it.
func unansweredCalls(records []Record) []unansweredCall {
	unansweredByParent := map[string][]ToolCall{}
	var parents []string

	for _, record := range records {
		switch record.Role {
		case "assistant":
			if _, isKnown := unansweredByParent[record.Parent]; !isKnown && record.Parent != "" {
				parents = append(parents, record.Parent)
			}

			unansweredByParent[record.Parent] = slices.Clone(record.ToolCalls)

		case "tool":
			unansweredByParent[record.Parent] = slices.DeleteFunc(unansweredByParent[record.Parent], func(call ToolCall) bool {
				return call.ID == record.ToolCallID
			})
		}
	}

	var unanswered []unansweredCall

	for _, parent := range append(parents, "") {
		for _, call := range unansweredByParent[parent] {
			unanswered = append(unanswered, unansweredCall{ToolCall: call, parent: parent})
		}
	}

	return unanswered
}

// eventsFromRecords rebuilds the events a page needs to show a stored
// session exactly as it looked while it was live.
func eventsFromRecords(records []Record) []Event {
	var events []Event

	for position, record := range records {
		// Of a subagent's conversation, the page shows only the tool calls;
		// its brief is in the call, and its answer is the call's result.
		if record.Parent != "" {
			switch record.Role {
			case "assistant":
				for _, call := range record.ToolCalls {
					events = append(events, Event{Type: "tool_call", ID: call.ID, Tool: call.Name, Args: call.Arguments, Parent: record.Parent, Call: callView(call)})
				}

			case "tool":
				events = append(events, Event{Type: "tool_result", ID: record.ToolCallID, Text: record.Content, Parent: record.Parent, Images: record.Images, Display: record.Display})
			}

			continue
		}

		switch record.Role {
		case "user":
			if record.Resumed {
				events = append(events, Event{Type: "continue", Time: record.Time})
			} else if record.Handoff != "" {
				events = append(events, Event{Type: "handoff", Text: record.Content, Profile: record.Handoff, Time: record.Time})
			} else {
				events = append(events, Event{Type: "user", Text: record.Content, Images: record.Images, Time: record.Time})
			}

		case "assistant":
			if record.Reasoning != "" {
				events = append(events, Event{Type: "reasoning", Text: record.Reasoning, Time: record.Time, Duration: record.ThinkingMs})
			}

			if record.Content != "" {
				events = append(events, Event{Type: "text", Text: record.Content, Time: record.Time})
			}

			if record.Usage != nil {
				events = append(events, Event{Type: "usage", Usage: record.Usage, ContextSize: record.ContextSize, Time: record.Time})
			}

			for _, call := range record.ToolCalls {
				events = append(events, Event{Type: "tool_call", ID: call.ID, Tool: call.Name, Args: call.Arguments, Time: record.Time, Call: callView(call)})
			}

		case "tool":
			events = append(events, Event{Type: "tool_result", ID: record.ToolCallID, Text: record.Content, Images: record.Images, Time: record.Time, Display: record.Display})

		case "continue":
			events = append(events, Event{Type: "continue", Time: record.Time})

		case "error":
			events = append(events, Event{Type: "error", Text: record.Content, Time: record.Time})

		case "compaction":
			if record.Content != "" {
				events = append(events, Event{Type: "summary", Text: record.Content})
			}

			keepsTurn := record.Content != "" && record.KeepFrom < position
			events = append(events, Event{Type: "compaction", Usage: record.Usage, ContextSize: record.ContextSize, KeepsTurn: keepsTurn})
		}
	}

	if len(events) > 0 {
		events = append(events, Event{Type: "done"})
	}

	return events
}
