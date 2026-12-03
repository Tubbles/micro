package buffer

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/micro-editor/micro/v2/internal/config"
	"github.com/micro-editor/micro/v2/internal/tshighlight"
)

// TestBufferMatchTreesitterVsRegex checks that SharedBuffer.Match
// actually dispatches on the "treesitter" setting rather than always
// using one engine, and that tree-sitter's byte-offset captures land at
// the right RUNE column once routed through the real Match seam (not
// just tshighlight's own unit tests).
//
// Line 2 is `var café = 1`: café's é is a 2-byte, 1-rune UTF-8 character,
// so the '=' operator after it sits at byte offset 10 but rune column 9.
// If Match's byte->rune conversion were wrong, the breakpoint would land
// on column 10 instead.
//
// "var" is also a convenient marker for which engine ran: go.yaml's
// regex rules put it in the "preproc" group, while the tree-sitter Go
// grammar captures it as "@keyword", which internal/tshighlight's
// mapping table sends to "statement" (see internal/tshighlight/mapping.go).
// Different group names from the same source line is proof Match
// genuinely switched engines, not just that both happened to agree.
func TestBufferMatchTreesitterVsRegex(t *testing.T) {
	const src = "package main\n\nvar café = 1\n"
	b := NewBufferFromString(src, "main.go", BTDefault)
	if ft, _ := b.Settings["filetype"].(string); ft != "go" {
		t.Fatalf("buffer filetype = %q, want %q (path-based filetype detection)", ft, "go")
	}

	b.Settings["treesitter"] = true
	tsMatch := b.Match(2)
	tsKeyword, ok := tsMatch[0]
	if !ok {
		t.Fatalf("Match(2) with treesitter=true has no entry at column 0; got %v", tsMatch)
	}
	if want := "statement"; tsKeyword.String() != want {
		t.Errorf(`tree-sitter group for "var" = %q, want %q`, tsKeyword.String(), want)
	}
	// "café" is a rune 4..8 (byte 4..9, since é is 2 bytes): its
	// variable capture should start at rune column 4 and its
	// end-of-capture reset should land on rune column 8, not byte
	// column 9. The '=' operator right after it should then start at
	// rune column 9, not byte column 10. Getting byte->rune conversion
	// wrong shifts both of these by one.
	if variable, ok := tsMatch[4]; !ok || variable.String() != "identifier.var" {
		t.Errorf(`Match(2)[4] = (%v, %v), want ("identifier.var", true) for café's start; got %v`, variable, ok, tsMatch)
	}
	if reset, ok := tsMatch[8]; !ok || reset.String() != "" {
		t.Errorf(`Match(2)[8] = (%v, %v), want (default, true) for café's end (rune column 8, not byte column 9); got %v`, reset, ok, tsMatch)
	}
	if operator, ok := tsMatch[9]; !ok || operator.String() != "symbol.operator" {
		t.Errorf(`Match(2)[9] = (%v, %v), want ("symbol.operator", true) for '=' (rune column 9, not byte column 10); got %v`, operator, ok, tsMatch)
	}

	b.Settings["treesitter"] = false
	regexMatch := b.Match(2)
	regexKeyword, ok := regexMatch[0]
	if !ok {
		t.Fatalf("Match(2) with treesitter=false has no entry at column 0; got %v", regexMatch)
	}
	if want := "preproc"; regexKeyword.String() != want {
		t.Errorf(`regex group for "var" = %q, want %q (go.yaml's preproc pattern)`, regexKeyword.String(), want)
	}
}

// TestBufferMatchNoGrammarFallsBackToRegex checks that Match falls
// through to the regex engine's own LineArray.Match unchanged when
// treesitter is on but tshighlight has no grammar for the buffer's
// filetype (here "unknown", the default syntax, which is deliberately
// absent from tshighlight's filetype table).
func TestBufferMatchNoGrammarFallsBackToRegex(t *testing.T) {
	b := NewBufferFromString("hello world\n", "", BTDefault)
	if ft, _ := b.Settings["filetype"].(string); ft != "unknown" {
		t.Fatalf("buffer filetype = %q, want %q", ft, "unknown")
	}
	b.Settings["treesitter"] = true

	got := b.Match(0)
	want := b.LineArray.Match(0)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Match(0) = %v with treesitter=true and no grammar, want the regex engine's own %v", got, want)
	}
}

// notesSyntax is the syntax file of a filetype that has no tree-sitter
// grammar of its own and highlights with markdown's rules, the way a
// plugin shows markdown files under a filetype of its own. The %s is
// for a "treesitter" key.
const notesSyntax = `filetype: notes

detect:
    filename: "\\.notes$"

%s

rules:
    - include: "markdown"
`

// addSyntaxFile registers data as a user syntax file named name until
// the test ends.
func addSyntaxFile(t *testing.T, name, data string) {
	config.PluginAddRuntimeFileFromMemory(config.RTSyntax, name, data)
	// config cannot remove one file, so this goes back to the runtime
	// files the package's init registers.
	t.Cleanup(func() { config.InitRuntimeFiles(false) })
}

// TestSyntaxFileNamesTreesitterGrammar checks that a buffer whose
// filetype has no grammar gets, once the "treesitter" option is on, the
// groups of the grammar its syntax file names with the "treesitter" key,
// and that without the key it keeps the regex groups.
func TestSyntaxFileNamesTreesitterGrammar(t *testing.T) {
	const text = "# Notes\n\nSome *text* and `code`.\n"
	for _, test := range []struct {
		name, key  string
		treesitter bool
	}{
		{"with_key", "treesitter: markdown", true},
		{"without_key", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			addSyntaxFile(t, "notes", fmt.Sprintf(notesSyntax, test.key))
			b := newRegexHighlightedBuffer(t, text, "syntax_key_"+test.name+".notes")
			if filetype := b.Settings["filetype"]; filetype != "notes" {
				t.Fatalf("filetype = %v, want notes", filetype)
			}
			markdown, ok := tshighlight.NewBuffer("markdown")
			if !ok {
				t.Fatal("no tree-sitter grammar for markdown")
			}
			if err := markdown.Reparse(b.Bytes()); err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(markdown.LineMatch(0), b.LineArray.Match(0)) {
				t.Fatalf("tree-sitter and regex groups of %q are both %v, want a line that tells them apart", b.Line(0), b.LineArray.Match(0))
			}
			if err := b.SetOptionNative("treesitter", true); err != nil {
				t.Fatal(err)
			}
			for y := 0; y < b.LinesNum(); y++ {
				want, engine := b.LineArray.Match(y), "regex"
				if test.treesitter {
					want, engine = markdown.LineMatch(y), "tree-sitter markdown"
				}
				if got := b.Match(y); !reflect.DeepEqual(got, want) {
					t.Errorf("Match(%d) for %q = %v, want the %s groups %v", y, b.Line(y), got, engine, want)
				}
			}
		})
	}
}

// newRegexHighlightedBuffer opens text as path with the regex engine's
// first highlight run here rather than in UpdateRules' goroutine, so a
// test can read regex groups without racing it. The buffer is closed
// when the test ends.
func newRegexHighlightedBuffer(t *testing.T, text, path string) *Buffer {
	t.Helper()
	previous := config.GlobalSettings["syntax"]
	config.GlobalSettings["syntax"] = false
	b := NewBufferFromString(text, path, BTDefault)
	config.GlobalSettings["syntax"] = previous
	t.Cleanup(b.Close)
	b.Settings["syntax"] = true
	b.Highlighter.HighlightStates(b)
	b.Highlighter.HighlightMatches(b, 0, b.End().Y)
	return b
}

// checkRegexGroups checks that every line of b gets, through Match, the
// regex groups a freshly opened buffer holding the same text gets.
func checkRegexGroups(t *testing.T, b *Buffer) {
	t.Helper()
	reference := newRegexHighlightedBuffer(t, string(b.Bytes()), "reference_"+b.Path)
	// Closed now, not only when the test ends: a second buffer opened at
	// the same path would share this one's text.
	defer reference.Close()
	for y := 0; y < b.LinesNum(); y++ {
		if got, want := b.Match(y), reference.LineArray.Match(y); !reflect.DeepEqual(got, want) {
			t.Errorf("Match(%d) for %q = %v, want the regex groups %v", y, b.Line(y), got, want)
		}
	}
}

// recordingMessager stands in for the info bar.
type recordingMessager struct {
	messages []string
}

func (m *recordingMessager) Message(msg ...any) {
	m.messages = append(m.messages, fmt.Sprint(msg...))
}

func recordMessages(t *testing.T) *recordingMessager {
	previous := prompt
	t.Cleanup(func() { prompt = previous })
	recorder := &recordingMessager{}
	prompt = recorder
	return recorder
}

// failReparse makes every tree-sitter reparse report err from now on,
// and returns the number of reparses attempted.
func failReparse(t *testing.T, err error) *int {
	previous := reparseTreesitter
	t.Cleanup(func() { reparseTreesitter = previous })
	calls := 0
	reparseTreesitter = func(*tshighlight.Buffer, []byte) error {
		calls++
		return err
	}
	return &calls
}

// The errors tshighlight's Reparse reports for a panic and a timeout.
// tshighlight's own tests cause both for real; a test here cannot reach
// gotreesitter without an exported seam, so it injects the report.
var (
	injectedPanic   = errors.New("tree-sitter panicked: injected")
	injectedTimeout = errors.New("tree-sitter took longer than 200 ms to parse")
)

// TestMatchFallsBackToRegexWhenTreesitterFails checks that a failed
// reparse, whether a panic or a timeout, leaves Match returning the
// regex groups of the current text, including edits made while
// tree-sitter served the buffer and edits made after the failure, and
// that the user is told once, with the file name and the cause.
func TestMatchFallsBackToRegexWhenTreesitterFails(t *testing.T) {
	for _, test := range []struct {
		name  string
		err   error
		cause string
	}{
		{"panic", injectedPanic, "panicked"},
		{"timeout", injectedTimeout, "took longer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := "fallback_" + test.name + ".go"
			b := newRegexHighlightedBuffer(t, "package main\n\nvar x = 1\n", path)
			recorder := recordMessages(t)
			b.Settings["treesitter"] = true
			if group := b.Match(2)[0].String(); group != "statement" {
				t.Fatalf(`"var" group = %q, want tree-sitter's "statement"`, group)
			}

			b.Insert(Loc{0, 3}, "var y = 2\n")
			failReparse(t, test.err)
			checkRegexGroups(t, b)

			b.Insert(Loc{0, 4}, "/* note\n")
			checkRegexGroups(t, b)

			if len(recorder.messages) != 1 {
				t.Fatalf("messages = %q, want exactly one", recorder.messages)
			}
			message := recorder.messages[0]
			if !strings.Contains(message, path) || !strings.Contains(message, test.cause) {
				t.Errorf("message = %q, want it to name %q and say %q", message, path, test.cause)
			}
		})
	}
}

// TestTreesitterEmptyDocumentIsNotAFailure checks that an empty
// document, which tree-sitter highlights as nothing, keeps tree-sitter
// serving the buffer, unlike a timeout, which also highlights nothing.
func TestTreesitterEmptyDocumentIsNotAFailure(t *testing.T) {
	b := newRegexHighlightedBuffer(t, "", "empty_document.go")
	recorder := recordMessages(t)
	b.Settings["treesitter"] = true
	b.Match(0)
	if !b.treesitterServes() || b.tsFailed || len(recorder.messages) != 0 {
		t.Errorf("after Match on an empty document: tree-sitter serves = %v, failed = %v, messages = %q; want true, false, none",
			b.treesitterServes(), b.tsFailed, recorder.messages)
	}
}

// TestEditsWhileTreesitterServesSkipRegex checks that an edit while
// tree-sitter serves the buffer leaves the regex engine's line state
// alone: the line the edit created has no regex match yet.
func TestEditsWhileTreesitterServesSkipRegex(t *testing.T) {
	b := newRegexHighlightedBuffer(t, "package main\n\nvar x = 1\n", "skip_regex.go")
	b.Settings["treesitter"] = true
	b.Match(0)

	b.Insert(Loc{0, 3}, "var y = 2\n")
	if !b.regexStale {
		t.Error("regexStale = false after an edit while tree-sitter serves the buffer, want true")
	}
	if match := b.LineArray.Match(3); match != nil {
		t.Errorf("regex match of the inserted line = %v, want nil (the regex engine ran)", match)
	}
}

// TestRegexGroupsAfterTreesitterSwitchedOff checks that edits made while
// tree-sitter served the buffer show up in the regex groups once the
// "treesitter" option is switched off. The block comment changes the
// regex state of every line after it, not only the edited ones.
func TestRegexGroupsAfterTreesitterSwitchedOff(t *testing.T) {
	b := newRegexHighlightedBuffer(t, "package main\n\nvar x = 1\n\nfunc f() {}\n", "switched_off.go")
	if err := b.SetOptionNative("treesitter", true); err != nil {
		t.Fatal(err)
	}
	b.Match(0)

	b.Insert(Loc{0, 2}, "/* note\n")
	b.Insert(Loc{0, 0}, "// header\n")
	if err := b.SetOptionNative("treesitter", false); err != nil {
		t.Fatal(err)
	}
	checkRegexGroups(t, b)
}

// TestTreesitterFailureRetriedOnlyAfterChange checks that Match does not
// retry a failed reparse, and that it does retry once the filetype
// changes or the "treesitter" option is set again, still telling the
// user only once.
func TestTreesitterFailureRetriedOnlyAfterChange(t *testing.T) {
	b := newRegexHighlightedBuffer(t, "package main\n", "retry.go")
	recorder := recordMessages(t)
	reparses := failReparse(t, injectedPanic)
	if err := b.SetOptionNative("treesitter", true); err != nil {
		t.Fatal(err)
	}

	b.Match(0)
	b.Match(0)
	if *reparses != 1 {
		t.Fatalf("reparses after two Match calls = %d, want 1", *reparses)
	}

	if err := b.SetOptionNative("filetype", "c"); err != nil {
		t.Fatal(err)
	}
	b.Match(0)
	b.Match(0)
	if *reparses != 2 {
		t.Fatalf("reparses after a filetype change = %d, want 2", *reparses)
	}

	if err := b.SetOptionNative("treesitter", false); err != nil {
		t.Fatal(err)
	}
	if err := b.SetOptionNative("treesitter", true); err != nil {
		t.Fatal(err)
	}
	b.Match(0)
	b.Match(0)
	if *reparses != 3 {
		t.Fatalf("reparses after setting the option again = %d, want 3", *reparses)
	}
	if len(recorder.messages) != 1 {
		t.Errorf("messages = %q, want exactly one", recorder.messages)
	}
}

// TestTreesitterServesAfterFiletypeChange checks that a failure is
// forgotten once the filetype changes: when the reparse for the new
// filetype succeeds, tree-sitter keeps serving the buffer, and the next
// Match neither reparses nor falls back to the regex engine.
func TestTreesitterServesAfterFiletypeChange(t *testing.T) {
	b := newRegexHighlightedBuffer(t, "package main\n\nvar x = 1\n", "refiletype.c")
	recordMessages(t)
	previous := reparseTreesitter
	t.Cleanup(func() { reparseTreesitter = previous })
	reparses := 0
	reparseTreesitter = func(buffer *tshighlight.Buffer, source []byte) error {
		reparses++
		if reparses == 1 {
			return injectedPanic
		}
		return previous(buffer, source)
	}
	if err := b.SetOptionNative("treesitter", true); err != nil {
		t.Fatal(err)
	}
	b.Match(2)

	if err := b.SetOptionNative("filetype", "go"); err != nil {
		t.Fatal(err)
	}
	b.Match(2)
	if group := b.Match(2)[0].String(); reparses != 2 || group != "statement" {
		t.Errorf(`after the filetype change: reparses = %d, "var" group = %q; want 2 and tree-sitter's "statement"`, reparses, group)
	}
}

// setTreesitter sets the "treesitter" option of b the way setlocal does.
func setTreesitter(t *testing.T, b *Buffer, on bool) {
	t.Helper()
	if err := b.SetOptionNative("treesitter", on); err != nil {
		t.Fatal(err)
	}
}

// missingGrammarMessage is what the user is told about
// missing_grammar.ini, since tree-sitter has no grammar for ini.
const missingGrammarMessage = "missing_grammar.ini: no tree-sitter grammar for filetype ini, using regex highlighting instead"

// TestTreesitterMissingGrammarReportedOnce checks that turning the
// "treesitter" option on for a filetype without a grammar says so once,
// when Match runs rather than when the option is set.
func TestTreesitterMissingGrammarReportedOnce(t *testing.T) {
	b := newRegexHighlightedBuffer(t, "[section]\nkey = value\n", "missing_grammar.ini")
	recorder := recordMessages(t)
	setTreesitter(t, b, true)
	if len(recorder.messages) != 0 {
		t.Fatalf("messages before Match = %q, want none", recorder.messages)
	}
	want := []string{missingGrammarMessage}
	b.Match(0)
	if !reflect.DeepEqual(recorder.messages, want) {
		t.Fatalf("messages after the first Match = %q, want %q", recorder.messages, want)
	}
	b.Match(1)
	b.Match(0)
	if !reflect.DeepEqual(recorder.messages, want) {
		t.Errorf("messages after more Match calls = %q, want still %q", recorder.messages, want)
	}
}

// TestTreesitterMissingGrammarReportedAgain checks that turning the
// "treesitter" option off and on again says so a second time.
func TestTreesitterMissingGrammarReportedAgain(t *testing.T) {
	b := newRegexHighlightedBuffer(t, "[section]\n", "missing_grammar.ini")
	recorder := recordMessages(t)
	setTreesitter(t, b, true)
	b.Match(0)
	setTreesitter(t, b, false)
	setTreesitter(t, b, true)
	b.Match(0)
	if want := []string{missingGrammarMessage, missingGrammarMessage}; !reflect.DeepEqual(recorder.messages, want) {
		t.Errorf("messages = %q, want %q", recorder.messages, want)
	}
}

// TestTreesitterGrammarNotReportedMissing checks that turning the
// "treesitter" option on says nothing for a filetype with a grammar, or
// for one whose syntax file names a filetype with a grammar.
func TestTreesitterGrammarNotReportedMissing(t *testing.T) {
	t.Run("go", func(t *testing.T) {
		checkNoMissingGrammarMessage(t, newRegexHighlightedBuffer(t, "package main\n", "has_grammar.go"))
	})
	t.Run("syntax_file_key", func(t *testing.T) {
		addSyntaxFile(t, "notes", fmt.Sprintf(notesSyntax, "treesitter: markdown"))
		checkNoMissingGrammarMessage(t, newRegexHighlightedBuffer(t, "# Notes\n", "has_grammar.notes"))
	})
}

// TestTreesitterMissingGrammarNotReportedWithoutSyntax checks that
// turning the "treesitter" option on says nothing for a buffer without a
// syntax of its own, which a global set reaches too, such as a plugin's
// pane of unknown filetype or the log, and that the report is consumed.
func TestTreesitterMissingGrammarNotReportedWithoutSyntax(t *testing.T) {
	for name, open := range map[string]func(t *testing.T) *Buffer{
		"unknown": func(t *testing.T) *Buffer {
			return newRegexHighlightedBuffer(t, "hello world\n", "")
		},
		"log": func(t *testing.T) *Buffer {
			b := NewBufferFromString("log line\n", "", BTLog)
			t.Cleanup(b.Close)
			// A filetype that is reported for a buffer with syntax
			// highlighting, so only the buffer type keeps this one quiet.
			b.Settings["filetype"] = "ini"
			return b
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := open(t)
			recorder := recordMessages(t)
			setTreesitter(t, b, true)
			b.Match(0)
			if len(recorder.messages) != 0 || b.tsReportMissingGrammar {
				t.Errorf("messages = %q, report still pending = %v; want none and false", recorder.messages, b.tsReportMissingGrammar)
			}
		})
	}
}

// checkNoMissingGrammarMessage checks that turning the "treesitter"
// option on for b has tree-sitter serve it, without a message.
func checkNoMissingGrammarMessage(t *testing.T, b *Buffer) {
	t.Helper()
	recorder := recordMessages(t)
	setTreesitter(t, b, true)
	b.Match(0)
	if !b.treesitterServes() || len(recorder.messages) != 0 {
		t.Errorf("tree-sitter serves = %v, messages = %q; want true and none", b.treesitterServes(), recorder.messages)
	}
}

// genGoSource builds a syntactically valid, repetitive Go source file
// with nFuncs small functions, for benchmarking highlight cost on a
// large-ish buffer.
func genGoSource(nFuncs int) string {
	var sb strings.Builder
	sb.WriteString("package bench\n\n")
	for i := 0; i < nFuncs; i++ {
		fmt.Fprintf(&sb, "func f%d(x int) int {\n\treturn x + %d\n}\n\n", i, i)
	}
	return sb.String()
}

// benchmarkEditAndMatch simulates the cost pattern a real edit session
// puts on the highlight engine: an edit through the buffer (inserting
// one character into a function name on line 10, or removing it again)
// followed by re-drawing a viewport's worth of lines (Match), repeated
// b.N times, on a ~2000-line Go buffer.
func benchmarkEditAndMatch(b *testing.B, treesitter bool) {
	src := genGoSource(500)
	buf := NewBufferFromString(src, "bench.go", BTDefault)
	buf.Settings["treesitter"] = treesitter

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%2 == 0 {
			buf.Insert(Loc{6, 10}, "y")
		} else {
			buf.Remove(Loc{6, 10}, Loc{7, 10})
		}
		for y := 10; y < 40; y++ {
			buf.Match(y)
		}
	}
}

// BenchmarkTreesitterEditGoBuffer and BenchmarkRegexEditGoBuffer
// compare highlight cost with the "treesitter" setting on vs off,
// editing near the top of a large-ish Go buffer and re-reading a
// 30-line viewport, the pattern a real render pass follows after a
// keystroke. Run with:
//
//	go test ./internal/buffer/... -bench 'EditGoBuffer' -benchmem -run '^$'
func BenchmarkTreesitterEditGoBuffer(b *testing.B) { benchmarkEditAndMatch(b, true) }
func BenchmarkRegexEditGoBuffer(b *testing.B)      { benchmarkEditAndMatch(b, false) }
