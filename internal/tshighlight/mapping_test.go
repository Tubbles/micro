package tshighlight

import (
	"testing"

	"github.com/micro-editor/micro/v2/internal/config"
	"github.com/micro-editor/micro/v2/pkg/highlight"
)

// plainTargets are the captureGroups targets the default colorscheme
// may leave plain, each with the reason.
var plainTargets = map[string]string{
	"default":          "the captures that ask for no color (@none, @embedded)",
	"symbol":           "the regex syntax files give punctuation the same group, and the default colorscheme defines no symbol group",
	"symbol.brackets":  "the regex syntax files give brackets the same group, and the default colorscheme leaves brackets plain on purpose",
	"symbol.attribute": "the regex syntax files color attributes with no common group (identifier in html.yaml, special in rust.yaml), so none was picked",
}

// TestCaptureTargetsColored checks the rule of captureGroups' doc
// comment against the default colorscheme: every target that
// plainTargets does not list gets a color, through its own name or the
// longest dot prefix the colorscheme defines.
func TestCaptureTargetsColored(t *testing.T) {
	config.InitRuntimeFiles(false)
	previousColorscheme, previousDefStyle := config.Colorscheme, config.DefStyle
	t.Cleanup(func() { config.Colorscheme, config.DefStyle = previousColorscheme, previousDefStyle })
	var parsed []string
	colorscheme, _, err := config.LoadColorscheme("default", &parsed)
	if err != nil {
		t.Fatal(err)
	}
	config.Colorscheme = colorscheme

	plain := config.GetColor("default")
	for capture, target := range captureGroups {
		if _, ok := plainTargets[target]; ok {
			continue
		}
		if config.GetColor(target) == plain {
			t.Errorf("capture %q maps to %q, which the default colorscheme leaves plain", capture, target)
		}
	}
}

// TestCaptureGroupKnownMapping checks a few entries from captureGroups
// resolve to the documented target group name.
func TestCaptureGroupKnownMapping(t *testing.T) {
	cases := map[string]string{
		"comment":             "comment",
		"string":              "constant.string",
		"variable.builtin":    "identifier.builtin",
		"punctuation.bracket": "symbol.brackets",
	}
	for capture, wantName := range cases {
		got := captureGroup(capture)
		if got.String() != wantName {
			t.Errorf("captureGroup(%q).String() = %q, want %q", capture, got.String(), wantName)
		}
	}
}

// TestCaptureGroupUnmappedRegistersDottedGroup checks that a capture
// name with no entry in captureGroups still highlights: it is
// registered verbatim as a new group in highlight.Groups, so
// config.GetColor's longest-dot-prefix fallback can still find a parent
// group (or DefStyle) for it instead of the capture being dropped.
func TestCaptureGroupUnmappedRegistersDottedGroup(t *testing.T) {
	const capture = "future.exotic"

	if _, alreadyRegistered := highlight.Groups[capture]; alreadyRegistered {
		t.Fatalf("test capture %q is already registered; pick a different name", capture)
	}

	got := captureGroup(capture)

	registered, ok := highlight.Groups[capture]
	if !ok {
		t.Fatalf("captureGroup(%q) did not register %q in highlight.Groups", capture, capture)
	}
	if registered != got {
		t.Errorf("highlight.Groups[%q] = %v, want %v (the id captureGroup returned)", capture, registered, got)
	}
	if got.String() != capture {
		t.Errorf("captureGroup(%q).String() = %q, want %q", capture, got.String(), capture)
	}

	// Idempotent: a second call for the same capture must return the
	// same id, not mint a second group.
	again := captureGroup(capture)
	if again != got {
		t.Errorf("captureGroup(%q) returned %v then %v; want idempotent", capture, got, again)
	}
}
