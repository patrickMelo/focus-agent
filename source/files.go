package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

// The file tools do what the model would otherwise ask the shell for, so
// that looking around takes no approval and changing files takes one that
// says exactly what changes.

const (
	maxListDepth      = 3
	maxSearchMatches  = 100
	maxSearchFileSize = 1 << 20
	maxMatchLineBytes = 200
	deletedDirectory  = "deleted" // in .focus/archive
)

// maxReadFileBytes caps a file focus__read loads, which it does whole: far
// more than a model reads, and far less than could run Focus out of memory.
const maxReadFileBytes = 32 << 20

// Folders whose content is never what the model looks for, and only fills
// a listing or a search: version control, installed dependencies, and
// Focus's own, whose session would match every search with the search
// call itself.
var skippedFolderNames = []string{".git", "node_modules", ".venv", "__pycache__", focusDirectoryName}

var fileReadTool = Tool{
	Summary:  "Reads a file.",
	Approval: "Asks first outside the project.",
	Name:     "focus__read",
	Run:      runRead,
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__read",
		"description":"Read a text file as numbered lines, or look at a PNG, JPEG or GIF image.",
		"parameters":{"type":"object","properties":{
			"path":{"type":"string","description":"For example: source/main.go"},
			"offset":{"type":"integer","description":"First line, from 1"},
			"limit":{"type":"integer","description":"Most lines to return"}
		},"required":["path"]}}}`),
}

var fileEditTool = Tool{
	Summary:       "Replaces text in a file.",
	Approval:      "Asks first.",
	Name:          "focus__edit",
	NeedsApproval: true,
	Run:           runEdit,
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__edit",
		"description":"Replace text in a file you have read. old_string must appear exactly once: include enough lines to make it unique, without line numbers.",
		"parameters":{"type":"object","properties":{
			"path":{"type":"string"},
			"old_string":{"type":"string","description":"Exact text from the file"},
			"new_string":{"type":"string"}
		},"required":["path","old_string","new_string"]}}}`),
}

var fileWriteTool = Tool{
	Summary:       "Writes a whole file.",
	Approval:      "Asks first.",
	Name:          "focus__write",
	NeedsApproval: true,
	Run:           runWrite,
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__write",
		"description":"Create a file, with any missing directories, or replace all of one. To change part of a file, use focus__edit.",
		"parameters":{"type":"object","properties":{
			"path":{"type":"string"},
			"content":{"type":"string","description":"The whole content"}
		},"required":["path","content"]}}}`),
}

var fileListTool = Tool{
	Summary:  "Lists a directory, with file sizes.",
	Approval: "Asks first outside the project.",
	Name:     "focus__list",
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__list",
		"description":"List a directory: folders end with /, files show their size. Use it instead of ls or find.",
		"parameters":{"type":"object","properties":{
			"path":{"type":"string","description":"Default: the project root"},
			"depth":{"type":"integer","description":"Levels, 1 to 3. Default: 1"}
		}}}}`),
	Run: runList,
}

var fileSearchTool = Tool{
	Summary:  "Searches files for a regular expression.",
	Approval: "Asks first outside the project.",
	Name:     "focus__search",
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__search",
		"description":"Search files for a regular expression, as path:line: text. Use it instead of rg or grep. Start the pattern with (?i) to ignore case.",
		"parameters":{"type":"object","properties":{
			"pattern":{"type":"string","description":"For example: func \\w+Config"},
			"path":{"type":"string","description":"A directory or file. Default: the project root"},
			"glob":{"type":"string","description":"File names, for example: *.go"}
		},"required":["pattern"]}}}`),
	Run: runSearchFiles,
}

var fileMoveTool = Tool{
	Summary:       "Moves or renames a file or directory in the project.",
	Approval:      "Asks first.",
	Name:          "focus__move",
	NeedsApproval: true,
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__move",
		"description":"Move or rename a file or directory, creating missing directories. It never replaces one.",
		"parameters":{"type":"object","properties":{
			"from":{"type":"string","description":"For example: notes.md"},
			"to":{"type":"string","description":"For example: docs/notes.md"}
		},"required":["from","to"]}}}`),
	Run: runMove,
}

var fileDeleteTool = Tool{
	Summary:       "Deletes a file or directory, keeping a copy in .focus/archive/deleted.",
	Approval:      "Asks first.",
	Name:          "focus__delete",
	NeedsApproval: true,
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__delete",
		"description":"Delete a file or directory. A copy is kept in .focus/archive/deleted.",
		"parameters":{"type":"object","properties":{
			"path":{"type":"string","description":"For example: old_notes.md"}
		},"required":["path"]}}}`),
	Run: runDelete,
}

func runList(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error) {
	var arguments struct {
		Path  string `json:"path"`
		Depth int    `json:"depth"`
	}

	if err := decodeArguments(rawArguments, &arguments); err != nil {
		return "", err
	}

	if arguments.Path == "" {
		arguments.Path = "."
	}

	depth := min(max(arguments.Depth, 1), maxListDepth)
	root, err := resolveLookingPath(directory, arguments.Path)

	if err != nil {
		return "", err
	}

	if info, err := os.Stat(root); err != nil {
		return "", statError(directory, arguments.Path, err, "List its parent directory to see what is there.")
	} else if !info.IsDir() {
		return "", fmt.Errorf("%s is a file, not a directory. Read it with focus__read.", arguments.Path)
	}

	var output strings.Builder
	isCut := false

	var listLevel func(folder string, level int) error

	listLevel = func(folder string, level int) error {
		if err := ctx.Err(); err != nil {
			return err
		}

		entries, err := os.ReadDir(folder)

		// A folder below the one asked for that cannot be read is noted,
		// not allowed to lose the whole list.
		if err != nil && level > 0 {
			output.WriteString(strings.Repeat("  ", level) + "(cannot be read)\n")
			return nil
		}

		if err != nil {
			return fmt.Errorf("%s cannot be read (%v). List another directory.", displayPath(directory, folder), err)
		}

		// Folders first, where the model looks for structure. ReadDir has
		// already sorted by name, which the stable sort keeps.
		sort.SliceStable(entries, func(first, second int) bool {
			return entries[first].IsDir() && !entries[second].IsDir()
		})

		for _, entry := range entries {
			if output.Len() > outputLimit() {
				isCut = true
				return nil
			}

			indent := strings.Repeat("  ", level)

			// .focus is left out, not shown and refused when listed.
			if entry.IsDir() && isClosedToTools(directory, filepath.Join(folder, entry.Name())) {
				continue
			}

			if entry.IsDir() {
				output.WriteString(indent + entry.Name() + "/\n")

				if level+1 < depth && !slices.Contains(skippedFolderNames, entry.Name()) {
					if err := listLevel(filepath.Join(folder, entry.Name()), level+1); err != nil {
						return err
					}
				}

				continue
			}

			size := ""

			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
				size = "  " + formatSize(info.Size())
			} else if entry.Type()&fs.ModeSymlink != 0 {
				target, _ := os.Readlink(filepath.Join(folder, entry.Name()))
				size = "  (link to " + target + ", not followed)"
			}

			output.WriteString(indent + entry.Name() + size + "\n")
		}

		return nil
	}

	if err := listLevel(root, 0); err != nil {
		return "", err
	}

	if output.Len() == 0 {
		return "(empty directory)", nil
	}

	if isCut {
		output.WriteString("[the list was cut off; list a subdirectory, or with a smaller depth]\n")
	}

	return output.String(), nil
}

func formatSize(size int64) string {
	switch {
	case size < 1024:
		return fmt.Sprintf("%d B", size)
	case size < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(size)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(size)/1024/1024)
	}
}

func runSearchFiles(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error) {
	var arguments struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Glob    string `json:"glob"`
	}

	if err := decodeArguments(rawArguments, &arguments); err != nil {
		return "", err
	}

	if arguments.Pattern == "" {
		return "", errors.New("pattern is required, for example: func main")
	}

	if arguments.Path == "" {
		arguments.Path = "."
	}

	pattern, err := regexp.Compile(arguments.Pattern)

	if err != nil {
		return "", fmt.Errorf("the pattern is not a valid regular expression (%v). Escape characters such as ( [ * with a backslash to match them as text.", err)
	}

	if arguments.Glob != "" {
		if _, err := filepath.Match(arguments.Glob, ""); err != nil {
			return "", fmt.Errorf("the glob %q is not valid; use one such as *.go", arguments.Glob)
		}

		// The glob is matched against file names, so one with a folder in
		// it would match nothing and the answer would read as no matches.
		if strings.Contains(arguments.Glob, "/") {
			return "", fmt.Errorf("the glob %q has a folder in it, but the glob matches file names only, such as *.go. Put the folder in path.", arguments.Glob)
		}
	}

	root, err := resolveLookingPath(directory, arguments.Path)

	if err != nil {
		return "", err
	}

	if _, err := os.Stat(root); err != nil {
		return "", statError(directory, arguments.Path, err, "Use focus__list to see what is there.")
	}

	var output strings.Builder
	matchCount := 0
	errTooMany := errors.New("too many matches")

	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}

		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}

		if entry.IsDir() {
			if path != root && slices.Contains(skippedFolderNames, entry.Name()) {
				return filepath.SkipDir
			}

			return nil
		}

		if !entry.Type().IsRegular() {
			return nil
		}

		if arguments.Glob != "" {
			if matched, _ := filepath.Match(arguments.Glob, entry.Name()); !matched {
				return nil
			}
		}

		if info, err := entry.Info(); err != nil || info.Size() > maxSearchFileSize {
			return nil
		}

		data, err := os.ReadFile(path)

		// A NUL byte near the start means a binary file, whose "lines"
		// would only fill the result.
		if err != nil || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			return nil
		}

		shownPath := displayPath(directory, path)
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(make([]byte, 64*1024), maxSearchFileSize)
		lineNumber := 0

		for scanner.Scan() {
			lineNumber++
			line := scanner.Text()

			if !pattern.MatchString(line) {
				continue
			}

			if matchCount == maxSearchMatches || output.Len() > outputLimit() {
				return errTooMany
			}

			matchCount++

			if len(line) > maxMatchLineBytes {
				line = line[:maxMatchLineBytes] + "…"
			}

			fmt.Fprintf(&output, "%s:%d: %s\n", shownPath, lineNumber, strings.TrimSpace(line))
		}

		return nil
	})

	if errors.Is(walkErr, errTooMany) {
		fmt.Fprintf(&output, "[stopped after %d matches; narrow the pattern, the path or the glob]\n", matchCount)
	} else if walkErr != nil {
		return "", walkErr
	}

	if matchCount == 0 {
		return "No matches.", nil
	}

	return output.String(), nil
}

// displayPath writes a path in the project relative to it, as the model
// gives paths; one outside it stays absolute.
func displayPath(directory, path string) string {
	if !isInside(path, directory) {
		return path
	}

	relative, _ := filepath.Rel(directory, path)

	return relative
}

func runMove(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error) {
	var arguments struct {
		From string `json:"from"`
		To   string `json:"to"`
	}

	if err := decodeArguments(rawArguments, &arguments); err != nil {
		return "", err
	}

	from, err := resolveEntryPath(directory, arguments.From)

	if err != nil {
		return "", err
	}

	to, err := resolveEntryPath(directory, arguments.To)

	if err != nil {
		return "", err
	}

	if _, err := os.Lstat(from); err != nil {
		return "", statError(directory, arguments.From, err, "Use focus__list to see what is there.")
	}

	// Rename would refuse, but only after MkdirAll had left the new
	// folders inside behind.
	if isInside(to, from) {
		return "", fmt.Errorf("%s cannot be moved into itself. Choose a place outside it.", arguments.From)
	}

	if _, err := os.Lstat(to); err == nil {
		return "", fmt.Errorf("%s already exists. Delete it first, or choose another name.", arguments.To)
	}

	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return "", fmt.Errorf("the directory for %s could not be made (%v). Choose another place.", arguments.To, err)
	}

	if err := os.Rename(from, to); err != nil {
		return "", fmt.Errorf("%s could not be moved (%v). If the two places are on different disks, use focus__shell instead.", arguments.From, err)
	}

	return fmt.Sprintf("Moved %s to %s.", arguments.From, arguments.To), nil
}

// runDelete moves what it deletes into .focus/archive/deleted, under the
// time of the deletion and its path in the project, so nothing the model
// deletes is lost.
func runDelete(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error) {
	var arguments struct {
		Path string `json:"path"`
	}

	if err := decodeArguments(rawArguments, &arguments); err != nil {
		return "", err
	}

	path, err := resolveEntryPath(directory, arguments.Path)

	if err != nil {
		return "", err
	}

	if _, err := os.Lstat(path); err != nil {
		return "", statError(directory, arguments.Path, err, "Use focus__list to see what is there.")
	}

	// The copy must stay inside the archive, whatever the path resolved to.
	relative, err := filepath.Rel(directory, path)

	if err != nil || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("%s is not inside the project, so it cannot be deleted.", arguments.Path)
	}

	stamp := time.Now().Format("2006-01-02T15-04-05.000")
	archived := filepath.Join(directory, focusDirectoryName, archiveDirectory, deletedDirectory, stamp, relative)

	if err := os.MkdirAll(filepath.Dir(archived), 0o755); err != nil {
		return "", fmt.Errorf("the archive for %s could not be made (%v). Tell the user.", arguments.Path, err)
	}

	// .focus may be committed with the code; what the model deleted, a
	// .env among it, must not be committed along with it.
	ignoreFile := filepath.Join(directory, focusDirectoryName, archiveDirectory, deletedDirectory, ".gitignore")

	if err := os.WriteFile(ignoreFile, []byte("*\n"), 0o644); err != nil {
		return "", fmt.Errorf("the archive for %s could not be kept out of git (%v). Tell the user.", arguments.Path, err)
	}

	if err := os.Rename(path, archived); err != nil {
		return "", fmt.Errorf("%s could not be moved to the archive (%v). It may be on another disk than the project; delete it with focus__shell instead.", arguments.Path, err)
	}

	return fmt.Sprintf("Deleted %s. A copy is in %s.", arguments.Path, displayPath(directory, archived)), nil
}

// isGitRunPath reports whether a path in the project is one that git runs
// later: hooks and settings, which git runs the next time the user uses it,
// in the project's own .git and in any other below it, a submodule's
// (.git/modules/x) or a nested repository's. The file tools do not change
// them. AGENTS.md may be changed, but always asks first: see
// changesInstructions.
//
// What makes git take its settings from another folder counts too, since
// the model could fill that folder: a .git file anywhere (a submodule's or
// a linked worktree's, which names the folder git uses instead) and
// commondir (which names where config and hooks are read). A worktree's
// gitdir file and info/alternates are left alone: git reads no settings
// through them, only the worktree's place and stored objects.
//
// An entry that is moved or deleted is refused as soon as it is in a .git,
// but for a file that is there: moving a folder in could bring hooks with it.
func isGitRunPath(realProject, realPath string, isEntry bool) bool {
	relativePath, err := filepath.Rel(realProject, realPath)

	if err != nil {
		return false
	}

	// The project itself holds its .git.
	if relativePath == "." {
		return isEntry
	}

	parts := strings.Split(relativePath, string(filepath.Separator))
	gitIndex := slices.Index(parts, ".git")

	if gitIndex < 0 {
		return false
	}

	insideGit := parts[gitIndex+1:]

	// A file named .git, written anywhere, would point git elsewhere.
	if parts[len(parts)-1] == ".git" {
		return true
	}

	// Anything below them too: a write to .git/config/x would make the
	// config a folder.
	for _, protected := range []string{"hooks", "config", "config.worktree", "commondir"} {
		if slices.Contains(insideGit, protected) {
			return true
		}
	}

	if !isEntry {
		return false
	}

	info, err := os.Lstat(realPath)

	return err != nil || !info.Mode().IsRegular()
}

// isInside reports whether path is the directory or something within it.
// Both must be absolute and clean.
func isInside(path, directory string) bool {
	relativePath, err := filepath.Rel(directory, path)

	return err == nil && relativePath != ".." && !strings.HasPrefix(relativePath, ".."+string(filepath.Separator))
}

// resolveLookingPath is resolvePath for the tools that look: read, list
// and search. .focus holds the sessions, config and archive, which reach
// the model through Focus itself; read as files, a session would hand the
// model its own conversation again. Its skills stay open, as focus__skill
// sends the model to a skill's folder for the rest of it.
func resolveLookingPath(projectDirectory, path string) (string, error) {
	resolvedPath, err := resolvePath(projectDirectory, path)

	if err != nil {
		return "", err
	}

	if err := refuseLink(projectDirectory, path, true); err != nil {
		return "", err
	}

	if isClosedToTools(projectDirectory, resolvedPath) {
		return "", fmt.Errorf("%s belongs to Focus itself and is closed to the tools; its settings are on the user's Settings page. Look elsewhere in the project.", path)
	}

	return resolvedPath, nil
}

// isClosedToTools reports whether a path is in the project's .focus and
// outside its skills.
func isClosedToTools(projectDirectory, path string) bool {
	focusDirectory := filepath.Join(projectDirectory, focusDirectoryName)

	return isInside(path, focusDirectory) && !isInside(path, filepath.Join(focusDirectory, skillsDirectoryName))
}

// linkInPath returns the first symbolic link on a path, or empty. Focus
// never follows a link: a cloned repository can hold one that leads
// anywhere, and where it leads can change after a check. The path is walked
// as written, before it is cleaned, since the system follows a link before
// a later .. applies: cleaned, out/../x would hide the link out. With no
// link met, cleaning and the system agree. The last part counts only when
// the call acts on what the path leads to; a move or delete acts on the
// link itself.
func linkInPath(directory, path string, checksLast bool) string {
	if !filepath.IsAbs(path) {
		path = directory + string(filepath.Separator) + path
	}

	parts := strings.Split(path, string(filepath.Separator))
	current := string(filepath.Separator)

	for position, part := range parts {
		switch part {
		case "", ".":
			continue

		case "..":
			current = filepath.Dir(current)
			continue
		}

		current = filepath.Join(current, part)

		if position == len(parts)-1 && !checksLast {
			return ""
		}

		if info, err := os.Lstat(current); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return current
		}
	}

	return ""
}

// refuseLink is the error for a path through a link, which the model can
// get past by naming where the link leads.
func refuseLink(directory, path string, checksLast bool) error {
	if link := linkInPath(directory, path, checksLast); link != "" {
		return fmt.Errorf("%s goes through the symbolic link %s, and Focus never follows links. Use the path the link leads to instead.", path, displayPath(directory, link))
	}

	return nil
}

// resolveWritablePath is resolvePath for the tools that change files: the
// path must be in the project, outside its .focus directory and through no
// symbolic link.
func resolveWritablePath(projectDirectory, path string) (string, error) {
	return resolveChangeablePath(projectDirectory, path, false)
}

// resolveEntryPath is resolveWritablePath for focus__move and focus__delete,
// which act on the entry itself: a link is moved or deleted, not what it
// leads to, so only a link in the folders above it is refused. A folder holding
// .focus is refused too, and so is the project itself, which holds its .git,
// since moving or deleting them would carry those along. A folder holding a
// nested repository may go whole: its .git stays protected where it lands.
func resolveEntryPath(projectDirectory, path string) (string, error) {
	return resolveChangeablePath(projectDirectory, path, true)
}

func resolveChangeablePath(projectDirectory, path string, isEntry bool) (string, error) {
	resolvedPath, err := resolvePath(projectDirectory, path)

	if err != nil {
		return "", err
	}

	// An entry itself, which may be a link, is moved or deleted rather
	// than where it leads.
	if err := refuseLink(projectDirectory, path, !isEntry); err != nil {
		return "", err
	}

	realProject := filepath.Clean(projectDirectory)
	realPath := resolvedPath
	focusDirectory := filepath.Join(realProject, focusDirectoryName)

	if !isInside(realPath, realProject) {
		return "", fmt.Errorf("%s is outside the project. Files can only be changed inside it; use a path relative to the project root.", path)
	}

	if isInside(realPath, focusDirectory) {
		return "", fmt.Errorf("%s belongs to Focus itself and cannot be changed.", path)
	}

	if isEntry && isInside(focusDirectory, realPath) {
		return "", fmt.Errorf("%s holds .focus, which belongs to Focus. Move or delete what is in it, one path at a time.", path)
	}

	if isGitRunPath(realProject, realPath, isEntry) {
		return "", fmt.Errorf("%s can only be changed by the user. Tell them what to change instead.", path)
	}

	return resolvedPath, nil
}

func runRead(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error) {
	var arguments struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}

	if err := decodeArguments(rawArguments, &arguments); err != nil {
		return "", err
	}

	path, err := resolveLookingPath(directory, arguments.Path)

	if err != nil {
		return "", err
	}

	// Only a regular file is read: a named pipe would block the read where
	// Stop cannot end it, and a device may never end.
	info, err := os.Stat(path)

	switch {
	case err != nil:
		return "", readError(directory, arguments.Path, err)

	case info.IsDir():
		return "", readError(directory, arguments.Path, syscall.EISDIR)

	case !info.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a regular file, such as a pipe or a device, and cannot be read. Tell the user if they meant another file.", arguments.Path)

	case info.Size() > maxReadFileBytes:
		return "", fmt.Errorf("%s is %d MB, too large to read whole. Look at parts of it with focus__search, or with head, tail or sed -n through focus__shell.", arguments.Path, info.Size()>>20)
	}

	data, err := os.ReadFile(path)

	if err != nil {
		return "", readError(directory, arguments.Path, err)
	}

	if bytes.IndexByte(data, 0) >= 0 {
		return "", fmt.Errorf("%s is a binary file and cannot be read as text. Look at it with focus__shell, using file or xxd.", arguments.Path)
	}

	if len(data) == 0 {
		return "[the file is empty]", nil
	}

	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	firstLine, err := firstShownLine(arguments.Offset, len(lines), "file")

	if err != nil {
		return "", err
	}

	lineLimit := arguments.Limit

	if lineLimit <= 0 {
		lineLimit = currentLimits().ReadLines
	}

	var output strings.Builder

	writeLines(&output, lines, firstLine, lineLimit, "focus__read", numberedLine)

	return output.String(), nil
}

// numberedLine is focus__read's line format, which focus__edit's hints
// repeat so the model sees the same numbers in both.
func numberedLine(number int, line string) string {
	if len(line) > maxLineBytes {
		line = line[:maxLineBytes] + " [line cut]"
	}

	return fmt.Sprintf("%d\t%s\n", number, line)
}

func readError(directory, path string, err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return missingPathError(directory, path, "Check the path with focus__list or focus__search.")

	case errors.Is(err, syscall.EISDIR):
		return fmt.Errorf("%s is a directory. List it with focus__list.", path)

	default:
		return fmt.Errorf("%s could not be read (%v). Tell the user if it should be readable.", path, err)
	}
}

func runEdit(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error) {
	var arguments struct {
		Path      string `json:"path"`
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
	}

	if err := decodeArguments(rawArguments, &arguments); err != nil {
		return "", err
	}

	path, err := resolveWritablePath(directory, arguments.Path)

	if err != nil {
		return "", err
	}

	if arguments.OldString == "" {
		return "", errors.New("old_string is empty. To create a file or replace all of it, use focus__write.")
	}

	if arguments.OldString == arguments.NewString {
		return "", errors.New("old_string and new_string are identical, so nothing would change.")
	}

	fileInfo, err := os.Stat(path)

	if err != nil {
		return "", readError(directory, arguments.Path, err)
	}

	// A pipe or device would block the read where Stop cannot end it.
	if !fileInfo.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file, such as a folder, a pipe or a device, and cannot be edited. Tell the user if they meant another file.", arguments.Path)
	}

	data, err := os.ReadFile(path)

	if err != nil {
		return "", readError(directory, arguments.Path, err)
	}

	content := string(data)
	match, err := findEdit(content, arguments.OldString, arguments.NewString, arguments.Path)

	if err != nil {
		return "", err
	}

	content = content[:match.start] + match.replacement + content[match.end:]

	if err := os.WriteFile(path, []byte(content), fileInfo.Mode().Perm()); err != nil {
		return "", fmt.Errorf("%s could not be written (%v). Tell the user if it should be writable.", arguments.Path, err)
	}

	// The changed lines save the model reading the file again to check.
	var result strings.Builder
	fmt.Fprintf(&result, "Edited %s", arguments.Path)

	if match.note != "" {
		fmt.Fprintf(&result, " (%s)", match.note)
	}

	result.WriteString(". The changed part now reads:\n")
	result.WriteString(changedLines(content, match))

	return result.String(), nil
}

func runWrite(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error) {
	var arguments struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}

	if err := decodeArguments(rawArguments, &arguments); err != nil {
		return "", err
	}

	path, err := resolveWritablePath(directory, arguments.Path)

	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("the directory for %s could not be made (%v). Choose another place, or tell the user.", arguments.Path, err)
	}

	// A file written again keeps its permissions.
	permissions := os.FileMode(0o644)
	fileInfo, statErr := os.Stat(path)
	isNew := errors.Is(statErr, os.ErrNotExist)

	oldLineCount := 0

	// A pipe or device would block the write where Stop cannot end it.
	if statErr == nil && !fileInfo.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file, such as a folder, a pipe or a device, and cannot be written. Tell the user if they meant another file.", arguments.Path)
	}

	if statErr == nil {
		permissions = fileInfo.Mode().Perm()

		if oldContent, err := os.ReadFile(path); err == nil {
			oldLineCount = countLines(string(oldContent))
		}
	}

	if err := os.WriteFile(path, []byte(arguments.Content), permissions); err != nil {
		return "", fmt.Errorf("%s could not be written (%v). Tell the user if it should be writable.", arguments.Path, err)
	}

	// The model wrote the content itself, so it is not shown back. The line
	// counts show it a file it cut short by mistake.
	lineCount := countLines(arguments.Content)

	if isNew {
		return fmt.Sprintf("Created %s, %s.", arguments.Path, linesText(lineCount)), nil
	}

	return fmt.Sprintf("Replaced all of %s: it had %s, now %s.", arguments.Path, linesText(oldLineCount), linesText(lineCount)), nil
}

func countLines(text string) int {
	if text == "" {
		return 0
	}

	return strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
}

func linesText(count int) string {
	if count == 1 {
		return "1 line"
	}

	return fmt.Sprintf("%d lines", count)
}

// maxViewedFileBytes caps what the page's file viewer is sent: enough for
// any source file, not a log or a database someone pointed it at.
const maxViewedFileBytes = 2 * 1024 * 1024

// handleViewFile sends a text file of the project to the page's viewer, as
// a path in an answer opens it. Only files inside the project, through no
// link, and only text: the viewer is for reading code.
func (app *App) handleViewFile(response http.ResponseWriter, request *http.Request) {
	path, err := resolvePath(app.directory, request.URL.Query().Get("path"))

	if err != nil {
		http.Error(response, err.Error(), http.StatusBadRequest)
		return
	}

	realPath := path

	if !isInside(realPath, app.directory) || linkInPath(app.directory, request.URL.Query().Get("path"), true) != "" {
		http.Error(response, "only files inside the project can be viewed", http.StatusForbidden)
		return
	}

	info, err := os.Stat(realPath)

	switch {
	case err != nil:
		http.Error(response, "there is no such file in the project", http.StatusNotFound)
		return

	case info.IsDir():
		http.Error(response, "that is a folder, not a file", http.StatusBadRequest)
		return

	// A pipe or device would block the read, and the handler with it.
	case !info.Mode().IsRegular():
		http.Error(response, "that is not a regular file, such as a pipe or a device", http.StatusBadRequest)
		return

	case info.Size() > maxViewedFileBytes:
		http.Error(response, fmt.Sprintf("the file is larger than %d MB", maxViewedFileBytes/1024/1024), http.StatusRequestEntityTooLarge)
		return
	}

	// The page asks with HEAD whether a bare name in an answer is a file.
	if request.Method == http.MethodHead {
		response.WriteHeader(http.StatusOK)
		return
	}

	data, err := os.ReadFile(realPath)

	if err != nil {
		http.Error(response, err.Error(), http.StatusInternalServerError)
		return
	}

	if bytes.IndexByte(data, 0) >= 0 {
		http.Error(response, "that is a binary file, not text", http.StatusUnsupportedMediaType)
		return
	}

	response.Header().Set("Content-Type", "text/plain; charset=utf-8")
	response.Write(data)
}

// How much of the project a search for a missing path's name looks at, and
// how many places it names.
const (
	maxSimilarPathEntries = 20000
	maxSimilarPaths       = 3
)

// missingPathError says a path does not exist, with the places in the
// project where something of the same name is: a small model often gets
// the folder wrong, as src/main.go for source/main.go.
// statError explains why a path could not be looked at. Only a path that
// is not there gets guesses at similar ones; a folder that cannot be
// entered is there, and saying otherwise sends the model looking for it.
func statError(directory, path string, err error, advice string) error {
	if errors.Is(err, os.ErrNotExist) {
		return missingPathError(directory, path, advice)
	}

	return fmt.Errorf("%s could not be reached (%v). Tell the user if it should be.", path, err)
}

func missingPathError(directory, path, advice string) error {
	if similar := similarPaths(directory, path); len(similar) > 0 {
		return fmt.Errorf("%s does not exist. Did you mean %s?", path, strings.Join(similar, " or "))
	}

	return fmt.Errorf("%s does not exist. %s", path, advice)
}

func similarPaths(directory, path string) []string {
	name := strings.ToLower(filepath.Base(filepath.Clean(path)))

	if name == "." || name == string(filepath.Separator) {
		return nil
	}

	var found []string
	entryCount := 0
	errEnough := errors.New("enough")

	filepath.WalkDir(directory, func(entryPath string, entry fs.DirEntry, err error) error {
		entryCount++

		if entryCount > maxSimilarPathEntries || len(found) >= maxSimilarPaths {
			return errEnough
		}

		if err != nil {
			return nil
		}

		if entry.IsDir() && entryPath != directory && slices.Contains(skippedFolderNames, entry.Name()) {
			return filepath.SkipDir
		}

		if strings.ToLower(entry.Name()) == name && entryPath != directory {
			if relative, err := filepath.Rel(directory, entryPath); err == nil {
				found = append(found, filepath.ToSlash(relative))
			}
		}

		return nil
	})

	return found
}
