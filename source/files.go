package main

import (
	"bufio"
	"bytes"
	"context"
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

	tools "github.com/patrickMelo/focus-tools/package"
)

// The file tools do what the model would otherwise ask the shell for, so
// that looking around takes no approval and changing files takes one that
// says exactly what changes.

const (
	maxListBytes      = 256 << 10 // a list held whole, of which the model reads a page at a time
	maxSearchMatches  = 2000      // kept whole, of which the model reads a page at a time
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
	Command:  &readCommand,
}

type readArguments struct {
	Path string `json:"path" kind:"path" subject:"true" help:"For example: source/main.go"`
	tools.Paging
}

// An image is read by the agent before the call gets here, as it needs to
// know whether the model can see: see readImageFile.
var readCommand = tools.New(tools.Definition[readArguments]{
	Name:        "read",
	Description: "Read a text file as numbered lines, or look at a PNG, JPEG or GIF image.",
	Effect:      tools.Reads,
	Local:       true,
	Run:         runRead,
})

var fileEditTool = Tool{
	Summary:       "Replaces text in a file.",
	Approval:      "Asks first.",
	Name:          "focus__edit",
	NeedsApproval: true,
	Command:       &editCommand,
}

type editArguments struct {
	Path      string `json:"path" kind:"path" subject:"true" help:"For example: source/main.go"`
	OldString string `json:"old_string" min:"1" help:"Exact text from the file"`
	NewString string `json:"new_string" help:"The text to put in its place"`
}

var editCommand = tools.New(tools.Definition[editArguments]{
	Name:        "edit",
	Description: "Replace text in a file you have read. old_string must appear exactly once: include enough lines to make it unique, without line numbers.",
	Effect:      tools.Changes,
	Local:       true,
	Describe:    describeEdit,
	Check: func(ctx context.Context, arguments editArguments) error {
		return checkChange(ctx, arguments.Path, arguments.NewString, editStandIn)
	},
	Run: runEdit,
})

// The person approving an edit sees it as a change, coloured as the file.
func describeEdit(arguments editArguments) tools.Description {
	return tools.Description{
		Summary: arguments.Path,
		Measure: fmt.Sprintf("+%d −%d", countLines(arguments.NewString), countLines(arguments.OldString)),
		Preview: []tools.Block{{Kind: tools.DiffBlock, Before: arguments.OldString, After: arguments.NewString, Path: arguments.Path}},
	}
}

var fileWriteTool = Tool{
	Summary:       "Writes a whole file.",
	Approval:      "Asks first.",
	Name:          "focus__write",
	NeedsApproval: true,
	Command:       &writeCommand,
}

type writeArguments struct {
	Path    string `json:"path" kind:"path" subject:"true" help:"For example: source/main.go"`
	Content string `json:"content" help:"The whole content"`
}

var writeCommand = tools.New(tools.Definition[writeArguments]{
	Name:        "write",
	Description: "Create a file, with any missing directories, or replace all of one. To change part of a file, use focus__edit.",
	Effect:      tools.Changes,
	Local:       true,
	Describe:    describeWrite,
	Check: func(ctx context.Context, arguments writeArguments) error {
		return checkChange(ctx, arguments.Path, arguments.Content, writeStandIn)
	},
	Run: runWrite,
})

func describeWrite(arguments writeArguments) tools.Description {
	return tools.Description{
		Summary: arguments.Path,
		Measure: linesText(countLines(arguments.Content)),
		Preview: []tools.Block{{Kind: tools.CodeBlock, Text: arguments.Content, Path: arguments.Path}},
	}
}

var fileListTool = Tool{
	Summary:  "Lists a directory, with file sizes.",
	Approval: "Asks first outside the project.",
	Name:     "focus__list",
	Command:  &listCommand,
}

type listArguments struct {
	Path  string `json:"path" default:"." kind:"path" subject:"true" help:"A directory; . is the project root"`
	Depth int    `json:"depth" default:"1" min:"1" max:"3" clamp:"true" help:"Levels"`
	tools.Paging
}

var listCommand = tools.New(tools.Definition[listArguments]{
	Name:        "list",
	Description: "List a directory: folders end with /, files show their size. Use it instead of ls or find.",
	Effect:      tools.Reads,
	Local:       true,
	Run:         runList,
})

var fileSearchTool = Tool{
	Summary:  "Searches files for a regular expression.",
	Approval: "Asks first outside the project.",
	Name:     "focus__search",
	Command:  &searchCommand,
}

type searchArguments struct {
	Pattern string `json:"pattern" min:"1" help:"For example: func \\w+Config"`
	Path    string `json:"path" default:"." kind:"path" subject:"true" help:"A directory or file; . is the project root"`
	Glob    string `json:"glob,omitempty" help:"File names, for example: *.go"`
	tools.Paging
}

var searchCommand = tools.New(tools.Definition[searchArguments]{
	Name:        "search",
	Description: "Search files for a regular expression, as path:line: text. Use it instead of rg or grep. Start the pattern with (?i) to ignore case.",
	Effect:      tools.Reads,
	Local:       true,
	Describe:    describeSearch,
	Run:         runSearchFiles,
})

// What is searched for says more than where: the path is most often the
// whole project.
func describeSearch(arguments searchArguments) tools.Description {
	summary := arguments.Pattern

	if arguments.Path != "" && arguments.Path != "." {
		summary += " in " + arguments.Path
	}

	if arguments.Glob != "" {
		summary += " (" + arguments.Glob + ")"
	}

	return tools.Description{Summary: summary}
}

var fileMoveTool = Tool{
	Summary:       "Moves or renames a file or directory in the project.",
	Approval:      "Asks first.",
	Name:          "focus__move",
	NeedsApproval: true,
	Command:       &moveCommand,
}

type moveArguments struct {
	From string `json:"from" kind:"path" subject:"true" help:"For example: notes.md"`
	To   string `json:"to" kind:"path" subject:"true" help:"For example: docs/notes.md"`
}

var moveCommand = tools.New(tools.Definition[moveArguments]{
	Name:        "move",
	Description: "Move or rename a file or directory, creating missing directories. It never replaces one.",
	Effect:      tools.Changes,
	Local:       true,
	Describe: func(arguments moveArguments) tools.Description {
		return tools.Description{Summary: arguments.From + " → " + arguments.To}
	},
	Run: runMove,
})

var fileDeleteTool = Tool{
	Summary:       "Deletes a file or directory, keeping a copy in .focus/archive/deleted.",
	Approval:      "Asks first.",
	Name:          "focus__delete",
	NeedsApproval: true,
	Command:       &deleteCommand,
}

type deleteArguments struct {
	Path string `json:"path" kind:"path" subject:"true" help:"For example: old_notes.md"`
}

// A deletion keeps a copy, so it changes and does not destroy: it can be
// undone from the archive.
var deleteCommand = tools.New(tools.Definition[deleteArguments]{
	Name:        "delete",
	Description: "Delete a file or directory. A copy is kept in .focus/archive/deleted.",
	Effect:      tools.Changes,
	Local:       true,
	Run:         runDelete,
})

// runList returns the whole list, up to maxListBytes; the runner shows the
// model the part that fits and how to read on.
func runList(ctx context.Context, arguments listArguments) (tools.Result, error) {
	directory := projectDirectory(ctx)
	root, err := resolveLookingPath(directory, arguments.Path)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	if info, err := os.Stat(root); err != nil {
		return tools.Result{}, statError(directory, arguments.Path, err, "List its parent directory to see what is there.")
	} else if !info.IsDir() {
		return tools.Result{}, &tools.Problem{What: arguments.Path + " is a file, not a directory", Steps: []tools.Step{{To: "read it", Command: "read", Arguments: []tools.Argument{{Name: "path", Value: arguments.Path}}}}}
	}

	var output strings.Builder
	var omissions []tools.Omission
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
			omissions = append(omissions, tools.Omission{What: "the folder " + displayPath(directory, folder) + ", which cannot be read"})

			return nil
		}

		if err != nil {
			return &tools.Problem{What: fmt.Sprintf("%s cannot be read (%v)", displayPath(directory, folder), err), Next: "List another directory"}
		}

		// Folders first, where the model looks for structure. ReadDir has
		// already sorted by name, which the stable sort keeps.
		sort.SliceStable(entries, func(first, second int) bool {
			return entries[first].IsDir() && !entries[second].IsDir()
		})

		for _, entry := range entries {
			if output.Len() > maxListBytes {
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

				if level+1 < arguments.Depth && !slices.Contains(skippedFolderNames, entry.Name()) {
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
		return tools.Result{}, err
	}

	if output.Len() == 0 {
		return tools.Result{Text: "(empty directory)", Short: "Empty directory"}, nil
	}

	if isCut {
		omissions = append(omissions, tools.Omission{What: "the rest of the list, past its first " + formatSize(maxListBytes), With: &tools.Argument{Name: "depth", Value: 1}})
	}

	listing := tools.Block{Kind: tools.TextBlock, Text: output.String()}

	return tools.Result{Blocks: []tools.Block{listing}, NotCovered: omissions}, nil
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

// runSearchFiles returns every match, up to maxSearchMatches; the runner
// shows the model the part that fits. What it did not search is said, so
// that no match is not taken for none there.
func runSearchFiles(ctx context.Context, arguments searchArguments) (tools.Result, error) {
	directory := projectDirectory(ctx)
	pattern, err := regexp.Compile(arguments.Pattern)

	if err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("the pattern is not a valid regular expression (%v)", err), Next: "Escape characters such as ( [ * with a backslash to match them as text"}
	}

	if arguments.Glob != "" {
		if _, err := filepath.Match(arguments.Glob, ""); err != nil {
			return tools.Result{}, &tools.Problem{What: fmt.Sprintf("the glob %q is not valid", arguments.Glob), Next: "Use one such as *.go"}
		}

		// The glob is matched against file names, so one with a folder in
		// it would match nothing and the answer would read as no matches.
		if strings.Contains(arguments.Glob, "/") {
			return tools.Result{}, &tools.Problem{What: fmt.Sprintf("the glob %q has a folder in it, but the glob matches file names only, such as *.go", arguments.Glob), Next: "Put the folder in path"}
		}
	}

	root, err := resolveLookingPath(directory, arguments.Path)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	if _, err := os.Stat(root); err != nil {
		return tools.Result{}, statError(directory, arguments.Path, err, "List its parent directory to see what is there.")
	}

	var output strings.Builder
	matchCount := 0
	largeFiles, binaryFiles, unreadable := 0, 0, 0
	errTooMany := errors.New("too many matches")

	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			unreadable++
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

		if info, err := entry.Info(); err != nil {
			unreadable++
			return nil
		} else if info.Size() > maxSearchFileSize {
			largeFiles++
			return nil
		}

		data, err := os.ReadFile(path)

		if err != nil {
			unreadable++
			return nil
		}

		// A NUL byte near the start means a binary file, whose "lines"
		// would only fill the result.
		if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			binaryFiles++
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

			if matchCount == maxSearchMatches {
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

	var omissions []tools.Omission

	if errors.Is(walkErr, errTooMany) {
		omissions = append(omissions, tools.Omission{What: fmt.Sprintf("the matches after the first %d; narrow the pattern, the path or the glob", maxSearchMatches)})
	} else if walkErr != nil {
		return tools.Result{}, walkErr
	}

	if largeFiles > 0 {
		omissions = append(omissions, tools.Omission{What: fmt.Sprintf("%s over %s", countOf(largeFiles, "file"), formatSize(maxSearchFileSize))})
	}

	if binaryFiles > 0 {
		omissions = append(omissions, tools.Omission{What: countOf(binaryFiles, "binary file")})
	}

	if unreadable > 0 {
		omissions = append(omissions, tools.Omission{What: countOf(unreadable, "file or folder") + " that could not be read"})
	}

	if matchCount == 0 {
		return tools.Result{Text: "No matches.", Short: "No matches", NotCovered: omissions}, nil
	}

	matches := tools.Block{Kind: tools.TextBlock, Text: output.String()}

	return tools.Result{Blocks: []tools.Block{matches}, NotCovered: omissions, Short: countOf(matchCount, "match")}, nil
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

func runMove(ctx context.Context, arguments moveArguments) (tools.Result, error) {
	directory := projectDirectory(ctx)
	from, err := resolveEntryPath(directory, arguments.From)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	to, err := resolveEntryPath(directory, arguments.To)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	if _, err := os.Lstat(from); err != nil {
		return tools.Result{}, statError(directory, arguments.From, err, "List its directory to see what is there.")
	}

	// Rename would refuse, but only after MkdirAll had left the new
	// folders inside behind.
	if isInside(to, from) {
		return tools.Result{}, &tools.Problem{What: arguments.From + " cannot be moved into itself", Next: "Choose a place outside it"}
	}

	if _, err := os.Lstat(to); err == nil {
		return tools.Result{}, &tools.Problem{What: arguments.To + " already exists", Next: "Delete it first, or choose another name"}
	}

	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("the directory for %s could not be made (%v)", arguments.To, err), Next: "Choose another place"}
	}

	if err := os.Rename(from, to); err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("%s could not be moved (%v)", arguments.From, err), Steps: []tools.Step{{To: "move it across disks", Command: "shell"}}}
	}

	moved := fmt.Sprintf("Moved %s to %s.", arguments.From, arguments.To)

	return tools.Result{Text: moved, Short: moved}, nil
}

// runDelete moves what it deletes into .focus/archive/deleted, under the
// time of the deletion and its path in the project, so nothing the model
// deletes is lost.
func runDelete(ctx context.Context, arguments deleteArguments) (tools.Result, error) {
	directory := projectDirectory(ctx)
	path, err := resolveEntryPath(directory, arguments.Path)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	if _, err := os.Lstat(path); err != nil {
		return tools.Result{}, statError(directory, arguments.Path, err, "List its directory to see what is there.")
	}

	// The copy must stay inside the archive, whatever the path resolved to.
	relative, err := filepath.Rel(directory, path)

	if err != nil || !filepath.IsLocal(relative) {
		return tools.Result{}, &tools.Problem{What: arguments.Path + " is not inside the project, so it cannot be deleted", Next: "Delete only what is in the project"}
	}

	stamp := time.Now().Format("2006-01-02T15-04-05.000")
	archived := filepath.Join(directory, focusDirectoryName, archiveDirectory, deletedDirectory, stamp, relative)

	if err := focusLinkError(filepath.Join(directory, focusDirectoryName, archiveDirectory)); err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("%s cannot be archived (%v)", arguments.Path, err), Next: "Tell the user"}
	}

	if err := os.MkdirAll(filepath.Dir(archived), 0o755); err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("the archive for %s could not be made (%v)", arguments.Path, err), Next: "Tell the user"}
	}

	// .focus may be committed with the code; what the model deleted, a
	// .env among it, must not be committed along with it.
	ignoreFile := filepath.Join(directory, focusDirectoryName, archiveDirectory, deletedDirectory, ".gitignore")

	if err := os.WriteFile(ignoreFile, []byte("*\n"), 0o644); err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("the archive for %s could not be kept out of git (%v)", arguments.Path, err), Next: "Tell the user"}
	}

	if err := os.Rename(path, archived); err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("%s could not be moved to the archive (%v); it may be on another disk than the project", arguments.Path, err), Steps: []tools.Step{{To: "delete it", Command: "shell"}}}
	}

	return tools.Result{Text: fmt.Sprintf("Deleted %s. A copy is in %s.", arguments.Path, displayPath(directory, archived)), Short: "Deleted " + arguments.Path}, nil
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
		return isBareRepositoryPath(realProject, parts)
	}

	insideGit := parts[gitIndex+1:]

	// A file named .git, written anywhere, would point git elsewhere.
	if parts[len(parts)-1] == ".git" {
		return true
	}

	// Anything below them too: a write to .git/config/x would make the
	// config a folder.
	for _, protected := range gitRunNames {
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

// gitRunNames are what git reads settings or runs commands from in the
// folder it takes for a repository.
var gitRunNames = []string{"hooks", "config", "config.worktree", "commondir"}

// isBareRepositoryPath reports whether a path, outside any .git, could
// plant settings in a folder git takes for a bare repository: one holding
// HEAD, objects and refs, with no .git. Git looks for one upward from where
// it is run, so a config written beside a HEAD, with an fsmonitor command
// in it, would run at the user's next git status there. A HEAD is refused
// wherever it goes, so that no folder becomes one, and so are the settings
// in a folder that already holds a HEAD.
func isBareRepositoryPath(realProject string, parts []string) bool {
	if parts[len(parts)-1] == "HEAD" {
		return true
	}

	folder := realProject

	for _, part := range parts {
		if slices.Contains(gitRunNames, part) {
			if info, err := os.Lstat(filepath.Join(folder, "HEAD")); err == nil && !info.IsDir() {
				return true
			}
		}

		folder = filepath.Join(folder, part)
	}

	return false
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

// runRead returns the whole file, numbered; the runner shows the model the
// lines that fit and how to read on.
func runRead(ctx context.Context, arguments readArguments) (tools.Result, error) {
	directory := projectDirectory(ctx)
	path, err := resolveLookingPath(directory, arguments.Path)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	// Only a regular file is read: a named pipe would block the read where
	// Stop cannot end it, and a device may never end.
	info, err := os.Stat(path)

	switch {
	case err != nil:
		return tools.Result{}, readError(directory, arguments.Path, err)

	case info.IsDir():
		return tools.Result{}, readError(directory, arguments.Path, syscall.EISDIR)

	case !info.Mode().IsRegular():
		return tools.Result{}, &tools.Problem{What: arguments.Path + " is not a regular file, such as a pipe or a device, and cannot be read", Next: "Tell the user if they meant another file"}

	case info.Size() > maxReadFileBytes:
		return tools.Result{}, &tools.Problem{
			What:  fmt.Sprintf("%s is %d MB, too large to read whole", arguments.Path, info.Size()>>20),
			Steps: []tools.Step{{To: "find the part you need", Command: "search", Arguments: []tools.Argument{{Name: "path", Value: arguments.Path}}}, {To: "look at a part of it with head, tail or sed -n", Command: "shell"}},
		}
	}

	data, err := os.ReadFile(path)

	if err != nil {
		return tools.Result{}, readError(directory, arguments.Path, err)
	}

	if bytes.IndexByte(data, 0) >= 0 {
		return tools.Result{}, &tools.Problem{What: arguments.Path + " is a binary file and cannot be read as text", Steps: []tools.Step{{To: "look at it with file or xxd", Command: "shell"}}}
	}

	// What the model was shown of the file, so that a change to it can
	// tell whether the model knows what it changes.
	tools.Saw(ctx, path, fileVersion(info))

	if len(data) == 0 {
		return tools.Result{Text: "The file is empty.", Short: "Empty file"}, nil
	}

	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")

	for position, line := range lines {
		if len(line) > maxLineBytes {
			lines[position] = line[:maxLineBytes] + " [line cut]"
		}
	}

	content := tools.Block{Kind: tools.CodeBlock, Text: strings.Join(lines, "\n"), FirstLine: 1, Path: arguments.Path}

	return tools.Result{Blocks: []tools.Block{content}}, nil
}

// fileVersion tells one state of a file from another, for tools.Saw.
func fileVersion(info os.FileInfo) string {
	return fmt.Sprintf("%d %d", info.ModTime().UnixNano(), info.Size())
}

func readError(directory, path string, err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return missingPathError(directory, path, "Check the path")

	case errors.Is(err, syscall.EISDIR):
		return &tools.Problem{What: path + " is a directory", Steps: []tools.Step{{To: "see what is in it", Command: "list", Arguments: []tools.Argument{{Name: "path", Value: path}}}}}

	default:
		return &tools.Problem{What: fmt.Sprintf("%s could not be read (%v)", path, err), Next: "Tell the user if it should be readable"}
	}
}

// What to do instead of a line that stands for code left out, by the tool
// that would put it in.
const (
	editStandIn  = "focus__edit puts new_string in exactly as written, so that code would be lost. Give the whole new text, or a smaller old_string"
	writeStandIn = "focus__write replaces the whole file, so that code would be lost. Use focus__edit for each change instead"
)

// checkChange refuses to change a file the model has not read in this
// conversation, or one that changed since: a small model otherwise edits
// from memory, or from a version that is gone. A new file needs no reading.
// It also refuses new text with a line such as "// ... rest of the code
// unchanged", which a small model writes for code it leaves out: the code
// would be lost. A line the file already has is the file's own.
func checkChange(ctx context.Context, path, newText, standInNext string) error {
	resolved, err := resolveWritablePath(projectDirectory(ctx), path)

	if err != nil {
		return problemOf(err)
	}

	info, err := os.Stat(resolved)

	if err != nil || !info.Mode().IsRegular() {
		return nil
	}

	readFile := tools.Step{To: "read it", Command: readCommand.Name, Arguments: []tools.Argument{{Name: "path", Value: path}}}
	version, isSeen, isKnown := tools.Seen(ctx, resolved)

	switch {
	case isKnown && !isSeen:
		return &tools.Problem{What: path + " was not read in this conversation, so the change may not fit what it holds now", Steps: []tools.Step{readFile}}

	case isKnown && version != fileVersion(info):
		return &tools.Problem{What: path + " changed since you read it", Next: "Read it again before changing it", Steps: []tools.Step{readFile}}
	}

	oldContent, err := os.ReadFile(resolved)

	if err != nil {
		return nil
	}

	oldLines := map[string]bool{}

	for _, line := range strings.Split(string(oldContent), "\n") {
		oldLines[strings.TrimSpace(line)] = true
	}

	isKnownLine := func(line string) bool { return oldLines[strings.TrimSpace(line)] }

	if number, line, isFound := tools.StandIn(newText, isKnownLine); isFound {
		return &tools.Problem{What: fmt.Sprintf("line %d of the new text, %q, stands for code it leaves out", number, strings.TrimSpace(line)), Next: standInNext}
	}

	return nil
}

// sawWritten notes that the model knows the file as it is now: it wrote it.
func sawWritten(ctx context.Context, path string) {
	if info, err := os.Stat(path); err == nil {
		tools.Saw(ctx, path, fileVersion(info))
	}
}

// runEdit replaces the text the model quoted, which the library also finds
// when it is quoted almost right, and shows the changed lines so that the
// model need not read the file again to check.
func runEdit(ctx context.Context, arguments editArguments) (tools.Result, error) {
	directory := projectDirectory(ctx)
	path, err := resolveWritablePath(directory, arguments.Path)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	fileInfo, err := os.Stat(path)

	if err != nil {
		return tools.Result{}, readError(directory, arguments.Path, err)
	}

	// A pipe or device would block the read where Stop cannot end it.
	if !fileInfo.Mode().IsRegular() {
		return tools.Result{}, &tools.Problem{What: arguments.Path + " is not a regular file, such as a folder, a pipe or a device, and cannot be edited", Next: "Tell the user if they meant another file"}
	}

	data, err := os.ReadFile(path)

	if err != nil {
		return tools.Result{}, readError(directory, arguments.Path, err)
	}

	replaced, err := tools.Replace(string(data), arguments.OldString, arguments.NewString)

	if err != nil {
		return tools.Result{}, err
	}

	if err := replaceFile(path, []byte(replaced.Text), fileInfo.Mode().Perm()); err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("%s could not be written (%v)", arguments.Path, err), Next: "Tell the user if it should be writable"}
	}

	sawWritten(ctx, path)

	edited := "Edited " + arguments.Path

	if replaced.Note != "" {
		edited += " (" + replaced.Note + ")"
	}

	return tools.Result{Text: edited + ". The changed part now reads:", Blocks: []tools.Block{replaced.Block()}, Short: "Edited " + arguments.Path}, nil
}

func runWrite(ctx context.Context, arguments writeArguments) (tools.Result, error) {
	directory := projectDirectory(ctx)
	path, err := resolveWritablePath(directory, arguments.Path)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("the directory for %s could not be made (%v)", arguments.Path, err), Next: "Choose another place, or tell the user"}
	}

	// A file written again keeps its permissions.
	permissions := os.FileMode(0o644)
	fileInfo, statErr := os.Stat(path)
	isNew := errors.Is(statErr, os.ErrNotExist)

	oldLineCount := 0

	// A pipe or device would block the write where Stop cannot end it.
	if statErr == nil && !fileInfo.Mode().IsRegular() {
		return tools.Result{}, &tools.Problem{What: arguments.Path + " is not a regular file, such as a folder, a pipe or a device, and cannot be written", Next: "Tell the user if they meant another file"}
	}

	if statErr == nil {
		permissions = fileInfo.Mode().Perm()

		if oldContent, err := os.ReadFile(path); err == nil {
			oldLineCount = countLines(string(oldContent))
		}
	}

	writeFile := os.WriteFile

	if statErr == nil {
		writeFile = replaceFile
	}

	if err := writeFile(path, []byte(arguments.Content), permissions); err != nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("%s could not be written (%v)", arguments.Path, err), Next: "Tell the user if it should be writable"}
	}

	sawWritten(ctx, path)

	// The model wrote the content itself, so it is not shown back. The line
	// counts show it a file it cut short by mistake.
	lineCount := countLines(arguments.Content)
	written := fmt.Sprintf("Replaced all of %s: it had %s, now %s.", arguments.Path, linesText(oldLineCount), linesText(lineCount))

	if isNew {
		written = fmt.Sprintf("Created %s, %s.", arguments.Path, linesText(lineCount))
	}

	return tools.Result{Text: written, Short: written}, nil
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

	return &tools.Problem{What: fmt.Sprintf("%s could not be reached (%v)", path, err), Next: "Tell the user if it should be"}
}

func missingPathError(directory, path, advice string) error {
	if similar := similarPaths(directory, path); len(similar) > 0 {
		return &tools.Problem{What: path + " does not exist", Next: "Did you mean " + strings.Join(similar, " or ") + "?"}
	}

	return &tools.Problem{What: path + " does not exist", Next: advice}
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

// replaceFile puts new content in place of a file's through a temporary
// file renamed over it, so that a write cut short by a full disk or a kill
// leaves the old content whole rather than an empty or cut file. It also
// leaves a hard link alone: the path gets a file of its own, and whatever
// else shared the old one, such as a hook in .git, keeps its content.
func replaceFile(path string, data []byte, permissions os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".focus-*")

	if err != nil {
		return err
	}

	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()

	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		os.Remove(file.Name())
		return err
	}

	if err := os.Chmod(file.Name(), permissions); err != nil {
		os.Remove(file.Name())
		return err
	}

	if err := os.Rename(file.Name(), path); err != nil {
		os.Remove(file.Name())
		return err
	}

	return nil
}
