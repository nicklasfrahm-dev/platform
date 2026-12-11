package apidocs

import "strings"

// TokenKind classifies a token of highlighted code.
type TokenKind string

const (
	// TokenPlain is whitespace, punctuation and other identifiers.
	TokenPlain TokenKind = ""
	// TokenKey is the name of a member of an object.
	TokenKey TokenKind = "key"
	// TokenString is a string.
	TokenString TokenKind = "string"
	// TokenNumber is a number.
	TokenNumber TokenKind = "number"
	// TokenLiteral is a constant such as true, false, null, None or nil.
	TokenLiteral TokenKind = "literal"
	// TokenKeyword is a keyword of a language, such as const or import.
	TokenKeyword TokenKind = "keyword"
	// TokenComment is a comment.
	TokenComment TokenKind = "comment"
	// TokenFunction is the name of a function that is called.
	TokenFunction TokenKind = "function"
	// TokenShellVariable is a variable of a shell, such as $UP_TOKEN.
	TokenShellVariable TokenKind = "variable"
	// TokenFlag is a flag of a command, such as --header.
	TokenFlag TokenKind = "flag"
)

// Token is a part of highlighted code.
type Token struct {
	Kind TokenKind
	Text string
}

// HighlightJSON splits JSON into tokens to color them. Invalid JSON is split
// on a best effort basis, and joining the tokens always returns src.
func HighlightJSON(src string) []Token {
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
		end, kind := nextToken(src, pos)
		if end == pos {
			plain.WriteByte(src[pos])

			pos++

			continue
		}

		flush()

		tokens = append(tokens, Token{Kind: kind, Text: src[pos:end]})
		pos = end
	}

	flush()

	return tokens
}

// nextToken returns the end and the kind of the token at start, or start if
// the byte there is whitespace or punctuation.
func nextToken(src string, start int) (int, TokenKind) {
	switch char := src[start]; {
	case char == '"':
		end := stringEnd(src, start)
		if isKey(src, end) {
			return end, TokenKey
		}

		return end, TokenString
	case char == '-' || isDigit(char):
		return scan(src, start, isNumberByte), TokenNumber
	case isLower(char):
		return scan(src, start, isLower), TokenLiteral
	default:
		return start, TokenPlain
	}
}

// stringEnd returns the index after the string that starts at start.
func stringEnd(src string, start int) int {
	for i := start + 1; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}

	return len(src)
}

// isKey reports whether a colon follows the string that ends at end.
func isKey(src string, end int) bool {
	rest := strings.TrimLeft(src[end:], " \t\r\n")

	return strings.HasPrefix(rest, ":")
}

func scan(src string, start int, accept func(byte) bool) int {
	end := start + 1
	for end < len(src) && accept(src[end]) {
		end++
	}

	return end
}

func isDigit(char byte) bool {
	return char >= '0' && char <= '9'
}

func isNumberByte(char byte) bool {
	return isDigit(char) || strings.IndexByte("+-.eE", char) >= 0
}

func isLower(char byte) bool {
	return char >= 'a' && char <= 'z'
}
