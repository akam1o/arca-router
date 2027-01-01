package config

import "slices"

// Statements written in the syntax that arca-router used before 1.8 are still
// accepted. The parser reads both forms. Candidate edits are rewritten here so
// that a candidate only ever holds the current syntax, which is the one the
// serializer writes and the one "show | compare" is computed on.

// CandidateEdit is one change to a candidate in the current syntax.
type CandidateEdit struct {
	Delete bool
	Path   []string
}

// CanonicalSet returns the edits that "set <path>" makes in the current
// syntax. has reports whether the candidate holds a statement under a path.
func CanonicalSet(path []string, has func(path ...string) bool) []CandidateEdit {
	path = junosStatement(path, false)
	switch {
	case hasWords(path, "security", "users"):
		return setEdits(loginStatement(path, false)...)
	case hasWords(path, "security", "netconf"):
		stanza := []string{"system", "services", "netconf", "ssh"}
		if len(path) == 5 && path[2] == "ssh" && path[3] == "enabled" {
			if edits := presenceEdits(stanza, path[4]); edits != nil {
				return edits
			}
		}
		return setEdits(slices.Concat(stanza[:3], path[2:]))
	case hasWords(path, "system", "services", "snmp"):
		stanza := []string{"snmp"}
		if len(path) == 5 && path[3] == "enabled" {
			if edits := presenceEdits(stanza, path[4]); edits != nil {
				return edits
			}
		}
		edits := setEdits(snmpStatement(slices.Concat(stanza, path[3:])))
		// The old stanza stayed off until "enabled true" was set.
		if len(path) > 3 && !has(stanza...) {
			edits = append(edits, setEdits(append(stanza, "disable"))...)
		}
		return edits
	case hasWords(path, "snmp", "community"):
		return setEdits(snmpStatement(path))
	case hasWords(path, "routing-options", "static", "route") && len(path) > 4:
		statements, replaces, ok := staticRouteStatements(path)
		if !ok {
			return setEdits(path)
		}
		edits := setEdits(statements...)
		if replaces {
			// The single-line form described the whole route.
			edits = append([]CandidateEdit{{Delete: true, Path: path[:4]}}, edits...)
		}
		return edits
	case isOSPFInterface(path):
		if statements, ok := ospfInterfaceStatements(path); ok {
			return setEdits(statements...)
		}
	}
	return setEdits(renamed(path))
}

// CanonicalDelete returns the paths in the current syntax that
// "delete <path>" removes.
func CanonicalDelete(path []string) [][]string {
	path = junosStatement(path, true)
	switch {
	case hasWords(path, "security", "users"):
		return loginStatement(path, true)
	case hasWords(path, "security", "netconf"):
		stanza := []string{"system", "services", "netconf", "ssh"}
		if len(path) >= 4 && path[2] == "ssh" && path[3] == "enabled" {
			return [][]string{append(stanza, "disable")}
		}
		return [][]string{slices.Concat(stanza[:3], path[2:])}
	case hasWords(path, "system", "services", "snmp"):
		if len(path) >= 4 && path[3] == "enabled" {
			return [][]string{{"snmp", "disable"}}
		}
		return [][]string{slices.Concat([]string{"snmp"}, path[3:])}
	case hasWords(path, "routing-options", "static", "route") && len(path) > 4:
		if statements, _, ok := staticRouteStatements(path); ok {
			return statements
		}
	case isOSPFInterface(path):
		if statements, ok := ospfInterfaceStatements(path); ok {
			return statements
		}
	}
	return [][]string{renamed(path)}
}

func setEdits(paths ...[]string) []CandidateEdit {
	edits := make([]CandidateEdit, 0, len(paths))
	for _, path := range paths {
		edits = append(edits, CandidateEdit{Path: path})
	}
	return edits
}

func hasWords(path []string, words ...string) bool {
	return len(path) >= len(words) && slices.Equal(path[:len(words)], words)
}

// presenceEdits turns "enabled <bool>" into the statements of a stanza that is
// enabled by being present.
func presenceEdits(stanza []string, value string) []CandidateEdit {
	disable := append(slices.Clone(stanza), "disable")
	switch value {
	case "true", "yes", "on", "enable", "enabled":
		return []CandidateEdit{{Delete: true, Path: disable}, {Path: stanza}}
	case "false", "no", "off", "disable", "disabled":
		return setEdits(disable)
	}
	return nil
}

// snmpStatement spells out the only access level the agent offers.
func snmpStatement(path []string) []string {
	if len(path) == 3 && path[1] == "community" {
		return append(slices.Clone(path), "authorization", "read-only")
	}
	return path
}

// loginStatement moves "security users" statements to "system login". A
// deleted statement is matched without its value.
func loginStatement(path []string, deleting bool) [][]string {
	if len(path) < 5 {
		return [][]string{slices.Concat([]string{"system", "login"}, path[2:])}
	}
	user := []string{"system", "login", "user", path[3]}
	value := ""
	if len(path) > 5 {
		value = path[5]
	}
	statement := func(words ...string) [][]string {
		if !deleting && value != "" {
			words = append(words, value)
		}
		return [][]string{slices.Concat(user, words)}
	}
	switch path[4] {
	case "role":
		if deleting {
			return statement("class")
		}
		value = LoginClassForRole(value)
		return statement("class")
	case "password":
		if deleting || IsEncodedPasswordHash(value) {
			return statement("authentication", "encrypted-password")
		}
		return statement("authentication", "plain-text-password-value")
	case "ssh-key":
		if !deleting {
			return statement("authentication", SSHKeyStatement(value))
		}
		var statements [][]string
		for _, key := range sshKeyStatements {
			statements = append(statements, slices.Concat(user, []string{"authentication", key}))
		}
		return statements
	}
	return [][]string{slices.Concat(user, path[4:])}
}

// staticRouteStatements splits a static route given on one line into its
// statements. replaces reports the single-line form used before 1.8, which
// described the whole route rather than adding to it.
func staticRouteStatements(path []string) (statements [][]string, replaces, ok bool) {
	route := path[:4]
	add := func(words ...string) {
		statements = append(statements, slices.Concat(route, words))
	}
	const bfd = "bfd-liveness-detection"
	monitored, bare := false, false
	options := path[4:]
	value := func() (string, bool) {
		if len(options) < 2 {
			return "", false
		}
		v := options[1]
		options = options[2:]
		return v, true
	}
	for len(options) > 0 {
		keyword := options[0]
		switch keyword {
		case "next-hop", "preference", "distance":
			v, found := value()
			if !found {
				return nil, false, false
			}
			if keyword == "distance" {
				keyword, replaces = "preference", true
			}
			add(keyword, v)
		case bfd, "bfd":
			replaces = replaces || keyword == "bfd"
			monitored, bare = true, true
			options = options[1:]
		case "profile", "local-address", "source":
			v, found := value()
			if !found || !monitored {
				return nil, false, false
			}
			if keyword == "source" {
				keyword, replaces = "local-address", true
			}
			add(bfd, keyword, v)
			bare = false
		case "multihop", "multi-hop":
			if !monitored {
				return nil, false, false
			}
			replaces = replaces || keyword == "multi-hop"
			add(bfd, "multihop")
			bare = false
			options = options[1:]
		default:
			return nil, false, false
		}
	}
	if bare {
		add(bfd)
	}
	return statements, replaces, true
}

func isOSPFInterface(path []string) bool {
	return len(path) > 6 && path[0] == "protocols" && (path[1] == "ospf" || path[1] == "ospf3") &&
		path[2] == "area" && path[4] == "interface"
}

// ospfInterfaceStatements splits the options of an OSPF interface given on
// one line into their statements.
func ospfInterfaceStatements(path []string) (statements [][]string, ok bool) {
	iface := path[:6]
	options := path[6:]
	for len(options) > 0 {
		n := 1
		switch options[0] {
		case "passive":
		case "metric", "priority":
			n = 2
		case "bfd-liveness-detection", "bfd":
			if len(options) > 1 && options[1] == "profile" {
				n = 3
			}
		default:
			return nil, false
		}
		if len(options) < n {
			return nil, false
		}
		statement := slices.Concat(iface, options[:n])
		if statement[6] == "bfd" {
			statement[6] = "bfd-liveness-detection"
		}
		statements = append(statements, statement)
		options = options[n:]
	}
	return statements, true
}

// renamed replaces the keywords that changed name without changing meaning.
// It also applies to incomplete paths, as given to "delete".
func renamed(path []string) []string {
	rename := func(index int, word string) []string {
		path = slices.Clone(path)
		path[index] = word
		return path
	}
	switch {
	case len(path) > 2 && path[0] == "interfaces" && path[2] == "ether-options":
		return rename(2, "gigether-options")
	case len(path) > 6 && hasWords(path, "protocols", "bgp", "group") && path[4] == "neighbor" && path[6] == "bfd":
		return rename(6, "bfd-liveness-detection")
	case hasWords(path, "class-of-service", "traffic-control-profile"):
		return rename(1, "traffic-control-profiles")
	case hasWords(path, "class-of-service", "forwarding-class"):
		path = slices.Concat([]string{"class-of-service", "forwarding-classes", "class"}, path[2:])
		if len(path) > 4 && path[4] == "queue" {
			path[4] = "queue-num"
		}
	}
	return path
}
