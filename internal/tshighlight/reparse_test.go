package tshighlight

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// TestReparseReportsPanic checks that a panic inside gotreesitter comes
// out of Reparse as an errPanic error instead of unwinding into the
// caller, which in micro is the draw loop.
func TestReparseReportsPanic(t *testing.T) {
	previous := highlightDocument
	t.Cleanup(func() { highlightDocument = previous })
	highlightDocument = func(*gotreesitter.Highlighter, []byte) ([]gotreesitter.HighlightRange, *gotreesitter.Tree) {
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
