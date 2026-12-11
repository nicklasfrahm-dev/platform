package apidocs

import (
	"slices"
	"strings"
)

// lexer splits the code of a language into tokens. It only knows what the
// request samples use, which is enough to color them.
type lexer struct {
	keywords []string
	literals []string
	// comment starts a comment until the end of the line.
	comment string
	// quotes start strings, which end with the same quote. Backslashes
	// escape quotes, except in raw quotes.
	quotes    string
	rawQuotes string
	// shell enables variables, such as $UP_TOKEN, and flags, such as
	// --header.
	shell bool
	// yaml enables keys at the start of lines, such as current-context:.
	yaml bool
}

// matcher returns the end and the kind of the token at start, or start if
// there is none of its kind.
type matcher func(lex lexer, src string, start int) (int, TokenKind)

// lexers are the lexers of the languages. Their keywords are data, which
// languages share.
//
//nolint:gochecknoglobals,goconst // Constant definitions of the languages.
var lexers = map[string]lexer{
	languageCurl: {keywords: []string{"curl"}, comment: "#", quotes: `"'`, rawQuotes: "'", shell: true},
	languageJavaScript: {
		keywords: []string{"async", "await", "const", "else", "for", "function", "if", "let", "new", "of", "return", "var"},
		literals: []string{"false", "null", "true", "undefined"},
		comment:  "//",
		quotes:   "\"'`",
	},
	languagePython: {
		keywords: []string{"and", "as", "def", "else", "for", "from", "if", "import", "in", "not", "or", "return", "with"},
		literals: []string{"False", "None", "True"},
		comment:  "#",
		quotes:   `"'`,
	},
	languageGo: {
		keywords: []string{
			"const", "defer", "else", "for", "func", "go", "if", "import", "map", "package", "range", "return",
			"struct", "type", "var",
		},
		literals:  []string{"false", "nil", "true"},
		comment:   "//",
		quotes:    "\"`",
		rawQuotes: "`",
	},
	"yaml": {literals: []string{"false", "null", "true"}, comment: "#", quotes: `"'`, rawQuotes: "'", yaml: true},
}

// matchers are tried in order at every position of the code.
//
//nolint:gochecknoglobals // Constant list of matchers.
var matchers = []matcher{
	matchEscape, matchYAMLKey, matchComment, matchString, matchVariable, matchFlag, matchNumber, matchWord,
}

// Highlight splits code into tokens to color them, such as the code of a
// Sample or YAML. Code of unknown languages is a single plain token, and
// joining the tokens always returns src.
func Highlight(src, language string) []Token {
	lex, ok := lexers[language]
	if !ok {
		return []Token{{Kind: TokenPlain, Text: src}}
	}

	var (
		tokens []Token
		plain  strings.Builder
	)

	flush := func() {
		if plain.Len() > 0 {
			tokens = append(tokens, Token{Kind: TokenPlain, Text: plain.String()})
			plain.Reset()
		}
	}

	for pos := 0; pos < len(src); {
		end, kind := lex.next(src, pos)
		if kind == TokenPlain {
			plain.WriteString(src[pos:end])

			pos = end

			continue
		}

		flush()

		tokens = append(tokens, Token{Kind: kind, Text: src[pos:end]})
		pos = end
	}

	flush()

	return tokens
}

// next returns the end and the kind of the token at start. Bytes that no
// matcher accepts are plain.
func (lex lexer) next(src string, start int) (int, TokenKind) {
	for _, match := range matchers {
		if end, kind := match(lex, src, start); end > start {
			return end, kind
		}
	}

	return start + 1, TokenPlain
}

// matchEscape matches characters that a shell escapes outside of quotes,
// such as the quote in 'it'\”s', which do not start a string.
func matchEscape(lex lexer, src string, start int) (int, TokenKind) {
	if !lex.shell || src[start] != '\\' || start+1 >= len(src) {
		return start, TokenPlain
	}

	return start + 2, TokenPlain //nolint:mnd // The backslash and the character.
}

// matchYAMLKey matches the keys of mappings in YAML, which start a line or
// an item of a list, such as name in "- name: cph02".
func matchYAMLKey(lex lexer, src string, start int) (int, TokenKind) {
	if !lex.yaml || !isWordStart(src[start]) || !atLineStart(src, start) {
		return start, TokenPlain
	}

	end := scan(src, start, func(char byte) bool { return char == '-' || char == '.' || isWordByte(char) })
	if !strings.HasPrefix(src[end:], ":") || (end+1 < len(src) && src[end+1] != ' ' && src[end+1] != '\n') {
		return start, TokenPlain
	}

	return end, TokenKey
}

// atLineStart reports whether only indentation and list markers precede pos
// on its line.
func atLineStart(src string, pos int) bool {
	for i := pos - 1; i >= 0 && src[i] != '\n'; i-- {
		if src[i] != ' ' && src[i] != '-' {
			return false
		}
	}

	return true
}

func matchComment(lex lexer, src string, start int) (int, TokenKind) {
	if lex.comment == "" || !strings.HasPrefix(src[start:], lex.comment) || !atWordStart(src, start) {
		return start, TokenPlain
	}

	end := strings.IndexByte(src[start:], '\n')
	if end < 0 {
		return len(src), TokenComment
	}

	return start + end, TokenComment
}

// matchString matches a string. Strings followed by a colon are keys, such
// as of object literals.
func matchString(lex lexer, src string, start int) (int, TokenKind) {
	quote := src[start]
	if strings.IndexByte(lex.quotes, quote) < 0 {
		return start, TokenPlain
	}

	raw := strings.IndexByte(lex.rawQuotes, quote) >= 0
	end := len(src)

	for pos := start + 1; pos < len(src); pos++ {
		if src[pos] == '\\' && !raw {
			pos++

			continue
		}

		if src[pos] == quote {
			end = pos + 1

			break
		}
	}

	if isKey(src, end) {
		return end, TokenKey
	}

	return end, TokenString
}

// matchVariable matches variables of a shell, such as $UP_TOKEN.
func matchVariable(lex lexer, src string, start int) (int, TokenKind) {
	if !lex.shell || src[start] != '$' {
		return start, TokenPlain
	}

	end := scan(src, start, isWordByte)
	if end == start+1 {
		return start, TokenPlain
	}

	return end, TokenShellVariable
}

// matchFlag matches flags of a command, such as --header.
func matchFlag(lex lexer, src string, start int) (int, TokenKind) {
	if !lex.shell || !strings.HasPrefix(src[start:], "-") || !atWordStart(src, start) {
		return start, TokenPlain
	}

	end := scan(src, start, func(char byte) bool { return char == '-' || isWordByte(char) })
	if end == start+1 {
		return start, TokenPlain
	}

	return end, TokenFlag
}

func matchNumber(_ lexer, src string, start int) (int, TokenKind) {
	if !isDigit(src[start]) || !atWordStart(src, start) {
		return start, TokenPlain
	}

	return scan(src, start, func(char byte) bool { return isDigit(char) || char == '.' }), TokenNumber
}

// matchWord matches identifiers, which are keywords, literals, called
// functions or plain.
func matchWord(lex lexer, src string, start int) (int, TokenKind) {
	if !isWordStart(src[start]) {
		return start, TokenPlain
	}

	end := scan(src, start, isWordByte)
	word := src[start:end]

	switch {
	case slices.Contains(lex.keywords, word):
		return end, TokenKeyword
	case slices.Contains(lex.literals, word):
		return end, TokenLiteral
	case strings.HasPrefix(src[end:], "("):
		return end, TokenFunction
	default:
		return end, TokenPlain
	}
}

// atWordStart reports whether the byte at pos does not continue a word, such
// as the minus in a-b.
func atWordStart(src string, pos int) bool {
	return pos == 0 || !isWordByte(src[pos-1])
}

func isWordStart(char byte) bool {
	return char == '_' || (char|0x20 >= 'a' && char|0x20 <= 'z')
}

func isWordByte(char byte) bool {
	return isWordStart(char) || isDigit(char)
}
