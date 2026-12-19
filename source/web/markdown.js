"use strict";

// A small markdown renderer for the model's answers. Everything is built from
// DOM nodes and text content, never from HTML strings, so nothing the model
// writes can turn into markup of its own.

const fencePattern = /^\s*(`{3,}|~{3,})(.*)$/;
// The closing #s are taken off by headingText rather than here: spaces
// matched by more than one part of a pattern make long lines of them slow.
const headingPattern = /^\s{0,3}(#{1,6})\s+(.*)$/;
const rulePattern = /^\s{0,3}([-*_])(\s*\1){2,}\s*$/;
const quotePattern = /^\s{0,3}>\s?(.*)$/;
const listItemPattern = /^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/;
const tableDividerPattern = /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/;

// ------------------------------------------------------------------ Blocks

function isBlank(line) {
	return line.trim() === "";
}

function isTableStart(lines, lineNumber) {
	const nextLine = lines[lineNumber + 1];

	return lines[lineNumber].includes("|") && nextLine !== undefined && nextLine.includes("-") && tableDividerPattern.test(nextLine);
}

// True when the line begins something other than a paragraph.
function startsNewBlock(lines, lineNumber) {
	const line = lines[lineNumber];

	return (
		fencePattern.test(line) ||
		headingPattern.test(line) ||
		rulePattern.test(line) ||
		quotePattern.test(line) ||
		listItemPattern.test(line) ||
		isTableStart(lines, lineNumber)
	);
}

function closesFence(line, openingFence) {
	const trimmedLine = line.trim();

	return trimmedLine.length >= openingFence.length && trimmedLine === openingFence[0].repeat(trimmedLine.length);
}

// Each function below returns the number of the first line after its block.

function endOfCodeBlock(lines, firstLine) {
	const openingFence = lines[firstLine].match(fencePattern)[1];
	let lineNumber = firstLine + 1;

	while (lineNumber < lines.length && !closesFence(lines[lineNumber], openingFence)) {
		lineNumber++;
	}

	return Math.min(lineNumber + 1, lines.length);
}

function endOfQuote(lines, firstLine) {
	let lineNumber = firstLine;

	while (lineNumber < lines.length && quotePattern.test(lines[lineNumber])) {
		lineNumber++;
	}

	return lineNumber;
}

// A list runs over its items, their indented continuation lines, and empty
// lines that are followed by more of the same list.
function endOfList(lines, firstLine) {
	let lineNumber = firstLine + 1;

	while (lineNumber < lines.length) {
		const line = lines[lineNumber];

		if (fencePattern.test(line)) {
			break;
		}

		if (isBlank(line)) {
			const nextLine = lines[lineNumber + 1];
			const listContinues = nextLine !== undefined && !fencePattern.test(nextLine) && (listItemPattern.test(nextLine) || /^\s+\S/.test(nextLine));

			if (!listContinues) {
				break;
			}
		} else if (!listItemPattern.test(line) && !/^\s/.test(line) && startsNewBlock(lines, lineNumber)) {
			break;
		}

		lineNumber++;
	}

	return lineNumber;
}

function endOfTable(lines, firstLine) {
	let lineNumber = firstLine + 2;

	while (lineNumber < lines.length && lines[lineNumber].includes("|") && !isBlank(lines[lineNumber])) {
		lineNumber++;
	}

	return lineNumber;
}

function endOfParagraph(lines, firstLine) {
	let lineNumber = firstLine + 1;

	while (lineNumber < lines.length && !isBlank(lines[lineNumber]) && !startsNewBlock(lines, lineNumber)) {
		lineNumber++;
	}

	return lineNumber;
}

// Cuts the text into blocks. A block is its kind and its own lines, which
// is all that is needed to draw it.
function splitBlocks(lines) {
	const blocks = [];
	let lineNumber = 0;

	while (lineNumber < lines.length) {
		const line = lines[lineNumber];

		if (isBlank(line)) {
			lineNumber++;
			continue;
		}

		let kind = "paragraph";
		let endLine = 0;

		if (fencePattern.test(line)) {
			kind = "code";
			endLine = endOfCodeBlock(lines, lineNumber);
		} else if (headingPattern.test(line)) {
			kind = "heading";
			endLine = lineNumber + 1;
		} else if (rulePattern.test(line)) {
			kind = "rule";
			endLine = lineNumber + 1;
		} else if (quotePattern.test(line)) {
			kind = "quote";
			endLine = endOfQuote(lines, lineNumber);
		} else if (listItemPattern.test(line)) {
			kind = "list";
			endLine = endOfList(lines, lineNumber);
		} else if (isTableStart(lines, lineNumber)) {
			kind = "table";
			endLine = endOfTable(lines, lineNumber);
		} else {
			endLine = endOfParagraph(lines, lineNumber);
		}

		blocks.push({ kind, lines: lines.slice(lineNumber, endLine) });
		lineNumber = endLine;
	}

	return blocks;
}

// ------------------------------------------------------------------ Inline

// One alternative per kind of inline markup, tried at each position in turn.
const inlinePattern = new RegExp(
	[
		/\\([\\`*_{}[\]()#+\-.!|~>])/, // 1: escaped character
		/(`+)([^]+?)\2(?!`)/, // 2, 3: code
		/\*\*\*(?=\S)([^]*?\S)\*\*\*/, // 4: bold and italic
		/\*\*(?=\S)([^]*?\S)\*\*/, // 5: bold
		/(?<!\w)__(?=\S)([^]*?\S)__(?!\w)/, // 6: bold
		/\*(?=\S)([^*]*?\S)\*/, // 7: italic
		/(?<!\w)_(?=\S)([^_]*?\S)_(?!\w)/, // 8: italic
		/~~(?=\S)([^]*?\S)~~/, // 9: struck through
		/\[([^\]]+)\]\(([^)\s]+)\)/, // 10, 11: link
		/(https?:\/\/[^\s<>`"]+)/, // 12: bare address
	]
		.map((alternative) => alternative.source)
		.join("|"),
	"g",
);

function createLink(address, label) {
	const link = document.createElement("a");

	link.href = address;
	link.target = "_blank";
	link.rel = "noopener noreferrer";
	link.append(label);

	return link;
}

function wrapInline(tagName, text) {
	const element = document.createElement(tagName);
	appendInline(element, text);

	return element;
}

// Files that are text without being a language the highlighter knows.
const plainTextExtensions = new Set(["txt", "mod", "sum", "lock", "csv", "log", "env", "gitignore", "conf"]);

// Reads a path the model wrote in inline code, as in source/main.go:42 or
// app.js:10-20, or returns null for anything else. A bare name counts only
// with a line or a known kind of file, so that fmt.Println stays code.
function parseFileReference(text) {
	const match = text.match(/^((?:\.{1,2}\/|\/)?(?:[\w.@+-]+\/)*[\w.@+-]*[\w@+-])(?::(\d+)(?:-(\d+))?)?(?::\d+)?$/);

	if (!match) {
		return null;
	}

	const [, path, firstLine, lastLine] = match;
	const extension = path.split("/").pop().split(".").pop().toLowerCase();
	const looksLikeFile = path.includes("/") || firstLine !== undefined || languageForPath(path) !== "" || plainTextExtensions.has(extension);

	if (!looksLikeFile || !/[A-Za-z]/.test(path)) {
		return null;
	}

	return { path, line: Number(firstLine ?? 0), endLine: Number(lastLine ?? firstLine ?? 0) };
}

// Whether each bare file name exists in the project, asked once per name.
const fileExistence = new Map();

function checkFileExists(path) {
	if (!fileExistence.has(path)) {
		const check = fetch(`/file?path=${encodeURIComponent(path)}`, { method: "HEAD" })
			.then((response) => response.ok)
			.catch(() => false);

		fileExistence.set(path, check);
	}

	return fileExistence.get(path);
}

function makeFileLink(code, reference) {
	code.classList.add("file-reference");
	setHint(code, reference.line ? `Open ${reference.path} at line ${reference.line}` : `Open ${reference.path}`);

	code.addEventListener("click", (clickEvent) => {
		// The click must not reach the handler that closes popups.
		clickEvent.stopPropagation();
		document.dispatchEvent(new CustomEvent("open-file", { detail: reference }));
	});
}

// Inline code that names a file opens it in the page's viewer, at the line
// it names. The page listens for the event; this file only says what was
// asked for. A bare name, such as Node.js, may be a library rather than a
// file, so it becomes a link only once the project is found to have it.
function createInlineCode(text) {
	const code = document.createElement("code");
	const reference = parseFileReference(text);

	code.textContent = text;

	if (reference && (reference.path.includes("/") || reference.line)) {
		makeFileLink(code, reference);
	} else if (reference) {
		checkFileExists(reference.path).then((exists) => exists && makeFileLink(code, reference));
	}

	return code;
}

// Adds the text to the parent, turning inline markup into elements.
function appendInline(parent, text) {
	let plainStart = 0;

	for (const match of text.matchAll(inlinePattern)) {
		let matchedText = match[0];
		let node = null;

		if (match[1] !== undefined) {
			node = match[1];
		} else if (match[2] !== undefined) {
			node = createInlineCode(match[3].replace(/^ (.*[^ ].*) $/, "$1"));
		} else if (match[4] !== undefined) {
			node = document.createElement("strong");
			node.append(wrapInline("em", match[4]));
		} else if (match[5] !== undefined || match[6] !== undefined) {
			node = wrapInline("strong", match[5] ?? match[6]);
		} else if (match[7] !== undefined || match[8] !== undefined) {
			node = wrapInline("em", match[7] ?? match[8]);
		} else if (match[9] !== undefined) {
			node = wrapInline("del", match[9]);
		} else if (match[10] !== undefined) {
			// Only web addresses become links; anything else stays as written.
			node = /^https?:\/\//i.test(match[11]) ? createLink(match[11], wrapInline("span", match[10])) : matchedText;
		} else {
			// Punctuation that ends the sentence is not part of the address.
			matchedText = matchedText.replace(/[.,;:!?)\]*_'"]+$/, "");
			node = createLink(matchedText, matchedText);
		}

		parent.append(text.slice(plainStart, match.index), node);
		plainStart = match.index + matchedText.length;
	}

	parent.append(text.slice(plainStart));
}

// --------------------------------------------------------------- Rendering

function renderCodeBlock(block) {
	const openingFence = block.lines[0].match(fencePattern)[1];
	const lastLine = block.lines[block.lines.length - 1];
	const isClosed = block.lines.length > 1 && closesFence(lastLine, openingFence);
	const codeLines = block.lines.slice(1, isClosed ? -1 : undefined);
	const codeBlock = document.createElement("pre");

	// The word after the opening fence names the language.
	const languageName = block.lines[0].match(fencePattern)[2].trim().split(/\s+/)[0];

	const code = codeLines.join("\n");

	// An open block is the one streaming; it is drawn again every frame.
	if (!isClosed && code.length > maxStreamingHighlightedLength) {
		codeBlock.textContent = code;
	} else {
		showCode(codeBlock, code, languageName);
	}

	// Code is often copied to run or keep, so each block has its own Copy,
	// shown on hover to keep the text quiet.
	const wrapper = document.createElement("div");

	wrapper.className = "code-block";
	wrapper.append(codeBlock, createCopyButton(() => code, "Copy the code"));

	return wrapper;
}

// A Copy button, for a code block, an answer or a tool's output: the text is
// read when it is clicked, as output may still be arriving when it is made.
function createCopyButton(readText, title) {
	const button = document.createElement("button");

	button.type = "button";
	button.className = "copy-button";
	button.textContent = "Copy";
	button.title = title;
	button.addEventListener("click", () => copyToClipboard(readText(), button));

	return button;
}

// Copies text and says so on the button for a moment. The clipboard is only
// there on a secure page, such as one served from 127.0.0.1.
async function copyToClipboard(text, button) {
	// Kept from the first click: a second one would read "Copied".
	button.dataset.label ??= button.textContent;

	const label = button.dataset.label;

	try {
		await navigator.clipboard.writeText(text);
		button.textContent = "Copied";
	} catch {
		button.textContent = "Copy failed";
	}

	setTimeout(() => {
		button.textContent = label;
	}, 1500);
}

function renderHeading(block) {
	const [, marker, text] = block.lines[0].match(headingPattern);

	return wrapInline(`h${marker.length}`, headingText(text));
}

// A heading's text without its closing #s, which need a space before them:
// "# C#" keeps its #.
function headingText(text) {
	const trimmedText = text.trimEnd();
	let textEnd = trimmedText.length;

	while (textEnd > 0 && trimmedText[textEnd - 1] === "#") {
		textEnd--;
	}

	if (textEnd === 0) {
		return "";
	}

	if (textEnd < trimmedText.length && /\s/.test(trimmedText[textEnd - 1])) {
		return trimmedText.slice(0, textEnd).trimEnd();
	}

	return trimmedText;
}

function renderQuote(block) {
	const quote = document.createElement("blockquote");
	const quotedLines = block.lines.map((line) => line.match(quotePattern)[1]);

	for (const innerBlock of splitBlocks(quotedLines)) {
		quote.append(renderBlock(innerBlock));
	}

	return quote;
}

function readListItems(lines) {
	const items = [];

	for (const line of lines) {
		const match = line.match(listItemPattern);

		if (match) {
			const [, indent, marker, text] = match;
			const isOrdered = /\d/.test(marker);

			items.push({ indent: indent.length, isOrdered, number: isOrdered ? parseInt(marker, 10) : 0, text });
		} else if (!isBlank(line) && items.length > 0) {
			items[items.length - 1].text += "\n" + line.trim();
		}
	}

	return items;
}

function createList(item) {
	const list = document.createElement(item.isOrdered ? "ol" : "ul");

	if (item.isOrdered && item.number !== 1) {
		list.start = item.number;
	}

	return list;
}

// An item that starts with [ ] or [x] is a task, as the model writes a plan:
// its box shows whether it is done, and cannot be ticked, as the answer is
// the model's.
function renderListItem(text) {
	const task = text.match(/^\[([ xX])\][ \t]+/);

	if (!task) {
		return wrapInline("li", text);
	}

	const item = wrapInline("li", text.slice(task[0].length));
	const box = document.createElement("input");

	box.type = "checkbox";
	box.checked = task[1] !== " ";
	box.disabled = true;
	box.tabIndex = -1;
	item.classList.add("task-item");
	item.prepend(box);

	return item;
}

// Deeper indentation opens a list inside the item before it.
function renderList(block) {
	const items = readListItems(block.lines);
	const openLists = [{ indent: items[0].indent, element: createList(items[0]), lastItem: null }];

	for (const item of items) {
		while (openLists.length > 1 && openLists[openLists.length - 1].indent > item.indent) {
			openLists.pop();
		}

		let innermostList = openLists[openLists.length - 1];

		if (item.indent > innermostList.indent && innermostList.lastItem) {
			const nestedList = { indent: item.indent, element: createList(item), lastItem: null };

			innermostList.lastItem.append(nestedList.element);
			openLists.push(nestedList);
			innermostList = nestedList;
		}

		innermostList.lastItem = renderListItem(item.text);
		innermostList.element.append(innermostList.lastItem);
	}

	return openLists[0].element;
}

function splitTableRow(line) {
	const trimmedLine = line.trim().replace(/^\|/, "").replace(/\|$/, "");

	// A pipe after a backslash is part of the cell's text.
	return trimmedLine.split(/(?<!\\)\|/).map((cell) => cell.trim().replaceAll("\\|", "|"));
}

function columnAlignment(dividerCell) {
	if (dividerCell.startsWith(":") && dividerCell.endsWith(":")) {
		return "center";
	}

	return dividerCell.endsWith(":") ? "right" : "";
}

function renderTableRow(cellTag, cells, alignments) {
	const row = document.createElement("tr");

	for (let column = 0; column < alignments.length; column++) {
		const cell = wrapInline(cellTag, cells[column] ?? "");

		cell.style.textAlign = alignments[column];
		row.append(cell);
	}

	return row;
}

function renderTable(block) {
	const alignments = splitTableRow(block.lines[1]).map(columnAlignment);
	const table = document.createElement("table");
	const head = table.createTHead();
	const body = table.createTBody();

	head.append(renderTableRow("th", splitTableRow(block.lines[0]), alignments));

	for (const line of block.lines.slice(2)) {
		body.append(renderTableRow("td", splitTableRow(line), alignments));
	}

	// The wrapper lets a wide table scroll sideways by itself.
	const wrapper = document.createElement("div");

	wrapper.className = "table-wrapper";
	wrapper.append(table);

	return wrapper;
}

function renderBlock(block) {
	switch (block.kind) {
		case "code":
			return renderCodeBlock(block);

		case "heading":
			return renderHeading(block);

		case "rule":
			return document.createElement("hr");

		case "quote":
			return renderQuote(block);

		case "list":
			return renderList(block);

		case "table":
			return renderTable(block);

		default:
			return wrapInline("p", block.lines.map((line) => line.trim()).join("\n"));
	}
}

// Shows the text in the container. `shownBlocks` is what the previous call
// returned for the same container: blocks that have not changed keep their
// elements, so while an answer streams only its last block is drawn again.
function updateMarkdown(container, text, shownBlocks) {
	const blocks = splitBlocks(text.split("\n"));
	const nextShownBlocks = [];

	for (let position = 0; position < blocks.length; position++) {
		const source = blocks[position].kind + "\n" + blocks[position].lines.join("\n");
		const shownBlock = shownBlocks[position];

		if (shownBlock && shownBlock.source === source) {
			nextShownBlocks.push(shownBlock);
			continue;
		}

		const element = renderBlock(blocks[position]);

		if (shownBlock) {
			shownBlock.element.replaceWith(element);
		} else {
			container.append(element);
		}

		nextShownBlocks.push({ source, element });
	}

	for (const removedBlock of shownBlocks.slice(blocks.length)) {
		removedBlock.element.remove();
	}

	return nextShownBlocks;
}
