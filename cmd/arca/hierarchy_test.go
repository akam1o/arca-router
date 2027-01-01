package main

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

const hierarchyConfig = `set system host-name edge
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set interfaces ge-0/0/1 description "to core"
set protocols bgp group upstream type external
set protocols bgp group upstream neighbor 192.0.2.2 peer-as 65001
set protocols ospf area 0.0.0.0 interface ge-0/0/0`

func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = out
	run()
	os.Stdout = original
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestHierarchyLevels(t *testing.T) {
	c := &fakeInteractiveClient{}
	sh := &interactiveShell{client: c, mode: modeOperational, hostname: "edge", username: "admin"}
	if sh.buildPrompt() != "admin@edge> " {
		t.Fatal(sh.buildPrompt())
	}
	commandOutput(t, sh, "configure")
	if sh.buildPrompt() != "admin@edge# " || sh.banner() != "[edit]" {
		t.Fatal(sh.buildPrompt(), sh.banner())
	}
	for _, step := range []struct{ cmd, level string }{
		{"edit protocols", "[edit protocols]"},
		{"edit bgp group upstream neighbor 192.0.2.1", "[edit protocols bgp group upstream neighbor 192.0.2.1]"},
		{"up", "[edit protocols bgp group upstream]"},
		{"up 2", "[edit protocols]"},
		{"edit bgp group upstream", "[edit protocols bgp group upstream]"},
		{"exit", "[edit protocols]"},
		{"exit", "[edit]"},
		{"edit interfaces ge-0/0/0 unit 0 family inet", "[edit interfaces ge-0/0/0 unit 0 family inet]"},
		{"up", "[edit interfaces ge-0/0/0 unit 0]"},
		{"up", "[edit interfaces ge-0/0/0]"},
		{"up 9", "[edit]"},
		{"ed int ge-0/0/0", "[edit interfaces ge-0/0/0]"},
		{"quit", "[edit]"},
		{"edit routing-options static route 10.0.0.0/8", "[edit routing-options static route 10.0.0.0/8]"},
		{"top", "[edit]"},
	} {
		if got := commandOutput(t, sh, step.cmd); got != "" || sh.banner() != step.level {
			t.Errorf("%s: level %s, output %q, want %s", step.cmd, sh.banner(), got, step.level)
		}
	}
	for _, cmd := range []string{
		"edit nosuch", "edit system host-name", "edit system host-name edge", "edit protocols bgp group",
		"edit routing-options static route 10.0.0.0/8 next-hop 192.0.2.1", "edit protocols os", "up 0", "up x", "up 1 2", "exit now",
	} {
		if err := sh.processCommand(t.Context(), cmd); err == nil || sh.banner() != "[edit]" {
			t.Errorf("%s: error %v, level %s", cmd, err, sh.banner())
		}
	}
	if got := commandOutput(t, sh, "exit"); got != "Exiting configuration mode\n" || sh.mode != modeOperational || c.discardCalls != 1 || c.releaseLockCalls != 1 {
		t.Fatalf("exit without changes: %q", got)
	}
	if err := sh.processCommand(t.Context(), "exit"); !errors.Is(err, errExit) {
		t.Fatal(err)
	}
}

func TestExitWithUncommittedChanges(t *testing.T) {
	c := &fakeInteractiveClient{diffHasChanges: true}
	asked, answer := 0, "no"
	sh := &interactiveShell{client: c, mode: modeOperational, ask: func(string) string {
		asked++
		return answer
	}}
	commandOutput(t, sh, "configure")
	commandOutput(t, sh, "edit system")
	got := commandOutput(t, sh, "exit configuration-mode")
	if !strings.Contains(got, "not committed") || sh.mode != modeConfiguration || sh.banner() != "[edit system]" || c.discardCalls != 0 || asked != 1 {
		t.Fatalf("declined exit left the session: %q", got)
	}
	answer = "yes"
	if commandOutput(t, sh, "exit configuration-mode"); sh.mode != modeOperational || sh.banner() != "[edit]" || c.discardCalls != 1 || asked != 2 {
		t.Fatal("confirmed exit kept the session")
	}
	c.diffHasChanges, c.diffErr, answer = false, errors.New("diff unavailable"), "no"
	commandOutput(t, sh, "configure")
	if got := commandOutput(t, sh, "exit"); !strings.Contains(got, "diff unavailable") || sh.mode != modeConfiguration || asked != 3 {
		t.Fatalf("unknown candidate state must ask: %q", got)
	}
}

func TestAbbreviatedCommands(t *testing.T) {
	c := &fakeInteractiveClient{runningText: hierarchyConfig, candidateText: hierarchyConfig}
	sh := &interactiveShell{client: c, mode: modeOperational}
	if got := commandOutput(t, sh, "sh conf | mat host-name | cou"); got != "1\n" {
		t.Fatal(got)
	}
	if err := sh.processCommand(t.Context(), "c"); err == nil || !strings.Contains(err.Error(), "check, configure") {
		t.Fatal(err)
	}
	commandOutput(t, sh, "conf")
	if sh.mode != modeConfiguration {
		t.Fatal("abbreviated configure ignored")
	}
	for _, cmd := range []string{
		"se sys host-n sys", `set int ge-0/0/1 desc "to core"`, "del proto bg gr upstream", "set interfaces sys description proto",
	} {
		commandOutput(t, sh, cmd)
	}
	want := []string{
		"set system host-name sys", `set interfaces ge-0/0/1 description "to core"`, "delete protocols bgp group upstream",
		"set interfaces sys description proto",
	}
	if !slices.Equal(c.editTexts, want) {
		t.Fatalf("edits: %q", c.editTexts)
	}
	if got := commandOutput(t, sh, "sh | comp"); got != "No changes\n" {
		t.Fatal(got)
	}
	if got := commandOutput(t, sh, "comm conf ?"); !strings.Contains(got, "default 10") {
		t.Fatal(got)
	}
	if err := sh.processCommand(t.Context(), "s"); err == nil || !strings.Contains(err.Error(), "set, show") {
		t.Fatal(err)
	}
}

func TestShowConfigurationLevel(t *testing.T) {
	bgp := "set protocols bgp group upstream type external\nset protocols bgp group upstream neighbor 192.0.2.2 peer-as 65001\n"
	ospf := "set protocols ospf area 0.0.0.0 interface ge-0/0/0\n"
	c := &fakeInteractiveClient{runningText: hierarchyConfig, candidateText: strings.Replace(hierarchyConfig, "edge", "pending", 1)}
	sh := &interactiveShell{client: c, mode: modeOperational}
	for cmd, want := range map[string]string{
		"show configuration protocols bgp":        bgp,
		"show configuration interfaces ge-0/0/1":  "set interfaces ge-0/0/1 description \"to core\"\n",
		"show configuration system host-name":     "set system host-name edge\n",
		"show configuration proto bg | count":     "2\n",
		"show configuration protocols isis":       "",
		"show configuration | match ge-0/0/1":     "set interfaces ge-0/0/1 description \"to core\"\n",
		"show configuration system | except edge": "",
	} {
		if got := commandOutput(t, sh, cmd); got != want {
			t.Errorf("%s: %q", cmd, got)
		}
	}
	for _, cmd := range []string{"show configuration nosuch", "show configuration protocols nosuch", "show interfaces | count", "show configuration rollback 1 | count"} {
		if err := sh.processCommand(t.Context(), cmd); err == nil {
			t.Errorf("accepted %q", cmd)
		}
	}
	got := captureStdout(t, func() {
		if code := oneShotShow(t.Context(), c, []string{"configuration", "protocols", "ospf"}); code != ExitSuccess {
			t.Errorf("one-shot: exit %d", code)
		}
	})
	if got != ospf {
		t.Fatal(got)
	}

	commandOutput(t, sh, "configure")
	commandOutput(t, sh, "edit protocols")
	for cmd, want := range map[string]string{
		"show":                                  bgp + ospf,
		"show bgp":                              bgp,
		"show ospf":                             ospf,
		"show isis":                             "",
		"show bgp | count":                      "2\n",
		"show | match ospf":                     ospf,
		"show configuration system":             "set system host-name pending\n",
		"run show configuration system":         "set system host-name edge\n",
		"run show configuration system | count": "1\n",
		"show configuration | match host | count": "1\n",
		"show compare": "No changes\n",
	} {
		if got := commandOutput(t, sh, cmd); got != want {
			t.Errorf("%s: %q", cmd, got)
		}
	}
	for _, cmd := range []string{"show nosuch", "show bgp nosuch", "run show | count", "show compare | count"} {
		if err := sh.processCommand(t.Context(), cmd); err == nil {
			t.Errorf("accepted %q", cmd)
		}
	}
}

func TestInstantHelp(t *testing.T) {
	sh := &interactiveShell{client: &fakeInteractiveClient{}, mode: modeOperational, hostname: "edge"}
	help := func(text string, pos int) (out, rest string, ok bool) {
		t.Helper()
		var line []rune
		var at int
		out = captureStdout(t, func() { line, at, ok = sh.instantHelp([]rune(text), pos, '?') })
		if ok && at != pos-1 {
			t.Errorf("%q: cursor at %d", text, at)
		}
		return out, string(line), ok
	}
	for _, tc := range []struct{ text, rest, want, absent string }{
		{"show system ?", "show system ", "edge> show system ?\nPossible completions:\n", "vrrp"},
		{"show system ?", "show system ", "database", "host-name"},
		{"show sys?", "show sys", "system", "vrrp"},
		{"show configuration ?", "show configuration ", "Pipe through", "No valid"},
		{"show configuration | ?", "show configuration | ", "except", "vrrp"},
		{"show bgp neighbor ?", "show bgp neighbor ", "<address>", "routes"},
		{"bogus ?", "bogus ", "No valid completions", "Possible"},
		{"?", "", "configure", "commit"},
	} {
		out, rest, ok := help(tc.text, len([]rune(tc.text)))
		if !ok || rest != tc.rest || !strings.Contains(out, tc.want) || strings.Contains(out, tc.absent) {
			t.Errorf("%q: %t %q %s", tc.text, ok, rest, out)
		}
	}
	if out, rest, ok := help("show ?bgp", 6); !ok || rest != "show bgp" || !strings.Contains(out, "interfaces") {
		t.Errorf("help inside a line: %q %s", rest, out)
	}
	if _, _, ok := help(`show configuration | match "a?`, 30); ok {
		t.Error("quoted ? must stay literal")
	}
	if _, _, ok := sh.instantHelp([]rune("show"), 4, 'w'); ok {
		t.Error("ordinary key intercepted")
	}
	commandOutput(t, sh, "configure")
	commandOutput(t, sh, "edit interfaces ge-0/0/0")
	out, _, ok := help("set ?", 5)
	if !ok || !strings.Contains(out, "unit") || strings.Contains(out, "host-name") || !strings.HasSuffix(out, "\n[edit interfaces ge-0/0/0]\n") {
		t.Errorf("help at a level: %s", out)
	}
	sh.asking = true
	if _, _, ok := help("yes?", 4); ok {
		t.Error("help shown while answering a question")
	}
}

func TestLevelCompletion(t *testing.T) {
	sh := &interactiveShell{client: &fakeInteractiveClient{}, mode: modeOperational}
	complete := func(text string) string {
		line := []rune(text)
		suffixes, length := shellCompleter{sh: sh}.Do(line, len(line))
		words := make([]string, len(suffixes))
		for i, suffix := range suffixes {
			words[i] = string(line[len(line)-length:]) + strings.TrimSpace(string(suffix))
		}
		return strings.Join(words, " ")
	}
	check := func(cases map[string]string) {
		t.Helper()
		for text, want := range cases {
			if got := complete(text); got != want {
				t.Errorf("%q: %q, want %q", text, got, want)
			}
		}
	}
	check(map[string]string{
		"s": "show", "se": "", "show bgp n": "neighbor", "show interfaces ": "terse", "p": "ping",
		"show configuration proto": "protocols", "show configuration | c": "compare count",
	})
	commandOutput(t, sh, "configure")
	commandOutput(t, sh, "edit interfaces ge-0/0/0")
	check(map[string]string{
		"set u": "unit", "set unit 0 family inet a": "address", "edit u": "unit", "edit d": "", "delete des": "description",
		"run show o": "ospf ospf3", "commit c": "check comment confirmed", "show un": "unit", "p": "",
		"exit ": "configuration-mode",
	})
	sh.asking = true
	check(map[string]string{"set u": ""})
}

func TestSetPlainTextPasswordPrompts(t *testing.T) {
	c := &fakeInteractiveClient{}
	var prompts, answers []string
	sh := &interactiveShell{client: c, mode: modeOperational, ask: func(prompt string) string {
		prompts = append(prompts, prompt)
		answer := answers[0]
		answers = answers[1:]
		return answer
	}}
	commandOutput(t, sh, "configure")
	commandOutput(t, sh, "edit system login user alice")

	answers = []string{"correct horse", "correct horse"}
	if err := sh.processCommand(t.Context(), "set auth plain-text-password"); err != nil {
		t.Fatal(err)
	}
	want := `set system login user alice authentication plain-text-password-value "correct horse"`
	if len(c.editTexts) != 1 || c.editTexts[0] != want {
		t.Fatalf("edits: %q", c.editTexts)
	}
	if !slices.Equal(prompts, []string{"New password: ", "Retype new password: "}) {
		t.Fatalf("prompts: %q", prompts)
	}

	for name, entered := range map[string][]string{
		"passwords do not match": {"one", "two"},
		"must not be empty":      {""},
		"double quotes":          {`a"b`},
	} {
		answers = entered
		err := sh.processCommand(t.Context(), "set authentication plain-text-password")
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if len(c.editTexts) != 1 {
		t.Fatalf("a rejected password reached the candidate: %q", c.editTexts)
	}

	sh.ask = nil
	if err := sh.processCommand(t.Context(), "set authentication plain-text-password"); err == nil || !strings.Contains(err.Error(), "needs a terminal") {
		t.Fatalf("no terminal: %v", err)
	}
}
