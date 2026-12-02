package tshighlight

import (
	"github.com/odvcencio/gotreesitter/grammars"
)

// querySuffixes holds, per micro filetype, patterns appended to the
// bundled highlight query. When two captures of the same priority cover
// the same span, gotreesitter's Highlighter keeps the one from the later
// pattern, but these queries list their function patterns before the
// generic "(identifier) @variable" and "@property" patterns, as for an
// engine where the earlier pattern wins. Repeating the function patterns
// at the end lets a function, method or builtin name keep its group.
//
// Code injected into another language, such as Go in a Markdown code
// fence, is highlighted with the query gotreesitter's injection resolver
// gives, not with highlightQuery, so it gets no suffix: Go function names
// in a fence still show as variables.
var querySuffixes = map[string]string{
	"go":     goFunctionPatterns,
	"python": pythonMethodCallPattern,
}

// goFunctionPatterns repeats the bundled Go query's call and declaration
// patterns, which all lose to "(field_identifier) @property" or
// "(identifier) @variable". The builtin pattern stays after the plain
// call pattern so that a builtin call keeps @function.builtin.
const goFunctionPatterns = `
(call_expression
  function: (identifier) @function)
(call_expression
  function: (identifier) @function.builtin
  (#match? @function.builtin "^(append|cap|close|complex|copy|delete|imag|len|make|new|panic|print|println|real|recover)$"))
(call_expression
  function: (selector_expression
    field: (field_identifier) @function.method))
(function_declaration
  name: (identifier) @function)
(method_declaration
  name: (field_identifier) @function.method)
`

// pythonMethodCallPattern repeats the bundled Python query's method call
// pattern, which loses to "(attribute attribute: (identifier) @property)".
// Its other function patterns already come after "(identifier) @variable".
const pythonMethodCallPattern = `
(call
  function: (attribute attribute: (identifier) @function.method))
`

// highlightQuery returns the query NewBuffer compiles for filetype: the
// bundled query of entry without @spell captures, then the filetype's
// entry in querySuffixes.
func highlightQuery(filetype string, entry *grammars.LangEntry) string {
	return stripSpellCaptures(entry.HighlightQuery) + querySuffixes[filetype]
}
