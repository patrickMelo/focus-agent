"use strict";

const transcript = document.getElementById("transcript");
const messages = document.getElementById("messages");
const activity = document.getElementById("activity");
const activityText = document.getElementById("activity-text");
const composer = document.getElementById("composer");
const inputText = document.getElementById("input-text");
const sendButton = document.getElementById("send-button");
const modelTag = document.getElementById("model-tag");
const effortArea = document.getElementById("effort");
const effortButton = document.getElementById("effort-button");
const effortChoices = document.getElementById("effort-panel");
const contextText = document.getElementById("context-text");
const contextMeter = document.getElementById("context-meter");
const contextFill = document.getElementById("context-fill");
const cacheText = document.getElementById("cache-text");
const speedText = document.getElementById("speed-text");
const sessionStatsRows = document.getElementById("session-stats-rows");

const menuTag = document.getElementById("menu-tag");
const settingsTag = document.getElementById("settings-tag");
const mcpTag = document.getElementById("mcp-tag");
const skillsTag = document.getElementById("skills-tag");
const trustForget = document.getElementById("trust-forget");
const contextButton = document.getElementById("context-button");
const projectPath = document.getElementById("project-path");
const appVersion = document.getElementById("app-version");
const resetButton = document.getElementById("reset-button");
const wipeButton = document.getElementById("wipe-button");
const compactButton = document.getElementById("compact-button");
const compactArchiveButton = document.getElementById("compact-archive-button");
const contextDetails = document.getElementById("context-details");
const contextPercent = document.getElementById("context-percent");
const contextPanel = document.getElementById("context-panel");
const composerHint = document.getElementById("composer-hint");

const usualHint = composerHint.textContent;

const numberFormat = new Intl.NumberFormat("en-US");

// What is being streamed right now. Each is null between items.
let currentAnswer = null;
let currentReasoning = null;
let currentSummary = null;
let turnRunning = false;

// The name of the page files this page was loaded from, as the server gave
// it on the first connection.
let loadedBuild = "";
let approvalWaiting = false;

// Tool call id -> the elements that show it.
const toolCalls = new Map();

// The two profiles, in the order of their pills: Research first, as it
// comes first in the work. Build stays the default, which the server sets.
const profileNames = ["research", "build"];
const profilePills = document.getElementById("profile-pills");
const emptyState = document.getElementById("empty-state");

let profilesConfig = { active: "build", build: { disabled_tools: [], mcp_off: [] }, research: { disabled_tools: [], mcp_off: [] } };

// ---------------------------------------------------------------- Elements

function createElement(tagName, className, text) {
	const element = document.createElement(tagName);

	if (className) {
		element.className = className;
	}

	if (text !== undefined) {
		element.textContent = text;
	}

	return element;
}

function addToTranscript(element) {
	messages.append(element);

	return element;
}

// ------------------------------------------------------------------ Answer

// An answer is markdown. Its text is kept as it arrives and handed to the
// renderer, which only draws again the blocks that changed.
function startAnswer() {
	return createAnswer(addToTranscript(createElement("div", "answer")));
}

function createAnswer(container) {
	return { container, text: "", shownBlocks: [] };
}

// Answers are drawn at most once a frame, however many pieces of text
// arrive in between: drawing parses the whole answer, so drawing for every
// piece would grow with the square of its length.
const answersToDraw = new Set();

function appendAnswerText(answer, text) {
	answer.text += text;
	answersToDraw.add(answer);
	scheduleFrame();
}

// What changed since the last frame is drawn in the next one, and then the
// transcript follows it to the bottom if it was there before.
let isFrameScheduled = false;
let isFollowingBottom = false;

function scheduleFrame() {
	if (isFrameScheduled) {
		return;
	}

	isFrameScheduled = true;
	requestAnimationFrame(drawFrame);
}

function drawFrame() {
	isFrameScheduled = false;

	for (const answer of answersToDraw) {
		answer.shownBlocks = updateMarkdown(answer.container, answer.text, answer.shownBlocks);
	}

	answersToDraw.clear();

	if (isFollowingBottom) {
		transcript.scrollTop = transcript.scrollHeight;
		isFollowingBottom = false;
	}
}

function finishStreaming(endTime) {
	endReasoning(endTime);
	currentAnswer = null;
}

// ---------------------------------------------------------------- Thinking

// The model's reasoning shows open while it streams, and folds away when the
// model moves on, saying for how long it thought. Times come from the
// server, so a page that reads the turn later shows the same.
function startReasoning(event) {
	const disclosure = addToTranscript(createElement("details", "reasoning"));
	const summary = disclosure.appendChild(createElement("summary", "", "Thinking…"));
	// One text node takes every piece, rather than a node for each.
	const text = disclosure.appendChild(createElement("div", "reasoning-text")).appendChild(document.createTextNode(""));

	// A replayed reply arrives whole, with its duration.
	if (event.duration) {
		summary.textContent = `Thought for ${formatDuration(event.duration)}`;

		return { disclosure, summary, text, startTime: null };
	}

	disclosure.open = true;

	return { disclosure, summary, text, startTime: event.time ?? null };
}

function endReasoning(endTime) {
	if (!currentReasoning) {
		return;
	}

	const { disclosure, summary, startTime } = currentReasoning;

	if (startTime != null) {
		disclosure.open = false;
		summary.textContent = endTime ? `Thought for ${formatDuration(endTime - startTime)}` : "Thought";
	}

	currentReasoning = null;
}

function formatDuration(milliseconds) {
	const seconds = Math.max(1, Math.round(milliseconds / 1000));

	if (seconds < 60) {
		return `${seconds} s`;
	}

	if (seconds < 3600) {
		return `${Math.floor(seconds / 60)} min ${seconds % 60} s`;
	}

	return `${Math.floor(seconds / 3600)} h ${Math.floor(seconds % 3600 / 60)} min`;
}

// ---------------------------------------------------------------- Activity

// An activity line says what is going on right now, and for how long, so a
// slow step never looks like a stuck one, under the transcript. The time counts from when this
// kind of activity started, so a read's percentage changes but its time
// runs on. While override has something to say, the line says that.
const activityLines = [];

function createActivityLine(textElement, override = () => "") {
	const line = { kind: "", label: "", since: 0 };

	line.draw = () => {
		const elapsed = Date.now() - line.since;
		const text = override() || (line.label && elapsed >= 1000 ? `${line.label} ${formatDuration(elapsed)}` : line.label);

		// It is drawn for every streamed piece, mostly with the same text.
		if (textElement.textContent !== text) {
			textElement.textContent = text;
		}
	};

	line.show = (label, kind = label) => {
		if (kind !== line.kind) {
			line.kind = kind;
			line.since = Date.now();
		}

		line.label = label;
		line.draw();
	};

	line.clear = () => line.show("", "");

	activityLines.push(line);

	return line;
}

setInterval(() => {
	for (const line of activityLines.filter((line) => line.label)) {
		line.draw();
	}
}, 1000);

const chatActivity = createActivityLine(activityText, () => approvalWaiting ? "Waiting for your approval" : "");

// A sleeping model is loaded again for the request, which can take a
// minute.
function showWaitingForModel() {
	chatActivity.show(modelStatus.model?.sleeping ? "Waking the model…" : "Waiting for the model…");
}

// Below this many new tokens the server reads the prompt in a moment, and a
// line that changes for it would only flicker.
const progressShownFrom = 500;

// While llama.cpp reads a prompt it says how far it is. Reading most of it,
// as at the start or after Thinking or Effort changed the template's first
// lines, can take a minute. Says what is read and how far, as "the
// conversation… 40%", or nothing for a read too short to show.
function readingText(progress, whatIsRead) {
	const newTokens = progress.total - progress.cached;

	if (newTokens < progressShownFrom) {
		return "";
	}

	const percent = Math.floor(100 * (progress.processed - progress.cached) / newTokens);
	const isMostlyNew = progress.cached < progress.total / 2;

	return `${isMostlyNew ? whatIsRead : `${numberFormat.format(newTokens)} new tokens`}… ${percent}%`;
}

// Whose prompt is read: a subagent's, compaction's or the turn's own.
function showReadingProgress(event) {
	const reading = readingText(event.progress, event.parent ? "its conversation" : "the conversation");

	if (!reading) {
		return;
	}

	if (event.text === "compaction") {
		chatActivity.show(`Compacting: reading ${reading}`, "reading");
	} else {
		showActivity(event, `Reading ${reading}`, "reading");
	}
}

// The line under the chat says what the turn does, or with "Subagent:"
// before it, what its subagent does.
function showActivity(event, label, kind = label) {
	if (event.parent) {
		chatActivity.show(`Subagent: ${label[0].toLowerCase()}${label.slice(1)}`, kind);
	} else {
		chatActivity.show(label, kind);
	}
}

// -------------------------------------------------------------------- Turns

// A quiet line under a finished turn: how long it took, and a button to copy
// its answer. The speed and other numbers are in the context panel.
let currentTurn = null;

function startTurnRecord(event) {
	currentTurn = { startTime: event.time ?? null, lastTime: event.time ?? null, answer: null };
}

function finishTurnRecord() {
	if (!currentTurn) {
		return;
	}

	const { startTime, lastTime, answer } = currentTurn;
	const duration = startTime && lastTime && lastTime > startTime ? formatDuration(lastTime - startTime) : "";

	currentTurn = null;

	if (!duration && !answer) {
		return;
	}

	const footer = createElement("div", "turn-footer", duration);

	if (answer?.text) {
		footer.append(createCopyButton(() => answer.text, "Copy the answer as markdown"));
	}

	addToTranscript(footer);
}

// ------------------------------------------------------------- Tab title

// The tab's title shows a dot while Focus waits for the user: an approval,
// or a turn that ended while they were looking elsewhere.
let turnEndedUnseen = false;

function showTabTitle() {
	document.title = approvalWaiting || turnEndedUnseen ? "● Focus" : "Focus";
}

document.addEventListener("visibilitychange", () => {
	if (!document.hidden) {
		turnEndedUnseen = false;
		showTabTitle();
	}
});

// ------------------------------------------------------------------ Errors

// A turn that stopped on its own says why in words; what the server said
// stays underneath, small. When the model server was the cause, Continue
// takes the turn up again from what is already recorded.
function describeTurnError(text) {
	if (/read stream|unexpected EOF|connection refused|connection reset|broken pipe|chat request: Post/i.test(text)) {
		return { title: "The model server stopped while answering.", canContinue: true };
	}

	if (/^chat request: \d{3}|^server error:|^decode stream chunk/.test(text)) {
		return { title: "The model server could not answer.", canContinue: true };
	}

	return { title: text, canContinue: false };
}

function showTurnError(text) {
	const { title, canContinue } = describeTurnError(text);
	const message = createElement("div", "error-message");

	message.append(createElement("div", "error-title", title));

	if (title !== text) {
		message.append(createElement("div", "error-detail", text));
	}

	if (canContinue) {
		message.append(createButton("Continue", "continue-button", () => postOrNotify("/continue")));
	}

	addToTranscript(message);
}

// What a switch carried from the other profile: the brief for Research or
// the findings for Build, folded into a card, as it can be long. The line
// that tells the model where it came from is the card's title instead.
function showHandoff(text, fromProfile) {
	const disclosure = addToTranscript(createElement("details", "summary-card handoff-card"));
	const separatorAt = text.indexOf("\n\n");
	const body = separatorAt >= 0 ? text.slice(separatorAt + 2) : text;

	disclosure.append(createElement("summary", "", `From ${profileTitle(fromProfile)}`));
	appendAnswerText(createAnswer(disclosure.appendChild(createElement("div", "answer"))), body);
}

// Only the last turn can be continued, and only until something follows.
function removeContinueButtons() {
	for (const button of messages.querySelectorAll(".continue-button")) {
		button.remove();
	}
}

// --------------------------------------------------------------- Profiles

// The pills at the top switch the conversation between Build and Research,
// between turns; the server then sends the other profile's conversation.
function profileTitle(profile) {
	return profile === "research" ? "Research" : "Build";
}

function profileChoices() {
	return profileNames.map((name) => ({ name, label: profileTitle(name) }));
}

function showProfiles(profiles) {
	if (!profiles) {
		return;
	}

	profilesConfig = profiles;
	document.body.dataset.profile = profiles.active;
	emptyState.textContent = profiles.active === "research" ? "What are we researching today?" : "What are we building today?";
	showProfilePills();
}

function showProfilePills() {
	profilePills.replaceChildren();

	fillChoiceButtons(profilePills, profileChoices(), profilesConfig.active, async (profile) => {
		if (profile === profilesConfig.active) {
			return;
		}

		const result = await postOrNotify("/profile", { name: profile });

		// A refusal leaves the pill that was chosen before.
		if (!result.isDone) {
			showProfilePills();
		}
	});

	for (const pill of profilePills.children) {
		pill.disabled = turnRunning;
		pill.title = pill.dataset.choice === "research" ? "Research a question with the model, in a conversation of its own" : "Build: the conversation that changes the project";
	}
}

// -------------------------------------------------------------- Compaction

// The summary the model writes when the context is compacted. It is drawn
// like an answer, inside a card that is open while it is written.
function appendSummaryText(text) {
	if (!currentSummary) {
		const disclosure = addToTranscript(createElement("details", "summary-card"));
		const label = disclosure.appendChild(createElement("summary", "", "Summarising the conversation…"));

		disclosure.open = true;
		currentSummary = { disclosure, label, answer: createAnswer(disclosure.appendChild(createElement("div", "answer"))) };
	}

	chatActivity.show("Compacting the conversation…");
	appendAnswerText(currentSummary.answer, text);
}

// A compaction ends the summary being written: the card folds into one line
// with what it freed, and what it replaced is muted, as the model no longer
// sees it. Without a summary, only old tool output was dropped, which a line
// in the transcript tells.
function showCompaction(event) {
	if (currentSummary) {
		const { disclosure, label } = currentSummary;
		const tokensBefore = lastUsedTokens;
		const tokensAfter = event.usage?.prompt_tokens;

		label.textContent = tokensBefore && tokensAfter
			? `Context summarised · ${numberFormat.format(tokensBefore)} → ${numberFormat.format(tokensAfter)} tokens`
			: "Context summarised";

		// Compact and Archive starts a session with only the summary.
		if (!disclosure.previousElementSibling) {
			label.textContent = "Summary of the archived session";
		}

		disclosure.open = false;

		// A summary written during a turn covers what came before it; the
		// turn's start, a message or a Continue, stays in the context, so it
		// goes below the card.
		const turnStarts = [...messages.querySelectorAll(":scope > .user-message, :scope > .continued-note")];

		if (event.keeps_turn && turnStarts.length > 0) {
			turnStarts[turnStarts.length - 1].before(disclosure);
		}

		for (let element = disclosure.previousElementSibling; element; element = element.previousElementSibling) {
			element.classList.add("out-of-context");
		}

		currentSummary = null;
	} else {
		addToTranscript(createElement("div", "compaction-note", "Older tool output dropped from context"));
	}

	if (event.usage) {
		showContext(event.usage.prompt_tokens, event.context_size);
	}

	if (turnRunning) {
		showWaitingForModel();
	}
}

// A summary that failed half way must not look like one that counts.
function discardUnfinishedSummary() {
	if (currentSummary) {
		currentSummary.disclosure.remove();
		currentSummary = null;
	}
}

// ----------------------------------------------------------- User messages

// A user message carries a button that takes the conversation back to just
// before it, and puts its text back in the input to be changed and sent again.
function showUserMessage(text, images = []) {
	const message = createElement("div", "user-message");
	const rewindTitle = "Rewind to before this message: the conversation after it is removed, and its text goes back in the input";

	const rewindButton = createButton("Rewind", "rewind-button", () => {
		if (!turnRunning) {
			const question = "Rewind to before this message? It and everything after it leave the conversation. Files stay as they are now, and the session is first copied to .focus/archive.";

			if (confirm(question)) {
				rewindTo(message, text, images);
			}
		}
	}, rewindTitle);

	// Headings that only screen readers see, to move from turn to turn.
	message.append(createElement("h2", "screen-reader-only", "Your message"));

	if (images.length > 0) {
		message.append(createImageRow(images));
	}

	if (text) {
		message.append(createElement("div", "user-text", text));
	}

	message.append(rewindButton);
	addToTranscript(message);
	addToTranscript(createElement("h2", "screen-reader-only", "Focus"));
}

// An image shown whole over the page; a click anywhere or Escape closes it.
const imageViewer = document.getElementById("image-viewer");
const imageViewerImage = document.getElementById("image-viewer-image");

function openImageViewer(address, description) {
	imageViewerImage.src = address;
	imageViewerImage.alt = description;
	imageViewer.hidden = false;
}

imageViewer.addEventListener("click", () => {
	imageViewer.hidden = true;
});

document.addEventListener("keydown", (keyEvent) => {
	if (keyEvent.key === "Escape") {
		imageViewer.hidden = true;
	}
});

// The images a message carries, small; a click shows one whole.
function createImageRow(images) {
	const row = createElement("div", "message-images");

	for (const image of images) {
		const thumbnail = createElement("img", "image-thumbnail");
		const address = `/images/${encodeURIComponent(image.name)}`;

		thumbnail.src = address;
		thumbnail.alt = `Image, ${image.width}×${image.height}`;
		thumbnail.title = `${image.width}×${image.height}: click to open`;
		thumbnail.addEventListener("click", () => openImageViewer(address, thumbnail.alt));
		row.append(thumbnail);
	}

	return row;
}

async function rewindTo(message, text, images) {
	if (turnRunning) {
		return;
	}

	// The server counts the user's messages the same way: from zero, in order.
	const userMessages = [...messages.querySelectorAll(".user-message")];
	const rewind = await postOrNotify("/rewind", { message: userMessages.indexOf(message) });

	if (!rewind.isDone) {
		return;
	}

	notify("Rewound to before your message.");
	inputText.value = text;

	// The images go back too, read again from where Focus kept them.
	for (const image of images) {
		const response = await fetch(`/images/${encodeURIComponent(image.name)}`);

		if (response.ok) {
			addPendingImage({ dataURL: await readAsDataURL(await response.blob()), width: image.width, height: image.height });
		}
	}

	fitInputToText();
	inputText.focus();
}

// --------------------------------------------------------------- Tool calls

function parseArguments(rawArguments) {
	try {
		const parsedArguments = JSON.parse(rawArguments);

		if (parsedArguments && typeof parsedArguments === "object") {
			return parsedArguments;
		}
	} catch {
		// Arguments that are not JSON are shown as the model wrote them.
	}

	return null;
}

// A tool outside the library, such as an MCP server's, a switch or a
// subagent, is described by its arguments: what it acts on says the most,
// and failing that its first text argument. Built-in commands describe
// themselves, in event.call.
function summarizeOtherCall(toolName, toolArguments) {
	if (!toolArguments) {
		return "";
	}

	if (toolName === "focus__subagent") {
		return String(toolArguments.task ?? "").split("\n")[0];
	}

	const firstText = Object.values(toolArguments).find((value) => typeof value === "string");

	return String(firstText ?? "").split("\n")[0];
}

// A text argument too long for the call's line, such as a subagent's task
// or a switch's message, shows whole in its card.
function isLongText(value) {
	return typeof value === "string" && (value.includes("\n") || value.length > 80);
}

function describeOtherCall(details, toolName, toolArguments, rawArguments) {
	if (!toolArguments) {
		details.append(createElement("pre", "", rawArguments));
		return;
	}

	if (!builtInTools.includes(toolName)) {
		showCode(details.appendChild(createElement("pre")), JSON.stringify(toolArguments, null, 2), "json");
		return;
	}

	for (const value of Object.values(toolArguments).filter(isLongText)) {
		details.append(createElement("div", "call-text", value));
	}
}

// ------------------------------------------------------------------ Blocks

// A block is a part of what a built-in command shows: of its result, or of
// what a call will do. Its kind says how to draw it; text stays text.
// seenSpans are the parts of the block the model was shown, or null when
// it was shown all of the result.
function createBlock(block, seenSpans = null) {
	const element = createElement("div", "result-part");
	const languageName = block.language || languageForPath(block.path);

	if (block.title) {
		element.append(createElement("div", "part-title", block.title));
	}

	switch (block.kind) {
		case "code":
			element.append(createNumberedCode(block.text ?? "", block.first_line || 1, languageName, seenSpans));
			break;

		// The lines after go on from the lines before, as the model counts them.
		case "diff": {
			const before = block.before ?? "";

			element.append(createSeenText("removed-text", before, seenSpans, 1, languageName));
			element.append(createSeenText("added-text", block.after ?? "", seenSpans, 1 + splitLines(before).length, languageName));
			break;
		}

		case "markdown": {
			const markdown = createElement("div", "answer markdown-part");

			updateMarkdown(markdown, block.text ?? "", []);

			// Drawn markdown has no lines to match the spans with, so it is
			// dimmed only when the model saw none of it.
			if (!seenParts(seenSpans, 1, splitLines(block.text ?? "").length).some((part) => part.isSeen)) {
				markdown.classList.add("unseen");
			}

			element.append(markdown);
			break;
		}

		case "table":
			element.append(createTable(block.columns ?? [], block.rows ?? [], seenSpans));
			break;

		// Each fact is a line to the model, from 1.
		case "facts":
			for (const [factIndex, fact] of (block.facts ?? []).entries()) {
				const factElement = element.appendChild(createElement("div", "fact", fact.value ? `${fact.name}: ${fact.value}` : fact.name));

				if (!isLineSeen(seenSpans, factIndex + 1)) {
					factElement.classList.add("unseen");
				}
			}

			break;

		// The images a result has are drawn from event.images, which the
		// page can load.
		case "image":
			return null;

		default:
			element.append(createSeenText("tool-result", block.text ?? "", seenSpans, block.first_line || 1, ""));
	}

	// What others wrote, such as a page that was fetched.
	if (block.source) {
		element.append(createElement("div", "part-source", `From ${block.source}.`));
	}

	return element;
}

// Code keeps the numbers of its lines beside it, apart from the text, so
// that copying it takes only the code.
function createNumberedCode(code, firstLine, languageName, seenSpans = null) {
	const container = createElement("div", "numbered-code");
	const lines = splitLines(code);
	const parts = seenParts(seenSpans, firstLine, lines.length);
	const numbersColumn = container.appendChild(createElement("div", "line-numbers"));
	const codeColumn = container.appendChild(createElement("div", "code-lines"));

	for (const part of parts) {
		const partClass = part.isSeen ? "" : "unseen";
		const numbers = lines.slice(part.start, part.end).map((_, offset) => String(firstLine + part.start + offset));

		numbersColumn.append(createElement("pre", partClass, numbers.join("\n")));
		// A pre draws no line for a last empty one, which would move the code
		// below a part ending in one up from its numbers; a final line break
		// keeps every line, as a pre draws none for that itself.
		showCode(codeColumn.appendChild(createElement("pre", partClass)), lines.slice(part.start, part.end).join("\n") + "\n", languageName);
	}

	const firstSeenIndex = parts.findIndex((part) => part.isSeen && part.start > 0);

	if (firstSeenIndex >= 0) {
		scrollToSeenPart(container, codeColumn.children[firstSeenIndex]);
	}

	return container;
}

// Text, such as a fetched page or a command's output, in a pre of its own,
// with the lines the model was not shown dimmed. Each part is a span, so
// the text keeps wrapping as one.
function createSeenText(className, text, seenSpans, firstLine, languageName) {
	const container = createElement("pre", className);
	const lines = splitLines(text);
	const parts = seenParts(seenSpans, firstLine, lines.length);

	if (parts.length === 1 && parts[0].isSeen) {
		showCode(container, text, languageName);
		return container;
	}

	for (const [partIndex, part] of parts.entries()) {
		const isLast = partIndex === parts.length - 1;
		const partText = lines.slice(part.start, part.end).join("\n") + (isLast ? "" : "\n");

		showCode(container.appendChild(createElement("span", part.isSeen ? "" : "unseen")), partText, languageName);
	}

	const firstSeenIndex = parts.findIndex((part) => part.isSeen && part.start > 0);

	if (firstSeenIndex >= 0) {
		scrollToSeenPart(container, container.children[firstSeenIndex]);
	}

	return container;
}

// A closed card has no size; once it is first shown, it opens at the first
// part the model saw, with one line before it.
function scrollToSeenPart(container, seenElement) {
	const observer = new ResizeObserver(() => {
		if (container.clientHeight === 0) {
			return;
		}

		observer.disconnect();

		const lineHeight = parseFloat(getComputedStyle(seenElement).lineHeight) || 18;
		const offset = seenElement.getBoundingClientRect().top - container.getBoundingClientRect().top + container.scrollTop;

		container.scrollTop = Math.max(offset - lineHeight, 0);
	});

	observer.observe(container);
}

// The lines of a text as the model counts them: a last line break ends the
// last line rather than starting another.
function splitLines(text) {
	return text === "" ? [] : text.replace(/\n$/, "").split("\n");
}

function isLineSeen(seenSpans, lineNumber) {
	return !seenSpans || seenSpans.some((span) => span.first > 0 && span.first <= lineNumber && lineNumber <= span.last);
}

// A long result reaches the model in parts, but the page keeps all of it,
// so the lines the model was not shown are dimmed. seenParts splits the
// lines, from 0, into runs it saw and runs it did not: one run when it saw
// them all (seenSpans null). The spans count lines as the block numbers
// them. A block with none, or one of 0 to 0 (the model was told only that
// nothing is there), was not shown at all. A result shortened for keeping
// can have lost the lines a span names.
function seenParts(seenSpans, firstLine, lineCount) {
	if (!seenSpans) {
		return [{ start: 0, end: lineCount, isSeen: true }];
	}

	const seenRanges = seenSpans
		.filter((span) => span.first > 0)
		.map((span) => [Math.max(span.first - firstLine, 0), Math.min(span.last - firstLine + 1, lineCount)])
		.filter(([start, end]) => start < end)
		.sort((left, right) => left[0] - right[0]);

	const parts = [];
	let position = 0;

	for (const [start, end] of seenRanges) {
		if (start > position) {
			parts.push({ start: position, end: start, isSeen: false });
		}

		if (end > Math.max(start, position)) {
			parts.push({ start: Math.max(start, position), end, isSeen: true });
		}

		position = Math.max(position, end);
	}

	if (position < lineCount) {
		parts.push({ start: position, end: lineCount, isSeen: false });
	}

	return parts;
}

// Each row is a line to the model, from 1.
function createTable(columns, rows, seenSpans = null) {
	const table = createElement("table", "result-table");
	const headRow = table.createTHead().insertRow();

	for (const column of columns) {
		headRow.append(createElement("th", "", column));
	}

	const body = table.createTBody();

	for (const [rowIndex, row] of rows.entries()) {
		const tableRow = body.insertRow();

		if (!isLineSeen(seenSpans, rowIndex + 1)) {
			tableRow.className = "unseen";
		}

		for (const cell of row) {
			tableRow.append(createElement("td", "", cell));
		}
	}

	return table;
}

// A built-in command's result as it should be read: its own words, its
// warnings, and its blocks.
function createDisplay(display) {
	const container = createElement("div", "tool-display");

	// Empty when the model was shown all of it, or when it cannot be told.
	const shown = display.shown ?? [];

	// The command's own words are block -1 to the model.
	if (display.text) {
		container.append(createSeenText("tool-result", display.text, shown.length > 0 ? shown.filter((span) => span.block === -1) : null, 1, ""));
	}

	for (const warning of display.warnings ?? []) {
		container.append(createElement("div", "result-warning", warning));
	}

	for (const [blockIndex, block] of (display.blocks ?? []).entries()) {
		const seenSpans = shown.length > 0 ? shown.filter((span) => span.block === blockIndex) : null;
		const element = createBlock(block, seenSpans);

		if (element) {
			container.append(element);
		}
	}

	if (display.is_cut) {
		container.append(createElement("div", "result-warning", "Shortened: the whole result was too large to keep."));
	}

	return container;
}

function showToolCall(event) {
	const toolArguments = parseArguments(event.args);
	const disclosure = createElement("details", "tool-call");
	const summary = createElement("summary");
	const details = createElement("div", "tool-details");
	const result = createElement("pre", "tool-result", "running…");
	const resultBlock = createElement("div", "result-block");
	const copyButton = createCopyButton(() => toolCalls.get(event.id)?.resultText ?? "", "Copy the output");
	const measuredCall = event.call?.measure ?? "";
	const meta = createElement("span", "tool-meta", measuredCall);
	const callSummary = event.call ? event.call.summary : summarizeOtherCall(event.tool, toolArguments);

	summary.append(createElement("span", "tool-name", event.tool));
	summary.append(createElement("span", "tool-summary", callSummary));
	summary.append(meta);

	if (event.call) {
		for (const block of event.call.preview ?? []) {
			const element = createBlock(block);

			if (element) {
				details.append(element);
			}
		}

		// The open card hides a command's line, as it shows the command
		// below; calls saved before it did need it drawn here.
		if (event.tool === "focus__shell" && !event.call.preview?.length) {
			details.append(createElement("pre", "tool-result", toolArguments.command ?? ""));
		}
	} else {
		describeOtherCall(details, event.tool, toolArguments, event.args);
	}

	disclosure.dataset.tool = event.tool;

	// A subagent's card holds its task, its own calls and its report. It is
	// open while the subagent works and folds away when it is done.
	const steps = event.tool === "focus__subagent" ? createElement("div", "subagent-thread") : null;

	if (steps) {
		details.append(steps);
		disclosure.classList.add("subagent-card");
		disclosure.open = true;
	} else {
		// Long output is awkward to select by hand, so finished output has
		// its own Copy, shown on hover to keep the card quiet.
		copyButton.hidden = true;
		resultBlock.append(result, copyButton);
		details.append(resultBlock);
	}

	disclosure.append(summary, details);
	disclosure.dataset.status = "running";

	const parentCall = event.parent ? toolCalls.get(event.parent) : null;

	if (parentCall?.steps) {
		parentCall.steps.append(disclosure);
		parentCall.callCount++;
		parentCall.meta.textContent = countCalls(parentCall.callCount);
		chatActivity.show(`Subagent: ${event.tool} ${callSummary}`.trim());
	} else {
		addToTranscript(disclosure);
		chatActivity.show(`Running ${event.tool}…`);
	}

	toolCalls.set(event.id, { toolName: event.tool, disclosure, details, result, copyButton, resultText: "", steps, meta, measuredCall, approval: null, startTime: event.time ?? null, callCount: 0 });
}

function countCalls(callCount) {
	return callCount === 1 ? "1 call" : `${callCount} calls`;
}

function showApprovalRequest(event) {
	const toolCall = toolCalls.get(event.id);

	if (!toolCall) {
		return;
	}

	const approval = createElement("div", "approval");

	// What the call does beyond its arguments, such as what a switch does to
	// the other profile's session.
	if (event.note) {
		approval.append(createElement("div", "approval-note", event.note));
	}

	// An approved call runs from here, so its dot pulses until the result.
	// Always Allow also saves a rule, and fails without running the call
	// when the rule cannot be saved.
	async function approve(rule) {
		const result = await postOrNotify("/approve", rule ? { id: event.id, allow: true, rule } : { id: event.id, allow: true });

		if (!result.isDone) {
			return;
		}

		showApprovalAnswered(toolCall, true);
	}

	const approveButton = createButton("Approve", "", () => approve(""), "Enter");
	const denyButton = createButton("Deny", "secondary danger-button", () => postOrNotify("/approve", { id: event.id, allow: false }), "Escape");

	approval.append(denyButton);

	if (event.rule) {
		approval.append(createButton("Always Allow", "secondary", () => approve(event.rule), `Approve, and from now on run without asking: ${event.rule}`));
	}

	// Enter on the focused Approve approves; Escape denies from either
	// button, before it reaches the page, where it would close popups.
	approval.addEventListener("keydown", (keyEvent) => {
		if (keyEvent.key === "Escape") {
			keyEvent.stopPropagation();
			denyButton.click();
		}
	});

	approval.append(approveButton);
	toolCall.details.append(approval);
	toolCall.disclosure.open = true;

	// A subagent's request must be seen even when its card was closed.
	const parentCall = event.parent ? toolCalls.get(event.parent) : null;

	if (parentCall) {
		parentCall.disclosure.open = true;
	}

	// The buttons say it all; an empty result box would only repeat it.
	toolCall.disclosure.dataset.status = "waiting";
	toolCall.result.hidden = true;
	toolCall.approval = approval;
	toolCall.wasAsked = true;
	showApprovalWaiting(true);

	// In the next frame, by when a page reading the conversation again has
	// also read the answers to the requests of long ago, and only the one
	// still waiting, if any, is scrolled to.
	requestAnimationFrame(() => {
		if (toolCall.approval !== approval) {
			return;
		}

		approval.scrollIntoView({ block: "nearest" });

		// Keys go to the request, unless the user is writing: their next
		// message, or in a field of Settings, where Space or Enter would
		// otherwise approve a call they have not seen.
		const active = document.activeElement;
		const isEmptyInput = active === inputText && inputText.value === "";
		const isWriting = !isEmptyInput && active?.matches("input, textarea, select, [contenteditable]");

		if (!isWriting) {
			approveButton.focus({ preventScroll: true });
		}
	});
}

// The line under the input says so too, in case the request has scrolled
// out of view.
function showApprovalWaiting(isWaiting) {
	approvalWaiting = isWaiting;
	activity.classList.toggle("waiting", isWaiting);
	showHint();
	showTabTitle();
	chatActivity.draw();
}

// The line under the input says what matters most at the moment.
function showHint() {
	composerHint.classList.toggle("waiting", approvalWaiting);

	composerHint.textContent = approvalWaiting ? "Waiting for your approval" : usualHint;
}

// The status only picks the colour of the dot on the tool call's line. A
// built-in command says how it went; for the rest, and for calls Focus
// itself refused, the text tells.
const outcomeStatuses = { succeeded: "done", failed: "failed", partial: "partial", unsure: "partial", "not run": "failed" };

function resultStatus(toolName, resultText, display) {
	const notRun = ["The user denied this action.", "[stopped by the user]"];

	// Refused because the folder is not trusted: the user can change that.
	if (resultText.startsWith("Skipped: this folder is not trusted yet")) {
		return "untrusted";
	}

	if (notRun.includes(resultText) || resultText.startsWith("Skipped:") || resultText.startsWith("Interrupted:")) {
		return "skipped";
	}

	if (display) {
		return outcomeStatuses[display.outcome] ?? "done";
	}

	if (resultText.startsWith("Error:")) {
		return "failed";
	}

	// A subagent that stopped early still returns what it found.
	if (toolName === "focus__subagent" && resultText.startsWith("The subagent stopped because")) {
		return "partial";
	}

	return "done";
}

// The right end of a call's line says what it did, so the card rarely has
// to be opened.
function resultMeasure(status, resultText, display, measuredCall) {
	if (status === "untrusted") {
		return "not run: folder not trusted";
	}

	if (resultText === "The user denied this action.") {
		return "denied";
	}

	if (resultText === "[stopped by the user]") {
		return "stopped";
	}

	if (status === "skipped") {
		return "not run";
	}

	if (display?.measure) {
		return display.measure;
	}

	if (status === "failed") {
		return resultText.replace(/^Error:\s*/, "").split("\n")[0];
	}

	return measuredCall;
}

function showToolResult(event) {
	const toolCall = toolCalls.get(event.id);

	if (!toolCall) {
		return;
	}

	// An empty result comes with no text at all.
	const resultText = event.text ?? "";
	const status = resultStatus(toolCall.toolName, resultText, event.display);

	toolCall.result.hidden = false;
	toolCall.result.textContent = resultText;
	toolCall.resultText = resultText;
	toolCall.copyButton.hidden = resultText.trim() === "";
	toolCall.disclosure.dataset.status = status;
	toolCall.meta.textContent = resultMeasure(status, resultText, event.display, toolCall.measuredCall);

	// A built-in command's result is drawn from what it says it is; the
	// Copy button still gives the text the model read.
	if (event.display && !toolCall.steps) {
		const display = createDisplay(event.display);

		toolCall.result.replaceWith(display);
		toolCall.result = display;
	}
	toolCall.meta.title = toolCall.meta.textContent;

	// An image focus__read gave the model shows in the card, and its size is
	// what the line says, not its one line of text.
	if (event.images?.length > 0) {
		toolCall.details.append(createImageRow(event.images));
		toolCall.meta.textContent = event.images.map((image) => `${image.width}×${image.height}`).join(", ");
	}

	if (status === "untrusted") {
		toolCall.details.append(createReviewButton());
	}

	if (event.parent) {
		chatActivity.show("Subagent: thinking…");
	} else {
		showWaitingForModel();
	}

	if (toolCall.steps) {
		showSubagentResult(toolCall, status, event);
		toolCall.disclosure.open = false;
	}

	// A request opened the card; once the call is done it folds again.
	if (toolCall.wasAsked) {
		removeApproval(toolCall);
		toolCall.disclosure.open = false;
	}
}

// The answer is given, so the buttons go now rather than when the call
// ends, which for a long command can be minutes.
function showApprovalAnswered(toolCall, isAllowed) {
	removeApproval(toolCall);

	if (isAllowed && toolCall.disclosure.dataset.status === "waiting") {
		toolCall.disclosure.dataset.status = "running";
		toolCall.result.hidden = false;
		toolCall.result.textContent = "running…";
		chatActivity.show(`Running ${toolCall.toolName}…`);
	}
}

// Takes a request's buttons away once it is answered, giving the keys back
// to the input if they were on a button.
function removeApproval(toolCall) {
	if (!toolCall.approval) {
		return;
	}

	const hadFocus = toolCall.approval.contains(document.activeElement);

	toolCall.approval.remove();
	toolCall.approval = null;
	showApprovalWaiting(false);

	if (hadFocus) {
		inputText.focus({ preventScroll: true });
	}
}

// A subagent's line ends with how many calls it made and for how long, or
// why it stopped early; its report follows its calls, in the thread.
function showSubagentResult(toolCall, status, event) {
	const callsText = countCalls(toolCall.callCount);
	const duration = toolCall.startTime && event.time > toolCall.startTime ? ` · ${formatDuration(event.time - toolCall.startTime)}` : "";

	let report = "";

	if (status === "done") {
		toolCall.meta.textContent = callsText + duration;
		report = event.text;
	} else if (status === "partial") {
		const [, reason, lastWords] = event.text.match(/^The subagent stopped because (.*?)(?:, before it had an answer\.|\. Its last words:\n\n([\s\S]*))$/) ?? [];

		toolCall.meta.textContent = `stopped: ${(reason ?? "early").replace(/^its /, "")}`;
		report = lastWords ?? "";
	} else if (status === "failed") {
		toolCall.steps.append(createElement("pre", "tool-result", event.text));
	}

	toolCall.meta.title = toolCall.meta.textContent;

	if (report) {
		const reportElement = createElement("div", "answer subagent-report");

		updateMarkdown(reportElement, report, []);
		toolCall.steps.append(reportElement);
	}
}

// ------------------------------------------------------------ Notifications

// A short card under the status bar says what an action started from this
// page did, or why it did not. Results go after a few seconds, failures
// stay longer; a click puts either away.
const notificationsArea = document.getElementById("notifications");

function notify(text, isFailure = false) {
	const notification = createElement("div", isFailure ? "notification failure" : "notification", text);

	notification.setAttribute("role", isFailure ? "alert" : "status");
	notification.addEventListener("click", () => notification.remove());
	notificationsArea.append(notification);

	setTimeout(() => notification.remove(), isFailure ? 8000 : 4000);
}

// Posts an action and reports how it went: whether the server took it, its
// answer, and when it did not, why, in words for the notification.
async function postAction(path, body) {
	try {
		const response = await fetch(path, {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify(body ?? {}),
		});

		const answer = await response.text();

		// The server's own words, but for a turn in the way, which the page
		// says as what to do.
		if (response.status === 409 && answer.trim() === "a turn is already running") {
			return { isDone: false, answer, failure: "Wait until the turn is done." };
		}

		return { isDone: response.ok, answer, failure: answer.trim() || `Focus answered ${response.status}.` };
	} catch {
		return { isDone: false, answer: "", failure: "Focus cannot be reached." };
	}
}

// postAction for an action whose failure is told as a notification.
async function postOrNotify(path, body) {
	const result = await postAction(path, body);

	if (!result.isDone) {
		notify(result.failure, true);
	}

	return result;
}

// postAction for a settings page, whose refusal shows in its panel.
// beforeProblem redraws what the failure left changed, before the problem
// goes beside it.
async function postOrShowProblem(panel, path, body, beforeProblem) {
	const result = await postAction(path, body);

	if (!result.isDone) {
		beforeProblem?.();
		showPanelProblem(panel, result.failure);
	}

	return result.isDone;
}

// Reads from Focus, as postAction writes: the answer as text or parsed
// JSON, or why there is none, said as the page shows it.
async function getFromFocus(path, as = "text") {
	try {
		const response = await fetch(path);

		if (!response.ok) {
			const answer = await response.text();
			return { isDone: false, value: null, failure: answer.trim() || `Focus answered ${response.status}.` };
		}

		return { isDone: true, value: as === "json" ? await response.json() : await response.text(), failure: "" };
	} catch {
		return { isDone: false, value: null, failure: "Focus cannot be reached." };
	}
}

// -------------------------------------------------------------- Status bar

// The context window's size, from the last event that told it, and the
// share of it above which Focus compacts.
let knownContextSize = 0;
let knownCompactAt = 0;

// The tokens last counted, to tell how much a compaction freed.
let lastUsedTokens = 0;

// A compaction asked for with the Compact button: how many tokens there
// were before, and how many after once it is done. Null when none is running.
let requestedCompaction = null;

function showUsage(event) {
	speedText.textContent = `${event.usage.tokens_per_second.toFixed(1)} tk/s`;
	cacheText.textContent = numberFormat.format(event.usage.cached_tokens);

	showContext(event.usage.prompt_tokens + event.usage.completion_tokens, event.context_size);
	showContextPanelState();
}

// A label and its value on one line of a details popup. The label's hint
// says what the value counts.
function createPairRow(label, value, hint, valueClass) {
	const row = createElement("div", "details-row pair");
	const labelElement = createElement("span", "", label);

	setHint(labelElement, hint);
	row.append(labelElement, createElement("span", valueClass ?? "", value));

	return row;
}

// A duration as "45s", "12m" or "1h 12m".
// The session's numbers, one row each, with what a number leaves out in
// its label's hint. A session with no turn yet shows none.
function showSessionStats(stats) {
	sessionStatsRows.replaceChildren();

	if (!stats || stats.turns === 0) {
		showContextPanelState();
		return;
	}

	const addRow = (label, value, hint) => sessionStatsRows.append(createPairRow(label, value, hint, "details-tokens"));

	const generatingSeconds = stats.generating_ms / 1000;
	const averageSpeed = generatingSeconds > 0 ? stats.generated_tokens / generatingSeconds : 0;
	const prunes = stats.compactions - stats.summaries;

	addRow("Working time", formatDuration(stats.work_ms), "How long the model and its tools worked in this session, without the time approvals waited for you.");
	addRow("Turns", numberFormat.format(stats.turns), "Your messages, handoffs from the other profile and continues.");
	addRow("Average turn", formatDuration(stats.work_ms / stats.turns), `${numberFormat.format(Math.round(stats.generated_tokens / stats.turns))} tokens generated per turn.`);
	addRow("Model calls", numberFormat.format(stats.model_calls), `${numberFormat.format(stats.subagent_calls)} by subagents, ${numberFormat.format(stats.summaries)} for compaction summaries.`);
	addRow("Tool calls", numberFormat.format(stats.tool_calls), `${numberFormat.format(stats.denied_calls)} denied.`);
	addRow("Subagent tasks", numberFormat.format(stats.subagent_tasks));
	addRow("Compactions", numberFormat.format(stats.compactions), `${numberFormat.format(stats.summaries)} summarised, ${numberFormat.format(prunes)} only pruned old tool output.`);
	addRow("Tokens processed", numberFormat.format(stats.processed_tokens), "Prompt tokens the model server read, without those it had cached.");
	addRow("Tokens cached", numberFormat.format(stats.cached_tokens), "Prompt tokens the model server took from its cache.");
	addRow("Tokens generated", numberFormat.format(stats.generated_tokens), "Reasoning, answers and tool calls.");
	addRow("Average speed", `${averageSpeed.toFixed(1)} tk/s`, "Generated tokens over the time spent generating them, so long replies weigh more.");

	showContextPanelState();
}

// The context panel shows only what it has numbers for. With none, it says
// so, and the Session menu has nothing to compact or archive. The Session
// menu shows the stats once there are any.
function showContextPanelState() {
	const hasContext = contextDetails.childElementCount > 0 || contextText.textContent !== "";
	const hasReply = speedText.textContent !== "";
	const hasStats = sessionStatsRows.childElementCount > 0;

	document.getElementById("context-empty").hidden = hasContext || hasReply;
	document.getElementById("context-numbers").hidden = !hasContext;
	document.getElementById("last-reply").hidden = !hasReply;
	document.getElementById("session-stats").hidden = !hasStats;

	const hasConversation = hasContext || hasReply || messages.childElementCount > 0;

	// With nothing to compact or archive, those items go.
	for (const element of document.querySelectorAll("#session-panel .conversation-action")) {
		element.hidden = !hasConversation;
	}

	showSessionMenu();
}

// Wipe Archive shows only with an archived session to delete, and the
// divider only between it and the conversation's items. With neither, the
// Session menu has nothing to offer and goes.
let hasArchive = false;

function showSessionMenu() {
	const hasConversation = !compactButton.hidden;

	wipeButton.hidden = !hasArchive;
	document.getElementById("wipe-separator").hidden = !hasArchive || !hasConversation;
	document.getElementById("session").hidden = !hasArchive && !hasConversation;
}

function showArchiveState(isArchived) {
	hasArchive = isArchived;
	showSessionMenu();
}

function showContext(usedTokens, contextSize) {
	lastUsedTokens = usedTokens;

	if (!contextSize) {
		contextText.textContent = `${numberFormat.format(usedTokens)} tokens`;
		contextPercent.textContent = "?";
		return;
	}

	knownContextSize = contextSize;

	const usedFraction = usedTokens / contextSize;

	contextFill.style.width = `${Math.min(usedFraction, 1) * 100}%`;
	contextMeter.dataset.level = usedFraction > 0.9 ? "full" : usedFraction > 0.7 ? "high" : "normal";
	contextText.textContent = `${numberFormat.format(usedTokens)} of ${numberFormat.format(contextSize)} tokens`;
	contextPercent.textContent = `${Math.round(usedFraction * 100)}%`;
	showCompactionMark();
}

// A tick on the meter where compaction starts, and the numbers on hover.
function showCompactionMark() {
	const contextMark = document.getElementById("context-mark");
	const usedText = `${numberFormat.format(lastUsedTokens)} of ${numberFormat.format(knownContextSize)} tokens`;

	contextMark.hidden = !knownCompactAt;
	contextMark.style.left = `${knownCompactAt * 100}%`;

	contextButton.title = knownCompactAt
		? `${usedText} · compacts at ${numberFormat.format(Math.round(knownCompactAt * knownContextSize))}`
		: usedText;
}

// Lists what fills the context, in the panel under the meter. The model
// server counts the whole after each reply, and the parts that seldom
// change when they do; the rest is estimated from its size.
const partHints = {
	system_prompt: ["Counted by the model server.", "Estimated from its size."],
	tools: ["Counted by the model server, close: its chat template wraps them in a little more.", "Estimated from their size."],
	skills: ["The list counted by the model server, loaded skills estimated from their size.", "Estimated from their size."],
	images: ["Estimated from their size: about one token for each 32 by 32 pixels.", "Estimated from their size: about one token for each 32 by 32 pixels."],
	conversation: ["What is left of the total the model server counted.", "What is left of the total the model server counted."],
};

function showContextParts(parts, eventContextSize) {
	const contextSize = eventContextSize || knownContextSize;
	const skillTokens = parts.skills ?? 0;
	const imageTokens = parts.images ?? 0;
	const usedTokens = parts.system_prompt + parts.tools + skillTokens + imageTokens + parts.conversation;

	const rows = [
		["System prompt", parts.system_prompt, "system_prompt"],
		["Tools", parts.tools, "tools"],
		["Skills", skillTokens, "skills"],
		["Images", imageTokens, "images"],
		["Conversation", parts.conversation, "conversation"],
	];

	// A part with nothing in it, such as skills in a project without any,
	// is left out; Free stays, as it is the point.
	const shownRows = rows.filter(([, tokenCount]) => tokenCount > 0);

	if (contextSize) {
		shownRows.push(["Free", Math.max(contextSize - usedTokens, 0)]);
	}

	if (contextSize && knownCompactAt) {
		shownRows.push(["Compacts at", Math.round(knownCompactAt * contextSize)]);
	}

	contextDetails.replaceChildren();

	const counted = parts.counted ?? [];

	for (const [label, tokenCount, partName] of shownRows) {
		const row = createElement("div", "details-row");

		const share = contextSize ? `${(tokenCount / contextSize * 100).toFixed(1)}%` : "";

		const labelElement = createElement("span", "details-label", label);

		if (partHints[partName]) {
			setHint(labelElement, partHints[partName][counted.includes(partName) ? 0 : 1]);
		}

		row.append(labelElement);
		row.append(createElement("span", "details-tokens", numberFormat.format(tokenCount)));
		row.append(createElement("span", "details-share", share));
		contextDetails.append(row);
	}

	showContextPanelState();
}

function setTurnRunning(isRunning) {
	turnRunning = isRunning;
	document.body.classList.toggle("turn-running", isRunning);
	sendButton.textContent = isRunning ? "Stop" : "Send";
	sendButton.classList.toggle("secondary", isRunning);
	sendButton.classList.toggle("danger-button", isRunning);
	activity.hidden = !isRunning;
	resetButton.disabled = isRunning;

	if (isRunning) {
		showWaitingForModel();
	} else {
		chatActivity.clear();
	}

	wipeButton.disabled = isRunning;
	trustForget.disabled = isRunning;
	compactButton.disabled = isRunning;
	compactArchiveButton.disabled = isRunning;

	for (const pill of profilePills.children) {
		pill.disabled = isRunning;
	}

	if (!trustPanel.hidden) {
		showTrustAudit();
	}
}

// ------------------------------------------------------------------ Events

function clearTranscript() {
	messages.replaceChildren();
	speedText.textContent = "";
	cacheText.textContent = "";
	sessionStatsRows.replaceChildren();
	contextText.textContent = "";
	contextPercent.textContent = "0%";
	contextFill.style.width = "0";
	contextMeter.dataset.level = "normal";
	lastUsedTokens = 0;
	showCompactionMark();
	contextDetails.replaceChildren();
	showContextPanelState();
	toolCalls.clear();
	currentAnswer = null;
	currentReasoning = null;
	currentSummary = null;
	currentTurn = null;
	showApprovalWaiting(false);
	setTurnRunning(false);
}

function handleEvent(event) {
	// A message or Continue starts the next turn: its time is not the end of
	// the one before, which a replayed session finishes only then.
	const startsTurn = event.type === "user" || event.type === "continue" || event.type === "handoff";

	if (currentTurn && event.time && !startsTurn) {
		currentTurn.lastTime = Math.max(currentTurn.lastTime ?? 0, event.time);
	}

	if (event.compact_at) {
		knownCompactAt = event.compact_at;
	}

	if (event.parts) {
		showContextParts(event.parts, event.context_size);
	}

	switch (event.type) {
		case "reset":
			// The event names the page files the server has. A different
			// name than this page was loaded with means Focus was rebuilt
			// while the page stayed open, so the page loads its new self.
			if (loadedBuild && event.text && event.text !== loadedBuild) {
				location.reload();
				return;
			}

			loadedBuild = event.text ?? loadedBuild;
			clearTranscript();
			break;

		case "compacting":
			finishStreaming(event.time);
			setTurnRunning(true);
			chatActivity.show("Compacting the conversation…");
			break;

		// A message, or Continue on a turn that was cut off.
		case "user":
		case "continue":
		case "handoff":
			finishStreaming(event.time);
			finishTurnRecord();
			removeContinueButtons();

			if (event.type === "user") {
				showUserMessage(event.text ?? "", event.images ?? []);
			} else if (event.type === "handoff") {
				showHandoff(event.text ?? "", event.profile);
			} else {
				addToTranscript(createElement("div", "continued-note", "Continued"));
			}

			startTurnRecord(event);
			setTurnRunning(true);
			break;

		case "progress":
			showReadingProgress(event);
			break;

		// A tool call is shown once it is whole; until then the line says
		// the model is writing it, which for a long file can take a while.
		case "tool_writing":
			if (!event.parent) {
				endReasoning(event.time);
			}

			showActivity(event, `Generating ${event.tool} call…`);
			break;

		// A subagent's reasoning and text come without the text, which
		// reaches the page only in its result: the line says what it does.
		case "reasoning":
			showActivity(event, "Thinking…");

			if (event.parent) {
				break;
			}

			if (!currentReasoning) {
				currentReasoning = startReasoning(event);
			}

			currentReasoning.text.appendData(event.text);
			break;

		case "text":
			showActivity(event, "Writing…");

			if (event.parent) {
				break;
			}

			endReasoning(event.time);

			if (!currentAnswer) {
				currentAnswer = startAnswer();
			}

			appendAnswerText(currentAnswer, event.text);

			if (currentTurn) {
				currentTurn.answer = currentAnswer;
			}

			break;

		case "tool_call":
			finishStreaming(event.time);

			// Text before a tool call is a remark on the way, not the answer.
			if (currentTurn && !event.parent) {
				currentTurn.answer = null;
			}

			showToolCall(event);
			break;

		case "approval_request":
			showApprovalRequest(event);
			break;

		// A call can run long after its answer: a page opened meanwhile
		// must not offer to answer it again.
		case "approval_answered": {
			const toolCall = toolCalls.get(event.id);

			if (toolCall) {
				showApprovalAnswered(toolCall, event.enabled);
			}

			break;
		}

		case "tool_result":
			showToolResult(event);
			break;

		case "usage":
			showUsage(event);
			break;

		case "session_stats":
			showSessionStats(event.stats);
			break;

		case "summary":
			finishStreaming(event.time);
			appendSummaryText(event.text);
			break;

		case "compaction":
			finishStreaming(event.time);
			showCompaction(event);

			if (requestedCompaction && event.usage) {
				requestedCompaction.tokensAfter = event.usage.prompt_tokens;
			}

			break;

		case "mcp":
			showMCPStatus(event.mcp, Boolean(event.mcp_trusted));
			break;

		case "skills":
			showSkillsStatus(event.skills);
			break;

		case "appearance":
			showAppearance(event.appearance);
			break;

		case "model":
			knownModelName = event.text;
			showModelStatus();
			break;

		case "model_status":
			modelStatus = event.model_status;
			showModelStatus();
			break;

		case "folder":
			showFolderState(Boolean(event.enabled));
			break;

		case "archive":
			showArchiveState(Boolean(event.enabled));
			break;

		case "version":
			appVersion.textContent = event.text;
			break;

		case "project":
			projectPath.textContent = event.text;
			menuTag.textContent = event.text.split(/[\\/]/).filter(Boolean).pop() ?? event.text;
			break;

		case "trust":
			showTrust(Boolean(event.enabled));
			break;

		case "tools":
			showToolsStatus(event.built_in_tools ?? [], event.disabled_tools ?? []);
			break;

		case "profiles":
			showProfiles(event.profiles);
			break;

		case "fetch":
			showFetchSettings(event.fetch ?? {});
			break;

		case "images":
			showImagesSettings(event.images_config ?? {});
			break;

		case "limits":
			showLimitsSettings(event.limits ?? {});
			break;

		case "connection":
			showConnection(event.connection);
			break;

		case "prompts":
			promptsTag.textContent = event.enabled ? "Prompts (Custom)" : "Prompts";
			break;

		case "toggles":
			showToggles(event.toggles);
			break;

		case "approval":
			showAllowRules(event.approval.allow ?? []);
			break;

		case "error":
			finishStreaming(event.time);
			discardUnfinishedSummary();

			// A compaction asked for that did not happen is about the
			// button, not the conversation.
			if (requestedCompaction) {
				notify(event.text, true);
				requestedCompaction = null;
				break;
			}

			showTurnError(event.text);
			break;

		case "done":
			if (requestedCompaction?.tokensAfter != null) {
				const { tokensBefore, tokensAfter } = requestedCompaction;

				notify(`Compacted: ${numberFormat.format(tokensBefore)} → ${numberFormat.format(tokensAfter)} tokens.`);
			}

			requestedCompaction = null;
			finishStreaming(event.time);
			discardUnfinishedSummary();
			showApprovalWaiting(false);

			// A turn that ends while the user looks elsewhere marks the tab;
			// one replayed when the page loads is old news.
			if (turnRunning && document.hidden && event.time && Date.now() - event.time < 10000) {
				turnEndedUnseen = true;
				showTabTitle();
			}

			setTurnRunning(false);
			markUnfinishedCalls();
			finishTurnRecord();
			break;
	}
}

// After a turn no call is still running; one the session holds no result
// for, as when the turn was stopped first, shows as not run.
function markUnfinishedCalls() {
	for (const toolCall of toolCalls.values()) {
		const { disclosure, result } = toolCall;

		if (disclosure.dataset.status === "running" || disclosure.dataset.status === "waiting") {
			removeApproval(toolCall);
			disclosure.dataset.status = "skipped";
			result.hidden = false;
			result.textContent = "no result: the turn ended first";
		}
	}
}

function connect() {
	const eventSource = new EventSource("/events");

	eventSource.addEventListener("open", () => {
		isFocusConnected = true;
		isAccessRefused = false;
		showAvailability();
	});

	// The browser reconnects by itself, and the server then replays the
	// conversation, starting with a reset event. An answer other than the
	// stream, such as Focus refusing the page, makes it give up: then the
	// page tries again itself.
	eventSource.addEventListener("error", async () => {
		isFocusConnected = false;
		showAvailability();

		if (eventSource.readyState === EventSource.CLOSED) {
			try {
				isAccessRefused = (await fetch("/instructions")).status === 401;
			} catch {
				isAccessRefused = false;
			}

			showAvailability();
			setTimeout(connect, 3000);
		}
	});

	// The transcript follows new content, unless the user has scrolled up
	// to read. Where it stands is read once a frame, before the first event
	// of the frame changes anything: reading it after every event would make
	// the browser lay out the whole transcript each time.
	eventSource.addEventListener("message", (message) => {
		if (!isFrameScheduled) {
			const distanceFromBottom = transcript.scrollHeight - transcript.scrollTop - transcript.clientHeight;
			isFollowingBottom = distanceFromBottom < 40;
		}

		handleEvent(JSON.parse(message.data));
		scheduleFrame();
	});
}

// ------------------------------------------------------------------- Input

// The turn shows as running only once the server says so, so a second Enter
// before then would send the message again.
let isSending = false;

async function sendMessage() {
	const text = inputText.value.trim();

	if ((!text && pendingImages.length === 0) || turnRunning || isSending) {
		return;
	}

	isSending = true;
	const result = await postOrNotify("/send", { text, images: pendingImages.map((image) => image.dataURL) });
	isSending = false;

	if (!result.isDone) {
		return;
	}

	clearPendingImages();
	inputText.value = "";
	fitInputToText();
	transcript.scrollTop = transcript.scrollHeight;
}

// ------------------------------------------------------------------ Images

// Images pasted or dropped on the input wait above it until the message is
// sent, each with a button to take it out again.
const pendingImagesArea = document.getElementById("pending-images");
let pendingImages = [];

function addPendingImage(image) {
	pendingImages.push(image);
	showPendingImages();
}

function clearPendingImages() {
	pendingImages = [];
	showPendingImages();
}

function showPendingImages() {
	pendingImagesArea.hidden = pendingImages.length === 0;
	pendingImagesArea.replaceChildren();

	for (const image of pendingImages) {
		const item = createElement("div", "pending-image");
		const thumbnail = createElement("img", "image-thumbnail");
		const removeButton = createButton("×", "pending-image-remove", () => {
			pendingImages = pendingImages.filter((pendingImage) => pendingImage !== image);
			showPendingImages();
		}, "Remove this image");

		thumbnail.src = image.dataURL;
		thumbnail.alt = `Image, ${image.width}×${image.height}`;
		thumbnail.title = `${image.width}×${image.height}, as it will be sent: click to view`;
		thumbnail.addEventListener("click", () => openImageViewer(image.dataURL, thumbnail.alt));

		item.append(thumbnail, removeButton);
		pendingImagesArea.append(item);
	}
}

function readAsDataURL(blob) {
	return new Promise((resolve, reject) => {
		const reader = new FileReader();

		reader.addEventListener("load", () => resolve(reader.result));
		reader.addEventListener("error", () => reject(reader.error));
		reader.readAsDataURL(blob);
	});
}

// An image larger than the setting allows is scaled down here, so that the
// model is not sent more pixels than it needs. A PNG or JPEG small enough
// goes as it is; anything else becomes a PNG, which Focus keeps.
async function prepareImage(blob) {
	const bitmap = await createImageBitmap(blob);
	const maxSide = imagesSettings.max_side;
	const scale = maxSide ? Math.min(1, maxSide / Math.max(bitmap.width, bitmap.height)) : 1;

	if (scale === 1 && (blob.type === "image/png" || blob.type === "image/jpeg")) {
		return { dataURL: await readAsDataURL(blob), width: bitmap.width, height: bitmap.height };
	}

	const canvas = createElement("canvas");

	canvas.width = Math.max(1, Math.round(bitmap.width * scale));
	canvas.height = Math.max(1, Math.round(bitmap.height * scale));
	canvas.getContext("2d").drawImage(bitmap, 0, 0, canvas.width, canvas.height);

	const type = blob.type === "image/jpeg" ? "image/jpeg" : "image/png";

	return { dataURL: canvas.toDataURL(type, 0.9), width: canvas.width, height: canvas.height };
}

// Only a model that can see is given images; one that cannot would get a
// line naming each, which helps nobody.
async function addImageFiles(files) {
	const imageFiles = files.filter((file) => file.type.startsWith("image/"));

	if (imageFiles.length === 0) {
		return false;
	}

	if (modelStatus.model && !modelStatus.model.vision) {
		notify("This model cannot see images. Use a model with vision, started with its mmproj file.", true);
		return true;
	}

	for (const file of imageFiles) {
		try {
			addPendingImage(await prepareImage(file));
		} catch {
			notify(`${file.name || "The image"} could not be read as an image.`, true);
		}
	}

	return true;
}

inputText.addEventListener("paste", (pasteEvent) => {
	const files = [...pasteEvent.clipboardData.files];

	if (files.some((file) => file.type.startsWith("image/"))) {
		pasteEvent.preventDefault();
		addImageFiles(files);
	}
});

composer.addEventListener("dragover", (dragEvent) => {
	if (dragEvent.dataTransfer.types.includes("Files")) {
		dragEvent.preventDefault();
	}
});

composer.addEventListener("drop", (dropEvent) => {
	const files = [...dropEvent.dataTransfer.files];

	if (files.length > 0) {
		dropEvent.preventDefault();
		addImageFiles(files);
	}
});

// ------------------------------------------------------------------ Popups

// Each popup opens from its button, and only one is open at a time. A click
// outside its area, or Escape, puts it away. The area is checked on the
// click's path rather than its target, because redrawing a panel may already
// have taken the target out of the page.
const popups = [];

// staysOnClickAway keeps it open on a click beside it, staysOpen under
// another popup opened over it; afterShown runs once it is in view. A
// popup without a button, such as a modal the server asks for, is opened
// with openPopup.
function addPopup({ button, panel, area, onOpen, onClose, afterShown, staysOnClickAway = false, staysOpen = false }) {
	const popup = { panel, area, onOpen, onClose, afterShown, staysOnClickAway, staysOpen };
	popups.push(popup);

	button?.addEventListener("click", () => {
		if (panel.hidden) {
			openPopup(popup);
		} else {
			closePopup(popup);
		}
	});

	return popup;
}

// Opens the popup unless it is open; afterShown, when given, runs this time
// in place of the popup's own.
async function openPopup(popup, afterShown = popup.afterShown) {
	if (!popup.panel.hidden) {
		return;
	}

	// A popup that waits for an answer stays under the one opened.
	for (const otherPopup of popups.filter((otherPopup) => !otherPopup.staysOpen)) {
		closePopup(otherPopup);
	}

	await popup.onOpen?.();
	popup.panel.hidden = false;
	showModalBackdrop();
	afterShown?.();
}

function closePopup(popup) {
	if (!popup.panel.hidden) {
		popup.panel.hidden = true;
		showModalBackdrop();
		popup.onClose?.();
	}
}

// The settings open as modals in the middle of the page, over a dimmed
// background; the context and the theme stay small menus under their tags.
function showModalBackdrop() {
	const isModalOpen = popups.some((popup) => !popup.panel.hidden && popup.panel.classList.contains("modal"));

	document.getElementById("modal-backdrop").hidden = !isModalOpen;
}

document.addEventListener("click", (event) => {
	const path = event.composedPath();

	for (const popup of popups) {
		if (!popup.staysOnClickAway && !path.includes(popup.area)) {
			closePopup(popup);
		}
	}
});

document.addEventListener("keydown", (event) => {
	if (event.key === "Escape") {
		for (const popup of popups.filter((popup) => !popup.staysOpen)) {
			closePopup(popup);
		}
	}
});

addPopup({
	button: modelTag,
	panel: document.getElementById("model-panel"),
	area: document.getElementById("model"),
});

// The context panel opens from the meter, and holds only the numbers; what
// can be done to the conversation is under the Session tag.
addPopup({
	button: contextButton,
	panel: contextPanel,
	area: document.getElementById("context-usage"),
	onOpen: showContextPanelState,
});

const sessionPopup = addPopup({
	button: document.getElementById("session-tag"),
	panel: document.getElementById("session-panel"),
	area: document.getElementById("session"),
	onOpen: showContextPanelState,
});

// The Menu: the folder's trust, the appearance, and Settings.
const menuPopup = addPopup({
	button: menuTag,
	panel: document.getElementById("menu-panel"),
	area: document.getElementById("menu"),
});

showContextPanelState();

// AGENTS.md is edited on its page in Settings. The text is read from the
// file each time Settings opens, so it is never stale.
const instructionsPanel = document.getElementById("instructions-panel");
const instructionsText = document.getElementById("instructions-text");

// The text as last read or saved: Save is on only while the field differs.
let savedInstructions = "";

const instructionsSaveBar = createSaveBar([instructionsText], () => instructionsText.value !== savedInstructions, async () => {
	const content = instructionsText.value;
	if (!await postOrShowProblem(instructionsPanel, "/instructions", { content })) {
		return;
	}

	savedInstructions = content;
	notify(content.trim() === "" ? "AGENTS.md removed." : "AGENTS.md saved.");
});

instructionsPanel.append(instructionsSaveBar.bar);

async function loadInstructions() {
	const instructions = await getFromFocus("/instructions");

	instructionsPanel.querySelector(".panel-problem")?.remove();

	if (instructions.isDone) {
		savedInstructions = instructions.value;
		instructionsText.value = savedInstructions;
	} else {
		showPanelProblem(instructionsPanel, instructions.failure);
	}

	instructionsSaveBar.refresh();
}

// The Approvals page edits the rules for calls that run without asking.
// Save is on only while the text differs from the rules as last saved.
const approvalsPanel = document.getElementById("approvals-panel");
const approvalRulesText = document.getElementById("approval-rules");

let savedAllowRules = [];

setHint(document.getElementById("approval-rules-label"), "focus__shell go test * runs go test with any arguments; focus__edit source/* edits files under source; focus__read ~/go/pkg/* reads the Go module cache; focus__fetch https://go.dev/* fetches from go.dev; focus__web_search allows every search; focus__edit alone allows every edit in the project; focus__move needs a rule that covers both its ends; demo__* allows every tool of the MCP server demo. Always Allow on a request adds its exact command, path or URL here. The rules apply in a trusted folder only.");

function rulesFromText() {
	return approvalRulesText.value.split("\n").map((line) => line.trim()).filter(Boolean);
}

const approvalSaveBar = createSaveBar([approvalRulesText], () => rulesFromText().join("\n") !== savedAllowRules.join("\n"), async () => {
	if (!await postOrShowProblem(approvalsPanel, "/approval", { allow: rulesFromText() })) {
		return;
	}

	// Saved as the server keeps them: trimmed, without empty lines.
	savedAllowRules = rulesFromText();
	approvalRulesText.value = savedAllowRules.join("\n");
});

approvalsPanel.append(approvalSaveBar.bar);

function showAllowRules(rules) {
	const previous = savedAllowRules;

	savedAllowRules = rules;

	// Typed but unsaved rules stay, as on every other page.
	keepUnlessEdited(approvalRulesText, previous.join("\n"), rules.join("\n"));
	approvalSaveBar.refresh();
}

compactButton.addEventListener("click", () => {
	closePopup(sessionPopup);

	if (messages.childElementCount > 0) {
		const question = "Compact the conversation? The model writes a summary that replaces the conversation so far in its context. The page and the session file keep everything.";

		if (confirm(question)) {
			compactConversation();
		}
	}
});

async function compactConversation() {
	const tokensBefore = lastUsedTokens;
	requestedCompaction = { tokensBefore, tokensAfter: null };

	const compaction = await postAction("/compact");

	if (!compaction.isDone) {
		requestedCompaction = null;
		notify(compaction.failure, true);
	}
}

compactArchiveButton.addEventListener("click", async () => {
	closePopup(sessionPopup);

	const question = "Compact and archive? The model writes a summary of the conversation, the session moves to .focus/archive, and a new one starts from the summary.";

	if (messages.childElementCount > 0 && confirm(question)) {
		await postOrNotify("/compact-archive");
	}
});

resetButton.addEventListener("click", () => {
	closePopup(sessionPopup);

	if (messages.childElementCount === 0) {
		resetConversation(false);
		return;
	}

	if (confirm("Archive this session and start a new one? It is kept in .focus/archive.")) {
		resetConversation(true);
	}
});

async function resetConversation(hadConversation) {
	const reset = await postOrNotify("/reset");

	if (reset.isDone) {
		notify(hadConversation ? "Session archived in .focus/archive. A new one has started." : "There is nothing to archive yet.");
	}
}

wipeButton.addEventListener("click", () => {
	closePopup(sessionPopup);

	if (confirm("Delete every archived session? This session stays. This cannot be undone.")) {
		wipeSessions();
	}
});

async function wipeSessions() {
	const wipe = await postOrNotify("/wipe");

	if (!wipe.isDone) {
		return;
	}

	const deletedSessions = JSON.parse(wipe.answer).deleted_sessions;

	if (deletedSessions === 0) {
		notify("There were no archived sessions to delete.");
	} else {
		notify(`Deleted ${deletedSessions} archived ${deletedSessions === 1 ? "session" : "sessions"}.`);
	}
}

// The appearance, a mode and an accent colour, is chosen in a small panel
// under its button and kept by the server in the project's config file.
// The browser remembers it too, so that the page's <head> can apply it
// before anything is drawn.
const appearancePanel = document.getElementById("appearance-panel");
const systemDarkMode = matchMedia("(prefers-color-scheme: dark)");

let appearance = {
	mode: localStorage.getItem("theme") ?? "system",
	accent: localStorage.getItem("accent") ?? "indigo",
};

function showAppearance(newAppearance) {
	appearance = newAppearance;
	localStorage.setItem("theme", appearance.mode);
	localStorage.setItem("accent", appearance.accent);

	const systemTheme = systemDarkMode.matches ? "dark" : "light";
	const theme = appearance.mode === "system" ? systemTheme : appearance.mode;

	document.documentElement.dataset.theme = theme;
	document.documentElement.dataset.accent = appearance.accent;

	for (const choice of appearancePanel.querySelectorAll("button")) {
		const isChosen = choice.dataset.mode === appearance.mode || choice.dataset.accent === appearance.accent;

		choice.classList.toggle("chosen", isChosen);
	}
}

function chooseAppearance(change) {
	showAppearance({ ...appearance, ...change });
	postAction("/appearance", appearance);
}

appearancePanel.addEventListener("click", (event) => {
	const choice = event.target.closest("button");

	if (choice?.dataset.mode) {
		chooseAppearance({ mode: choice.dataset.mode });
	}

	if (choice?.dataset.accent) {
		chooseAppearance({ accent: choice.dataset.accent });
	}
});

// In system mode the page follows the system when it changes.
systemDarkMode.addEventListener("change", () => showAppearance(appearance));

showAppearance(appearance);

// ---------------------------------------------------------- MCP servers

// The MCP tab in Settings shows how many servers are connected, and its page
// turns them on and off, adds, changes and removes them. The server keeps
// the list in the project's config file; the page always sends it whole.
const mcpPanel = document.getElementById("mcp-panel");
// The built-in tools' names, from the server's tools event; any other tool
// is an MCP server's.
let builtInTools = [];

// What the server last said about each server.
let mcpStatuses = [];

// Whether this machine trusts the list, so it connects when Focus starts.
let isMCPTrusted = false;

// Whether the user trusts this folder; set by the trust tag's events below.
// Servers cannot connect before.
let isFolderTrusted = false;

// Whether the form is shown, so a new status does not replace it.
const mcpPage = createListPage(mcpPanel, () => showMCPList());

function showMCPStatus(statuses, isTrusted = false) {
	mcpStatuses = statuses ?? [];
	isMCPTrusted = isTrusted;

	const enabledServers = mcpStatuses.filter((status) => status.config.enabled !== false);

	const isWaiting = enabledServers.some((status) => status.state === "waiting");
	mcpTag.title = isWaiting ? "The servers are not started: open to look at them, then Connect" : "MCP servers";

	if (enabledServers.some((status) => status.state === "failed")) {
		mcpTag.dataset.state = "failed";
	} else if (isWaiting) {
		mcpTag.dataset.state = "waiting";
	} else if (enabledServers.some((status) => status.state === "starting")) {
		mcpTag.dataset.state = "starting";
	} else {
		delete mcpTag.dataset.state;
	}

	showSettingsTagState();

	// A form being filled in is not replaced under the user's hands.
	mcpPage.showListUnlessForm();
}

// The configuration of every server, as the server last described it.
function currentMCPConfigs() {
	const configs = {};

	for (const status of mcpStatuses) {
		configs[status.name] = structuredClone(status.config);
	}

	return configs;
}

// Sends the changed list to the server and reports whether it took it. A
// refusal is shown at the bottom of the panel.
async function saveMCPConfigs(configs, restart = []) {
	if (turnRunning) {
		showPanelProblem(mcpPanel, "Wait until the turn is finished: the tools cannot change in the middle of one.");
		return false;
	}

	return mcpPage.postChange("/mcp-servers", { servers: configs, restart });
}

function changeMCPServer(name, change) {
	const configs = currentMCPConfigs();

	change(configs[name]);
	saveMCPConfigs(configs);
}

function stateText(status) {
	if (status.config.enabled === false) {
		return "off";
	}

	return status.state;
}

function createCheckbox(isChecked, onChange) {
	const checkbox = createElement("input");

	checkbox.type = "checkbox";
	checkbox.checked = isChecked;
	checkbox.addEventListener("change", () => onChange(checkbox.checked));

	return checkbox;
}

// Every button the page builds: never a form's submit, with an optional
// tooltip.
function createButton(text, className, onClick, title = "") {
	const button = createElement("button", className, text);

	button.type = "button";
	button.title = title;
	button.addEventListener("click", onClick);

	return button;
}

// A row of choices, one of them chosen: a server's kind, or the prompt to
// edit. Choosing one marks it, then onChoose shows what it changes.
function fillChoiceButtons(container, choices, chosenName, onChoose) {
	function markChosen(name) {
		for (const choice of container.children) {
			choice.classList.toggle("chosen", choice.dataset.choice === name);
		}
	}

	for (const { name, label } of choices) {
		const choice = createButton(label, "kind-choice", () => {
			markChosen(name);
			onChoose(name);
		});

		choice.dataset.choice = name;
		container.append(choice);
	}

	markChosen(chosenName);
}

function createSmallButton(text, onClick) {
	return createButton(text, "secondary small-button", onClick);
}

function showMCPServer(status) {
	const isEnabled = status.config.enabled !== false;

	const { row, heading } = createPanelRow(status.name, isEnabled, "server", (isChecked) => {
		changeMCPServer(status.name, (config) => {
			config.enabled = isChecked;
		});
	});

	// What Connect would run or reach shows on the name, and why a server
	// failed on its state: each row stays one line.
	const target = status.config.url ?? [status.config.command, ...(status.config.args ?? [])].join(" ");
	const state = createElement("span", "row-state", stateText(status));

	setHint(heading.querySelector(".panel-row-name"), target);
	state.dataset.state = stateText(status);

	if (isEnabled && status.problem) {
		setHint(state, status.problem);
	}

	heading.append(state);

	heading.append(createElement("div", "spacer"));

	// Remove leads the buttons, away from Retry and Edit.
	heading.append(createRemoveButton(`Remove the MCP server ${status.name}?`, () => {
		const configs = currentMCPConfigs();

		delete configs[status.name];

		return saveMCPConfigs(configs);
	}, `MCP server ${status.name} removed.`));

	if (isEnabled && status.state === "failed") {
		heading.append(createSmallButton("Retry", () => saveMCPConfigs(currentMCPConfigs(), [status.name])));
	}

	const hasTools = isEnabled && status.tools?.length > 0;

	// The list of tools opens under the row; one the user opened stays open
	// when the panel is drawn again.
	if (hasTools) {
		const enabledCount = status.tools.filter((tool) => tool.enabled).length;

		const toolsButton = createSmallButton("Tools", () => {
			openToolLists.has(status.name) ? openToolLists.delete(status.name) : openToolLists.add(status.name);
			showMCPList();
		});

		toolsButton.title = `${enabledCount} of ${status.tools.length} tools offered to the model`;
		toolsButton.classList.toggle("chosen", openToolLists.has(status.name));
		heading.append(toolsButton);
	}

	heading.append(createSmallButton("Edit", () => showMCPForm(status)));

	if (hasTools && openToolLists.has(status.name)) {
		row.append(showMCPTools(status));
	}

	return row;
}

// Settings lists are in alphabetical order, so an item is found by its name
// whatever order the config or the server gives them in.
function sortedByName(items) {
	return [...items].sort((first, second) => first.name.localeCompare(second.name));
}

function showMCPTools(status) {
	const toolList = createElement("div", "mcp-tools");

	for (const tool of sortedByName(status.tools)) {
		const toolRow = createElement("label", "mcp-tool");

		const toolSwitch = createCheckbox(tool.enabled, (isChecked) => {
			changeMCPServer(status.name, (config) => {
				const disabledTools = new Set(config.disabled_tools ?? []);

				if (isChecked) {
					disabledTools.delete(tool.name);
				} else {
					disabledTools.add(tool.name);
				}

				config.disabled_tools = [...disabledTools];
			});
		});

		const toolName = createElement("span", "", tool.name);

		setHint(toolName, tool.description);
		toolRow.append(toolSwitch, toolName);
		toolList.append(toolRow);
	}

	return toolList;
}

const openToolLists = new Set();

function showMCPList() {
	mcpPage.isFormShown = false;
	showPanelList(mcpPanel, sortedByName(mcpStatuses).map(showMCPServer), "No servers yet.", "Add Server", () => showMCPForm(null));
	mcpPanel.prepend(mcpDefaults, mcpListHeading);
	mcpPanel.querySelector(".page-actions").prepend(mcpDefaultsSaveBar.button);

	// Servers wait for this each time Focus starts, so the user sees the
	// list, which may have come with a cloned project, before any of it runs.
	if (mcpStatuses.some((status) => status.state === "waiting") && !isFolderTrusted) {
		mcpPanel.querySelector(".page-actions").before(createElement("div", "note", "Trust this folder first, with Review in the banner above the input, to connect these servers."));
	} else if (mcpStatuses.some((status) => status.state === "waiting")) {
		const connectButton = createSmallButton("Connect", () => postOrShowProblem(mcpPanel, "/mcp-connect"));

		connectButton.title = "Start the servers above, and on this machine from now on, until the list is changed elsewhere";
		mcpPanel.querySelector(".page-actions").append(connectButton);
	}

	if (isMCPTrusted) {
		const forgetButton = createSmallButton("Forget", async () => {
			if (!await postOrShowProblem(mcpPanel, "/mcp-forget")) {
				return;
			}

			notify("This machine forgot the servers: Focus asks before connecting them again.");
		});

		forgetButton.title = "Ask before connecting these servers when Focus starts";
		forgetButton.classList.add("danger-button");

		const footer = mcpPanel.querySelector(".page-actions");
		footer.before(createElement("div", "note", "Trusted on this machine: these servers connect when Focus starts."));
		footer.append(forgetButton);
	}
}

// The MCP and Skills pages show a list, or a form in its place. A list that
// arrives from the server never replaces a form under the user's hands, and
// a refused change leaves things as they were, and so the list.
function createListPage(panel, showList) {
	const page = { isFormShown: false };

	page.showListUnlessForm = () => {
		if (!page.isFormShown) {
			showList();
		}
	};

	page.postChange = (path, body) => postOrShowProblem(panel, path, body, page.showListUnlessForm);

	return page;
}

// The MCP and Skills panels share their shape: a list of rows, each with a
// switch, a name and buttons, then an Add button; or a form in their place.
function showPanelList(panel, rows, emptyText, addLabel, onAdd, otherButtons = []) {
	panel.replaceChildren(...rows);

	if (rows.length === 0) {
		panel.append(createElement("div", "note", emptyText));
	}

	// The page's actions, at its bottom right like Save under AGENTS.md.
	const footer = createElement("div", "page-actions");

	footer.append(...otherButtons, createSmallButton(addLabel, onAdd));
	panel.append(footer);
}

// A row whose heading starts with an on/off switch and the name. The
// caller appends the rest to the heading.
function createPanelRow(name, isEnabled, kindName, onToggle) {
	const row = createElement("div", "panel-row");
	const heading = createElement("div", "panel-row-heading");
	const nameText = createElement("span", "panel-row-name", name);

	// A row of something that cannot be turned off, such as a template, has
	// no switch.
	if (onToggle) {
		const enabledSwitch = createCheckbox(isEnabled, onToggle);

		enabledSwitch.title = isEnabled ? `Turn this ${kindName} off` : `Turn this ${kindName} on`;
		heading.append(enabledSwitch);
	}

	heading.append(nameText);
	row.append(heading);

	return { row, heading, nameText };
}

// A Remove button, a trash can before Edit, that asks first and says when
// the removal is done. The browser asks: a question in the row would squeeze
// it.
function createRemoveButton(question, remove, doneText) {
	const button = createButton("", "trash-button", async () => {
		if (confirm(question) && await remove()) {
			notify(doneText);
		}
	}, "Remove");

	button.setAttribute("aria-label", "Remove");
	button.append(createTrashIcon());

	return button;
}

// A trash can drawn in the button's text colour.
function createTrashIcon() {
	const svgNamespace = "http://www.w3.org/2000/svg";
	const icon = document.createElementNS(svgNamespace, "svg");

	icon.setAttribute("viewBox", "0 0 24 24");
	icon.setAttribute("aria-hidden", "true");

	const shapes = ["M4 7h16", "M10 11v6", "M14 11v6", "M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12", "M9 7V4h6v3"];

	for (const shape of shapes) {
		const path = document.createElementNS(svgNamespace, "path");

		path.setAttribute("d", shape);
		icon.append(path);
	}

	return icon;
}

// Cancel and Save under a form. Save runs onSave, which reports whether it
// worked; then the list is shown again and the save confirmed.
function createFormButtons(showList, onSave) {
	const buttons = createElement("div", "page-actions");
	const saveButton = createButton("Save", "small-button", async () => {
		const doneText = await onSave();

		if (doneText) {
			showList();
			notify(doneText);
		}
	});

	buttons.append(createSmallButton("Cancel", showList), saveButton);

	return buttons;
}

// A refusal is shown at the bottom of the panel, replacing the one before.
function showPanelProblem(panel, text) {
	// Only the line this shows: the panel may list others, such as a skill
	// that failed in the trust review.
	panel.querySelector(".panel-problem")?.remove();

	// On a page with an action bar it goes in the bar, left of the actions.
	const actions = panel.querySelector(".page-actions");
	const problem = createElement("div", "problem-line panel-problem", text.trim());

	if (actions) {
		actions.prepend(problem);
	} else {
		panel.append(problem);
	}
}

// Lines of "name<separator>value" become an object, and back.
function linesToObject(text, separator) {
	const result = {};

	for (const line of text.split("\n")) {
		const separatorAt = line.indexOf(separator);

		if (separatorAt > 0) {
			result[line.slice(0, separatorAt).trim()] = line.slice(separatorAt + separator.length).trim();
		}
	}

	return result;
}

function objectToLines(object, separator) {
	return Object.entries(object ?? {}).map(([name, value]) => `${name}${separator}${value}`).join("\n");
}

// Text with more to say shows it on hover, and setHint marks it with a
// dotted underline. An empty hint takes both away.
function setHint(element, hint) {
	element.title = hint ?? "";
	element.classList.toggle("has-hint", Boolean(hint));
}

// A form field. Its hint shows when the label is hovered, to keep the form
// short; a dotted underline says there is one. Only the label carries it, so
// the hint does not pop up over the text being typed.
function createField(labelText, control, hint) {
	const field = createElement("label", "field");
	const label = createElement("span", "field-label", labelText);

	setHint(label, hint);

	field.append(label, control);

	return field;
}

// Number fields side by side, as many as fit on a line, so a page of
// limits is not a long column of wide boxes.
function createFieldRow(...fields) {
	const row = createElement("div", "field-row");

	row.append(...fields);

	return row;
}

function createTextInput(value, placeholder, isMultiline) {
	const input = createElement(isMultiline ? "textarea" : "input");

	input.value = value ?? "";
	input.placeholder = placeholder;
	input.spellcheck = false;

	if (isMultiline) {
		input.rows = 3;
	}

	return input;
}

// The fields of a skill or an MCP server in their Settings forms. They show
// examples, as one is written from scratch, and the multi-line ones share
// the page's height so the form fits without scrolling.
const secretHint = "$NAME takes the value from Focus's environment, so the secret stays out of the config file, which is committed with the project.";

function createSkillFields(skill) {
	const nameInput = createTextInput(skill?.name, "release-notes");
	const descriptionInput = createTextInput(skill?.description, "Write release notes from the git log since the last tag. Use when asked for release notes or a changelog.", true);
	const instructionsInput = createTextInput(skill?.instructions, "1. Find the last tag with git describe --tags --abbrev=0.\n2. …", true);
	const descriptionField = createField("Description", descriptionInput, "Say what it does and when to use it: the model decides from this alone.");
	const instructionsField = createField("Instructions", instructionsInput, "Markdown. The model reads them when it uses the skill.");

	instructionsInput.classList.add("skill-instructions");
	descriptionField.classList.add("filling-field", "short-filling-field");
	instructionsField.classList.add("filling-field");

	return {
		nameInput,
		fields: [createField("Name", nameInput, "Lowercase letters, digits and hyphens. The skill is kept in .focus/skills/name/SKILL.md."), descriptionField, instructionsField],
		read: () => ({ name: nameInput.value.trim(), description: descriptionInput.value, instructions: instructionsInput.value }),
	};
}

function createMCPCommandFields(config) {
	const commandInput = createTextInput(config.command, "npx");
	const argumentsInput = createTextInput((config.args ?? []).join("\n"), "-y\n@modelcontextprotocol/server-github", true);
	const environmentInput = createTextInput(objectToLines(config.env, "="), "GITHUB_TOKEN=$GITHUB_TOKEN", true);
	const argumentsField = createField("Arguments, one per line", argumentsInput);
	const environmentField = createField("Environment, NAME=value per line", environmentInput, secretHint);

	argumentsField.classList.add("filling-field", "short-filling-field");
	environmentField.classList.add("filling-field", "short-filling-field");

	return {
		fields: [createField("Command", commandInput, "It runs with your rights, as any command you run. Use only servers you trust."), argumentsField, environmentField],
		read: () => ({
			command: commandInput.value.trim(),
			args: argumentsInput.value.split("\n").map((line) => line.trim()).filter(Boolean),
			env: linesToObject(environmentInput.value, "="),
		}),
	};
}

function createMCPAddressFields(config) {
	const addressInput = createTextInput(config.url, "http://127.0.0.1:9000/mcp");
	const headersInput = createTextInput(objectToLines(config.headers, ": "), "Authorization: Bearer $DOCS_TOKEN", true);
	const headersField = createField("Headers, Name: value per line", headersInput, secretHint);

	headersField.classList.add("filling-field", "short-filling-field");

	return {
		fields: [createField("URL", addressInput, "Use only servers you trust."), headersField],
		read: () => ({ url: addressInput.value.trim(), headers: linesToObject(headersInput.value, ":") }),
	};
}

const mcpNameHint = "Its tools are offered to the model as name__tool.";

function showMCPForm(status) {
	const config = status ? structuredClone(status.config) : {};
	mcpPage.isFormShown = true;

	const nameInput = createTextInput(status?.name, "github");
	const command = createMCPCommandFields(config);
	const address = createMCPAddressFields(config);
	const approveSwitch = createCheckbox(config.approve !== false, () => {});
	const startTimeoutInput = createTimeoutInput(config.start_timeout, limitsSettings.mcp_start_timeout, 600);
	const callTimeoutInput = createTimeoutInput(config.call_timeout, limitsSettings.mcp_call_timeout, 3600);

	const commandKind = createElement("div", "mcp-kind");
	const commandFields = createElement("div", "mcp-kind-fields");
	const addressFields = createElement("div", "mcp-kind-fields");
	let usesAddress = Boolean(config.url);

	function showKind() {
		commandFields.hidden = usesAddress;
		addressFields.hidden = !usesAddress;
	}

	fillChoiceButtons(commandKind, [{ name: "command", label: "Command" }, { name: "url", label: "URL" }], usesAddress ? "url" : "command", (kindName) => {
		usesAddress = kindName === "url";
		showKind();
	});

	commandFields.append(...command.fields);
	addressFields.append(...address.fields);

	const approveField = createElement("label", "mcp-option");
	approveField.append(approveSwitch, createElement("span", "", "Ask before each call"));

	const buttons = createFormButtons(showMCPList, async () => {
		const name = nameInput.value.trim();
		const configs = currentMCPConfigs();

		if (name !== status?.name && configs[name]) {
			showPanelProblem(mcpPanel, `There is already a server called ${name}.`);
			return null;
		}

		if (status) {
			delete configs[status.name];
		}

		const newConfig = { enabled: config.enabled !== false, approve: approveSwitch.checked };

		if (config.disabled_tools?.length) {
			newConfig.disabled_tools = config.disabled_tools;
		}

		// Empty takes the default from General; the server refuses a value
		// outside the allowed range and says so.
		for (const [key, input] of [["start_timeout", startTimeoutInput], ["call_timeout", callTimeoutInput]]) {
			if (input.value.trim() !== "") {
				newConfig[key] = Number(input.value);
			}
		}

		configs[name] = { ...newConfig, ...(usesAddress ? address.read() : command.read()) };

		return await saveMCPConfigs(configs) ? `MCP server ${name} saved.` : null;
	});

	mcpPanel.replaceChildren(
		createField("Name", nameInput, mcpNameHint),
		commandKind,
		commandFields,
		addressFields,
		approveField,
		createFieldRow(
			createField("Start limit, seconds", startTimeoutInput, "How long it has to start and list its tools. Empty uses the default below the list. 5 to 600."),
			createField("Call limit, seconds", callTimeoutInput, "How long one of its tool calls may take. Empty uses the default below the list. 5 to 3600."),
		),
		buttons,
	);

	showKind();
	nameInput.focus();
}

// A server's own time limit: empty, showing the default as its placeholder,
// until one is set.
function createTimeoutInput(value, defaultSeconds, maxSeconds) {
	const input = createNumberInput(5, maxSeconds, value || undefined);

	input.placeholder = `Default: ${defaultSeconds}`;

	return input;
}

// ----------------------------------------------------------------- Trust

// The Menu tag's colour says whether the user trusts this folder, and the
// Menu's Review opens the trust modal. It lists what trusting turns on, read
// from the files as they are now, so it can be looked through first: a
// cloned repository brings all of it.
const trustTag = document.getElementById("trust-tag");
const trustPanel = document.getElementById("trust-panel");
const trustBody = document.getElementById("trust-body");
const trustActions = document.getElementById("trust-actions");

// Opens the trust popup from elsewhere on the page: the banner, or a call
// that was refused because the folder is not trusted.
function openTrustReview(clickEvent) {
	// The click must not reach the handler that closes popups.
	clickEvent.stopPropagation();

	openPopup(trustPopup);
}

function createReviewButton() {
	const button = createSmallButton("Review and Trust", openTrustReview);

	button.classList.add("review-button");

	return button;
}

document.getElementById("trust-banner-button").addEventListener("click", openTrustReview);

function showTrust(isTrusted) {
	isFolderTrusted = isTrusted;
	document.body.classList.toggle("untrusted", !isTrusted);
	showSettingsTagState();
	document.getElementById("trust-banner").hidden = isTrusted;

	// Once trusted, a refused call can only be asked for again.
	for (const button of document.querySelectorAll(".review-button")) {
		button.hidden = isTrusted;
	}

	skillsPage.showListUnlessForm();

	document.getElementById("trust-text").textContent = isTrusted ? "Folder is trusted" : "Folder is not trusted";
	trustTag.hidden = isTrusted;
	trustForget.hidden = !isTrusted;
	menuTag.dataset.state = isTrusted ? "trusted" : "untrusted";
	menuTag.title = isTrusted
		? "This folder is trusted on this machine"
		: "The model can only read, list and search files until you trust this folder";

	if (!trustPanel.hidden) {
		showTrustAudit();
	}

	// The MCP panel offers Connect only in a trusted folder.
	mcpPage.showListUnlessForm();
}

function createTrustSection(title, items, emptyText) {
	const section = [createElement("h3", "settings-section", title)];

	if (items.length === 0) {
		section.push(createElement("div", "note", emptyText));
	}

	return section.concat(items);
}

function createTrustItem(name, ...lines) {
	const item = createElement("div", "trust-item");
	item.append(createElement("span", "trust-item-name", name));

	for (const line of lines.filter(Boolean)) {
		item.append(line);
	}

	return item;
}

// Only the latest request's answer is drawn: an older one may come later.
let trustAuditRequest = 0;

async function showTrustAudit() {
	const request = ++trustAuditRequest;
	const trust = await getFromFocus("/trust", "json");

	if (request !== trustAuditRequest) {
		return;
	}

	if (!trust.isDone) {
		trustBody.replaceChildren(createElement("div", "problem-line", trust.failure));
		trustActions.replaceChildren();
		return;
	}

	const audit = trust.value;

	const introduction = audit.trusted
		? "Trusted on this machine: the model can run commands, change files, and use the AGENTS.md, skills and MCP servers below."
		: "Until you trust this folder, the model can only read, list and search its files. Trusting it turns on everything below from the next turn, so look through it first.";

	const instructionsItems = audit.instructions ? [createElement("pre", "trust-text", audit.instructions)] : [];

	const skillItems = audit.skills.map((skill) => createTrustItem(
		skill.name,
		createElement("span", "", skill.description),
		skill.files.length > 0 ? createElement("pre", "code-line", `Files: ${skill.files.join(", ")}`) : null,
		skill.problem ? createElement("span", "problem-line", skill.problem) : null,
	));

	const serverItems = audit.mcp_servers.map((server) => {
		const names = [...(server.env_names ?? []).map((name) => `env ${name}`), ...(server.header_names ?? []).map((name) => `header ${name}`)];

		return createTrustItem(
			server.name + (server.enabled ? "" : " (off)"),
			createElement("pre", "code-line", server.url ?? server.command.join(" ")),
			names.length > 0 ? createElement("span", "note", names.join(", ")) : null,
			server.asks ? null : createElement("span", "trust-warning", "Its calls run without asking."),
		);
	});

	const promptItems = audit.prompts.map((prompt) => createTrustItem(
		`${prompt.title}, from .focus/prompts/${prompt.file}`,
		createElement("pre", "trust-text", prompt.override),
	));

	const settingItems = [];

	if (audit.allow_rules.length > 0) {
		settingItems.push(createElement("span", "trust-warning", audit.trusted
			? "These calls run without asking:"
			: "Once this folder is trusted, these calls would run without asking:"));
		settingItems.push(createElement("pre", "trust-text", audit.allow_rules.join("\n")));
	}

	if (audit.server_url) {
		settingItems.push(createElement("span", "trust-warning", audit.trusted
			? `The config sends the conversation to ${audit.server_url}, unless Focus was started with another address.`
			: `The config sends the conversation to ${audit.server_url} once this folder is trusted.`));
	}

	const trustButton = createSmallButton(audit.trusted ? "Forget" : "Trust This Folder", async () => {
		const result = await setFolderTrust(!audit.trusted);

		if (result.isDone) {
			closePopup(trustPopup);
		} else {
			showPanelProblem(trustActions.parentElement, result.failure);
		}
	});

	// What the model may do cannot change in the middle of a turn.
	trustButton.disabled = turnRunning;

	if (audit.trusted) {
		trustButton.classList.add("danger-button");
	} else {
		trustButton.classList.remove("secondary");
	}

	const waitNote = turnRunning
		? createElement("span", "note", audit.trusted ? "You can take the trust back once this turn ends." : "You can trust the folder once this turn ends.")
		: null;

	trustActions.replaceChildren(...[waitNote, trustButton].filter(Boolean));

	trustBody.replaceChildren(
		createElement("p", "settings-intro", introduction),
		...createTrustSection("AGENTS.md", instructionsItems, "None."),
		...createTrustSection("Skills", skillItems, "None."),
		...createTrustSection("MCP servers", serverItems, "None. Servers also need Connect in the MCP panel."),
		...createTrustSection("Custom prompts", promptItems, "None: the built-in prompts are used."),
		...(settingItems.length > 0 ? createTrustSection("Settings", settingItems, "") : []),
		...(audit.can_remember ? [] : [createElement("div", "trust-warning", "This machine has no /etc/machine-id, so trust lasts until Focus stops.")]),
	);
}

const trustPopup = addPopup({
	button: trustTag,
	panel: trustPanel,
	area: document.getElementById("trust"),
	onOpen: showTrustAudit,
});

document.getElementById("trust-close").addEventListener("click", () => closePopup(trustPopup));

// Forget takes the trust back from the Menu, without the modal: there is
// nothing to look through first. Not in the middle of a turn, as what the
// model may do cannot change then.
trustForget.addEventListener("click", async () => {
	closePopup(menuPopup);

	const result = await setFolderTrust(false);

	if (!result.isDone) {
		notify(result.failure, true);
	}
});

// Trust is given in the modal and taken back there or from the Menu; either
// way the page says what it changed.
async function setFolderTrust(isTrusted) {
	const result = await postAction(isTrusted ? "/trust" : "/untrust");

	if (result.isDone) {
		notify(isTrusted ? "Folder trusted: everything turns on from the next turn." : "This folder is no longer trusted: the model can only read, list and search files.");
	}

	return result;
}

// Opened from the Menu, the click must not reach the handler that closes
// popups clicked away from, as the modal is not inside the Menu.
trustTag.addEventListener("click", (event) => event.stopPropagation());

// ------------------------------------------------------------ File viewer

// A path the model wrote opens the file here, read-only, at the lines it
// named. It has no tag of its own: openPopup opens it.
const fileViewer = document.getElementById("file-viewer");
const fileViewerBody = document.getElementById("file-viewer-body");
const fileViewerMark = document.getElementById("file-viewer-mark");
const fileViewerLineHeight = 20;
const fileViewerTopPadding = 10;

const fileViewerPopup = addPopup({ panel: fileViewer, area: fileViewer });

document.getElementById("file-viewer-close").addEventListener("click", () => closePopup(fileViewerPopup));

// Only the file asked for last is shown, however the answers come back.
let fileViewerRequest = 0;

async function openFileViewer({ path, line, endLine }) {
	const request = ++fileViewerRequest;
	const file = await getFromFocus(`/file?path=${encodeURIComponent(path)}`);

	if (request !== fileViewerRequest) {
		return;
	}

	if (!file.isDone) {
		notify(`${path}: ${file.failure}`, true);
		return;
	}

	const text = file.value;

	const lines = text.replace(/\n$/, "").split("\n");

	document.getElementById("file-viewer-title").textContent = line ? `${path}:${line}${endLine > line ? `-${endLine}` : ""}` : path;
	document.getElementById("file-viewer-gutter").textContent = lines.map((_, position) => position + 1).join("\n");
	const fileViewerCode = document.getElementById("file-viewer-code");

	showCode(fileViewerCode, lines.join("\n"), languageForPath(path));

	const firstMarked = Math.min(Math.max(line, 1), lines.length);
	const lastMarked = Math.min(Math.max(endLine, firstMarked), lines.length);

	fileViewerMark.hidden = !line;
	fileViewerMark.style.top = `${fileViewerTopPadding + (firstMarked - 1) * fileViewerLineHeight}px`;
	fileViewerMark.style.height = `${(lastMarked - firstMarked + 1) * fileViewerLineHeight}px`;

	// The named line sits a third of the way down, with what leads to it
	// above. The popup shows a moment after it is opened, so the scroll
	// waits for that.
	function scrollToMark() {
		fileViewerBody.scrollTop = line ? (firstMarked - 1) * fileViewerLineHeight - fileViewerBody.clientHeight / 3 : 0;
		fileViewerBody.scrollLeft = 0;
	}

	if (fileViewer.hidden) {
		openPopup(fileViewerPopup, scrollToMark);
	} else {
		scrollToMark();
	}
}

document.addEventListener("open-file", (openEvent) => openFileViewer(openEvent.detail));

// ----------------------------------------------------------------- Tools

// The Tools page turns the built-in tools on and off for this project, in
// both profiles; MCP tools are turned off on the MCP page. A change applies
// from the next turn.
const toolsPanel = document.getElementById("tools-panel");

let disabledToolNames = [];

// The server sends the built-in tools with the texts the Tools page shows,
// so the page keeps no list of its own.
let toolDescriptions = [];

function showToolsStatus(tools, disabledNames) {
	toolDescriptions = tools;
	builtInTools = tools.map((tool) => tool.name);
	disabledToolNames = disabledNames;

	showToolsList();
}

async function changeTool(name, isEnabled) {
	const disabled = isEnabled
		? disabledToolNames.filter((candidate) => candidate !== name)
		: [...disabledToolNames, name];

	if (!await postOrShowProblem(toolsPanel, "/tools", { disabled }, showToolsList)) {
		return;
	}

	notify(`The ${name} tool is ${isEnabled ? "on" : "off"} from the next turn.`);
}

// The fetch settings: the contact fetch gives Wikimedia sites, which block
// clients that do not name themselves, and the memory for the cache of
// fetched pages and searches. The Web page's Save sends both.
let fetchSettings = { contact: "", cache_mb: 100 };
let imagesSettings = { max_side: 1280 };

// A number field starts at its setting's value, so the first settings to
// arrive count as unedited and replace it.
function createNumberInput(min, max, value, step = 1) {
	const input = createElement("input");

	input.type = "number";
	input.min = String(min);
	input.max = String(max);
	input.step = String(step);
	input.value = value === undefined ? "" : String(value);

	return input;
}

// The whole number a field holds when it differs from the saved one; none
// while it is empty or not a whole number, so Save stays off.
function readIntegerChange(input, savedValue) {
	const value = Number(input.value);

	return input.value !== "" && Number.isInteger(value) && value !== savedValue ? value : undefined;
}

const imageSideInput = createNumberInput(0, 8192, imagesSettings.max_side);

// The limits setting: how long turns run, when to compact, the model's
// temperature and reply length, and what the tools may take and return.
// Each field is built from this list and placed in its section of the
// General page. An optional field may be left empty, which saves none.
const limitFields = [
	{ key: "max_rounds", label: "Model calls per turn", min: 5, max: 500, fallback: 50, hint: "A turn that makes this many model calls without a final answer stops, and Continue starts another." },
	{ key: "subagent_rounds", label: "Calls per subagent task", min: 5, max: 200, fallback: 25, hint: "A subagent that reaches this many model calls stops and answers with what it has." },
	{ key: "compact_at", label: "Compact at, % of context", min: 40, max: 85, fallback: 80, hint: "When the conversation fills this much of the context, old tool output is dropped, and the conversation summarised if that is not enough. Lower leaves more room; higher keeps more." },
	{ key: "temperature", label: "Temperature", min: 0, max: 2, step: 0.05, fallback: null, isOptional: true, placeholder: "Server's", hint: "Empty leaves it to the model server, which uses its command line or the model's own recommendation; best for thinking models, which can loop at a low one. Lower is more predictable." },
	{ key: "reply_tokens", label: "Reply limit, tokens", min: 1024, max: 262144, fallback: 32768, hint: "The longest reply the model may write, reasoning included, so that a model caught in a loop stops. A cut reply is noted to the model, which goes on." },
	{ key: "output_kb", label: "Output limit, KB", min: 2, max: 64, fallback: 8, hint: "A longer result comes in parts, and the model reads on. Higher shows the model more at once, and fills a small context faster. A skill comes in parts of at least 8 KB." },
	{ key: "shell_timeout", label: "Command limit, seconds", min: 10, max: 3600, fallback: 120, hint: "A command still running after this long is stopped." },
	{ key: "search_results", label: "Search results", min: 1, max: 20, fallback: 8, hint: "How many results focus__web_search returns." },
	{ key: "mcp_start_timeout", label: "Start limit, seconds", min: 5, max: 600, fallback: 90, hint: "How long an MCP server has to start and list its tools. A server can set its own in its form." },
	{ key: "mcp_call_timeout", label: "Call limit, seconds", min: 5, max: 3600, fallback: 120, hint: "How long an MCP tool call may take. A server can set its own in its form." },
];

let limitsSettings = Object.fromEntries(limitFields.map((field) => [field.key, field.fallback]));
const limitInputs = {};

for (const field of limitFields) {
	limitInputs[field.key] = createNumberInput(field.min, field.max, limitsSettings[field.key] ?? undefined, field.step);
	limitInputs[field.key].placeholder = field.placeholder ?? "";
}

function limitField(key) {
	const field = limitFields.find((candidate) => candidate.key === key);

	return createField(field.label, limitInputs[key], `${field.hint} ${field.min} to ${field.max}.`);
}

// What a Save of the given limits would send: every limit when one of them
// changed, as the server checks them together, with the saved value for the
// rest. Nothing while one of the given fields is empty or not a number.
function changedLimitsSettings(keys) {
	const values = { ...limitsSettings };

	for (const field of limitFields.filter((candidate) => keys.includes(candidate.key))) {
		const input = limitInputs[field.key];
		const value = Number(input.value);

		if (input.value === "" && field.isOptional) {
			values[field.key] = null;
			continue;
		}

		if (input.value === "" || !Number.isFinite(value) || (field.step === undefined && !Number.isInteger(value))) {
			return {};
		}

		values[field.key] = value;
	}

	return keys.some((key) => values[key] !== limitsSettings[key]) ? values : {};
}

function showLimitsSettings(settings) {
	const previous = limitsSettings;

	limitsSettings = Object.fromEntries(limitFields.map((field) => [field.key, settings[field.key] ?? field.fallback]));

	for (const field of limitFields) {
		keepUnlessEdited(limitInputs[field.key], String(previous[field.key] ?? ""), String(limitsSettings[field.key] ?? ""));
	}

	refreshSaveBars();
}

function showImagesSettings(settings) {
	const previous = imagesSettings;

	imagesSettings = { max_side: settings.max_side ?? 0 };
	showSavedFields("images", previous);
}

const fetchContactInput = createTextInput("", "https://example.org/you or you@example.org");
const cacheSizeInput = createNumberInput(0, 4096, fetchSettings.cache_mb);

function showFetchSettings(settings) {
	const previous = fetchSettings;

	fetchSettings = { contact: settings.contact ?? "", cache_mb: settings.cache_mb ?? 0 };
	showSavedFields("fetch", previous);
}

function createFetchFields() {
	return [
		createField("Contact for Wikimedia sites", fetchContactInput, "Wikipedia and its sister sites block fetches that do not name a contact. A URL or an email address; it is sent only to them."),
		createFieldRow(createField("Cache, MB", cacheSizeInput, "Fetched pages and searches are kept in memory for 10 minutes, or as long as the page's headers allow, up to a day; the oldest go first when it is full. 0 turns it off.")),
	];
}

// A field shows the newly saved value, unless the user has changed it since
// the last one: then it keeps what they typed until they save.
function keepUnlessEdited(input, previousValue, savedValue) {
	if (input.value === previousValue) {
		input.value = savedValue;
	}
}

// The action bar of every page that edits text or fields: Save is on while
// they differ from what is saved, and Enter in a one-line field saves too.
// A save that fails shows why in the bar the button is in, which for the MCP
// defaults is the list's.
function createSaveBar(inputs, isChanged, save, label = "Save") {
	const bar = createElement("div", "page-actions");

	function refresh() {
		saveButton.disabled = !isChanged();
	}

	const saveButton = createButton(label, "small-button", async () => {
		saveButton.disabled = true;
		saveButton.parentElement.querySelector(".panel-problem")?.remove();
		await save();
		refresh();
	});

	saveButton.disabled = true;

	for (const input of inputs) {
		input.addEventListener(input.type === "checkbox" ? "change" : "input", refresh);

		if (input.tagName === "INPUT" && input.type !== "checkbox") {
			input.addEventListener("keydown", (event) => {
				if (event.key === "Enter" && !saveButton.disabled) {
					saveButton.click();
				}
			});
		}
	}

	bar.append(saveButton);

	return { bar, button: saveButton, refresh };
}

// ------------------------------------------------------------ Welcome

// A folder without .focus shows only the welcome card: nothing is written
// there until the user chooses to use Focus in it.
const welcome = document.getElementById("welcome");
const welcomeModel = document.getElementById("welcome-model");
const welcomeInstructions = document.getElementById("welcome-instructions");
const welcomeInstructionsNote = document.getElementById("welcome-instructions-note");
const initButton = document.getElementById("init-button");
let isFolderInitialized = true;

function showFolderState(isInitialized) {
	const wasInitialized = isFolderInitialized;

	isFolderInitialized = isInitialized;
	document.body.classList.toggle("uninitialized", !isInitialized);
	welcome.hidden = isInitialized;

	if (!isInitialized) {
		document.getElementById("welcome-path").textContent = projectPath.textContent;
		showModelStatus();
		showWelcomeInstructions();
		showWelcomeSkills();
	} else if (!wasInitialized) {
		inputText.focus();
	}
}

// ------------------------------------------------------------ Availability

// The page needs Focus, and Focus needs the model server. While either is
// missing the page shows only the waiting card, and comes back by itself.
let isFocusConnected = false;
let isAccessRefused = false;
let modelStatus = { state: "checking", server_url: "" };
let knownModelName = "";

function showModelStatus() {
	const serverURL = modelStatus.server_url;
	const model = modelStatus.model;
	const modelText = knownModelName || "Ready";

	welcomeModel.textContent = `${modelText}, at ${serverURL}.`;

	// The tag says at a glance what matters while working: that the model
	// sleeps, or that it cannot use tools. The popup has the rest.
	modelTag.hidden = !knownModelName;
	modelTag.textContent = knownModelName + (model?.sleeping ? " · Sleeping" : "");
	modelTag.classList.toggle("lacks-tools", Boolean(model?.lacks_tools));
	modelTag.title = model?.lacks_tools ? "This model cannot use tools: open for more" : "The model and its server";

	showModelDetails();
	showEffortChoice();
	showAvailability();
}

// Everything the model server says of its model, in the tag's popup.
function showModelDetails() {
	const model = modelStatus.model;
	const details = document.getElementById("model-details");
	const note = document.getElementById("model-note");
	const rows = [["Server", modelStatus.server_url]];

	if (model) {
		const toolsRow = ["Tools", model.lacks_tools ? "Not supported" : "Supported", model.lacks_tools ? "lacks-tools" : ""];

		rows.unshift(["Name", model.name], ["Quantization", model.type]);
		rows.push(
			["Context", model.context_size ? `${numberFormat.format(model.context_size)} tokens` : ""],
			["Conversations at once", model.slots ? String(model.slots) : ""],
			toolsRow,
			["Images", model.vision ? "Supported" : "Not supported"],
			["Reasoning effort", model.effort_levels?.length ? model.effort_levels.map(effortName).join(", ") : "Not supported"],
			["Slot save", model.slot_save === undefined ? "" : (model.slot_save ? "Supported" : "Not supported")],
			["State", model.sleeping ? "Sleeping" : "Awake"],
			["Build", model.build],
		);
	}

	details.replaceChildren();

	for (const [label, value, className] of rows) {
		if (!value) {
			continue;
		}

		// A long value is cut to the popup's width; its tooltip has it whole.
		const row = createPairRow(label, value, undefined, className);
		row.lastChild.title = value;
		details.append(row);
	}

	const notes = [];

	if (model?.lacks_tools) {
		notes.push("This model's chat template has no place for tools, so the model can only talk: it cannot read or change anything. Start llama-server with --jinja, or use another model.");
	}

	if (model?.sleeping) {
		notes.push("The server unloaded the model while it was unused, so the first reply is slow while it loads again.");
	}

	note.hidden = notes.length === 0;
	note.textContent = notes.join(" ");
}

// While the model server is silent, the waiting card can point Focus at
// another one. Only a trusted folder uses a saved address, and an address
// given when Focus started wins over it, so the card says what to do then.
const waitingServerForm = document.getElementById("waiting-server");
const waitingServerInput = document.getElementById("waiting-server-url");

function canChooseServer() {
	return !connectionSettings.server_from_argument;
}

function serverChoiceNote(state) {
	if ((state !== "unreachable" && state !== "failing") || canChooseServer()) {
		return "";
	}

	return "\nFocus was started with this address: start it again with another,\nor without one to use the saved address.";
}

function showWaitingServerField(isShown) {
	const wasShown = !waitingServerForm.hidden;

	waitingServerForm.hidden = !(isShown && canChooseServer());

	// Filled once when it appears, so a check every few seconds does not
	// replace what the user is typing.
	if (!waitingServerForm.hidden && !wasShown) {
		waitingServerInput.value = modelStatus.server_url ?? "";
	}
}

waitingServerForm.addEventListener("submit", async (submitEvent) => {
	submitEvent.preventDefault();

	const result = await postOrNotify("/connection", { server_url: waitingServerInput.value.trim(), use_now: true });

	if (!result.isDone) {
		return;
	}

	notify(`Connecting to ${waitingServerInput.value.trim()}…`);
});

function showAvailability() {
	const { state, detail, server_url: serverURL } = modelStatus;

	const modelWaits = {
		checking: ["Connecting to the model server…", `Asking ${serverURL}.`],
		loading: ["The model server is loading the model…", `${serverURL} answers, and is not ready yet.`],
		unreachable: ["Waiting for the model server…", `Cannot reach the model server at ${serverURL}.\nStart it or connect to another address.`],
		failing: ["The model server is failing", `${serverURL} answered ${detail}.\nCheck its output; this page comes back once it recovers.`],
	};

	let wait = null;

	if (isAccessRefused) {
		wait = ["This browser is not let in", "Open the link Focus printed when it started."];
	} else if (!isFocusConnected) {
		wait = ["Waiting for Focus…", `Cannot reach Focus at ${location.host}. Start it again.`];
	} else if (state !== "ready") {
		wait = modelWaits[state] ?? [state, ""];
	}

	const wasWaiting = document.body.classList.contains("waiting");

	document.body.classList.toggle("waiting", Boolean(wait));

	if (wait) {
		document.getElementById("waiting-title").textContent = wait[0];
		document.getElementById("waiting-detail").textContent = wait[1] + serverChoiceNote(state);
	}

	showWaitingServerField(Boolean(wait) && isFocusConnected && !isAccessRefused && (state === "unreachable" || state === "failing"));

	if (!wait && wasWaiting && isFolderInitialized) {
		inputText.focus();
	}
}

async function showWelcomeInstructions() {
	const text = (await getFromFocus("/instructions")).value ?? "";

	welcomeInstructions.textContent = text;
	welcomeInstructions.hidden = !text.trim();
	welcomeInstructionsNote.textContent = text.trim()
		? "This folder has one; the model will follow it:"
		: "There is none. Add one later in Settings, to tell the model how this project works.";
}

// The skills a new project most often wants are ticked to begin with.
const welcomeSkillNames = new Set(["init", "plan", "debug", "commit-message"]);
const welcomeSkills = document.getElementById("welcome-skills");

async function showWelcomeSkills() {
	const templates = await loadSkillTemplates();

	welcomeSkills.replaceChildren(...templates.map((template) => {
		const choice = createElement("label", "toggle");
		const box = createElement("input");

		box.type = "checkbox";
		box.value = template.name;
		box.checked = welcomeSkillNames.has(template.name);
		choice.title = template.description;
		choice.append(box, createElement("span", "", template.name));

		return choice;
	}));
}

initButton.addEventListener("click", async () => {
	const chosenSkills = [...welcomeSkills.querySelectorAll("input:checked")].map((box) => box.value);

	initButton.disabled = true;
	const result = await postAction("/init");
	initButton.disabled = false;

	if (!result.isDone) {
		notify(result.failure, true);
		return;
	}

	for (const name of chosenSkills) {
		const added = await postAction("/skill", { action: "template", name });

		if (!added.isDone) {
			notify(`Skill ${name}: ${added.failure}`, true);
		}
	}
});

// ------------------------------------------------------------ Connection

// The model server and the page's address, as saved in the config. The
// model server applies at once; the address from the next start.
let connectionSettings = { server_url: "", server_url_in_use: "", server_from_argument: false, listen: "", trusted: false };
const serverURLInput = createTextInput("", "http://127.0.0.1:8080");
const listenInput = createTextInput("", "127.0.0.1:7878");

// Its label carries a hint that changes with the settings, so it is kept.
const serverURLField = createField("Model server", serverURLInput);

// The plain fields of the connection, Web and images settings. Each is
// sent when it differs from its saved value: a text field trimmed, a number
// field only as a whole number.
const plainFields = [
	{ input: serverURLInput, group: "connection", key: "server_url" },
	{ input: listenInput, group: "connection", key: "listen" },
	{ input: fetchContactInput, group: "fetch", key: "contact" },
	{ input: cacheSizeInput, group: "fetch", key: "cache_mb", isNumber: true },
	{ input: imageSideInput, group: "images", key: "max_side", isNumber: true },
];

function savedSettings(group) {
	return { connection: connectionSettings, fetch: fetchSettings, images: imagesSettings }[group];
}

function fieldsOf(group, keys) {
	return plainFields.filter((field) => field.group === group && (!keys || keys.includes(field.key)));
}

// What a Save of a group's fields, or of some of them, would send: only
// those that differ from the config.
function changedFields(group, keys) {
	const change = {};

	for (const field of fieldsOf(group, keys)) {
		const saved = savedSettings(group)[field.key];
		const typed = field.input.value.trim();
		const value = field.isNumber ? readIntegerChange(field.input, saved) : typed !== saved ? typed : undefined;

		if (value !== undefined) {
			change[field.key] = value;
		}
	}

	return change;
}

// A field the user changed and has not saved keeps what they typed.
function showSavedFields(group, previous) {
	for (const field of fieldsOf(group)) {
		keepUnlessEdited(field.input, String(previous[field.key]), String(savedSettings(group)[field.key]));
	}

	refreshSaveBars();
}

function showConnection(settings) {
	const previous = connectionSettings;

	connectionSettings = settings;
	showAvailability();
	showSavedFields("connection", previous);

	if (settings.server_from_argument) {
		setHint(serverURLField.firstChild, `Focus was started with ${settings.server_url_in_use}, which it uses until it is started without an address.`);
	} else if (settings.server_url_in_use !== settings.server_url.replace(/\/+$/, "")) {
		setHint(serverURLField.firstChild, `In use: ${settings.server_url_in_use}. The saved address is used once this folder is trusted.`);
	} else {
		setHint(serverURLField.firstChild, "Changes apply from the next message.");
	}
}

// The Model and General pages, and the limits under the Tools and MCP
// lists, each save their own fields. A Save sends only what its page shows;
// the limits it does not show go with their saved values, as the server
// takes the limits together. A refusal stops there and shows beside Save.
const modelFields = document.getElementById("model-fields");
const generalFields = document.getElementById("general-fields");
const modelLimitKeys = ["max_rounds", "subagent_rounds", "compact_at", "temperature", "reply_tokens"];
const toolLimitKeys = ["output_kb", "shell_timeout", "search_results"];
const mcpLimitKeys = ["mcp_start_timeout", "mcp_call_timeout"];

function limitInputsFor(keys) {
	return keys.map((key) => limitInputs[key]);
}

function hasChanges(changes) {
	return changes.some(([, change]) => Object.keys(change).length > 0);
}

// Posts each change that holds something, in order, and reports whether
// all were taken.
async function saveChanges(changes, problemPlace) {
	for (const [path, change] of changes) {
		if (Object.keys(change).length === 0) {
			continue;
		}

		if (!await postOrShowProblem(problemPlace, path, change)) {
			return false;
		}
	}

	return true;
}

function modelChanges() {
	return [
		["/connection", changedFields("connection", ["server_url"])],
		["/limits", changedLimitsSettings(modelLimitKeys)],
		["/images", changedFields("images")],
	];
}

function generalChanges() {
	return [
		["/connection", changedFields("connection", ["listen"])],
		["/fetch", changedFields("fetch")],
	];
}

const modelSaveBar = createSaveBar([serverURLInput, imageSideInput, ...limitInputsFor(modelLimitKeys)], () => hasChanges(modelChanges()), async () => {
	if (await saveChanges(modelChanges(), modelFields)) {
		notify("Settings saved.");
	}
});

const generalSaveBar = createSaveBar([listenInput, fetchContactInput, cacheSizeInput], () => hasChanges(generalChanges()), async () => {
	const { listen } = changedFields("connection", ["listen"]);

	if (await saveChanges(generalChanges(), generalFields)) {
		notify(listen === undefined ? "Settings saved." : `Settings saved. Focus listens on ${listen} from its next start.`);
	}
});

// A list page's limits, above its list so a long list does not hide them.
// Their Save sits in the page's bar, which stays at the bottom however
// long the list, beside the list's own actions.
function createLimitsSection(keys, heading, panel, saveLabel, doneText) {
	const section = createElement("div", "settings-fields settings-subsection");
	section.append(createElement("h3", "settings-section", heading), createFieldRow(...keys.map(limitField)));

	const saveBar = createSaveBar(limitInputsFor(keys), () => Object.keys(changedLimitsSettings(keys)).length > 0, async () => {
		if (await saveChanges([["/limits", changedLimitsSettings(keys)]], panel)) {
			notify(doneText);
		}
	}, saveLabel);

	return { section, saveBar };
}

// The limits on what the tools take and return, and the time limits an MCP
// server takes unless it sets its own.
const { section: toolsLimits, saveBar: toolsLimitsSaveBar } = createLimitsSection(toolLimitKeys, "Limits", toolsPanel, "Save Limits", "Limits saved.");
const { section: mcpDefaults, saveBar: mcpDefaultsSaveBar } = createLimitsSection(mcpLimitKeys, "Defaults", mcpPanel, "Save Defaults", "Defaults saved.");
const toolsListHeading = createElement("h3", "settings-section", "Built-in tools");
const mcpListHeading = createElement("h3", "settings-section", "Servers");

// The MCP page starts on its list, with the defaults below it.
showMCPStatus([]);

function refreshSaveBars() {
	for (const saveBar of [modelSaveBar, generalSaveBar, toolsLimitsSaveBar, mcpDefaultsSaveBar]) {
		saveBar.refresh();
	}
}

// Edits left unsaved are dropped when Settings closes.
function resetSettingsInputs() {
	for (const field of plainFields) {
		field.input.value = String(savedSettings(field.group)[field.key]);
	}

	for (const field of limitFields) {
		limitInputs[field.key].value = String(limitsSettings[field.key]);
	}

	refreshSaveBars();
}

modelFields.append(
	createElement("h3", "settings-section", "Server"),
	serverURLField,
	createElement("h3", "settings-section", "Turns"),
	createFieldRow(...["max_rounds", "subagent_rounds", "compact_at"].map(limitField)),
	createElement("h3", "settings-section", "Replies"),
	createFieldRow(...["temperature", "reply_tokens"].map(limitField)),
	createElement("h3", "settings-section", "Images"),
	createFieldRow(createField("Longest side, pixels", imageSideInput, "A pasted image larger than this is scaled down before it is sent: a full-HD screenshot costs about 2,000 tokens, one at 1280 about 900. 0 sends images as they are.")),
	modelSaveBar.bar,
);

generalFields.append(
	createElement("h3", "settings-section", "Page"),
	createField("Page address", listenInput, "Used from the next start; this machine only."),
	createElement("h3", "settings-section", "Web"),
	...createFetchFields(),
	generalSaveBar.bar,
);

function showToolsList() {
	const rows = sortedByName(toolDescriptions).map((tool) => {
		const { row } = createPanelRow(tool.name, !disabledToolNames.includes(tool.name), "tool", (isChecked) => changeTool(tool.name, isChecked));

		setHint(row.querySelector(".panel-row-name"), `${tool.summary} ${tool.approval}`);
		return row;
	});

	toolsPanel.replaceChildren(toolsLimits, toolsListHeading, ...rows, toolsLimitsSaveBar.bar);
}

// --------------------------------------------------------------- Prompts

// The Prompts page edits the four prompts: each profile's system prompt,
// compaction's and the subagents'. Saving writes an override to
// .focus/prompts; Use Built-in removes it. Overrides apply from the next
// turn, and only in a trusted folder.
const promptsTag = document.getElementById("prompts-tag");
const promptsPanel = document.getElementById("prompts-panel");

const promptNotes = {
	system: "Build's system prompt, sent first in every request. {{dir}} becomes the project's path; AGENTS.md and the skills list follow it. A change makes the model read the whole conversation again once.",
	research: "Research's system prompt, sent first in every request. {{dir}} becomes the project's path; AGENTS.md and the skills list follow it. A change makes the model read the whole conversation again once.",
	compaction: "Asks for the summary that replaces older messages when the context fills up. A prompt that does not ask for a faithful summary ruins compaction.",
	subagent: "The system prompt of a subagent, followed by AGENTS.md. {{dir}} becomes the project's path. Its task is its only message.",
};

let promptList = [];
let arePromptOverridesUsed = false;
let chosenPromptName = "system";

// What was typed into each prompt and not saved, kept while Settings is open
// so that choosing another prompt does not lose it.
const promptDrafts = new Map();

async function loadPrompts() {
	const prompts = await getFromFocus("/prompts", "json");

	if (!prompts.isDone) {
		promptsPanel.replaceChildren(createElement("div", "problem-line", prompts.failure));
		return;
	}

	promptList = prompts.value.prompts;
	arePromptOverridesUsed = prompts.value.trusted;

	showPromptEditor();
}

function showPromptEditor() {
	const prompt = promptList.find((candidate) => candidate.name === chosenPromptName);
	const choices = createElement("div", "prompt-choices");
	const promptChoices = promptList.map((candidate) => ({ name: candidate.name, label: candidate.title + (candidate.override ? " (Custom)" : "") }));

	fillChoiceButtons(choices, promptChoices, chosenPromptName, (promptName) => {
		chosenPromptName = promptName;
		showPromptEditor();
	});

	const parts = [choices];

	const promptText = createElement("textarea", "prompt-text");
	const savedText = prompt.override || prompt.default;

	promptText.spellcheck = false;
	promptText.value = promptDrafts.get(prompt.name) ?? savedText;

	// The user should know whether they edit a custom prompt or the built-in
	// one, and whether their text still differs from it.
	const sourceLine = createElement("div", "prompt-source");
	const sourceText = createElement("span", "", prompt.override ? `Custom, from .focus/prompts/${prompt.file}.` : "Built in.");
	const changedMark = createElement("span", "changed-mark", "Changed, not saved");

	changedMark.hidden = promptText.value === savedText;
	sourceLine.append(sourceText, changedMark);
	parts.push(createElement("div", "note", promptNotes[prompt.name]), sourceLine);

	if (prompt.override && !arePromptOverridesUsed) {
		parts.push(createElement("div", "trust-warning", "Not used until this folder is trusted: the built-in prompt is used instead."));
	}

	async function savePrompt(content, doneText) {
		if (!await postOrShowProblem(promptsPanel, "/prompts", { name: prompt.name, content })) {
			return;
		}

		promptDrafts.delete(prompt.name);
		notify(doneText);
		await loadPrompts();
	}

	const saveBar = createSaveBar([promptText], () => promptText.value !== savedText, () => savePrompt(promptText.value, `${prompt.title} prompt saved; it applies from the next turn.`));

	promptText.addEventListener("input", () => {
		changedMark.hidden = promptText.value === savedText;
		promptDrafts.set(prompt.name, promptText.value);
	});

	if (prompt.override) {
		const builtInButton = createButton("Use Built-in", "remove-button", () => {
			if (confirm(`Delete the custom ${prompt.title.toLowerCase()} prompt and use the built-in one?`)) {
				savePrompt("", `The ${prompt.title.toLowerCase()} prompt is the built-in one again.`);
			}
		});

		saveBar.bar.prepend(builtInButton, createElement("div", "spacer"));
	}

	promptsPanel.replaceChildren(...parts, promptText, saveBar.bar);
	saveBar.refresh();
}

// ---------------------------------------------------------------- Skills

// The Skills tab in Settings shows how many skills the model is offered, and
// its page turns them on and off, adds, changes and removes them. The server
// writes each change to .focus/skills and the config file.
const skillsPanel = document.getElementById("skills-panel");

// What the server last said about each skill.
let skillStatuses = [];

// Whether the form is shown, so a new list does not replace it.
const skillsPage = createListPage(skillsPanel, () => showSkillsList());

function showSkillsStatus(skills) {
	skillStatuses = skills ?? [];

	if (skillStatuses.some((skill) => skill.enabled && skill.problem)) {
		skillsTag.dataset.state = "failed";
	} else {
		delete skillsTag.dataset.state;
	}

	showSettingsTagState();

	skillsPage.showListUnlessForm();
}

// Sends one change and reports whether the server took it. A refusal is
// shown at the bottom of the panel.
function changeSkill(change) {
	return skillsPage.postChange("/skill", change);
}

function showSkill(skill) {
	const { row, heading } = createPanelRow(skill.name, skill.enabled, "skill", (isChecked) => {
		changeSkill({ action: isChecked ? "enable" : "disable", name: skill.name });
	});

	// The description is a hint on the name, to keep the list short.
	setHint(heading.querySelector(".panel-row-name"), skill.description);

	if (skill.problem) {
		const problem = createElement("span", "row-problem", "cannot be used");

		setHint(problem, skill.problem);
		heading.append(problem);
	}

	heading.append(createElement("div", "spacer"));

	heading.append(createRemoveButton(
		`Remove the skill ${skill.name}? Its folder moves to .focus/archive.`,
		() => changeSkill({ action: "remove", name: skill.name }),
		`Skill ${skill.name} removed.`,
	));

	heading.append(createSmallButton("Edit", () => showSkillForm(skill)));

	return row;
}

function showSkillsList() {
	skillsPage.isFormShown = false;
	showPanelList(skillsPanel, sortedByName(skillStatuses).map(showSkill), "No skills yet.", "Add Skill", () => showSkillForm(null), [createSmallButton("Add from Template", showSkillTemplates)]);

	if (!isFolderTrusted && skillStatuses.length > 0) {
		skillsPanel.prepend(createElement("div", "trust-warning", "Not used until this folder is trusted."));
	}
}

// The form to add a skill, or to change one; skill is null for a new one.
// The skills built into Focus, as the server lists them; read once.
let skillTemplates = null;

async function loadSkillTemplates() {
	if (!skillTemplates) {
		skillTemplates = (await getFromFocus("/skill-templates", "json")).value;
	}

	return skillTemplates ?? [];
}

// The templates, one per line: the description is a hint on the name. Add
// copies one as it is; Edit opens it in the form first, to change before
// it is saved.
async function showSkillTemplates() {
	skillsPage.isFormShown = true;

	const templates = await loadSkillTemplates();
	const takenNames = new Set(skillStatuses.map((skill) => skill.name));

	const rows = templates.map((template) => {
		const { row, heading, nameText } = createPanelRow(template.name);

		setHint(nameText, template.description);
		heading.append(createElement("div", "spacer"));

		if (takenNames.has(template.name)) {
			heading.append(createElement("span", "note", "in the project"));
		} else {
			heading.append(createSmallButton("Edit", () => showSkillForm(template, true)));
			heading.append(createSmallButton("Add", async () => {
				if (await changeSkill({ action: "template", name: template.name })) {
					notify(`Skill ${template.name} added.`);

					// The skills list may arrive after this answer, so the row
					// changes here rather than by drawing the list again.
					heading.replaceChildren(nameText, createElement("div", "spacer"), createElement("span", "note", "in the project"));
				}
			}));
		}

		return row;
	});

	showPanelList(skillsPanel, rows, "Focus could not list its templates.", "Back", showSkillsList);
}

function showSkillForm(skill, isNew = false) {
	skillsPage.isFormShown = true;

	const skillFields = createSkillFields(skill);

	const buttons = createFormButtons(showSkillsList, async () => {
		const fields = skillFields.read();
		const isSaved = await changeSkill({ action: "save", original_name: isNew ? "" : skill?.name ?? "", ...fields });

		return isSaved ? `Skill ${fields.name} saved.` : null;
	});

	skillsPanel.replaceChildren(...skillFields.fields, buttons);
	skillFields.nameInput.focus();
}

showSkillsStatus([]);

// -------------------------------------------------------------- Settings

// One modal holds the project's settings, a page for each kind. The texts
// being edited are read when it opens, not on each change of page, so moving
// between pages keeps what was typed until Cancel, Escape or Save.
const settingsTabs = [...document.querySelectorAll("#settings-tabs button")];
const settingsPages = [...document.querySelectorAll(".settings-page")];

// What the project brings with it; an untrusted folder offers only the
// other pages, as the model may not use these yet.
const projectPageNames = ["instructions", "skills", "mcp", "tools", "approvals", "prompts"];
let chosenSettingsPage = "instructions";

function showSettingsPage(pageName) {
	chosenSettingsPage = pageName;

	for (const tab of settingsTabs) {
		tab.classList.toggle("chosen", tab.dataset.page === pageName);
	}

	for (const page of settingsPages) {
		page.hidden = page.dataset.page !== pageName;
	}

	document.getElementById("settings-pages").scrollTop = 0;

	if (pageName === "instructions") {
		instructionsText.focus();
	}
}

const settingsPopup = addPopup({
	button: settingsTag,
	panel: document.getElementById("settings-panel"),
	area: document.getElementById("settings"),
	staysOnClickAway: true,
	onOpen: async () => {
		await Promise.all([loadInstructions(), loadPrompts()]);
		showMCPList();
		showSkillsList();
		showToolsList();
	},
	// Edits left unsaved are dropped on close, as on every other page.
	onClose: () => {
		showMCPList();
		showSkillsList();
		resetSettingsInputs();
		promptDrafts.clear();
		approvalRulesText.value = savedAllowRules.join("\n");
		approvalsPanel.querySelector(".panel-problem")?.remove();
		approvalSaveBar.refresh();
	},
	// Servers waiting for Connect are why the tag is amber, so it opens on them.
	afterShown: () => {
		let pageName = chosenSettingsPage;

		if (isFolderTrusted && mcpTag.dataset.state === "waiting") {
			pageName = "mcp";
		} else if (!isFolderTrusted && projectPageNames.includes(pageName)) {
			pageName = "general";
		}

		showSettingsPage(pageName);
	},
});

for (const tab of settingsTabs) {
	tab.addEventListener("click", () => showSettingsPage(tab.dataset.page));
}

document.getElementById("settings-close").addEventListener("click", () => closePopup(settingsPopup));

// The tag carries what its tabs would say: amber while MCP servers wait to
// be connected, red when a server or a skill fails. Those tabs are hidden in
// an untrusted folder, and so is what they would say.
function showSettingsTagState() {
	const tabStates = [mcpTag.dataset.state, skillsTag.dataset.state];

	if (!isFolderTrusted) {
		delete settingsTag.dataset.state;
	} else if (tabStates.includes("failed")) {
		settingsTag.dataset.state = "failed";
	} else if (tabStates.includes("waiting")) {
		settingsTag.dataset.state = "waiting";
	} else {
		delete settingsTag.dataset.state;
	}

	// The Menu tag carries the same dot, as Settings is inside it.
	if (settingsTag.dataset.state) {
		menuTag.dataset.attention = settingsTag.dataset.state;
	} else {
		delete menuTag.dataset.attention;
	}
}

// The input grows with its text; the stylesheet caps the height.
function fitInputToText() {
	inputText.style.height = "auto";
	inputText.style.height = `${inputText.scrollHeight}px`;
}

inputText.addEventListener("input", fitInputToText);

// The toggles are Focus's to keep, in the project's config file: any change
// is sent whole, and every page shows what Focus sends back.
// The switches as the server last confirmed them, to go back to when it
// refuses a change.
let savedToggles = { thinking: false, reasoning_effort: "" };

function showToggles(toggles) {
	savedToggles = toggles;
	showEffortChoice();
}

// The level the model gets: the saved one when the server lists it, else
// the first it lists, as Focus sends it. None for a template that takes none.
function effectiveEffort() {
	const levels = modelStatus.model?.effort_levels ?? [];

	return levels.includes(savedToggles.reasoning_effort) ? savedToggles.reasoning_effort : (levels[0] ?? "");
}

// The levels in words. Templates name them as they like, so a level not
// listed here is shown as the server gives it, capitalised; what is sent is
// always the template's own word.
const effortNames = {
	none: "None",
	minimal: "Minimal",
	low: "Low",
	medium: "Medium",
	high: "High",
	xhigh: "Extra High",
	max: "Maximum",
};

function effortName(level) {
	return effortNames[level] ?? level.charAt(0).toUpperCase() + level.slice(1);
}

// Thinking and its level are one menu: Off, then a line for each level the
// template takes, or a single On for one that takes none. The button is in
// the accent colour while thinking is on.
function showEffortChoice() {
	const levels = modelStatus.model?.effort_levels ?? [];
	const chosenLevel = effectiveEffort();
	const onName = chosenLevel ? effortName(chosenLevel) : "On";

	effortButton.textContent = `Thinking: ${savedToggles.thinking ? onName : "Off"}`;
	effortButton.classList.toggle("thinking", savedToggles.thinking);
	effortButton.title = savedToggles.thinking
		? "The model reasons before it answers" + (chosenLevel ? `; sent as ${chosenLevel}` : "")
		: "The model answers straight away";

	const offChoice = createThinkingChoice("Thinking: Off", !savedToggles.thinking, () => saveToggles(false));
	const levelChoices = levels.length === 0
		? [createThinkingChoice("Thinking: On", savedToggles.thinking, () => saveToggles(true))]
		: levels.map((level) => {
			const choice = createThinkingChoice(`Thinking: ${effortName(level)}`, savedToggles.thinking && level === chosenLevel, () => saveToggles(true, level));

			choice.title = `Sent to the model as ${level}`;
			return choice;
		});

	effortChoices.replaceChildren(offChoice, createElement("hr", "menu-separator"), ...levelChoices);
}

function createThinkingChoice(label, isChosen, choose) {
	const choice = createButton(label, "menu-item", () => {
		closePopup(effortPopup);
		choose();
	});

	choice.classList.toggle("chosen", isChosen);

	return choice;
}

// A level not chosen just now stays as saved, so one chosen for another
// model comes back when that model does.
async function saveToggles(isThinking, effortLevel = savedToggles.reasoning_effort) {
	const result = await postAction("/toggles", {
		thinking: isThinking,
		reasoning_effort: effortLevel,
	});

	if (!result.isDone) {
		showToggles(savedToggles);
		notify(result.failure, true);
	}
}

const effortPopup = addPopup({
	button: effortButton,
	panel: effortChoices,
	area: effortArea,
});

showEffortChoice();

composer.addEventListener("submit", (submitEvent) => {
	submitEvent.preventDefault();

	if (turnRunning) {
		postAction("/stop");
		return;
	}

	sendMessage();
});

inputText.addEventListener("keydown", (keyEvent) => {
	if (keyEvent.key !== "Enter" || keyEvent.shiftKey || keyEvent.isComposing) {
		return;
	}

	keyEvent.preventDefault();
	sendMessage();
});

connect();
