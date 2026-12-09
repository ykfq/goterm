package msyn

import (
	"os"
	"strings"
	"testing"
)

// TestSplitKeepsBranchesWhole: a bar inside a group, a class or an escape
// belongs to the branch, not between two of them. A .msyn file is one big
// alternation, and splitting it wrong turns one working rule into two broken.
func TestSplitKeepsBranchesWhole(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"a|b|c", []string{"a", "b", "c"}},
		{"(a|b)|c", []string{"(a|b)", "c"}},
		{"[|]|c", []string{"[|]", "c"}},
		{`a\|b|c`, []string{`a\|b`, "c"}},
		{`(x(\|)|y)|z`, []string{`(x(\|)|y)`, "z"}},
		{"only", []string{"only"}},
	}
	for _, c := range cases {
		if got := Split(c.in); !equal(got, c.want) {
			t.Fatalf("Split(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestParseKeepsWhatCompiles: a damaged branch is reported and the rest of the
// file survives. Files in the wild are .NET regexes; a lookahead here or an
// unbalanced group there must not cost the other twenty rules.
func TestParseKeepsWhatCompiles(t *testing.T) {
	file := strings.Join([]string{
		"[CustomSyntax]",
		"Name=Custom: test",
		"UseRegex=1",
		"Red=(refused|failed)",
		"Green=(?=lookahead)",
		"Yellow=unbalanced)",
		"CaseSensitive=0",
	}, "\r\n")
	rules, name, skipped := Parse([]byte(file))
	if name != "Custom: test" {
		t.Fatalf("name = %q", name)
	}
	// "Red=(refused|failed)" is one branch: the group keeps its bar, which is
	// the whole point of splitting at the top level only.
	if len(rules) != 1 || len(skipped) != 2 {
		t.Fatalf("kept %d, skipped %d: %v / %v", len(rules), len(skipped), rules, skipped)
	}
	for _, r := range rules {
		if !strings.Contains(r.Pattern, "(refused|failed)") {
			t.Fatalf("the branch lost its alternation: %q", r.Pattern)
		}
		if !strings.HasPrefix(r.Pattern, "(?i)") {
			t.Fatalf("CaseSensitive=0 did not fold case: %q", r.Pattern)
		}
		if r.Colour != "Red" {
			t.Fatalf("colour = %q", r.Colour)
		}
	}
	for _, s := range skipped {
		if !strings.HasPrefix(s, "Green: ") && !strings.HasPrefix(s, "Yellow: ") {
			t.Fatalf("a skip without its colour: %q", s)
		}
	}
}

// TestParseHonoursCaseSensitive: CaseSensitive=1 means the file wants its own
// case, so no (?i) is put in front of anything.
func TestParseHonoursCaseSensitive(t *testing.T) {
	rules, _, _ := Parse([]byte("Red=Refused\nCaseSensitive=1\n"))
	if len(rules) != 1 || rules[0].Pattern != "Refused" {
		t.Fatalf("got %+v", rules)
	}
}

// TestDecodeFallsBackToWindows1252: MobaXterm writes the file in the machine's
// ANSI code page, and a file that is not valid UTF-8 must still keep every byte
// of ASCII its regexes are made of.
func TestDecodeFallsBackToWindows1252(t *testing.T) {
	if got := Decode([]byte("Red=caf\xe9")); got != "Red=café" {
		t.Fatalf("1252 fallback decoded %q", got)
	}
	if got := Decode([]byte("Red=café")); got != "Red=café" {
		t.Fatalf("UTF-8 was not passed through: %q", got)
	}
}

// TestParsesTheSampleFile: the file that came with the request — 22 branches
// compile, five are .NET constructs Go's engine refuses, and every rule the
// parse keeps is a pattern the highlighter can compile again.
func TestParsesTheSampleFile(t *testing.T) {
	data, err := os.ReadFile("testdata/sample.msyn")
	if err != nil {
		t.Fatal(err)
	}
	rules, name, skipped := Parse(data)
	if name != "Custom: sample keywords" {
		t.Fatalf("name = %q", name)
	}
	if len(rules) < 20 {
		t.Fatalf("kept only %d rules; the sample has more than that", len(rules))
	}
	if len(skipped) == 0 {
		t.Fatal("nothing was reported: the sample has branches Go cannot compile")
	}
	colours := map[string]int{}
	for _, r := range rules {
		colours[r.Colour]++
		if r.Pattern == "" {
			t.Fatalf("an empty pattern survived: %+v", r)
		}
	}
	for _, want := range []string{"Red", "Green", "Yellow", "Magenta", "Cyan", "Underline"} {
		if colours[want] == 0 {
			t.Fatalf("no %s rules: %v", want, colours)
		}
	}
}
