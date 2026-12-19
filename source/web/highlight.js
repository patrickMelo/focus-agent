"use strict";

// A small syntax highlighter. It does not understand the languages; it
// knows, for each, what its comments, strings and keywords look like, which
// is most of what makes a short piece of code easier to read. Like the
// markdown renderer, it builds elements with text content and never HTML.

function words(text) {
	return new Set(text.split(" "));
}

// Strings that end on their own line, with backslash escapes.
const doubleQuoted = /"(?:\\.|[^"\\\n])*"?/;
const singleQuoted = /'(?:\\.|[^'\\\n])*'?/;

// A single character, as in Go, Rust and C. Kept apart from strings so that
// a Rust lifetime such as 'a is not taken for the start of one.
const characterLiteral = /'(?:\\[^\n]+?|[^'\\\n])'/;

// Each language is described by:
//   keywords, types   words coloured as such
//   lineComment       what starts a comment that runs to the end of the line
//   blockComment      the pair that opens and closes a longer comment
//   strings           patterns for its string literals
//   extras            further patterns, tried first, each with its own kind
//   ignoreCase        keywords are matched whatever their case
const languages = {
	go: {
		keywords: words("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false iota"),
		types: words("any bool byte comparable complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string uint uint8 uint16 uint32 uint64 uintptr"),
		lineComment: "//",
		blockComment: ["/*", "*/"],
		strings: [doubleQuoted, /`[^`]*`?/, characterLiteral],
	},

	javascript: {
		keywords: words("async await break case catch class const continue debugger default delete do else export extends finally for from function get if import in instanceof let new of return set static super switch this throw try typeof var void while with yield true false null undefined"),
		types: words("Array Boolean Date Error Map Number Object Promise RegExp Set String Symbol"),
		lineComment: "//",
		blockComment: ["/*", "*/"],
		strings: [doubleQuoted, singleQuoted, /`(?:\\.|[^`\\])*`?/],
	},

	python: {
		keywords: words("and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield True False None self"),
		types: words("bool bytes dict float frozenset int list object set str tuple"),
		lineComment: "#",
		strings: [/[rRbBfFuU]{0,2}"""[^]*?(?:"""|(?![^]))/, /[rRbBfFuU]{0,2}'''[^]*?(?:'''|(?![^]))/, /[rRbBfFuU]{0,2}"(?:\\.|[^"\\\n])*"?/, /[rRbBfFuU]{0,2}'(?:\\.|[^'\\\n])*'?/],
		extras: [{ kind: "function", pattern: /@[\w.]+/ }],
	},

	shell: {
		keywords: words("case do done elif else esac export fi for function if in local return select then until while"),

		// A # only starts a comment at the start of a word; $# and ${#x} do not.
		extras: [
			{ kind: "comment", pattern: /(?<![^\s;])#.*/ },
			{ kind: "type", pattern: /\$(?:\{[^}\n]*\}|[\w@#?*!$-]+)/ },
		],

		strings: [doubleQuoted, /'[^']*'?/],
	},

	json: {
		keywords: words("true false null"),
		extras: [{ kind: "function", pattern: /"(?:\\.|[^"\\\n])*"(?=\s*:)/ }],
		strings: [doubleQuoted],
	},

	rust: {
		keywords: words("as async await break const continue crate dyn else enum extern fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait type unsafe use where while true false"),
		types: words("bool char f32 f64 i8 i16 i32 i64 i128 isize str u8 u16 u32 u64 u128 usize String Vec Option Result Box"),
		lineComment: "//",
		blockComment: ["/*", "*/"],
		strings: [doubleQuoted, characterLiteral],
	},

	c: {
		keywords: words("auto break case const continue default do else enum extern for goto if inline register restrict return sizeof static struct switch typedef union volatile while _Alignas _Alignof _Atomic _Bool _Generic _Noreturn _Static_assert _Thread_local true false NULL"),
		types: words("bool char double float int long short signed size_t unsigned void int8_t int16_t int32_t int64_t uint8_t uint16_t uint32_t uint64_t"),
		lineComment: "//",
		blockComment: ["/*", "*/"],
		strings: [doubleQuoted, characterLiteral],
		extras: [{ kind: "keyword", pattern: /^[ \t]*#[ \t]*\w+/ }],
	},

	html: {
		blockComment: ["<!--", "-->"],
		strings: [doubleQuoted],

		extras: [
			{ kind: "keyword", pattern: /<\/?[A-Za-z][\w-]*|\/?>/ },
			{ kind: "function", pattern: /[\w-]+(?==")/ },
		],
	},

	css: {
		blockComment: ["/*", "*/"],
		strings: [doubleQuoted, singleQuoted],

		extras: [
			{ kind: "keyword", pattern: /@[\w-]+/ },
			{ kind: "function", pattern: /(?<=[{;]\s*|^\s+)[\w-]+(?=\s*:)/ },
			{ kind: "number", pattern: /#[\da-fA-F]{3,8}\b/ },
		],
	},

	sql: {
		keywords: words("add all alter and as asc begin between by case check column commit constraint create cross database default delete desc distinct drop else end exists foreign from full group having if in index inner insert into is join key left like limit not null offset on or order outer primary references right rollback select set table then union unique update values view when where with"),
		types: words("bigint blob boolean char date decimal float int integer numeric real serial text time timestamp varchar"),
		lineComment: "--",
		blockComment: ["/*", "*/"],
		strings: [/'(?:''|[^'])*'?/],
		ignoreCase: true,
	},

	yaml: {
		keywords: words("true false null yes no on off"),
		strings: [doubleQuoted, singleQuoted],

		extras: [
			{ kind: "comment", pattern: /(?<![^\s])#.*/ },
			{ kind: "function", pattern: /^[ \t]*(?:- +)?[\w.\/-]+(?=:(?:\s|$))/ },
		],
	},

	cpp: {
		keywords: words("alignas alignof asm auto break case catch class concept const consteval constexpr constinit const_cast continue co_await co_return co_yield decltype default delete do dynamic_cast else enum explicit export extern final for friend goto if import inline module mutable namespace new noexcept nullptr operator override private protected public register reinterpret_cast requires return sizeof static static_assert static_cast struct switch template this thread_local throw try typedef typeid typename union using virtual volatile while true false NULL"),
		types: words("bool char char8_t char16_t char32_t double float int long short signed size_t unsigned void wchar_t int8_t int16_t int32_t int64_t uint8_t uint16_t uint32_t uint64_t std string vector map set unordered_map unique_ptr shared_ptr optional"),
		lineComment: "//",
		blockComment: ["/*", "*/"],
		strings: [/R"\([^]*?(?:\)"|(?![^]))/, doubleQuoted, characterLiteral],
		extras: [{ kind: "keyword", pattern: /^[ \t]*#[ \t]*\w+/ }],
	},

	java: {
		keywords: words("abstract assert break case catch class const continue default do else enum extends final finally for goto if implements import instanceof interface native new package permits private protected public record return sealed static strictfp super switch synchronized this throw throws transient try var void volatile while yield true false null"),
		types: words("boolean byte char double float int long short Boolean Byte Character Double Float Integer Long Object Short String List Map Set Optional"),
		lineComment: "//",
		blockComment: ["/*", "*/"],
		strings: [/"""[^]*?(?:"""|(?![^]))/, doubleQuoted, characterLiteral],
		extras: [{ kind: "function", pattern: /@\w+/ }],
	},

	csharp: {
		keywords: words("abstract as async await base break case catch checked class const continue default delegate do else enum event explicit extern finally fixed for foreach get goto if implicit in init interface internal is lock namespace new operator out override params private protected public readonly record ref required return sealed set sizeof stackalloc static struct switch this throw try typeof unchecked unsafe using value var virtual volatile when where while with yield true false null"),
		types: words("bool byte char decimal double dynamic float int long nint nuint object sbyte short string uint ulong ushort void List Dictionary Task IEnumerable"),
		lineComment: "//",
		blockComment: ["/*", "*/"],
		strings: [/\$?@"(?:""|[^"])*"?/, /\$?"(?:\\.|[^"\\\n])*"?/, characterLiteral],
		extras: [{ kind: "keyword", pattern: /^[ \t]*#[ \t]*\w+/ }, { kind: "function", pattern: /(?<=\[)\w+(?=[\](])/ }],
	},

	// PHP's keywords are matched whatever their case, as PHP does. # starts a
	// comment unless it opens an attribute, #[...].
	php: {
		keywords: words("abstract and array as break callable case catch class clone const continue declare default do echo else elseif empty enddeclare endfor endforeach endif endswitch endwhile enum extends final finally fn for foreach function global goto if implements include include_once instanceof insteadof interface isset list match namespace new or print private protected public readonly require require_once return static switch throw trait try unset use var while xor yield true false null"),
		types: words("int float string bool array object mixed void never iterable self parent"),
		lineComment: "//",
		blockComment: ["/*", "*/"],
		strings: [doubleQuoted, singleQuoted],
		extras: [{ kind: "comment", pattern: /#(?!\[).*/ }, { kind: "meta", pattern: /<\?(?:php|=)?|\?>/ }, { kind: "type", pattern: /\$\w+/ }],
		ignoreCase: true,
	},

	powershell: {
		keywords: words("begin break catch class continue data do dynamicparam else elseif end enum exit filter finally for foreach function hidden if in param process return static switch throw trap try until using while $true $false $null"),
		lineComment: "#",
		blockComment: ["<#", "#>"],
		strings: [/@"[^]*?(?:"@|(?![^]))/, /@'[^]*?(?:'@|(?![^]))/, /"(?:`.|[^"`])*"?/, /'(?:''|[^'])*'?/],
		extras: [
			{ kind: "keyword", pattern: /-(?:and|or|not|xor|band|bor|is|isnot|as|f|[ci]?(?:eq|ne|gt|ge|lt|le|like|notlike|match|notmatch|contains|notcontains|in|notin|replace|split|join))\b/ },
			{ kind: "type", pattern: /\$(?:\{[^}\n]*\}|[\w:]+)/ },
			{ kind: "function", pattern: /\b[a-z]+-[a-z]\w*/ },
		],
		ignoreCase: true,
	},

	lua: {
		keywords: words("and break do else elseif end false for function goto if in local nil not or repeat return then true until while self"),
		lineComment: "--",
		blockComment: ["--[[", "]]"],
		strings: [doubleQuoted, singleQuoted, /\[\[[^]*?(?:\]\]|(?![^]))/],
	},

	// Assembly is coloured by position: a label ends in a colon, the first
	// word after it is the instruction, and directives start with a dot.
	assembly: {
		plainWords: true,
		lineComment: ";",
		strings: [doubleQuoted, singleQuoted],
		extras: [
			{ kind: "comment", pattern: /(?<=^|\s)(?:#[ \t]|\/\/|@[ \t]).*/ },
			{ kind: "function", pattern: /^[ \t]*[\w.$]+:/ },
			{ kind: "keyword", pattern: /(?<=^[ \t]*(?:[\w.$]+:[ \t]*)?)\.?[a-z][\w.]*/ },
			{ kind: "type", pattern: /%?\b(?:[re]?[abcd]x|[abcd][lh]|[re]?[sd]il?|[re]?[sb]pl?|r(?:1[0-5]|[89])[dwb]?|[re]ip|[xyz]mm\d+|[xwrqdsvh]\d+|sp|lr|pc|fp|zr)\b/ },
			{ kind: "number", pattern: /[#$]?(?:0[xX][\da-fA-F]+|\b\d+)\b/ },
		],
		ignoreCase: true,
	},

	vb: {
		keywords: words("addhandler addressof alias and andalso as async await byref byval call case catch class const continue declare default delegate dim do each else elseif end enum erase error event exit false finally for friend function get global goto handles if implements imports in inherits interface is isnot let lib like loop me mod module mustinherit mustoverride mybase myclass namespace new next not nothing notinheritable notoverridable of on operator option optional or orelse overloads overridable overrides paramarray partial private property protected public raiseevent readonly redim removehandler resume return select set shadows shared static step stop structure sub synclock then throw to true try trycast typeof until using when while with withevents writeonly xor"),
		types: words("boolean byte char date decimal double integer long object sbyte short single string uinteger ulong ushort variant"),
		lineComment: "'",
		strings: [/"(?:""|[^"\n])*"?/],
		extras: [{ kind: "comment", pattern: /^[ \t]*rem\b.*/ }, { kind: "keyword", pattern: /^[ \t]*#\w+/ }],
		ignoreCase: true,
	},

	pascal: {
		keywords: words("and array as asm begin case class const constructor destructor div do downto else end except exports file finalization finally for function goto if implementation in inherited initialization inline interface is label library mod nil not object of or out override packed private procedure program property protected public published raise record repeat resourcestring result self set shl shr then threadvar to try type unit until uses var virtual abstract while with xor true false"),
		types: words("boolean byte cardinal char currency double extended int64 integer longint longword pointer real shortint single smallint string tobject variant word"),
		lineComment: "//",
		blockComment: ["{", "}"],
		strings: [/'(?:''|[^'\n])*'?/],
		extras: [{ kind: "comment", pattern: /\(\*[^]*?(?:\*\)|(?![^]))/ }],
		ignoreCase: true,
	},

	// Markdown is coloured by its marks, not by words.
	markdown: {
		plainWords: true,
		extras: [
			{ kind: "meta", pattern: /^[ \t]*(?:```|~~~).*$/ },
			{ kind: "keyword", pattern: /^#{1,6}[ \t].*$/ },
			{ kind: "string", pattern: /`[^`\n]+`/ },
			{ kind: "function", pattern: /!?\[[^\]\n]*\]\([^)\n]*\)/ },
			{ kind: "type", pattern: /\*\*[^*\n]+\*\*|__[^_\n]+__/ },
			{ kind: "keyword", pattern: /^[ \t]*(?:[-*+]|\d+[.)])(?=[ \t])|^[ \t]*>/ },
		],
	},

	toml: {
		keywords: words("true false inf nan"),
		lineComment: "#",
		strings: [/"""[^]*?(?:"""|(?![^]))/, /'''[^]*?(?:'''|(?![^]))/, doubleQuoted, /'[^'\n]*'?/],
		extras: [
			{ kind: "keyword", pattern: /^[ \t]*\[\[?[^\]\n]+\]\]?/ },
			// Spaces inside a key are matched only between its words, never
			// by two parts of the pattern at once, which would make long runs
			// of spaces take seconds; the INI key below is built the same way.
			{ kind: "function", pattern: /^[ \t]*[\w.\-"']+(?:[ \t]+[\w.\-"']+)*(?=[ \t]*=)/ },
		],
	},

	// The values of an INI file are whatever follows the =, so they stay plain.
	ini: {
		plainWords: true,
		extras: [
			{ kind: "comment", pattern: /^[ \t]*[;#].*/ },
			{ kind: "keyword", pattern: /^[ \t]*\[[^\]\n]+\]/ },
			{ kind: "function", pattern: /^[ \t]*[^=:\s;#\[](?:[ \t]*[^=:\s])*(?=[ \t]*[=:])/ },
		],
		strings: [doubleQuoted],
	},

	dockerfile: {
		lineComment: "#",
		strings: [doubleQuoted, singleQuoted],
		extras: [
			{ kind: "keyword", pattern: /^[ \t]*(?:FROM|RUN|CMD|LABEL|MAINTAINER|EXPOSE|ENV|ADD|COPY|ENTRYPOINT|VOLUME|USER|WORKDIR|ARG|ONBUILD|STOPSIGNAL|HEALTHCHECK|SHELL)\b/ },
			{ kind: "keyword", pattern: /\b(?:AS|as)\b(?=[ \t]+\w+[ \t]*$)/ },
			{ kind: "type", pattern: /\$(?:\{[^}\n]*\}|\w+)/ },
		],
		plainWords: true,
	},

	makefile: {
		keywords: words("ifeq ifneq ifdef ifndef else endif include define endef export unexport override private vpath"),
		lineComment: "#",
		strings: [doubleQuoted, singleQuoted],
		extras: [
			{ kind: "function", pattern: /^[^\s:=#][^:=#\n]*(?=:(?!=))/ },
			{ kind: "type", pattern: /\$(?:\([^)\n]*\)|\{[^}\n]*\}|[@<^+?*%])/ },
		],
	},

	protobuf: {
		keywords: words("edition enum extend extensions import map max message oneof option optional package public repeated required reserved returns rpc service stream syntax to weak true false"),
		types: words("bool bytes double fixed32 fixed64 float int32 int64 sfixed32 sfixed64 sint32 sint64 string uint32 uint64"),
		lineComment: "//",
		blockComment: ["/*", "*/"],
		strings: [doubleQuoted, singleQuoted],
	},

	graphql: {
		keywords: words("directive enum extend fragment implements input interface mutation on query repeatable scalar schema subscription type union true false null"),
		types: words("Boolean Float ID Int String"),
		lineComment: "#",
		strings: [/"""[^]*?(?:"""|(?![^]))/, doubleQuoted],
		extras: [{ kind: "type", pattern: /\$\w+/ }, { kind: "function", pattern: /@\w+/ }],
	},

	// A diff is coloured by line, not by word.
	diff: {
		plainWords: true,

		extras: [
			{ kind: "meta", pattern: /^(?:@@.*|diff .*|index .*|--- .*|\+\+\+ .*)$/ },
			{ kind: "inserted", pattern: /^\+.*$/ },
			{ kind: "deleted", pattern: /^-.*$/ },
		],
	},
};

languages.typescript = {
	...languages.javascript,
	keywords: new Set([...languages.javascript.keywords, ...words("abstract any as declare enum implements interface keyof namespace never private protected public readonly type unknown")]),
	types: new Set([...languages.javascript.types, ...words("boolean number string symbol bigint object void")]),
};

// Other names a code block or a file may use for the languages above.
const languageAliases = {
	golang: "go",
	js: "javascript", jsx: "javascript", mjs: "javascript", cjs: "javascript",
	ts: "typescript", tsx: "typescript",
	py: "python", python3: "python",
	sh: "shell", bash: "shell", zsh: "shell", console: "shell",
	jsonc: "json", json5: "json",
	rs: "rust",
	h: "c",
	cc: "cpp", cxx: "cpp", hpp: "cpp", hh: "cpp", hxx: "cpp", "c++": "cpp", ino: "cpp",
	cs: "csharp", "c#": "csharp",
	phtml: "php",
	ps1: "powershell", psm1: "powershell", psd1: "powershell", pwsh: "powershell", ps: "powershell",
	asm: "assembly", s: "assembly", nasm: "assembly", masm: "assembly", x86asm: "assembly", armasm: "assembly",
	vbnet: "vb", "vb.net": "vb", vbs: "vb", vba: "vb", bas: "vb", visualbasic: "vb",
	delphi: "pascal", pas: "pascal", dpr: "pascal", lpr: "pascal", pp: "pascal", objectpascal: "pascal",
	md: "markdown", mdx: "markdown",
	cfg: "ini", conf: "ini", properties: "ini", editorconfig: "ini", gitconfig: "ini",
	docker: "dockerfile", containerfile: "dockerfile",
	make: "makefile", mk: "makefile", mak: "makefile", gnumakefile: "makefile",
	proto: "protobuf",
	gql: "graphql", graphqls: "graphql",
	htm: "html", xml: "html", svg: "html",
	scss: "css", less: "css",
	yml: "yaml",
	patch: "diff",
};

const numberPattern = /\b(?:0[xXbBoO][\da-fA-F_]+|\d[\d_]*(?:\.[\d_]+)?(?:[eE][+-]?\d+)?)\b/;
const wordPattern = /[A-Za-z_$][\w$]*/;

function escapeForPattern(text) {
	return text.replace(/[.*+?^${}()|[\]\\\/]/g, "\\$&");
}

// Joins everything a language can contain into one pattern. Each part is a
// named group, so a match says which part it was: extra0, extra1, ...,
// comment, string, number or word.
function buildPattern(language) {
	const parts = [];

	(language.extras ?? []).forEach((extra, position) => {
		parts.push(`(?<extra${position}>${extra.pattern.source})`);
	});

	const commentPatterns = [];

	if (language.blockComment) {
		const [opening, closing] = language.blockComment.map(escapeForPattern);

		// Without its closing mark, as while it is still being written, the
		// comment runs to the end of the code.
		commentPatterns.push(`${opening}[^]*?(?:${closing}|(?![^]))`);
	}

	if (language.lineComment) {
		commentPatterns.push(`${escapeForPattern(language.lineComment)}.*`);
	}

	if (commentPatterns.length > 0) {
		parts.push(`(?<comment>${commentPatterns.join("|")})`);
	}

	if (language.strings) {
		parts.push(`(?<string>${language.strings.map((pattern) => pattern.source).join("|")})`);
	}

	if (!language.plainWords) {
		parts.push(`(?<number>${numberPattern.source})`);
		parts.push(`(?<word>${wordPattern.source})`);
	}

	// A language whose keywords ignore case, such as SQL or PowerShell, has
	// marks that do too.
	return new RegExp(parts.join("|"), language.ignoreCase ? "gmi" : "gm");
}

function findLanguage(name) {
	const lowerName = String(name ?? "").toLowerCase();
	const language = languages[languageAliases[lowerName] ?? lowerName];

	if (language && !language.pattern) {
		language.pattern = buildPattern(language);
	}

	return language ?? null;
}

// The language of a file, judged by its name, as Dockerfile and Makefile
// have no extension, or else by the end of it; an empty string when it is
// not one of those above.
function languageForPath(path) {
	const fileName = String(path ?? "").split(/[\\/]/).pop().toLowerCase();

	if (fileName === "dockerfile" || fileName.startsWith("dockerfile.") || fileName === "containerfile") {
		return "dockerfile";
	}

	if (findLanguage(fileName.replace(/^\./, "")) && !fileName.includes(".", 1)) {
		return fileName.replace(/^\./, "");
	}

	const extension = fileName.split(".").pop();

	return findLanguage(extension) ? extension : "";
}

// Says what kind of token a match is, or an empty string for plain text.
function tokenKind(language, match, text) {
	const groups = match.groups;

	for (let position = 0; position < (language.extras ?? []).length; position++) {
		if (groups[`extra${position}`] !== undefined) {
			return language.extras[position].kind;
		}
	}

	if (groups.comment !== undefined) {
		return "comment";
	}

	if (groups.string !== undefined) {
		return "string";
	}

	if (groups.number !== undefined) {
		return "number";
	}

	const word = language.ignoreCase ? match[0].toLowerCase() : match[0];

	if (language.keywords?.has(word)) {
		return "keyword";
	}

	if (language.types?.has(word)) {
		return "type";
	}

	// A name directly followed by an opening parenthesis is being called or
	// defined as a function.
	if (text[match.index + match[0].length] === "(") {
		return "function";
	}

	return "";
}

// Code past these is shown plain: colouring a very large file, or a
// minified one, would hold up the page. A code block still streaming is
// drawn again every frame, so it is coloured only while it is short.
const maxHighlightedLength = 300_000;
const maxHighlightedLineLength = 2_000;
const maxStreamingHighlightedLength = 4_000;

function isTooLargeToHighlight(code) {
	return code.length > maxHighlightedLength || code.split("\n").some((line) => line.length > maxHighlightedLineLength);
}

// Puts the code in the element, coloured when the language is known and the
// code not too large, and as plain text otherwise.
function showCode(element, code, languageName) {
	const language = findLanguage(languageName);

	if (!language || isTooLargeToHighlight(code)) {
		element.textContent = code;
		return;
	}

	const pieces = [];
	let plainStart = 0;

	for (const match of code.matchAll(language.pattern)) {
		const kind = tokenKind(language, match, code);

		if (!kind || match[0] === "") {
			continue;
		}

		const token = document.createElement("span");

		token.className = `token-${kind}`;
		token.textContent = match[0];
		pieces.push(code.slice(plainStart, match.index), token);
		plainStart = match.index + match[0].length;
	}

	pieces.push(code.slice(plainStart));
	element.replaceChildren(...pieces);
}
