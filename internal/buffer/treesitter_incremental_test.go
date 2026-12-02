package buffer

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/micro-editor/micro/v2/internal/tshighlight"
	"github.com/micro-editor/micro/v2/internal/util"
)

// reparseCounts counts tree-sitter reparses by whether they could reuse
// the tree of the reparse before.
type reparseCounts struct {
	fresh, incremental int
}

// countReparses counts every tree-sitter reparse from now on.
func countReparses(t *testing.T) *reparseCounts {
	previous := reparseTreesitter
	t.Cleanup(func() { reparseTreesitter = previous })
	counts := &reparseCounts{}
	reparseTreesitter = func(tsb *tshighlight.Buffer, source []byte) error {
		if tsb.HasTree() {
			counts.incremental++
		} else {
			counts.fresh++
		}
		return previous(tsb, source)
	}
	return counts
}

// checkRecordedEdits checks, from now on, that every edit recorded with
// tree-sitter describes the change b has just gone through, and returns
// the number of edits recorded. Each must be an insert or a removal that
// turns the text before it into the text after it, with points that are
// the rows and byte columns of its offsets.
func checkRecordedEdits(t *testing.T, b *Buffer) *int {
	previous := recordTreesitterEdit
	t.Cleanup(func() { recordTreesitterEdit = previous })
	before := b.Bytes()
	count := 0
	recordTreesitterEdit = func(tsb *tshighlight.Buffer, edit tshighlight.Edit) {
		after := b.Bytes()
		if problem := editProblem(before, after, edit); problem != "" {
			t.Fatalf("recorded edit %+v %s; text before around it %q, after %q",
				edit, problem, around(before, edit.StartByte), around(after, edit.StartByte))
		}
		before = after
		count++
		previous(tsb, edit)
	}
	return &count
}

// editProblem says what is wrong with edit as a description of the
// change from before to after, or returns "".
func editProblem(before, after []byte, edit tshighlight.Edit) string {
	if edit.OldEndByte != edit.StartByte && edit.NewEndByte != edit.StartByte {
		return "is neither an insert nor a removal"
	}
	if edit.StartByte > edit.OldEndByte || edit.OldEndByte > len(before) || edit.StartByte > edit.NewEndByte || edit.NewEndByte > len(after) {
		return "is out of range"
	}
	rebuilt := append(append(append([]byte{}, before[:edit.StartByte]...), after[edit.StartByte:edit.NewEndByte]...), before[edit.OldEndByte:]...)
	if !bytes.Equal(rebuilt, after) {
		return "does not turn the text before into the text after"
	}
	if pointAt(before, edit.StartByte) != edit.StartPoint || pointAt(before, edit.OldEndByte) != edit.OldEndPoint || pointAt(after, edit.NewEndByte) != edit.NewEndPoint {
		return "has points that do not match its offsets"
	}
	return ""
}

// around returns the bytes of text up to 20 bytes either side of offset.
func around(text []byte, offset int) []byte {
	offset = min(max(offset, 0), len(text))
	return text[max(offset-20, 0):min(offset+20, len(text))]
}

// pointAt returns the row and byte column of offset in text.
func pointAt(text []byte, offset int) tshighlight.Point {
	lineStart := bytes.LastIndexByte(text[:offset], '\n') + 1
	return tshighlight.Point{Row: bytes.Count(text[:offset], []byte{'\n'}), Column: offset - lineStart}
}

// TestUndescribedChangeForcesFreshParse checks that a change insert and
// remove did not describe to tree-sitter makes the next reparse start
// from scratch, while an edit through Insert does not.
func TestUndescribedChangeForcesFreshParse(t *testing.T) {
	changes := map[string]func(b *Buffer){
		// The way Retab changes lines.
		"MarkModified": func(b *Buffer) {
			b.lines[2].data = []byte("const x = 1")
			b.MarkModified(2, 2)
		},
		"fileformat": func(b *Buffer) {
			if err := b.SetOptionNative("fileformat", "dos"); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			b := newRegexHighlightedBuffer(t, "package main\n\nvar x = 1\n", "undescribed_"+name+".go")
			b.Settings["treesitter"] = true
			counts := countReparses(t)
			b.Match(0)
			b.Insert(Loc{0, 3}, "var y = 2\n")
			b.Match(0)
			change(b)
			b.Insert(Loc{0, 4}, "var z = 3\n")
			b.Match(0)
			if counts.fresh != 2 || counts.incremental != 1 {
				t.Errorf("%d fresh reparses, %d incremental; want 2 and 1", counts.fresh, counts.incremental)
			}
		})
	}
}

// TestEditWhileTreesitterDoesNotServeRecordsNothing checks that an edit
// made while the "treesitter" option is off records no edit with the
// tree-sitter state that stays behind, and drops its tree instead.
func TestEditWhileTreesitterDoesNotServeRecordsNothing(t *testing.T) {
	b := newRegexHighlightedBuffer(t, "package main\n\nvar x = 1\n", "not_served.go")
	b.Settings["treesitter"] = true
	b.Match(0)
	b.Settings["treesitter"] = false
	b.Insert(Loc{0, 3}, "var y = 2\n")
	if b.tsHighlighter.HasTree() {
		t.Error("tree kept after an edit while tree-sitter did not serve the buffer, want none")
	}
}

// incrementalEditCount is the number of edits each run of
// TestTreesitterIncrementalMatchesFreshParse makes.
const incrementalEditCount = 150

// TestTreesitterIncrementalMatchesFreshParse edits buffers through their
// own Insert and Remove and checks that every edit recorded with
// tree-sitter describes the change exactly, and that after every edit
// each line's tree-sitter groups, from an incremental reparse, are those
// a fresh parse of the same text gives. Each language runs once with
// unix and once with dos line endings.
func TestTreesitterIncrementalMatchesFreshParse(t *testing.T) {
	for _, sample := range incrementalSamples(t) {
		for _, endings := range []string{"unix", "dos"} {
			t.Run(sample.filetype+"_"+endings, func(t *testing.T) {
				text := sample.text
				if endings == "dos" {
					text = strings.ReplaceAll(text, "\n", "\r\n")
				}
				checkIncrementalRun(t, sample.filetype, text, "incremental_"+endings+"."+sample.extension)
			})
		}
	}
}

func checkIncrementalRun(t *testing.T, filetype, text, path string) {
	b := newRegexHighlightedBuffer(t, text, path)
	if got := b.Settings["filetype"]; got != filetype {
		t.Fatalf("filetype of %s = %v, want %s", path, got, filetype)
	}
	if strings.Contains(text, "\r\n") != (b.Endings == FFDos) {
		t.Fatalf("line endings of %s = %v, do not match the text", path, b.Endings)
	}
	b.Settings["treesitter"] = true
	counts := countReparses(t)
	editor := randomEditor{random: rand.New(rand.NewSource(1)), buffer: b}
	// One reference for the run, since compiling a query, odin's above
	// all, takes far longer than parsing these texts. It only ever
	// parses from scratch.
	reference, ok := tshighlight.NewBuffer(filetype)
	if !ok {
		t.Fatalf("no tree-sitter grammar for %s", filetype)
	}
	checkMatchesFreshParse(t, b, reference, "the initial parse")
	recorded := checkRecordedEdits(t, b)
	for step := 0; step < incrementalEditCount; step++ {
		var edit string
		switch step {
		case incrementalEditCount / 2:
			edit = editor.remove(b.Start(), b.End())
		case incrementalEditCount/2 + 1:
			edit = editor.insert(b.Start(), text)
		default:
			edit = editor.edit(step)
		}
		checkMatchesFreshParse(t, b, reference, fmt.Sprintf("edit %d (%s)", step, edit))
	}
	if counts.fresh != 1 || counts.incremental == 0 || *recorded < counts.incremental {
		t.Errorf("%d fresh reparses, %d incremental, %d edits recorded; want only the first fresh, and an edit for each incremental one",
			counts.fresh, counts.incremental, *recorded)
	}
}

// checkMatchesFreshParse checks that every line of b has the groups
// reference gives it after parsing b's text from scratch.
func checkMatchesFreshParse(t *testing.T, b *Buffer, reference *tshighlight.Buffer, edit string) {
	t.Helper()
	b.Match(0)
	if b.tsFailed {
		t.Fatalf("tree-sitter failed after %s", edit)
	}
	reference.DropTree()
	if err := reference.Reparse(b.Bytes()); err != nil {
		t.Fatalf("fresh parse after %s: %v", edit, err)
	}
	for y := 0; y < b.LinesNum(); y++ {
		if got, want := b.Match(y), reference.LineMatch(y); !reflect.DeepEqual(got, want) {
			t.Fatalf("after %s, line %d %q:\nincremental %v\nfresh       %v", edit, y, b.Line(y), got, want)
		}
	}
}

// incrementalSample is a text that
// TestTreesitterIncrementalMatchesFreshParse edits.
type incrementalSample struct {
	filetype, extension, text string
}

func incrementalSamples(t *testing.T) []incrementalSample {
	read := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	return []incrementalSample{
		{"go", "go", read("loc.go")},
		{"lua", "lua", read("../../runtime/plugins/autoclose/autoclose.lua")},
		{"yaml", "yaml", read("../../runtime/syntax/go.yaml")},
		{"markdown", "md", read("../../runtime/help/tutorial.md")},
		{"c", "c", cSample},
		{"python", "py", pythonSample},
		{"odin", "odin", odinSample},
		{"javascript", "js", javascriptSample},
	}
}

// randomEditor makes the edits of one run, through the buffer's own
// Insert and Remove.
type randomEditor struct {
	random *rand.Rand
	buffer *Buffer
}

// incrementalCharacters are the single characters editor inserts,
// multi-byte runes and a lone '\r' (kept as a byte of the line) among
// them.
var incrementalCharacters = []string{
	"a", "Z", "_", "0", " ", "\t", "{", "}", "(", ")", "[", "]", "\"", "'", "`",
	";", ":", ",", ".", "=", "#", "/", "*", "-", "\n", "\r", "é", "中", "😀",
}

// incrementalSnippets are the multi-line texts editor inserts, with
// multi-byte runes and both "\n" and "\r\n" line breaks.
var incrementalSnippets = []string{
	"{\n\tü := \"中\"\n}\n",
	"// ñ\r\nx",
	"\"é\n",
	"😀 = [1, 2]\r\n",
	"\n\n",
	"/* å\nä */",
}

func (editor randomEditor) pick(choices []string) string {
	return choices[editor.random.Intn(len(choices))]
}

func (editor randomEditor) location() Loc {
	y := editor.random.Intn(editor.buffer.LinesNum())
	x := editor.random.Intn(util.CharacterCount(editor.buffer.LineBytes(y)) + 1)
	return Loc{x, y}
}

func (editor randomEditor) insert(loc Loc, text string) string {
	editor.buffer.Insert(loc, text)
	return fmt.Sprintf("insert %q at %v", text, loc)
}

func (editor randomEditor) remove(start, end Loc) string {
	start = clamp(start, editor.buffer.LineArray)
	end = clamp(end, editor.buffer.LineArray)
	editor.buffer.Remove(start, end)
	return fmt.Sprintf("remove %v to %v", start, end)
}

// edit makes one edit of the kind step selects, and describes it.
func (editor randomEditor) edit(step int) string {
	b := editor.buffer
	switch step % 9 {
	case 0:
		return editor.insert(editor.location(), editor.pick(incrementalCharacters))
	case 1:
		// Lines copied from elsewhere in the text, as a paste would.
		start := editor.location()
		copied := b.Substr(start, clamp(Loc{editor.random.Intn(40), start.Y + 1 + editor.random.Intn(4)}, b.LineArray))
		return editor.insert(editor.location(), string(copied))
	case 2:
		return editor.insert(editor.location(), editor.pick(incrementalSnippets))
	case 3:
		// Inside one line.
		start := editor.location()
		lineLength := util.CharacterCount(b.LineBytes(start.Y))
		return editor.remove(start, Loc{min(start.X+1+editor.random.Intn(8), lineLength), start.Y})
	case 4:
		start := editor.location()
		return editor.remove(start, start.Move(1+editor.random.Intn(120), b))
	case 5:
		if editor.random.Intn(2) == 0 {
			return editor.insert(b.Start(), editor.pick(incrementalCharacters))
		}
		return editor.remove(b.Start(), b.Start().Move(1+editor.random.Intn(3), b))
	case 6:
		if editor.random.Intn(2) == 0 {
			return editor.insert(b.End(), editor.pick(incrementalSnippets))
		}
		return editor.remove(b.End().Move(-1-editor.random.Intn(3), b), b.End())
	case 7:
		loc, found := editor.afterMultiByteCharacter()
		if !found {
			return editor.insert(editor.location(), "é")
		}
		return editor.insert(loc, editor.pick(incrementalCharacters))
	default:
		// A removal that takes a multi-byte character with it.
		loc, found := editor.afterMultiByteCharacter()
		if !found {
			return editor.insert(editor.location(), "中")
		}
		return editor.remove(loc.Move(-1-editor.random.Intn(2), b), loc.Move(editor.random.Intn(3), b))
	}
}

// afterMultiByteCharacter returns the location right after a multi-byte
// character, searching from a random line.
func (editor randomEditor) afterMultiByteCharacter() (Loc, bool) {
	lineCount := editor.buffer.LinesNum()
	first := editor.random.Intn(lineCount)
	for offset := 0; offset < lineCount; offset++ {
		y := (first + offset) % lineCount
		line := editor.buffer.LineBytes(y)
		for x := 1; len(line) > 0; x++ {
			_, _, size := util.DecodeCharacter(line)
			line = line[size:]
			if size > 1 {
				return Loc{x, y}, true
			}
		}
	}
	return Loc{}, false
}

const cSample = `#include <stdio.h>
#include <string.h>

/* Grüße: a sample with multi-byte text, 中文 and 😀. */
typedef struct point {
	int x, y;
} point;

static const char *greeting = "héllo, wörld";

static int add(int a, int b)
{
	return a + b; // sum ü
}

int main(int argc, char **argv)
{
	point p = { .x = 1, .y = 2 };
	for (int i = 0; i < argc; i++) {
		if (strlen(argv[i]) > 3) {
			printf("%s: %d\n", argv[i], add(p.x, i));
		}
	}
	switch (p.y) {
	case 2:
		puts(greeting);
		break;
	default:
		return 1;
	}
	return 0;
}
`

const pythonSample = `import os
from dataclasses import dataclass

# Café: a sample with multi-byte text, 日本語 and 🐍.


@dataclass
class Point:
    x: int = 0
    y: int = 0

    def distance(self, other: "Point") -> float:
        """Return the distance to other, in ünits."""
        return ((self.x - other.x) ** 2 + (self.y - other.y) ** 2) ** 0.5


def main(argv):
    points = [Point(i, i * 2) for i in range(10)]
    total = sum(p.distance(points[0]) for p in points)
    if total > 10 and not os.environ.get("QUIET"):
        print(f"total: {total:.2f} ✓")
    with open(argv[0], encoding="utf-8") as handle:
        for line in handle:
            yield line.strip()


if __name__ == "__main__":
    main(["naïve.txt"])
`

const odinSample = `package main

import "core:fmt"
import "core:strings"

// Smörgåsbord: a sample with multi-byte text, 中文 and 🦫.

Point :: struct {
	x, y: int,
}

Shape :: union {
	Point,
	f32,
}

add :: proc(a, b: int) -> int {
	return a + b
}

main :: proc() {
	p := Point{x = 1, y = 2}
	names := []string{"åsa", "björn", "zoë"}
	for name, index in names {
		if strings.has_prefix(name, "b") {
			fmt.println(index, name, add(p.x, index))
		}
	}
	switch p.y {
	case 2:
		fmt.println("två")
	case:
		fmt.println("other")
	}
	defer fmt.println("done ✓")
}
`

const javascriptSample = `'use strict';

// Ñandú: a sample with multi-byte text, 한국어 and 🎉.
const greeting = "héllo";

class Point {
	constructor(x, y) {
		this.x = x;
		this.y = y;
	}

	distance(other) {
		return Math.hypot(this.x - other.x, this.y - other.y);
	}
}

function main(names) {
	const points = names.map((name, index) => new Point(index, name.length));
	for (const point of points) {
		if (point.y > 3) {
			console.log(` + "`${greeting}: ${point.distance(points[0])} ✓`" + `);
		}
	}
	return points.filter((p) => p.x % 2 === 0);
}

module.exports = { main, Point };
`
