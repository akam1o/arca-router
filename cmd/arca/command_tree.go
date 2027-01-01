package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	configcli "github.com/akam1o/arca-router/pkg/cli"
	pkgconfig "github.com/akam1o/arca-router/pkg/config"
)

// The command tree is the single source for Tab completion, "?" help and
// unique abbreviations. Configuration paths come from the set-command grammar.
type cmdNode = pkgconfig.SyntaxNode

func node(name, help string, children ...*cmdNode) *cmdNode {
	return &cmdNode{Name: name, Help: help, Children: children}
}

func arg(name, value, help string, children ...*cmdNode) *cmdNode {
	return &cmdNode{Name: name, Arg: value, Help: help, Children: children}
}

func rest(name, value, help string) *cmdNode {
	return &cmdNode{Name: name, Arg: value, Rest: true, Help: help}
}

func value(name, help string, children ...*cmdNode) *cmdNode {
	return &cmdNode{Arg: name, Help: help, Children: children}
}

func anyOrder(n *cmdNode) *cmdNode {
	n.Options = true
	return n
}

func pipeCommands() *cmdNode {
	return &cmdNode{Children: []*cmdNode{
		node("compare", "Compare the candidate with the running configuration"),
		node("count", "Count lines"),
		node("display", "Select the output format", node("set", "Show set commands")),
		arg("except", "<regex>", "Show only lines that do not match"),
		arg("match", "<regex>", "Show only lines that match"),
	}}
}

func routeTextCommand() *cmdNode {
	neighbor := func() *cmdNode { return arg("bgp", "<address>", "BGP neighbor") }
	return anyOrder(node("route", "Show the routing table",
		node("advertising-protocol", "Show routes advertised to a neighbor", neighbor()),
		node("inet", "Show IPv4 routes"),
		node("inet6", "Show IPv6 routes"),
		node("instance", "Show routing-instance table mapping", value("<instance-name>", "Routing instance name")),
		arg("protocol", "<protocol>", "Show routes learned from one protocol"),
		node("receive-protocol", "Show routes received from a neighbor", neighbor()),
		arg("table", "<table>", "Show one table: inet.0 or inet6.0")))
}

func systemCommands() []*cmdNode {
	return []*cmdNode{
		node("commit", "Show pending confirmation and commit history", value("<limit>", "Number of commits")),
		node("database", "Show SQLite storage and maintenance status"),
		arg("rollback", "<N>", "Show the configuration N commits back"),
		node("uptime", "Show how long the daemon has been running"),
	}
}

func configurationShowCommand() *cmdNode {
	return node("configuration", "Show the configuration", append([]*cmdNode{
		arg("rollback", "<N>", "Show the configuration N commits back"),
	}, pkgconfig.Syntax().Children...)...)
}

// sharedShowCommands are available in both modes.
func sharedShowCommands() []*cmdNode {
	return []*cmdNode{
		node("compatibility", "Show the compatibility policy"),
		configurationShowCommand(),
		node("history", "Show the commit history", value("<count>", "Number of commits")),
		node("security", "Show security information",
			node("certificates", "Inspect a PEM certificate file",
				value("<pem-file>", "Certificate file", node("detail", "Show all certificate fields")))),
		node("system", "Show system information", append(systemCommands(),
			node("configuration", "Managed configuration backups",
				node("backups", "List managed configuration backups",
					value("<directory>", "Backup directory",
						arg("verify", "<id>", "Verify the checksum of a generation"),
						arg("diff", "<id>", "Compare a generation with the running configuration")))))...),
	}
}

func operationalShowCommands() []*cmdNode {
	return append(sharedShowCommands(),
		node("bfd", "Show BFD sessions",
			node("status", "Show BFD operational state"),
			node("brief", "Show a summary of BFD peers"),
			node("counters", "Show BFD packet counters"),
			arg("peer", "<address>", "Show one BFD peer", node("counters", "Show packet counters of the peer")),
			anyOrder(node("session", "Show BFD sessions",
				arg("address", "<address>", "Show one BFD peer"),
				node("brief", "Show a summary of BFD peers"),
				node("detail", "Show all BFD session fields"),
				node("extensive", "Show all BFD session fields")))),
		// "neighbors" is accepted too. Listing it would make every
		// abbreviation of "neighbor" ambiguous.
		node("bgp", "Show BGP information",
			node("summary", "Show the BGP summary"),
			arg("neighbor", "<address>", "Show one BGP neighbor, or all without an address",
				node("routes", "Show routes accepted from the neighbor"),
				node("received-routes", "Show routes received from the neighbor"),
				node("advertised-routes", "Show routes advertised to the neighbor"),
				node("filtered-routes", "Show routes rejected by import policy")),
			rest("validation", "<prefix> <origin-as>", "Check the RPKI origin state")),
		node("class-of-service", "Show class-of-service intent"),
		node("evpn", "Show EVPN and VXLAN overlay intent"),
		anyOrder(node("forwarding-path", "Trace the forwarding decision for a flow",
			arg("source", "<address>", "Source address"),
			arg("destination", "<address>", "Destination address"),
			arg("vrf", "<name>", "Routing instance"),
			arg("ingress", "<port>", "Ingress port"),
			arg("protocol", "<protocol>", "IP protocol"),
			arg("source-port", "<port>", "Source port"),
			arg("destination-port", "<port>", "Destination port"))),
		node("ha", "Show HA convergence status"),
		anyOrder(node("interfaces", "Show interface status",
			node("terse", "Show the status table"),
			value("<interface-name>", "Interface name"))),
		node("lcp", "Show VPP LCP reconciliation status"),
		node("nat44", "Show NAT44 state", node("pool", "Show pool addresses"), node("sessions", "Show sessions")),
		node("nat64", "Show NAT64 state", node("pool", "Show pool addresses"), node("sessions", "Show sessions")),
		node("ospf", "Show OSPFv2 information", node("neighbor", "Show OSPFv2 neighbors")),
		node("ospf3", "Show OSPFv3 information", node("neighbor", "Show OSPFv3 neighbors")),
		routeTextCommand(),
		anyOrder(node("routes", "Show route state",
			arg("prefix", "<prefix>", "Show one prefix"),
			arg("protocol", "<protocol>", "Show routes learned from one protocol"))),
		node("routing-instances", "Show routing-instance table mapping", value("<instance-name>", "Routing instance name")),
		anyOrder(node("telemetry", "Show telemetry events as JSON lines",
			arg("path", "<path>", "Telemetry path to subscribe to"),
			arg("interval", "<duration>", "Sample interval"),
			arg("count", "<events>", "Stop after this many events"),
			node("once", "Print one sample and stop"),
			anyOrder(node("paths", "List telemetry paths",
				node("live", "Ask the daemon for its catalog"),
				node("default", "Show default paths only"),
				node("default-only", "Show default paths only"),
				arg("cardinality", "<class>", "Filter by cardinality"),
				arg("path", "<path>", "Filter by path"),
				arg("payload-schema", "<schema>", "Filter by payload schema"),
				arg("schema", "<schema>", "Filter by payload schema"),
				arg("encoding", "<encoding>", "Filter by encoding"))))),
		node("version", "Show the daemon and CLI versions"),
		node("vrrp", "Show VRRP status"),
	)
}

// runCommands mirrors the operational commands that "run" accepts.
func runCommands() *cmdNode {
	return node("run", "Run an operational command",
		arg("ping", "<address>", "Send ICMP echo requests (source: CLI host)"),
		arg("traceroute", "<address>", "Trace the path to a host (source: CLI host)"),
		node("show", "Show operational information", operationalShowCommands()...))
}

func backupCommand() *cmdNode {
	return node("backup", "Save a configuration to a file",
		node("configuration", "Save the configuration",
			arg("managed", "<directory>", "Save a running generation", arg("retain", "<count>", "Generations to keep")),
			rest("rollback", "<N> <path>", "Save the configuration N commits back"),
			value("<path>", "Destination file")))
}

func checkCommand() *cmdNode {
	return node("check", "Run preflight checks",
		node("upgrade", "Check readiness for an upgrade", arg("backup", "<path>", "Verify a configuration backup")))
}

func monitorCommand() *cmdNode {
	return node("monitor", "Measure in real time",
		anyOrder(arg("twamp", "<address:port>", "Measure RTT, jitter and loss from this CLI host",
			arg("source", "<address>", "Source address"),
			arg("alternate", "<address:port>", "Alternate reflector"),
			arg("alternate-source", "<address>", "Source address for the alternate path"),
			arg("count", "<packets>", "Packets per round"),
			arg("interval", "<duration>", "Interval between packets"),
			arg("timeout", "<duration>", "Reply timeout"),
			arg("rounds", "<rounds>", "Number of rounds"))))
}

func requestCommand() *cmdNode {
	return node("request", "Make a system request",
		node("security", "Security requests",
			node("certificate", "Certificate requests",
				rest("import", "<chain> <key> <ca> <name> <new-bundle>", "Stage a certificate bundle"))))
}

func operationalCommands() []*cmdNode {
	return []*cmdNode{
		backupCommand(),
		checkCommand(),
		node("configure", "Enter configuration mode"),
		node("exit", "Exit the CLI"),
		node("help", "Show available commands"),
		monitorCommand(),
		arg("ping", "<address>", "Send ICMP echo requests (source: CLI host)"),
		node("quit", "Exit the CLI"),
		requestCommand(),
		node("show", "Show information", operationalShowCommands()...),
		arg("traceroute", "<address>", "Trace the path to a host (source: CLI host)"),
	}
}

// oneShotCommands are the commands of "arca <command>". They only serve to
// expand abbreviations: a word the tree does not know is left as typed.
func oneShotCommands() *cmdNode {
	show := append(operationalShowCommands(),
		rest("top-talkers", "<options>", "Rank IPFIX sources by ingress and VRF"))
	return &cmdNode{Children: []*cmdNode{
		backupCommand(),
		checkCommand(),
		node("collect", "Collect local state",
			rest("diagnostics", "<path> [metrics-port <port>]", "Save a local JSON status report")),
		node("help", "Show available commands"),
		monitorCommand(),
		requestCommand(),
		node("show", "Show information", show...),
		node("version", "Show version information"),
	}}
}

// configurationCommands builds the configuration-mode commands. at is the
// grammar node of the current edit path, so paths complete relative to it.
func configurationCommands(at *cmdNode) []*cmdNode {
	var levels []*cmdNode
	for _, child := range at.Children {
		if child.Editable() {
			levels = append(levels, child)
		}
	}
	leave := node("configuration-mode", "Leave configuration mode")
	show := append(sharedShowCommands(), node("compare", "Show differences from the running configuration"))
	return []*cmdNode{
		backupCommand(),
		anyOrder(node("commit", "Commit the candidate configuration",
			node("and-quit", "Commit and leave configuration mode"),
			node("check", "Validate and preview impact without committing"),
			arg("comment", "<text>", "Commit with a message"),
			node("confirmed", "Roll back automatically unless confirmed",
				value("<minutes>", "Minutes before automatic rollback, 1-65535 (default 10)")))),
		node("compare", "Show differences from the running configuration"),
		{Name: "delete", Help: "Delete a configuration statement", Children: at.Children, Options: at.Options},
		node("discard-changes", "Discard all candidate changes"),
		{Name: "edit", Help: "Enter a configuration hierarchy level", Children: levels},
		node("exit", "Exit this level, or configuration mode at the top", leave),
		node("help", "Show available commands"),
		node("quit", "Exit this level, or configuration mode at the top", leave),
		node("restore", "Replace the candidate configuration",
			node("configuration", "Replace the candidate configuration",
				rest("managed", "<directory> <id>", "Restore a verified managed generation"),
				arg("rollback", "<N>", "Restore the configuration N commits back"),
				value("<path>", "Backup file"))),
		node("rollback", "Load an earlier configuration into the candidate",
			value("<N>", "Revision to load; 0 or nothing discards the edits. Running configuration changes on commit")),
		runCommands(),
		{Name: "set", Help: "Add or modify a configuration statement", Children: at.Children, Options: at.Options},
		node("show", "Show the candidate configuration at this level", mergeNodes(show, at.Children)...),
		node("top", "Move to the top of the hierarchy"),
		node("up", "Move up in the hierarchy", value("<levels>", "Number of levels")),
	}
}

// mergeNodes combines two keyword lists. Keywords present in both keep the
// children of each.
func mergeNodes(a, b []*cmdNode) []*cmdNode {
	merged := slices.Clone(a)
	for _, extra := range b {
		i := slices.IndexFunc(merged, func(n *cmdNode) bool { return n.Name == extra.Name && n.Arg == extra.Arg })
		if i < 0 {
			merged = append(merged, extra)
			continue
		}
		both := *merged[i]
		both.Children = mergeNodes(both.Children, extra.Children)
		merged[i] = &both
	}
	return merged
}

// commandTree returns the commands of the current mode. A nil shell yields
// the commands of both modes.
func (sh *interactiveShell) commandTree() *cmdNode {
	if sh == nil {
		return &cmdNode{Children: mergeNodes(operationalCommands(), configurationCommands(pkgconfig.Syntax()))}
	}
	if sh.mode == modeOperational {
		return &cmdNode{Children: operationalCommands()}
	}
	at := pkgconfig.Syntax()
	if match, err := at.Walk(sh.editPath); err == nil && len(match.Tokens) == len(sh.editPath) {
		at = match.Node
	}
	return &cmdNode{Children: configurationCommands(at)}
}

// expandTokens replaces unique keyword abbreviations. Tokens after the first
// unknown word are left for the command handler to reject.
func expandTokens(root *cmdNode, tokens []string) ([]string, error) {
	match, err := root.Walk(tokens)
	if err != nil {
		return nil, err
	}
	return append(slices.Clone(match.Tokens), tokens[len(match.Tokens):]...), nil
}

func quoteTokens(tokens []string) string {
	quoted := make([]string, len(tokens))
	for i, token := range tokens {
		if token == "" || strings.ContainsAny(token, " \t|?") {
			token = `"` + token + `"`
		}
		quoted[i] = token
	}
	return strings.Join(quoted, " ")
}

// expandLine expands abbreviations in every pipeline stage. A stage that
// needs no expansion is returned verbatim. A trailing "?" asks for help and
// is kept apart from the words before it.
func (sh *interactiveShell) expandLine(line string) ([]string, error) {
	stages := splitPipeline(line)
	for i, stage := range stages {
		tokens, err := configcli.TokenizeCommand(stage)
		if err != nil {
			return nil, fmt.Errorf("parse command: %w", err)
		}
		help := i == len(stages)-1 && len(tokens) > 0 && tokens[len(tokens)-1] == "?" && strings.HasSuffix(stage, "?")
		if help {
			tokens = tokens[:len(tokens)-1]
		}
		root := sh.commandTree()
		if i > 0 {
			root = pipeCommands()
		}
		expanded, err := expandTokens(root, tokens)
		if err != nil {
			return nil, err
		}
		if slices.Equal(expanded, tokens) {
			continue
		}
		stages[i] = quoteTokens(expanded)
		if help {
			stages[i] += " ?"
		}
	}
	return stages, nil
}

type completion struct {
	name string
	help string
	// keyword is false for a free-form value, which Tab cannot complete.
	keyword bool
}

// completions lists what may follow words.
func completions(root *cmdNode, words []string) ([]completion, error) {
	match, err := root.Walk(words)
	if err != nil {
		return nil, err
	}
	if len(match.Tokens) != len(words) {
		return nil, fmt.Errorf("syntax error at '%s'", words[len(match.Tokens)])
	}
	at := match.Node
	var list []completion
	if match.NeedArg {
		for _, choice := range at.Values {
			list = append(list, completion{name: choice, help: at.Help, keyword: true})
		}
		if len(list) == 0 {
			list = append(list, completion{name: at.Arg, help: at.Help})
		}
		return list, nil
	}
	for _, child := range at.Children {
		list = append(list, completion{name: child.Label(), help: child.Help, keyword: child.Name != ""})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].keyword != list[j].keyword {
			return !list[i].keyword
		}
		return list[i].name < list[j].name
	})
	return list, nil
}

// completionContext splits the text before the cursor into the grammar to
// use, the complete words and the word being typed.
func (sh *interactiveShell) completionContext(text string) (root *cmdNode, words []string, partial string, ok bool) {
	stages := splitPipeline(text)
	stage := stages[len(stages)-1]
	root = sh.commandTree()
	if len(stages) > 1 {
		root = pipeCommands()
	}
	words, err := configcli.TokenizeCommand(stage)
	if err != nil {
		return nil, nil, "", false
	}
	if len(words) > 0 && !strings.HasSuffix(text, " ") && !strings.HasSuffix(text, "\t") {
		partial = words[len(words)-1]
		words = words[:len(words)-1]
		if !strings.HasSuffix(text, partial) {
			return nil, nil, "", false
		}
	}
	return root, words, partial, true
}

// shellCompleter completes keywords for readline. Without a shell it offers
// the commands of both modes.
type shellCompleter struct {
	sh *interactiveShell
}

func (c shellCompleter) Do(line []rune, pos int) ([][]rune, int) {
	if c.sh != nil && c.sh.asking {
		return nil, 0
	}
	root, words, partial, ok := c.sh.completionContext(string(line[:pos]))
	if !ok {
		return nil, 0
	}
	list, err := completions(root, words)
	if err != nil {
		return nil, 0
	}
	var suffixes [][]rune
	for _, item := range list {
		if item.keyword && strings.HasPrefix(item.name, partial) {
			suffixes = append(suffixes, []rune(item.name[len(partial):]+" "))
		}
	}
	return suffixes, len([]rune(partial))
}

func printCompletions(list []completion, partial string) bool {
	printed := false
	for _, item := range list {
		if item.keyword && !strings.HasPrefix(item.name, partial) {
			continue
		}
		if !printed {
			fmt.Println("Possible completions:")
			printed = true
		}
		fmt.Printf("  %-28s %s\n", item.name, item.help)
	}
	return printed
}

// acceptsPipe reports whether words select configuration text, which is the
// only output the pipe filters apply to.
func (sh *interactiveShell) acceptsPipe(words []string) bool {
	if len(words) > 0 && words[0] == "run" {
		words = words[1:]
	} else if sh.mode == modeConfiguration && len(words) > 0 && words[0] == "show" {
		_, ok := configPath(sh.editPath, words[1:])
		return ok || len(words) > 1 && words[1] == "configuration"
	}
	return len(words) > 1 && words[0] == "show" && words[1] == "configuration"
}

func (sh *interactiveShell) contextHelp(words []string) error {
	if len(words) == 0 {
		sh.showHelp()
		return nil
	}
	if (words[0] == "run" || words[0] == "commit" || words[0] == "rollback") && sh.mode != modeConfiguration {
		return fmt.Errorf("enter configuration mode with 'configure' to use %s", words[0])
	}
	list, err := completions(sh.commandTree(), words)
	if err != nil {
		return err
	}
	printed := printCompletions(list, "")
	if sh.acceptsPipe(words) {
		fmt.Printf("  %-28s %s\n", "|", "Pipe through "+pipeHelp)
		printed = true
	}
	if !printed {
		fmt.Println("  <[Enter]>                    Execute this command")
	}
	return nil
}

// instantHelp shows the completions for the text before the cursor as soon
// as "?" is typed. A quoted "?" stays literal, as in a regular expression.
func (sh *interactiveShell) instantHelp(line []rune, pos int, key rune) ([]rune, int, bool) {
	if key != '?' || sh.asking || pos < 1 || pos > len(line) || line[pos-1] != '?' {
		return nil, 0, false
	}
	before := string(line[:pos-1])
	if strings.Count(before, `"`)%2 == 1 {
		return nil, 0, false
	}
	if sh.rl != nil {
		sh.rl.Clean()
	}
	fmt.Printf("%s%s\n", sh.buildPrompt(), string(line[:pos]))
	root, words, partial, ok := sh.completionContext(before)
	var list []completion
	if ok {
		var err error
		if list, err = completions(root, words); err != nil {
			ok = false
		}
	}
	printed := ok && printCompletions(list, partial)
	if ok && partial == "" && len(splitPipeline(before)) == 1 && sh.acceptsPipe(words) {
		fmt.Printf("  %-28s %s\n", "|", "Pipe through "+pipeHelp)
		printed = true
	}
	if !printed {
		fmt.Println("No valid completions")
	}
	if sh.mode == modeConfiguration {
		fmt.Println(sh.banner())
	}
	return append(slices.Clone(line[:pos-1]), line[pos:]...), pos - 1, true
}
