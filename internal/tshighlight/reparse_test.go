package tshighlight

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/micro-editor/micro/v2/pkg/highlight"
	gotreesitter "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

// TestReparseReportsPanic checks that a panic inside gotreesitter comes
// out of Reparse as an errPanic error instead of unwinding into the
// caller, which in micro is the draw loop.
func TestReparseReportsPanic(t *testing.T) {
	previous := highlightDocument
	t.Cleanup(func() { highlightDocument = previous })
	highlightDocument = func(*gotreesitter.Highlighter, []byte, *gotreesitter.Tree) ([]gotreesitter.HighlightRange, *gotreesitter.Tree) {
		panic("injected")
	}

	buffer, ok := NewBuffer("go")
	if !ok {
		t.Fatal(`NewBuffer("go") = false, want a grammar for "go"`)
	}
	err := buffer.Reparse([]byte("package main\n"))
	if !errors.Is(err, errPanic) || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("Reparse error = %v, want errPanic carrying the panic value", err)
	}
}

// TestFailedReparseKeepsNoTree checks that a Reparse that fails, by a
// panic or by the timeout, leaves the Buffer with no tree to reuse.
func TestFailedReparseKeepsNoTree(t *testing.T) {
	failures := map[string]func(t *testing.T, buffer *Buffer){
		"panic": func(t *testing.T, _ *Buffer) {
			previous := highlightDocument
			t.Cleanup(func() { highlightDocument = previous })
			highlightDocument = func(*gotreesitter.Highlighter, []byte, *gotreesitter.Tree) ([]gotreesitter.HighlightRange, *gotreesitter.Tree) {
				panic("injected")
			}
		},
		"timeout": func(t *testing.T, buffer *Buffer) {
			previous := parseTimeout
			t.Cleanup(func() { parseTimeout = previous })
			parseTimeout = 1
			limited, _ := NewBuffer("go")
			buffer.highlighter = limited.highlighter
		},
	}
	for name, fail := range failures {
		t.Run(name, func(t *testing.T) {
			buffer, _ := NewBuffer("go")
			if err := buffer.Reparse([]byte("package main\n")); err != nil || !buffer.HasTree() {
				t.Fatalf("Reparse = %v, tree kept = %v; want nil, true", err, buffer.HasTree())
			}
			fail(t, buffer)
			if err := buffer.Reparse(generatedGoSource(1000)); err == nil {
				t.Fatal("Reparse = nil, want the injected failure")
			}
			if buffer.HasTree() {
				t.Error("tree kept after a failed Reparse, want none")
			}
		})
	}
}

// TestPendingEditsBounded checks that the Buffer keeps up to
// maxPendingEdits edits for its next Reparse, and drops its tree at the
// next one. The edits are never applied, so their values do not matter.
func TestPendingEditsBounded(t *testing.T) {
	buffer, _ := NewBuffer("go")
	if err := buffer.Reparse([]byte("package main\n")); err != nil {
		t.Fatal(err)
	}
	for count := 1; count <= maxPendingEdits+1; count++ {
		buffer.Edit(Edit{})
		if got, want := buffer.HasTree(), count <= maxPendingEdits; got != want {
			t.Fatalf("tree kept after %d edits = %v, want %v", count, got, want)
		}
	}
}

func generatedGoSource(functions int) []byte {
	var source strings.Builder
	source.WriteString("package main\n\n")
	for index := 0; index < functions; index++ {
		fmt.Fprintf(&source, "func f%d(x int) int {\n\treturn x + %d\n}\n\n", index, index)
	}
	return []byte(source.String())
}

// TestReparseReportsTimeout checks that a parse stopped by the timeout
// is an errTimeout error, where the plain Highlight call returned no
// ranges and so looked like an empty document, and that an empty
// document, under the same limit, is still not a failure.
func TestReparseReportsTimeout(t *testing.T) {
	previous := parseTimeout
	t.Cleanup(func() { parseTimeout = previous })
	parseTimeout = 1

	buffer, ok := NewBuffer("go")
	if !ok {
		t.Fatal(`NewBuffer("go") = false, want a grammar for "go"`)
	}
	if err := buffer.Reparse(nil); err != nil {
		t.Fatalf("Reparse of an empty document = %v, want nil", err)
	}

	var source strings.Builder
	source.WriteString("package main\n\n")
	for index := 0; index < 1000; index++ {
		fmt.Fprintf(&source, "func f%d(x int) int {\n\treturn x + %d\n}\n\n", index, index)
	}
	if err := buffer.Reparse([]byte(source.String())); !errors.Is(err, errTimeout) {
		t.Fatalf("Reparse with a 1 µs limit = %v, want errTimeout", err)
	}
}

// forgetWarmUps makes warmUp treat every filetype as new for the rest of
// the test, and restores warmUpParse afterwards.
func forgetWarmUps(t *testing.T) {
	previousWarmedUp, previousParse := warmedUp, warmUpParse
	t.Cleanup(func() { warmedUp, warmUpParse = previousWarmedUp, previousParse })
	warmedUp = map[string]bool{}
}

// TestWarmUpOncePerFiletype checks that NewBuffer parses a filetype's
// warm up document once per process, not once per Buffer. Whether the
// warm up keeps the first timed parse within the limit is not tested:
// that needs a limit between two machine dependent durations, and a
// process where nothing parsed the language before.
func TestWarmUpOncePerFiletype(t *testing.T) {
	forgetWarmUps(t)
	parse := warmUpParse
	calls := map[string]int{}
	warmUpParse = func(entry *grammars.LangEntry, lang *gotreesitter.Language) {
		calls[entry.Name]++
		parse(entry, lang)
	}

	for _, filetype := range []string{"odin", "go", "odin"} {
		if _, ok := NewBuffer(filetype); !ok {
			t.Fatalf("NewBuffer(%q) = false, want a grammar", filetype)
		}
	}
	if want := map[string]int{"odin": 1, "go": 1}; !reflect.DeepEqual(calls, want) {
		t.Errorf("warm up parses = %v, want %v", calls, want)
	}
}

// TestWarmUpPanicMeansNoGrammar checks that a grammar that panics on the
// warm up document gets no Buffer, so the caller uses the regex engine.
func TestWarmUpPanicMeansNoGrammar(t *testing.T) {
	forgetWarmUps(t)
	warmUpParse = func(*grammars.LangEntry, *gotreesitter.Language) { panic("injected") }

	if buffer, ok := NewBuffer("go"); ok || buffer != nil {
		t.Fatalf(`NewBuffer("go") = (%v, %v), want (nil, false)`, buffer, ok)
	}
}

// TestLineMatchBeforeReparse checks that a Buffer whose Reparse never
// succeeded gives every line an empty match instead of panicking.
func TestLineMatchBeforeReparse(t *testing.T) {
	buffer, ok := NewBuffer("go")
	if !ok {
		t.Fatal(`NewBuffer("go") = false, want a grammar for "go"`)
	}
	if match := buffer.LineMatch(0); !reflect.DeepEqual(match, highlight.LineMatch{0: 0}) {
		t.Errorf("LineMatch(0) = %v, want an empty match", match)
	}
}
