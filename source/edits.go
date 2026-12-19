package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// How focus__edit finds the text to replace. A small model often copies
// old_string almost right: with the line numbers focus__read shows, with
// spaces for tabs, or with trailing spaces lost. Each of those is tried in
// turn, and only a single match is ever replaced.

const (
	// The most lines an edit's result shows of the changed part; a longer
	// one shows its start and end.
	maxShownEditLines = 30

	// The lines shown before and after the changed part.
	editContextLines = 2
)

// lineNumberPrefix is what focus__read puts before each line.
var lineNumberPrefix = regexp.MustCompile(`^\s*\d+\t`)

// editMatch is where old_string was found in a file, and what replaces it.
type editMatch struct {
	start, end  int    // byte offsets in the file's content
	replacement string // new_string, adjusted to the file when the match was loose
	note        string // how the match was loosened, empty for an exact one
}

// findEdit finds old_string in content. The error, for no match or several,
// says what the model should do differently.
func findEdit(content, oldString, newString, path string) (editMatch, error) {
	if match, isFound, err := findExactly(content, oldString, newString, path); isFound || err != nil {
		return match, err
	}

	// Line numbers copied from focus__read. An old_string of numbers alone
	// strips to nothing, which would match everywhere.
	strippedOld, isStripped := stripLineNumbers(oldString)
	isStripped = isStripped && strings.TrimSpace(strippedOld) != ""

	if isStripped {
		// Per line, as the model may add unnumbered lines to the ones it
		// copied.
		strippedNew := stripEachLineNumber(newString)
		match, isFound, err := findExactly(content, strippedOld, strippedNew, path)

		if isFound || err != nil {
			match.note = "the line numbers in old_string were left out"
			return match, err
		}

		match, isFound, err = findIgnoringWhitespace(content, strippedOld, strippedNew, path)

		if isFound || err != nil {
			if match.note != "" {
				match.note += ", and the line numbers in old_string were left out"
			}

			return match, err
		}
	}

	// Tried as written too: a file's own lines may start with a number and
	// a tab, as in tab-separated data.
	if match, isFound, err := findIgnoringWhitespace(content, oldString, newString, path); isFound || err != nil {
		return match, err
	}

	if isStripped {
		oldString = strippedOld
	}

	return editMatch{}, errors.New(notFoundMessage(content, oldString, path))
}

func findExactly(content, oldString, newString, path string) (editMatch, bool, error) {
	start := strings.Index(content, oldString)

	if start < 0 {
		return editMatch{}, false, nil
	}

	// Count misses matches that overlap, such as "}\n}\n" in "}\n}\n}\n",
	// so a second match is looked for from just after the first.
	if start < len(content) && strings.Contains(content[start+1:], oldString) {
		return editMatch{}, true, fmt.Errorf("old_string appears %d times in %s. Include more surrounding lines so that it matches exactly once.", max(2, strings.Count(content, oldString)), path)
	}

	return editMatch{start: start, end: start + len(oldString), replacement: newString}, true, nil
}

// stripLineNumbers takes focus__read's line numbers off every line, when
// every line that has text has one.
func stripLineNumbers(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	numberedCount := 0

	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}

		if !lineNumberPrefix.MatchString(line) {
			return text, false
		}

		numberedCount++
	}

	if numberedCount == 0 {
		return text, false
	}

	return stripEachLineNumber(text), true
}

// stripEachLineNumber takes focus__read's line number off each line that
// has one.
func stripEachLineNumber(text string) string {
	lines := strings.Split(text, "\n")

	for position, line := range lines {
		lines[position] = lineNumberPrefix.ReplaceAllString(line, "")
	}

	return strings.Join(lines, "\n")
}

// findIgnoringWhitespace matches whole lines by their text alone, ignoring
// indentation, trailing spaces and line endings. The replacement takes the
// file's indentation where new_string used old_string's, and its line
// endings.
func findIgnoringWhitespace(content, oldString, newString, path string) (editMatch, bool, error) {
	untrimmedOldLines := strings.Split(strings.ReplaceAll(oldString, "\r\n", "\n"), "\n")
	oldLines := trimBlankEnds(untrimmedOldLines)

	if len(oldLines) == 0 {
		return editMatch{}, false, nil
	}

	fileLines := strings.Split(content, "\n")
	var matchStarts []int

	for start := 0; start+len(oldLines) <= len(fileLines); start++ {
		if linesMatch(fileLines[start:start+len(oldLines)], oldLines) {
			matchStarts = append(matchStarts, start)
		}
	}

	switch {
	case len(matchStarts) == 0:
		return editMatch{}, false, nil

	case len(matchStarts) > 1:
		return editMatch{}, true, fmt.Errorf("old_string was not found exactly, and ignoring whitespace it appears %d times in %s. Read the file and copy the text exactly, with more surrounding lines.", len(matchStarts), path)
	}

	firstLine := matchStarts[0]
	matchedLines := fileLines[firstLine : firstLine+len(oldLines)]

	// Whole lines are replaced, from the start of the first to the end of
	// the last, so new_string loses its own final line break.
	start := 0

	for _, line := range fileLines[:firstLine] {
		start += len(line) + 1
	}

	end := start + len(strings.Join(matchedLines, "\n"))
	newLines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(newString, "\r\n", "\n"), "\n"), "\n")

	// The blank lines trimmed off old_string were not matched, so as many
	// come off new_string, or they would be added to the file. Its final
	// line break is the one taken off just above.
	leadingBlanks := slices.Index(untrimmedOldLines, oldLines[0])
	trailingBlanks := len(untrimmedOldLines) - leadingBlanks - len(oldLines)
	newLines = trimBlankLines(newLines, leadingBlanks, max(trailingBlanks-1, 0))
	indents := indentMap(oldLines, matchedLines)
	usesCRLF := strings.HasSuffix(matchedLines[0], "\r")

	for position, line := range newLines {
		indent := leadingWhitespace(line)

		// A blank line keeps no indent, or it would end in spaces.
		if fileIndent, isKnown := indents[indent]; isKnown && strings.TrimSpace(line) != "" {
			line = fileIndent + line[len(indent):]
		}

		if usesCRLF {
			line += "\r"
		}

		newLines[position] = line
	}

	replacement := strings.Join(newLines, "\n")

	// The last matched line keeps no \r of its own when the file's last
	// line has none.
	if usesCRLF && !strings.HasSuffix(matchedLines[len(matchedLines)-1], "\r") {
		replacement = strings.TrimSuffix(replacement, "\r")
	}

	// Taking lines out takes their line break too, rather than leave an
	// empty line where they were.
	if newString == "" {
		replacement = ""

		if end < len(content) {
			end++
		}
	}

	return editMatch{start: start, end: end, replacement: replacement, note: "old_string matched only when whitespace was ignored, so the file's indentation was kept"}, true, nil
}

func trimBlankEnds(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}

	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}

	return lines
}

// trimBlankLines takes up to leading blank lines off the start of lines
// and up to trailing off the end.
func trimBlankLines(lines []string, leading, trailing int) []string {
	for ; leading > 0 && len(lines) > 0 && strings.TrimSpace(lines[0]) == ""; leading-- {
		lines = lines[1:]
	}

	for ; trailing > 0 && len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == ""; trailing-- {
		lines = lines[:len(lines)-1]
	}

	return lines
}

func linesMatch(fileLines, oldLines []string) bool {
	for position, oldLine := range oldLines {
		if strings.TrimSpace(fileLines[position]) != strings.TrimSpace(oldLine) {
			return false
		}
	}

	return true
}

func leadingWhitespace(line string) string {
	return line[:len(line)-len(strings.TrimLeft(line, " \t"))]
}

// indentMap pairs each indentation old_string used with the one the file
// has on the same line, so that new_string can be written the file's way.
func indentMap(oldLines, fileLines []string) map[string]string {
	indents := map[string]string{}

	for position, oldLine := range oldLines {
		if strings.TrimSpace(oldLine) == "" {
			continue
		}

		oldIndent := leadingWhitespace(oldLine)

		if _, isKnown := indents[oldIndent]; !isKnown {
			indents[oldIndent] = leadingWhitespace(fileLines[position])
		}
	}

	return indents
}

// notFoundMessage points the model at the lines most like the first line
// of old_string, so it can copy them instead of reading the file again.
func notFoundMessage(content, oldString, path string) string {
	message := fmt.Sprintf("old_string was not found in %s, even ignoring whitespace. Copy the text exactly from the file, without line numbers.", path)
	oldLines := trimBlankEnds(strings.Split(oldString, "\n"))

	if len(oldLines) == 0 {
		return message
	}

	wanted := wordSet(oldLines[0])
	fileLines := strings.Split(content, "\n")
	bestLine, bestScore := -1, 0.0

	for position, line := range fileLines {
		if score := similarity(wanted, wordSet(line)); score > bestScore {
			bestLine, bestScore = position, score
		}
	}

	if bestScore < 0.5 {
		return message
	}

	lastLine := min(bestLine+len(oldLines)+editContextLines, len(fileLines))

	return message + " The closest lines are:\n" + numberedLines(fileLines, max(bestLine-editContextLines, 0), lastLine)
}

func wordSet(line string) map[string]bool {
	words := map[string]bool{}

	for _, word := range strings.FieldsFunc(line, func(character rune) bool {
		return !(character == '_' || character >= '0' && character <= '9' || character >= 'A' && character <= 'Z' || character >= 'a' && character <= 'z' || character > 127)
	}) {
		words[word] = true
	}

	return words
}

// similarity is the share of words two lines have in common.
func similarity(first, second map[string]bool) float64 {
	if len(first) == 0 || len(second) == 0 {
		return 0
	}

	shared := 0

	for word := range first {
		if second[word] {
			shared++
		}
	}

	return float64(shared) / float64(len(first)+len(second)-shared)
}

// numberedLines writes lines[from:to] as focus__read does, numbered from 1.
func numberedLines(lines []string, from, to int) string {
	var output strings.Builder

	for position := from; position < to; position++ {
		output.WriteString(numberedLine(position+1, strings.TrimSuffix(lines[position], "\r")))
	}

	return output.String()
}

// changedLines shows the part of the edited file that changed, with a few
// lines around it, so the model can check the edit without reading the
// file again.
func changedLines(content string, match editMatch) string {
	lines := strings.Split(content, "\n")
	firstChanged := strings.Count(content[:match.start], "\n")
	lastChanged := firstChanged + strings.Count(match.replacement, "\n")
	from := max(firstChanged-editContextLines, 0)
	to := min(lastChanged+1+editContextLines, len(lines))

	// A final line break leaves an empty last element, not a line.
	if to == len(lines) && lines[len(lines)-1] == "" {
		to--
	}

	if to-from <= maxShownEditLines {
		return numberedLines(lines, from, to)
	}

	half := maxShownEditLines / 2

	return numberedLines(lines, from, from+half) + fmt.Sprintf("[%d lines]\n", to-from-2*half) + numberedLines(lines, to-half, to)
}
