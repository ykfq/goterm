// Package msyn reads MobaXterm syntax files (.msyn) into keyword-highlight
// rules.
//
// The format is an INI whose values are one big alternation per colour:
//
//	[CustomSyntax]
//	Name=Custom: sample keywords
//	UseRegex=1
//	Red=(refused|failed|not found)
//	Green=(accepted|enabled)
//	CaseSensitive=0
//
// Files in the wild are .NET regexes — close to, but not the same as, Go's —
// and are often damaged. Each branch is compiled on its own: what compiles is
// kept, what does not is reported with its reason, and one bad branch never
// costs the whole file.
package msyn

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// Rule is one compiled branch: a colour name from the file, and the regex that
// selects the text it colours.
type Rule struct {
	Colour  string `json:"colour"`
	Pattern string `json:"pattern"`
}

// colourKeys maps the file's keys onto the colour names the settings dialog
// uses. Underline is an attribute rather than a colour, kept so links stay
// links.
var colourKeys = []string{"Red", "Green", "Yellow", "Blue", "Magenta", "Cyan", "White", "Underline"}

// Parse reads one .msyn file. rules is what compiled; skipped is one line per
// branch that did not, each naming its colour and the reason.
func Parse(data []byte) (rules []Rule, name string, skipped []string) {
	text := Decode(data)
	caseSensitive := false
	values := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			continue // sections: only one kind of file arrives here
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		switch key {
		case "Name":
			name = value
		case "CaseSensitive":
			caseSensitive = value == "1"
		default:
			values[key] = value
		}
	}

	prefix := ""
	if !caseSensitive {
		prefix = "(?i)"
	}
	for _, key := range colourKeys {
		value := values[key]
		if value == "" {
			continue
		}
		for _, branch := range Split(value) {
			branch = strings.TrimSpace(branch)
			if branch == "" {
				continue
			}
			if _, err := regexp.Compile(prefix + branch); err != nil {
				skipped = append(skipped, key+": "+err.Error())
				continue
			}
			rules = append(rules, Rule{Colour: key, Pattern: prefix + branch})
		}
	}
	return rules, name, skipped
}

// Decode turns a .msyn file's bytes into text: strict UTF-8 when the file is
// UTF-8, Windows-1252 otherwise, which is what MobaXterm writes on a machine
// whose regional settings say so. The ASCII a regex is made of survives either
// way, byte for byte.
func Decode(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	decoded, err := charmap.Windows1252.NewDecoder().Bytes(data)
	if err != nil {
		return string(data)
	}
	return string(decoded)
}

// Split cuts an alternation at its top-level "|" only: a bar inside a group, a
// character class or an escape belongs to the branch, not between branches.
func Split(pattern string) []string {
	var branches []string
	depth, class, escaped, start := 0, false, false, 0
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case class:
			if c == ']' {
				class = false
			}
		case c == '[':
			class = true
		case c == '(':
			depth++
		case c == ')':
			if depth > 0 {
				depth--
			}
		case c == '|' && depth == 0:
			branches = append(branches, pattern[start:i])
			start = i + 1
		}
	}
	return append(branches, pattern[start:])
}
