package config

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func syntaxTokens(line string) []string {
	var tokens []string
	lexer := NewLexer(strings.NewReader(line))
	for {
		token := lexer.NextToken()
		switch token.Type {
		case TokenEOF, TokenEOL, TokenError:
			return tokens
		case TokenSet:
		default:
			tokens = append(tokens, token.Value)
		}
	}
}

// Every statement the parser accepts must be reachable through the grammar
// tree, or hierarchy navigation and completion would miss it. Statements in
// the syntax used before 1.8 are checked in the form the candidate keeps.
func TestSyntaxCoversParserStatements(t *testing.T) {
	sources, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{"../../examples/*.conf", "../../*.md", "../../docs/*/*.md"} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, matches...)
	}
	statement := regexp.MustCompile("(?m)\\bset [a-z][^\"`\\\\\n]*")
	seen := make(map[string]bool)
	for _, source := range sources {
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range statement.FindAllString(string(data), -1) {
			line = strings.TrimSpace(line)
			if seen[line] {
				continue
			}
			seen[line] = true
			if _, err := NewParser(strings.NewReader(line)).Parse(); err != nil {
				continue
			}
			for _, edit := range CanonicalSet(syntaxTokens(line), func(...string) bool { return true }) {
				if edit.Delete {
					continue
				}
				match, err := Syntax().Walk(edit.Path)
				if err != nil || match.NeedArg || !slices.Equal(match.Tokens, edit.Path) {
					t.Errorf("%s: grammar stops after %q of %q (%v)", line, match.Tokens, edit.Path, err)
				}
			}
		}
	}
	if len(seen) < 200 {
		t.Fatalf("only %d statements checked", len(seen))
	}
}

func TestSyntaxWalk(t *testing.T) {
	levels := func(path string) []int {
		match, err := Syntax().Walk(strings.Fields(path))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		ends := make([]int, len(match.Levels))
		for i, level := range match.Levels {
			ends[i] = level.End
		}
		return ends
	}
	for path, want := range map[string][]int{
		"protocols bgp group upstream neighbor 192.0.2.1": {1, 2, 4, 6},
		"interfaces ge-0/0/0 unit 0 family inet":          {1, 2, 4, 6},
		"routing-instances blue":                          {1, 2},
		"policy-options policy-statement p term t from":   {1, 3, 5, 6},
	} {
		if got := levels(path); !slices.Equal(got, want) {
			t.Errorf("%s: levels %v, want %v", path, got, want)
		}
	}

	for path, want := range map[string]string{
		"proto bg gr upstream nei 192.0.2.1 peer 65001":                       "protocols bgp group upstream neighbor 192.0.2.1 peer-as 65001",
		"int ge-0/0/0 un 0 fam inet addr 192.0.2.1/24":                        "interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24",
		"routing-options static route 0.0.0.0/0 next 192.0.2.1 pref 5 bfd":    "routing-options static route 0.0.0.0/0 next-hop 192.0.2.1 preference 5 bfd-liveness-detection",
		"routing-options static route 0.0.0.0/0 bfd multihop prof fast":       "routing-options static route 0.0.0.0/0 bfd-liveness-detection multihop profile fast",
		"protocols ospf area 0 interface ge-0/0/0 metric 10 passive bfd":      "protocols ospf area 0 interface ge-0/0/0 metric 10 passive bfd-liveness-detection",
		"system login user alice auth plain-text-password-v secret":           "system login user alice authentication plain-text-password-value secret",
		"snmp comm public auth read-only":                                     "snmp community public authorization read-only",
		"class forwarding-classes class voice queue 5":                        "class-of-service forwarding-classes class voice queue-num 5",
		"protocols segment-routing policy p binding-sid 100 segment-list a b": "protocols segment-routing policy p binding-sid 100 segment-list a b",
		"routing-instances blue vrf-target imp":                               "routing-instances blue vrf-target imp",
	} {
		match, err := Syntax().Walk(strings.Fields(path))
		if got := strings.Join(match.Tokens, " "); err != nil || got != want {
			t.Errorf("%s: %q %v", path, got, err)
		}
	}

	if _, err := Syntax().Walk([]string{"protocols", "ospf"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Syntax().Walk([]string{"protocols", "os"}); err == nil || !strings.Contains(err.Error(), "ospf, ospf3") {
		t.Fatalf("ambiguous abbreviation: %v", err)
	}
	if match, err := Syntax().Walk([]string{"system", "bogus", "x"}); err != nil || len(match.Tokens) != 1 {
		t.Fatalf("unknown keyword: %v %v", match.Tokens, err)
	}
	if match, err := Syntax().Walk([]string{"protocols", "bgp", "group"}); err != nil || !match.NeedArg {
		t.Fatalf("missing key: %+v %v", match, err)
	}
	for path, want := range map[string]bool{
		"protocols bgp group upstream":                    true,
		"interfaces":                                      true,
		"interfaces ge-0/0/0 unit 0":                      true,
		"system host-name":                                false,
		"routing-options static route 0.0.0.0/0":          true,
		"routing-options static route 0.0.0.0/0 next-hop": false,
		"system login user alice authentication":          true,
		"system services netconf ssh":                     true,
		"snmp community public":                           false,
		"routing-instances blue vrf-target":               false,
	} {
		match, err := Syntax().Walk(strings.Fields(path))
		if err != nil || (match.Node.Editable() && !match.NeedArg) != want {
			t.Errorf("%s: editable %t, want %t (%v)", path, !want, want, err)
		}
	}
}
