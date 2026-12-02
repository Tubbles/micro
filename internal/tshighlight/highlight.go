// Package tshighlight is micro's tree-sitter syntax highlighting backend
// (D-45 in work/roadmap-2026-07-decisions.md). It is strictly opt-in via
// the per-buffer "treesitter" setting; the regex engine in pkg/highlight
// remains the permanent default and fallback.
//
// Buffer fills the exact same highlight.LineMatch shape the regex engine
// fills (see internal/buffer's SharedBuffer.Match), so colorschemes work
// unchanged: internal/config/colorscheme.go's GetColor resolves group
// names by longest-dot-prefix regardless of which engine produced them.
package tshighlight

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"unicode/utf8"

	"github.com/micro-editor/micro/v2/pkg/highlight"
	gotreesitter "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

// parseTimeoutMicros bounds one parse of a buffer, in microseconds. A
// parse that runs longer stops, and Reparse reports errTimeout.
const parseTimeoutMicros = 200_000

// parseTimeout is the limit NewBuffer gives each Highlighter. It is
// parseTimeoutMicros, a variable only so tests can lower it.
var parseTimeout uint64 = parseTimeoutMicros

var (
	errPanic   = errors.New("tree-sitter panicked")
	errTimeout = fmt.Errorf("tree-sitter took longer than %d ms to parse", parseTimeoutMicros/1000)
)

// maxPendingEdits bounds the edits a Buffer keeps for its next Reparse.
// Past it, the Buffer drops its tree, so a replace-all or a macro does
// not pay for every edit, and the next Reparse parses from scratch.
const maxPendingEdits = 64

// highlightDocument parses and highlights the whole of source, reusing
// oldTree if it is not nil. It is a variable only so tests can make it
// panic.
var highlightDocument = func(highlighter *gotreesitter.Highlighter, source []byte, oldTree *gotreesitter.Tree) ([]gotreesitter.HighlightRange, *gotreesitter.Tree) {
	return highlighter.HighlightIncremental(source, oldTree)
}

// Point is a position in a document: Row counts the '\n' bytes before
// it, and Column the bytes between the last of them and it.
type Point struct {
	Row, Column int
}

// Edit describes one change to a document, in the byte offsets and
// points of the document as it was just before the change: the bytes
// from StartByte to OldEndByte were replaced by bytes that end at
// NewEndByte.
type Edit struct {
	StartByte, OldEndByte, NewEndByte    int
	StartPoint, OldEndPoint, NewEndPoint Point
}

// spellCapturePattern matches @spell / @nospell capture tokens in a
// highlight query. These are nvim-treesitter's spellcheck metadata
// channel, not highlight groups: a node captured "@comment @spell"
// yields two identical-span captures. gotreesitter v0.20.9 returned
// both and its overlap resolution kept the @spell one, so the node
// rendered under an unknown "spell" group, i.e. unstyled, instead of as
// a comment. Since v0.57.0 the Highlighter drops @spell and @nospell
// captures itself, so stripSpellCaptures, which removes the tokens
// before query compilation, is redundant with the version pinned in
// go.mod, but harmless. The initial 14-language set's queries contain
// no @spell at all (verified against the gotreesitter version pinned in
// go.mod), so this only affects languages whose queries use it (odin is
// the first bundled one).
var spellCapturePattern = regexp.MustCompile(`@(no)?spell\b`)

func stripSpellCaptures(query string) string {
	return spellCapturePattern.ReplaceAllString(query, "")
}

// Buffer holds the tree-sitter parsing and highlighting state for one
// micro buffer. It is created (via NewBuffer) once a grammar is known to
// exist for the buffer's filetype, then reused across edits: describe
// each edit with Edit (or call DropTree for a change that cannot be
// described), call Reparse after edits, and LineMatch to read a line's
// highlight groups.
//
// Buffer is not safe for concurrent use; callers (internal/buffer) drive
// it from the same goroutine that owns the underlying micro Buffer, the
// same assumption pkg/highlight's regex engine already makes.
type Buffer struct {
	highlighter *gotreesitter.Highlighter

	// tree is the tree of the last successful Reparse, or nil when the
	// next Reparse must parse from scratch. pendingEdits are the edits
	// made to its document since, in order.
	tree         *gotreesitter.Tree
	pendingEdits []gotreesitter.InputEdit

	source     []byte
	lineStarts []int // byte offset of the start of each line in source
	ranges     []gotreesitter.HighlightRange

	// lineCache memoizes LineMatch results between calls to Reparse.
	// bufwindow.go's getStyle calls Match(y) once per rendered column on
	// a line, so without this a single render pass would redo the
	// byte->rune conversion for the same line width times; see D-48
	// discussion in Reparse's doc comment.
	lineCache map[int]highlight.LineMatch
}

// NewBuffer creates a tree-sitter highlighting Buffer for the given
// micro filetype, or returns (nil, false) if no grammar is registered
// for it or its grammar panics in warmUp (the caller should fall back
// to the regex highlighter).
func NewBuffer(filetype string) (*Buffer, bool) {
	entry := languageEntry(filetype)
	if entry == nil {
		return nil, false
	}
	lang := entry.Language()
	if lang == nil {
		return nil, false
	}
	if !warmUp(filetype, entry, lang) {
		return nil, false
	}

	opts := []gotreesitter.HighlighterOption{gotreesitter.WithHighlighterTimeoutMicros(parseTimeout)}
	if entry.TokenSourceFactory != nil {
		// Some grammars (c and cpp among micro's filetypes, at the
		// gotreesitter version pinned in go.mod) register a
		// language-specific lexer bridge instead of the generic DFA
		// lexer. grammars.ParseFile follows the same nil-check to decide
		// between Parser.Parse and Parser.ParseWithTokenSource; the
		// Highlighter equivalent is this option.
		factory := entry.TokenSourceFactory
		opts = append(opts, gotreesitter.WithTokenSourceFactory(func(source []byte) gotreesitter.TokenSource {
			return factory(source, lang)
		}))
	}

	highlighter, err := gotreesitter.NewHighlighter(lang, highlightQuery(filetype, entry), opts...)
	if err != nil {
		return nil, false
	}
	return &Buffer{highlighter: highlighter, lineCache: make(map[int]highlight.LineMatch)}, true
}

// warmedUp holds the filetypes warmUp has prepared in this process.
var (
	warmedUpLock sync.Mutex
	warmedUp     = map[string]bool{}
)

// warmUp parses a one byte document of filetype, once per process, with
// a parser that has no timeout. gotreesitter builds a language's parse
// tables on its first parse and keeps them on the Language, and it
// counts that work against the timeout, so without this a slow machine
// could time out on the first file of a language with large tables and
// fall back to the regex engine. warmUp reports false if gotreesitter
// panicked.
func warmUp(filetype string, entry *grammars.LangEntry, lang *gotreesitter.Language) (ok bool) {
	warmedUpLock.Lock()
	defer warmedUpLock.Unlock()
	if warmedUp[filetype] {
		return true
	}
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	warmUpParse(entry, lang)
	warmedUp[filetype] = true
	return true
}

// warmUpParse parses a one byte document the way the Highlighter parses
// a document, with the token source of entry if it has one, and
// releases the tree. HighlightIncremental does not parse an empty
// document. It is a variable only so tests can count its calls and make
// it panic.
var warmUpParse = func(entry *grammars.LangEntry, lang *gotreesitter.Language) {
	source := []byte("a")
	parser := gotreesitter.NewParser(lang)
	var tree *gotreesitter.Tree
	if entry.TokenSourceFactory != nil {
		tree, _ = parser.ParseWithTokenSource(source, entry.TokenSourceFactory(source, lang))
	} else {
		tree, _ = parser.Parse(source)
	}
	tree.Release()
}

// HasTree reports whether the next Reparse can reuse the tree of the
// last one, which is when Edit records edits. Callers can skip working
// out an edit while it is false.
func (b *Buffer) HasTree() bool {
	return b.tree != nil
}

// Edit records an edit made to the document since the last Reparse, so
// that the next Reparse can reuse the unchanged parts of its tree. Edits
// must be recorded in the order they were made, each in the coordinates
// of the document as it was just before it. Without a tree Edit does
// nothing, and past maxPendingEdits it drops the tree instead.
func (b *Buffer) Edit(edit Edit) {
	if b.tree == nil {
		return
	}
	if len(b.pendingEdits) == maxPendingEdits {
		b.DropTree()
		return
	}
	b.pendingEdits = append(b.pendingEdits, gotreesitter.InputEdit{
		StartByte:   uint32(edit.StartByte),
		OldEndByte:  uint32(edit.OldEndByte),
		NewEndByte:  uint32(edit.NewEndByte),
		StartPoint:  treePoint(edit.StartPoint),
		OldEndPoint: treePoint(edit.OldEndPoint),
		NewEndPoint: treePoint(edit.NewEndPoint),
	})
}

func treePoint(point Point) gotreesitter.Point {
	return gotreesitter.Point{Row: uint32(point.Row), Column: uint32(point.Column)}
}

// DropTree makes the next Reparse parse from scratch. Call it for any
// change to the document that was not recorded with Edit.
func (b *Buffer) DropTree() {
	b.tree.Release()
	b.tree = nil
	b.pendingEdits = b.pendingEdits[:0]
}

// Reparse re-parses and re-highlights source (the buffer's full
// content, e.g. LineArray.Bytes()) and caches the resulting captures for
// LineMatch to read.
//
// When the Buffer still has the tree of its last Reparse, Reparse applies
// the pending edits to it and parses incrementally, so gotreesitter
// reuses the subtrees the edits did not touch. Otherwise it parses from
// scratch.
//
// The highlight query still runs over the whole new tree, the per-edit
// cost D-48 asks to restrict. It is mitigated on the read side: LineMatch
// only converts gotreesitter's byte-offset captures into a line's
// rune-indexed highlight.LineMatch when that line is asked for,
// and internal/buffer only calls Reparse lazily from Match(), not from
// MarkModified directly, so a buffer that changes off-screen (a
// background tab, a bulk replace-all before the next render) reparses at
// most once, right before its next redraw, not once per edit.
//
// Reparse returns an error instead of a result when the parse runs past
// parseTimeoutMicros (errTimeout) or stops early for another reason, or
// when gotreesitter panics (errPanic, recovered here). A Buffer whose
// Reparse failed must not be used again: the failure leaves its
// Highlighter in an unknown state.
func (b *Buffer) Reparse(source []byte) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = fmt.Errorf("%w: %v", errPanic, value)
		}
	}()
	oldTree := b.tree
	b.tree = nil
	// gotreesitter hands back oldTree itself, with one more handle, when
	// source did not change, so releasing it once is right either way.
	defer oldTree.Release()
	for _, edit := range b.pendingEdits {
		oldTree.Edit(edit)
	}
	b.pendingEdits = b.pendingEdits[:0]
	ranges, tree := highlightDocument(b.highlighter, source, oldTree)
	if err := parseStopError(tree); err != nil {
		tree.Release()
		return err
	}
	b.tree = tree
	b.source = source
	b.ranges = ranges
	b.lineStarts = computeLineStarts(source)
	clear(b.lineCache)
	return nil
}

// parseStopError reports a parse that stopped before the end of the
// document. An accepted prefix is the exception: gotreesitter accepted a
// tree for the start of the document and the highlighter colors it, and
// YAML documents in the middle of an edit can end that way.
func parseStopError(tree *gotreesitter.Tree) error {
	if !tree.ParseStoppedEarly() {
		return nil
	}
	switch reason := tree.ParseStopReason(); reason {
	case gotreesitter.ParseStopAcceptedPrefix:
		return nil
	case gotreesitter.ParseStopTimeout:
		return errTimeout
	default:
		return fmt.Errorf("tree-sitter stopped parsing early: %s", reason)
	}
}

// LineMatch returns the tree-sitter-derived highlight.LineMatch for line
// y, converting gotreesitter's document-relative byte-offset
// HighlightRanges to micro's per-line rune-column LineMatch. Results are
// cached until the next Reparse.
func (b *Buffer) LineMatch(y int) highlight.LineMatch {
	if m, ok := b.lineCache[y]; ok {
		return m
	}
	m := b.computeLineMatch(y)
	b.lineCache[y] = m
	return m
}

func (b *Buffer) computeLineMatch(y int) highlight.LineMatch {
	match := highlight.LineMatch{0: 0}
	if y < 0 || y >= len(b.lineStarts) {
		return match
	}

	lineStart := b.lineStarts[y]
	var lineEnd int
	if y+1 < len(b.lineStarts) {
		lineEnd = b.lineStarts[y+1]
	} else {
		lineEnd = len(b.source)
	}
	lineData := b.source[lineStart:lineEnd]
	// computeLineStarts only ever splits on '\n', so a Windows-style
	// line ending leaves a trailing '\r' in lineData; strip it so rune
	// columns line up with micro's own line storage, which never
	// includes line-ending bytes (see LineArray.Bytes).
	if n := len(lineData); n > 0 && lineData[n-1] == '\r' {
		lineData = lineData[:n-1]
	}

	// b.ranges is sorted by StartByte and non-overlapping (gotreesitter's
	// Highlight/HighlightIncremental resolve overlapping captures before
	// returning, picking the narrowest one at each position), so a
	// binary search for the first range that could reach this line plus
	// a linear scan until ranges move past it is enough.
	first := sort.Search(len(b.ranges), func(i int) bool {
		return b.ranges[i].EndByte > uint32(lineStart)
	})
	for i := first; i < len(b.ranges); i++ {
		r := b.ranges[i]
		if int(r.StartByte) >= lineEnd {
			break
		}
		startCol := runeColumn(lineData, clampInt(int(r.StartByte)-lineStart, 0, len(lineData)))
		endCol := runeColumn(lineData, clampInt(int(r.EndByte)-lineStart, 0, len(lineData)))
		match[startCol] = captureGroup(r.Capture)
		match[endCol] = 0
	}
	return match
}

// runeColumn converts a byte offset within line into a rune (character)
// column, matching the rune-indexed convention pkg/highlight's regex
// engine uses for LineMatch keys. A capture starting after a multi-byte
// rune must land on that rune's column, not its byte offset, or the
// display layer (which walks LineMatch by rune column, see
// bufwindow.go's getStyle) would color the wrong character.
func runeColumn(line []byte, byteOffset int) int {
	return utf8.RuneCount(line[:byteOffset])
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// computeLineStarts returns the byte offset of the start of each line in
// source, split on '\n' (matching exactly how LineArray.Bytes joins
// lines, whether the buffer uses unix or dos line endings).
func computeLineStarts(source []byte) []int {
	starts := make([]int, 1, 16)
	starts[0] = 0
	for i, c := range source {
		if c == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}
