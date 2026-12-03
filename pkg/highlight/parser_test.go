package highlight

import "testing"

func parseTestDef(t *testing.T, syntax string) (*Def, error) {
	t.Helper()
	f, err := ParseFile([]byte(syntax))
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	return ParseDef(f, &Header{})
}

// TestParseDefTreesitterFiletype checks that ParseDef reads a syntax
// file's "treesitter" key into TreesitterFiletype, leaves it empty when
// the key is absent, and reports a value that is not a string as an
// error.
func TestParseDefTreesitterFiletype(t *testing.T) {
	const rules = "rules:\n    - include: \"markdown\"\n"
	for _, test := range []struct {
		name, syntax, want string
		wantError          bool
	}{
		{"key", "filetype: notes\ntreesitter: markdown\n" + rules, "markdown", false},
		{"no key", "filetype: notes\n" + rules, "", false},
		{"not a string", "filetype: notes\ntreesitter: [markdown]\n" + rules, "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			def, err := parseTestDef(t, test.syntax)
			if test.wantError {
				if err == nil {
					t.Errorf("ParseDef error = nil, want one")
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseDef: %v", err)
			}
			if def.TreesitterFiletype != test.want {
				t.Errorf("TreesitterFiletype = %q, want %q", def.TreesitterFiletype, test.want)
			}
		})
	}
}
