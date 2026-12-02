package tshighlight

import (
	"strings"
	"testing"
)

// groupCase names a token on a line of a test source and the group its
// first character should get.
type groupCase struct {
	line  int
	token string
	want  string
}

// checkGroups highlights source as filetype and checks every case. The
// token is located with strings.Index, so each must be unique on its
// line, and the sources are ASCII, so its byte index is its rune column.
func checkGroups(t *testing.T, filetype, source string, cases []groupCase) {
	t.Helper()
	buffer, ok := NewBuffer(filetype)
	if !ok {
		t.Fatalf("NewBuffer(%q) = false, want a grammar", filetype)
	}
	if err := buffer.Reparse([]byte(source)); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(source, "\n")
	for _, test := range cases {
		column := strings.Index(lines[test.line], test.token)
		if column < 0 {
			t.Fatalf("token %q not found on line %d %q", test.token, test.line, lines[test.line])
		}
		match := buffer.LineMatch(test.line)
		group, ok := match[column]
		if !ok || group.String() != test.want {
			t.Errorf("line %d %q: group of %q = %q (present %v), want %q; line match %v",
				test.line, lines[test.line], test.token, group.String(), ok, test.want, match)
		}
	}
}

// TestGoFunctionNamesKeepTheirGroups checks that querySuffixes makes Go
// function, method and builtin names win over the bundled query's later
// "@variable" and "@property" patterns, while a plain variable and a
// plain field access keep those groups.
func TestGoFunctionNamesKeepTheirGroups(t *testing.T) {
	const source = "package main\n\n" +
		"func hello() {\n" +
		"\ttotal := len(items)\n" +
		"\tfmt.Println(total, point.x)\n" +
		"\thello()\n" +
		"}\n\n" +
		"func (s S) Run() {}\n"
	checkGroups(t, "go", source, []groupCase{
		{2, "hello", "identifier"},
		{3, "total", "identifier.var"},
		{3, "len", "identifier.builtin"},
		{4, "Println", "identifier.method"},
		{4, "point", "identifier.var"},
		{4, "x)", "statement.member"},
		{5, "hello", "identifier"},
		{8, "Run", "identifier.method"},
	})
}

// TestPythonMethodCallKeepsItsGroup checks that querySuffixes makes a
// Python method call win over the bundled query's later "@property"
// pattern, while function and builtin calls keep their groups and a
// plain variable and a plain attribute access keep theirs.
func TestPythonMethodCallKeepsItsGroup(t *testing.T) {
	const source = "def greet(name):\n" +
		"    total = len(items)\n" +
		"    items.append(total)\n" +
		"    return greet(point.x)\n"
	checkGroups(t, "python", source, []groupCase{
		{0, "greet", "identifier"},
		{1, "total", "identifier.var"},
		{1, "len", "identifier.builtin"},
		{2, "append", "identifier.method"},
		{3, "greet", "identifier"},
		{3, "point", "identifier.var"},
		{3, "x)", "statement.member"},
	})
}
