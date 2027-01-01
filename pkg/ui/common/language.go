package common

import (
	"github.com/alecthomas/chroma/v3"
	"github.com/alecthomas/chroma/v3/lexers"
)

// Glamour uses the same Chroma registry to resolve these names when rendering code.
var fileLexers = lexers.GlobalLexerRegistry

// FileLanguage returns the lexer name for a filename. It analyses the supplied
// content when the filename is empty.
func FileLanguage(filename, content string) string {
	if filename == "" && content != "" {
		return lexerName(fileLexers.Analyse(content))
	}
	return lexerName(fileLexers.Match(filename))
}

// IsFileMarkdown reports whether the filename or file content identifies Markdown.
func IsFileMarkdown(content, filename string) bool {
	lexer := fileLexers.Match(filename)
	if lexer == nil {
		lexer = fileLexers.Analyse(content)
	}
	return lexerName(lexer) == "markdown"
}

func lexerName(lexer chroma.Lexer) string {
	if lexer != nil && lexer.Config() != nil {
		return lexer.Config().Name
	}
	return ""
}
