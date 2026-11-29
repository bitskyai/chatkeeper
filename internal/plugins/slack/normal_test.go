package slack

import "testing"

// A styled copy compares equal to its rich text only when the marks enclose
// whole runs; characters that belong to an address, a token or a word stay.
func TestNormalKeepsLiteralMarks(t *testing.T) {
	same := []struct{ plain, shown string }{
		{"*bold* and _it_ and ~gone~ and `code`", "bold and it and gone and code"},
		{"(*bold*), done.", "(bold), done."},
		{"*very* *very* good", "very very good"},
	}
	for _, c := range same {
		if normal(c.plain, true) != normal(c.shown, true) {
			t.Errorf("%q should cover %q: %q vs %q", c.shown, c.plain, normal(c.plain, true), normal(c.shown, true))
		}
	}
	differ := []struct{ plain, shown string }{
		{"see https://x.test/a_b", "see https://x.test/ab"},
		{"<https://x.test/a_b>", "<https://x.test/ab>"},
		{"snake_case_name", "snakecasename"},
		{"2*3*4", "234"},
		{"a~b~c", "abc"},
		{"*not closed", "not closed"},
	}
	for _, c := range differ {
		if normal(c.plain, true) == normal(c.shown, true) {
			t.Errorf("%q must not cover %q (both %q)", c.shown, c.plain, normal(c.plain, true))
		}
	}
}

// A fallback that differs from the blocks only in an address is kept.
func TestCoveredKeepsDifferentAddress(t *testing.T) {
	if covered("docs at https://x.test/a_b", []string{"docs at https://x.test/ab"}, true) {
		t.Fatal("fallback with a different address was treated as covered")
	}
	if !covered("*docs* at https://x.test/a_b", []string{"docs at https://x.test/a_b"}, true) {
		t.Fatal("styled fallback of the same text was not covered")
	}
}
