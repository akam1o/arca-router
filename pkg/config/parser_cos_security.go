package config

import (
	"fmt"
	"strconv"
)

// parseClassOfService parses QoS and traffic-control configuration.
func (p *Parser) parseClassOfService(config *Config) error {
	if config.ClassOfService == nil {
		config.ClassOfService = &ClassOfServiceConfig{
			ForwardingClasses:      make(map[string]*ForwardingClass),
			TrafficControlProfiles: make(map[string]*TrafficControlProfile),
			Interfaces:             make(map[string]*CoSInterface),
		}
	}
	if p.current.Type != TokenWord {
		return p.error("expected class-of-service parameter")
	}
	param := p.current.Value
	p.nextToken()

	switch param {
	case "forwarding-classes":
		if !p.take("class") {
			return p.error("expected 'class' after forwarding-classes")
		}
		return p.parseForwardingClass(config.ClassOfService, "queue-num")
	case "forwarding-class":
		return p.parseForwardingClass(config.ClassOfService, "queue")
	case "traffic-control-profiles", "traffic-control-profile":
		return p.parseTrafficControlProfile(config.ClassOfService)
	case "interfaces":
		return p.parseCoSInterface(config.ClassOfService)
	default:
		return p.error(fmt.Sprintf("unsupported class-of-service parameter: %s", param))
	}
}

func (p *Parser) parseForwardingClass(cos *ClassOfServiceConfig, keyword string) error {
	if p.current.Type != TokenWord {
		return p.error("expected forwarding-class name")
	}
	name := p.current.Value
	p.nextToken()
	if !p.take(keyword) {
		return p.error(fmt.Sprintf("expected '%s' after forwarding-class name", keyword))
	}
	if p.current.Type != TokenNumber {
		return p.error("expected queue number")
	}
	queue, err := strconv.Atoi(p.current.Value)
	if err != nil {
		return p.error(fmt.Sprintf("invalid queue number: %s", p.current.Value))
	}
	if cos.ForwardingClasses == nil {
		cos.ForwardingClasses = make(map[string]*ForwardingClass)
	}
	cos.ForwardingClasses[name] = &ForwardingClass{Name: name, Queue: queue}
	p.nextToken()
	return nil
}

func (p *Parser) parseTrafficControlProfile(cos *ClassOfServiceConfig) error {
	if p.current.Type != TokenWord {
		return p.error("expected traffic-control-profile name")
	}
	name := p.current.Value
	p.nextToken()
	if cos.TrafficControlProfiles == nil {
		cos.TrafficControlProfiles = make(map[string]*TrafficControlProfile)
	}
	if cos.TrafficControlProfiles[name] == nil {
		cos.TrafficControlProfiles[name] = &TrafficControlProfile{Name: name}
	}
	profile := cos.TrafficControlProfiles[name]

	if p.current.Type != TokenWord {
		return p.error("expected traffic-control-profile parameter")
	}
	param := p.current.Value
	p.nextToken()

	switch param {
	case "policing-rate", "burst-size", "mark-dscp", "priority-rate", "default-rate", "priority-dscp":
		n, err := strconv.ParseUint(p.current.Value, 10, 64)
		if err != nil || (param != "mark-dscp" && param != "priority-dscp" && n == 0) {
			return p.error("invalid " + param)
		}
		switch param {
		case "priority-rate":
			profile.PriorityRate = n
		case "default-rate":
			profile.DefaultRate = n
		case "priority-dscp":
			profile.PriorityDSCP = strconv.FormatUint(n, 10)
		case "policing-rate":
			profile.PolicingRate = n
		case "burst-size":
			profile.BurstSize = n
		case "mark-dscp":
			profile.MarkDSCP = strconv.FormatUint(n, 10)
		}
		p.nextToken()
		return nil
	case "shaping-rate":
		if p.current.Type != TokenNumber {
			return p.error("expected shaping-rate value")
		}
		rate, err := strconv.ParseUint(p.current.Value, 10, 64)
		if err != nil {
			return p.error(fmt.Sprintf("invalid shaping-rate: %s", p.current.Value))
		}
		profile.ShapingRate = rate
		p.nextToken()
		return nil
	case "scheduler-map":
		if p.current.Type != TokenWord {
			return p.error("expected scheduler-map name")
		}
		profile.SchedulerMap = p.current.Value
		p.nextToken()
		return nil
	default:
		return p.error(fmt.Sprintf("unsupported traffic-control-profile parameter: %s", param))
	}
}

func (p *Parser) parseCoSInterface(cos *ClassOfServiceConfig) error {
	if p.current.Type != TokenWord {
		return p.error("expected class-of-service interface name")
	}
	name := p.current.Value
	p.nextToken()
	if p.current.Type != TokenWord || p.current.Value != "output-traffic-control-profile" {
		return p.error("expected output-traffic-control-profile")
	}
	p.nextToken()
	if p.current.Type != TokenWord {
		return p.error("expected traffic-control-profile name")
	}
	if cos.Interfaces == nil {
		cos.Interfaces = make(map[string]*CoSInterface)
	}
	cos.Interfaces[name] = &CoSInterface{
		Name:                        name,
		OutputTrafficControlProfile: p.current.Value,
	}
	p.nextToken()
	return nil
}

// parseSecurity parses security configuration (Phase 3)
// Syntax:
//
//	set security netconf ssh enabled <true|false>
//	set security netconf ssh listen-address <address>
//	set security netconf ssh port <port>
//	set security users user <username> password <password>
//	set security users user <username> role <role>
//	set security users user <username> ssh-key "<key>"
//	set security rate-limit per-ip <limit>
//	set security rate-limit per-user <limit>
func (p *Parser) parseSecurity(config *Config) error {
	if p.current.Type != TokenWord {
		return p.error("expected security parameter")
	}

	param := p.current.Value
	p.nextToken()

	switch param {
	case "netconf":
		return p.parseSecurityNETCONF(config)
	case "users":
		return p.parseSecurityUsers(config)
	case "rate-limit":
		return p.parseSecurityRateLimit(config)
	default:
		return p.error(fmt.Sprintf("unsupported security parameter: %s", param))
	}
}

// parseSecurityNETCONF parses the NETCONF configuration syntax used before
// 1.8, where the listener is switched by an explicit boolean.
//
//	set security netconf ssh enabled <true|false>
//	set security netconf ssh listen-address <address>
//	set security netconf ssh port <port>
func (p *Parser) parseSecurityNETCONF(config *Config) error {
	if p.current.Type != TokenWord || p.current.Value != "ssh" {
		return p.error("expected 'ssh' after 'netconf'")
	}
	p.nextToken()

	if p.current.Type != TokenWord {
		return p.error("expected netconf ssh parameter")
	}
	param := p.current.Value
	p.nextToken()

	ssh := netconfSSH(config)
	if param == "enabled" {
		enabled, err := p.parseBool()
		if err != nil {
			return err
		}
		ssh.Enabled = enabled
		ssh.EnabledSet = true
		return nil
	}
	return p.parseNETCONFSSHParameter(ssh, param)
}

// parseNETCONFService parses the NETCONF over SSH service. Configuring the
// stanza enables the listener; "disable" turns it off and keeps its settings.
//
//	set system services netconf ssh
//	set system services netconf ssh port <port>
//	set system services netconf ssh listen-address <address>
//	set system services netconf ssh disable
func (p *Parser) parseNETCONFService(config *Config) error {
	if !p.take("ssh") {
		return p.error("expected 'ssh' after 'netconf'")
	}
	ssh := netconfSSH(config)
	switch {
	case p.current.Type == TokenEOL || p.current.Type == TokenEOF:
	case p.current.Type != TokenWord:
		return p.error("expected netconf ssh parameter")
	case p.current.Value == "disable":
		p.nextToken()
		p.netconfDisabled = true
	default:
		param := p.current.Value
		p.nextToken()
		if err := p.parseNETCONFSSHParameter(ssh, param); err != nil {
			return err
		}
	}
	ssh.Enabled = !p.netconfDisabled
	ssh.EnabledSet = true
	return nil
}

func netconfSSH(config *Config) *NETCONFSSHConfig {
	if config.Security == nil {
		config.Security = &SecurityConfig{}
	}
	if config.Security.NETCONF == nil {
		config.Security.NETCONF = &NETCONFConfig{}
	}
	if config.Security.NETCONF.SSH == nil {
		config.Security.NETCONF.SSH = &NETCONFSSHConfig{}
	}
	return config.Security.NETCONF.SSH
}

func (p *Parser) parseNETCONFSSHParameter(ssh *NETCONFSSHConfig, param string) error {
	switch param {
	case "listen-address":
		if p.current.Type != TokenWord && p.current.Type != TokenString {
			return p.error("expected netconf ssh listen address")
		}
		ssh.ListenAddress = p.current.Value
		p.nextToken()
		return nil
	case "port":
		if p.current.Type != TokenWord && p.current.Type != TokenNumber {
			return p.error("expected port number")
		}
		port, err := strconv.Atoi(p.current.Value)
		if err != nil {
			return p.error(fmt.Sprintf("invalid port number: %s", p.current.Value))
		}
		if port < 0 || port > 65535 {
			return p.error(fmt.Sprintf("port number out of range: %d", port))
		}
		ssh.Port = port
		p.nextToken()
		return nil
	default:
		return p.error(fmt.Sprintf("unsupported netconf ssh parameter: %s", param))
	}
}

// parseSystemLogin parses the login users.
//
//	set system login user <username> class <super-user|operator|read-only>
//	set system login user <username> authentication encrypted-password "<hash>"
//	set system login user <username> authentication plain-text-password-value "<password>"
//	set system login user <username> authentication <ssh-ed25519|ssh-ecdsa|ssh-rsa|ssh-dsa> "<key>"
func (p *Parser) parseSystemLogin(config *Config) error {
	if !p.take("user") {
		return p.error("expected 'user' after 'login'")
	}
	if p.current.Type != TokenWord {
		return p.error("expected username")
	}
	username := p.current.Value
	p.nextToken()

	if config.Security == nil {
		config.Security = &SecurityConfig{}
	}
	if config.Security.Users == nil {
		config.Security.Users = make(map[string]*UserConfig)
	}
	if config.Security.Users[username] == nil {
		config.Security.Users[username] = &UserConfig{Username: username}
	}
	user := config.Security.Users[username]

	if p.current.Type != TokenWord {
		return p.error("expected user parameter (class, authentication)")
	}
	param := p.current.Value
	p.nextToken()

	switch param {
	case "class":
		if p.current.Type != TokenWord {
			return p.error("expected login class")
		}
		role, ok := RoleForLoginClass(p.current.Value)
		if !ok {
			return p.error(fmt.Sprintf("invalid login class: %s (must be super-user, operator, or read-only)", p.current.Value))
		}
		user.Role = role
		p.nextToken()
		return nil
	case "authentication":
		return p.parseLoginAuthentication(user)
	default:
		return p.error(fmt.Sprintf("unsupported user parameter: %s", param))
	}
}

func (p *Parser) parseLoginAuthentication(user *UserConfig) error {
	if p.current.Type != TokenWord {
		return p.error("expected authentication method")
	}
	method := p.current.Value
	p.nextToken()

	switch {
	case method == "encrypted-password":
		if p.current.Type != TokenWord && p.current.Type != TokenString {
			return p.error("expected encrypted password")
		}
		if err := ValidatePasswordHash(p.current.Value); err != nil {
			return p.error(fmt.Sprintf("invalid encrypted-password (use plain-text-password-value for a clear-text password): %v", err))
		}
		user.Password = p.current.Value
	case method == "plain-text-password-value":
		if p.current.Type != TokenWord && p.current.Type != TokenString {
			return p.error("expected password value")
		}
		password, err := NormalizePasswordForStorage(p.current.Value)
		if err != nil {
			return p.error(fmt.Sprintf("failed to protect password value: %v", err))
		}
		user.Password = password
	case isSSHKeyStatement(method):
		if p.current.Type != TokenString {
			return p.error("expected SSH key string")
		}
		if want := SSHKeyStatement(p.current.Value); want != method {
			return p.error(fmt.Sprintf("%s does not match the key type; use %s", method, want))
		}
		user.SSHKey = p.current.Value
	case method == PasswordPromptStatement:
		return p.error("plain-text-password prompts for the password in the interactive CLI; use plain-text-password-value <password> here")
	default:
		return p.error(fmt.Sprintf("unsupported authentication method: %s", method))
	}
	p.nextToken()
	return nil
}

// parseSecurityUsers parses user configuration
// Syntax:
//
//	set security users user <username> password <password>
//	set security users user <username> role <role>
//	set security users user <username> ssh-key "<key>"
func (p *Parser) parseSecurityUsers(config *Config) error {
	if config.Security == nil {
		config.Security = &SecurityConfig{}
	}
	if config.Security.Users == nil {
		config.Security.Users = make(map[string]*UserConfig)
	}

	if p.current.Type != TokenWord || p.current.Value != "user" {
		return p.error("expected 'user' after 'users'")
	}
	p.nextToken()

	if p.current.Type != TokenWord {
		return p.error("expected username")
	}

	username := p.current.Value
	p.nextToken()

	// Get or create user
	if config.Security.Users[username] == nil {
		config.Security.Users[username] = &UserConfig{
			Username: username,
		}
	}
	user := config.Security.Users[username]

	if p.current.Type != TokenWord {
		return p.error("expected user parameter (password, role, ssh-key)")
	}

	param := p.current.Value
	p.nextToken()

	switch param {
	case "password":
		if p.current.Type != TokenWord && p.current.Type != TokenString {
			return p.error("expected password value")
		}
		password, err := NormalizePasswordForStorage(p.current.Value)
		if err != nil {
			return p.error(fmt.Sprintf("failed to protect password value: %v", err))
		}
		user.Password = password
		p.nextToken()

	case "role":
		if p.current.Type != TokenWord {
			return p.error("expected role value")
		}
		role := p.current.Value
		if role != "admin" && role != "operator" && role != "read-only" {
			return p.error(fmt.Sprintf("invalid role: %s (must be admin, operator, or read-only)", role))
		}
		user.Role = role
		p.nextToken()

	case "ssh-key":
		if p.current.Type != TokenString {
			return p.error("expected SSH key string")
		}
		user.SSHKey = p.current.Value
		p.nextToken()

	default:
		return p.error(fmt.Sprintf("unsupported user parameter: %s", param))
	}

	return nil
}

// parseSecurityRateLimit parses rate limit configuration
// Syntax:
//
//	set security rate-limit per-ip <limit>
//	set security rate-limit per-user <limit>
func (p *Parser) parseSecurityRateLimit(config *Config) error {
	if config.Security == nil {
		config.Security = &SecurityConfig{}
	}
	if config.Security.RateLimit == nil {
		config.Security.RateLimit = &RateLimitConfig{}
	}

	if p.current.Type != TokenWord {
		return p.error("expected rate-limit parameter")
	}

	param := p.current.Value
	p.nextToken()

	if p.current.Type != TokenWord && p.current.Type != TokenNumber {
		return p.error("expected rate limit value")
	}

	limit, err := strconv.Atoi(p.current.Value)
	if err != nil {
		return p.error(fmt.Sprintf("invalid rate limit: %s", p.current.Value))
	}

	if limit < 1 || limit > 1000 {
		return p.error(fmt.Sprintf("rate limit out of range: %d (must be 1-1000)", limit))
	}

	switch param {
	case "per-ip":
		config.Security.RateLimit.PerIP = limit
	case "per-user":
		config.Security.RateLimit.PerUser = limit
	default:
		return p.error(fmt.Sprintf("unsupported rate-limit parameter: %s", param))
	}

	p.nextToken()
	return nil
}

func appendUniqueString(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}
