package pool

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type Store struct {
	dir string
}

func NewStore(dir string) Store {
	return Store{dir: dir}
}

func (s Store) Init() (bool, error) {
	if err := os.MkdirAll(s.dir, 0755); err != nil {
		return false, err
	}
	lock, err := s.lock()
	if err != nil {
		return false, err
	}
	defer lock.Close()
	_, configErr := os.Stat(filepath.Join(s.dir, "config.yaml"))
	_, stateErr := os.Stat(filepath.Join(s.dir, "state.yaml"))
	if configErr == nil && stateErr == nil {
		return false, nil
	}
	if !errors.Is(configErr, os.ErrNotExist) || !errors.Is(stateErr, os.ErrNotExist) {
		return false, errors.New("incomplete or inaccessible pool store; recover existing config and state before initialization")
	}
	if err := s.commitPair(defaultConfig, defaultState); err != nil {
		return false, err
	}
	return true, nil
}

func (s Store) Load() (Config, State, error) {
	lock, err := s.lock()
	if err != nil {
		return Config{}, State{}, err
	}
	defer lock.Close()
	return s.load()
}

func (s Store) load() (Config, State, error) {
	cfgBytes, err := os.ReadFile(filepath.Join(s.dir, "config.yaml"))
	if err != nil {
		return Config{}, State{}, fmt.Errorf("read config: %w; run poolctl init first", err)
	}
	stateBytes, err := os.ReadFile(filepath.Join(s.dir, "state.yaml"))
	if err != nil {
		return Config{}, State{}, fmt.Errorf("read state: %w; run poolctl init first", err)
	}

	cfg, err := parseConfig(string(cfgBytes))
	if err != nil {
		return Config{}, State{}, err
	}
	state := parseState(string(stateBytes))
	state.originalNodes = maps.Clone(state.Nodes)
	state.originalApps = maps.Clone(state.Apps)
	return cfg, state, nil
}

func (s Store) SaveState(state State) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	_, live, err := s.load()
	if err != nil {
		return err
	}
	if err := mergeRecords("node", state.originalNodes, state.Nodes, live.Nodes); err != nil {
		return err
	}
	if err := mergeRecords("app", state.originalApps, state.Apps, live.Apps); err != nil {
		return err
	}
	if maps.Equal(live.Nodes, live.originalNodes) && maps.Equal(live.Apps, live.originalApps) {
		return nil
	}
	return s.replaceFile("state.yaml", []byte(formatState(live)))
}

func (s Store) AddNode(node Node) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, state, err := s.load()
	if err != nil {
		return err
	}
	if err := validateNewNode(cfg, node); err != nil {
		return err
	}
	if node.Role == "" {
		node.Role = "worker"
	}
	if node.Provider == "" {
		node.Provider = "digitalocean"
	}
	if node.CostMode == "" {
		node.CostMode = "credit_temporary"
	}
	if node.Placement == "" {
		node.Placement = "burst"
	}
	if node.Guard.MaxDiskPercent == 0 {
		node.Guard.MaxDiskPercent = 80
	}
	if node.Guard.MaxMemoryPercent == 0 {
		node.Guard.MaxMemoryPercent = 85
	}
	if node.Guard.MaxLoad1 == 0 {
		node.Guard.MaxLoad1 = 3.5
	}

	cfg.Nodes = append(cfg.Nodes, node)
	state.ensure()
	if _, ok := state.Nodes[node.Name]; !ok {
		state.Nodes[node.Name] = NodeState{}
	}
	return s.commitPair(formatConfig(cfg), formatState(state))
}

func (s Store) AddApp(app App) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, state, err := s.load()
	if err != nil {
		return err
	}
	app = appWithDefaults(app)
	if err := validateNewApp(cfg, app); err != nil {
		return err
	}
	cfg.Apps = append(cfg.Apps, app)
	state.ensure()
	dnsStatus := "manual"
	if app.ManageDNS {
		dnsStatus = "pending"
	}
	state.Apps[app.Name] = AppState{Node: app.PreferNode, Status: "configured", DNSStatus: dnsStatus}
	return s.commitPair(formatConfig(cfg), formatState(state))
}

func (s Store) SetAppDNS(name, status, message string) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, state, err := s.load()
	if err != nil {
		return err
	}
	if _, ok := cfg.FindApp(name); !ok {
		return fmt.Errorf("unknown app %q", name)
	}
	message = strings.Join(strings.Fields(message), " ")
	if len(message) > 240 {
		message = message[:240]
	}
	state.SetAppDNS(name, status, message)
	return s.replaceFile("state.yaml", []byte(formatState(state)))
}

// RecordAppDeployment commits verified placement against the latest DNS state.
func (s Store) RecordAppDeployment(name, node, image string) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, state, err := s.load()
	if err != nil {
		return err
	}
	for i := range cfg.Apps {
		if cfg.Apps[i].Name != name {
			continue
		}
		state.SetApp(name, node, "deployed")
		if image == "" {
			return s.replaceFile("state.yaml", []byte(formatState(state)))
		}
		if !safeImageReference(image) {
			return errors.New("invalid deployed image reference")
		}
		cfg.Apps[i].Image = image
		return s.commitPair(formatConfig(cfg), formatState(state))
	}
	return fmt.Errorf("unknown app %q", name)
}

func (s Store) SetAppImage(name, image string) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, _, err := s.load()
	if err != nil {
		return err
	}
	if !safeImageReference(image) {
		return errors.New("image must be a registry reference without spaces or shell metacharacters")
	}
	for i := range cfg.Apps {
		if cfg.Apps[i].Name == name {
			cfg.Apps[i].Image = image
			return s.replaceFile("config.yaml", []byte(formatConfig(cfg)))
		}
	}
	return fmt.Errorf("unknown app %q", name)
}

func (s Store) UpdateApp(name string, app App) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, state, err := s.load()
	if err != nil {
		return err
	}
	app = appWithDefaults(app)
	app.Name = name
	if err := validateApp(cfg, app, name); err != nil {
		return err
	}
	found := false
	for i := range cfg.Apps {
		if cfg.Apps[i].Name == name {
			app.ManagedCredentials = cfg.Apps[i].ManagedCredentials
			cfg.Apps[i] = app
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("unknown app %q", name)
	}
	current := state.Apps[name]
	if current.Status != "deployed" {
		current.Node = app.PreferNode
		current.Status = "configured"
	}
	if app.ManageDNS {
		current.DNSStatus = "pending"
		current.DNSMessage = "application configuration changed; DNS must be verified"
	} else {
		current.DNSStatus = "manual"
		current.DNSMessage = ""
	}
	state.Apps[name] = current
	return s.commitPair(formatConfig(cfg), formatState(state))
}

func (s Store) DeleteApp(name string) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, state, err := s.load()
	if err != nil {
		return err
	}
	apps := cfg.Apps[:0]
	found := false
	for _, app := range cfg.Apps {
		if app.Name == name {
			found = true
			continue
		}
		apps = append(apps, app)
	}
	if !found {
		return fmt.Errorf("unknown app %q", name)
	}
	cfg.Apps = apps
	delete(state.Apps, name)
	if err := s.removeDeployTokens(name); err != nil {
		return err
	}
	return s.commitPair(formatConfig(cfg), formatState(state))
}

func (s Store) SetNodeJoined(name string, joined bool) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, state, err := s.load()
	if err != nil {
		return err
	}
	if !cfg.HasNode(name) {
		return fmt.Errorf("unknown node %q", name)
	}
	state.SetJoined(name, joined)
	return s.replaceFile("state.yaml", []byte(formatState(state)))
}

func validateNewNode(cfg Config, node Node) error {
	if node.Name == "" {
		return errors.New("missing node name")
	}
	if !safeID(node.Name) {
		return errors.New("node name may contain only letters, numbers, dash, and underscore")
	}
	if cfg.HasNode(node.Name) {
		return fmt.Errorf("node %q already exists", node.Name)
	}
	if node.PublicIP == "" {
		return errors.New("missing public IP")
	}
	if !validSSHUser(node.SSHUser) {
		return errors.New("supply a valid SSH account name")
	}
	if node.SSHKey == "" {
		return errors.New("missing SSH key path")
	}
	if node.OverlayIP == "" {
		return errors.New("missing overlay IP")
	}
	for _, existing := range cfg.Nodes {
		if existing.OverlayIP == node.OverlayIP {
			return fmt.Errorf("overlay IP %q is already used by %s", node.OverlayIP, existing.Name)
		}
	}
	return nil
}

func validateNewApp(cfg Config, app App) error {
	return validateApp(cfg, app, "")
}

func validateApp(cfg Config, app App, existingName string) error {
	if len(app.Name) > 64 {
		return errors.New("app name must be 64 characters or fewer")
	}
	if !safeID(app.Name) {
		return errors.New("app name may contain only letters, numbers, dash, and underscore")
	}
	if _, ok := cfg.FindApp(app.Name); ok && app.Name != existingName {
		return fmt.Errorf("app %q already exists", app.Name)
	}
	if len(app.Image) > 255 || !safeImageReference(app.Image) {
		return errors.New("image must be a registry reference without spaces or shell metacharacters")
	}
	if len(app.Domain) > 253 {
		return errors.New("domain must be 253 characters or fewer")
	}
	if !validDomain(app.Domain) {
		return errors.New("domain must be a hostname without a scheme, path, or port")
	}
	for _, existing := range cfg.Apps {
		if existing.Name != existingName && strings.EqualFold(existing.Domain, app.Domain) {
			return fmt.Errorf("domain %q is already used by %s", app.Domain, existing.Name)
		}
	}
	if app.Port < 1 || app.Port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	if app.CPU < 100 || app.CPU > 16000 {
		return errors.New("CPU must be between 100 and 16000 MHz")
	}
	if app.MemoryMB < 64 || app.MemoryMB > 65536 {
		return errors.New("memory must be between 64 and 65536 MB")
	}
	if !validHealthPath(app.HealthPath) {
		return errors.New("health path must start with / and contain no spaces, quotes, or backslashes")
	}
	if app.PreferNode == "" {
		return errors.New("target node is required")
	}
	if !cfg.HasNode(app.PreferNode) {
		return fmt.Errorf("unknown target node %q", app.PreferNode)
	}
	if err := validateAppEnv(app.Env); err != nil {
		return err
	}
	return nil
}

func validSSHUser(user string) bool { return safeID(user) && !strings.HasPrefix(user, "-") }

func validateAppEnv(env map[string]string) error {
	if len(env) > 64 {
		return errors.New("environment may contain at most 64 variables")
	}
	total := 0
	for key, value := range env {
		if err := validateLiteralEnvironment(value); err != nil {
			return fmt.Errorf("environment variable %q: %w", key, err)
		}
		if !validEnvName(key) {
			return fmt.Errorf("environment variable %q must use letters, numbers, and underscore and must not start with a number", key)
		}
		upper := strings.ToUpper(key)
		for _, marker := range []string{"SECRET", "TOKEN", "PASSWORD", "PASSWD", "PRIVATE_KEY", "API_KEY", "CREDENTIAL"} {
			if strings.Contains(upper, marker) {
				return fmt.Errorf("environment variable %q looks secret-bearing; use managed app secrets or the legacy operator-installed file instead", key)
			}
		}
		if len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") {
			return fmt.Errorf("environment variable %q must be a single line of at most 4096 bytes", key)
		}
		total += len(key) + len(value)
	}
	if total > 16<<10 {
		return errors.New("environment variables may use at most 16 KiB total")
	}
	return nil
}

func validEnvName(raw string) bool {
	if raw == "" || raw[0] >= '0' && raw[0] <= '9' {
		return false
	}
	for _, r := range raw {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func appWithDefaults(app App) App {
	if app.CPU == 0 {
		app.CPU = 500
	}
	if app.MemoryMB == 0 {
		app.MemoryMB = 512
	}
	if app.HealthPath == "" {
		app.HealthPath = "/"
	}
	return app
}

func safeImageReference(raw string) bool {
	if raw == "" || len(raw) > 255 {
		return false
	}
	for _, r := range raw {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._/:@-", r) {
			continue
		}
		return false
	}
	return true
}

func validDomain(raw string) bool {
	if raw == "" || len(raw) > 253 || strings.ContainsAny(raw, ":/ \\`\"") {
		return false
	}
	labels := strings.Split(raw, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
				continue
			}
			return false
		}
	}
	return true
}

func validHealthPath(raw string) bool {
	if !strings.HasPrefix(raw, "/") || len(raw) > 256 {
		return false
	}
	for _, r := range raw {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/-_.~?&=%:", r) {
			continue
		}
		return false
	}
	return true
}

func safeID(raw string) bool {
	for _, r := range raw {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return raw != ""
}

func parseConfig(raw string) (Config, error) {
	cfg := Config{}
	var section string
	var currentNode *Node
	var currentApp *App

	flushNode := func() {
		if currentNode != nil {
			cfg.Nodes = append(cfg.Nodes, *currentNode)
			currentNode = nil
		}
	}
	flushApp := func() {
		if currentApp != nil {
			cfg.Apps = append(cfg.Apps, *currentApp)
			currentApp = nil
		}
	}

	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasSuffix(trimmed, ":") && strings.Count(trimmed, ":") == 1 && !strings.HasPrefix(trimmed, "- ") {
			switch strings.TrimSuffix(trimmed, ":") {
			case "nodes":
				flushApp()
				section = "nodes"
			case "apps":
				flushNode()
				section = "apps"
			default:
				if section == "" {
					key := strings.TrimSuffix(trimmed, ":")
					if key != "guard" && key != "placement" {
						return Config{}, fmt.Errorf("unsupported top-level section %q", key)
					}
				}
			}
			continue
		}

		if strings.HasPrefix(trimmed, "name:") && section == "" {
			cfg.Name = value(trimmed)
			continue
		}

		if strings.HasPrefix(trimmed, "- name:") {
			if section == "nodes" {
				flushNode()
				currentNode = &Node{Name: strings.TrimSpace(strings.TrimPrefix(trimmed, "- name:"))}
			} else if section == "apps" {
				flushApp()
				currentApp = &App{Name: strings.TrimSpace(strings.TrimPrefix(trimmed, "- name:"))}
			}
			continue
		}

		if section == "nodes" && currentNode != nil {
			applyNodeField(currentNode, trimmed)
		}
		if section == "apps" && currentApp != nil {
			if err := applyAppField(currentApp, trimmed); err != nil {
				return Config{}, err
			}
		}
	}

	flushNode()
	flushApp()
	if cfg.Name == "" {
		cfg.Name = "personal-compute-pool"
	}
	return cfg, nil
}

func applyNodeField(node *Node, line string) {
	switch {
	case strings.HasPrefix(line, "role:"):
		node.Role = value(line)
	case strings.HasPrefix(line, "provider:"):
		node.Provider = value(line)
	case strings.HasPrefix(line, "cost_mode:"):
		node.CostMode = value(line)
	case strings.HasPrefix(line, "placement:"):
		node.Placement = value(line)
	case strings.HasPrefix(line, "public_ip:"):
		node.PublicIP = value(line)
	case strings.HasPrefix(line, "ssh_user:"):
		node.SSHUser = value(line)
	case strings.HasPrefix(line, "ssh_key:"):
		node.SSHKey = value(line)
	case strings.HasPrefix(line, "overlay_ip:"):
		node.OverlayIP = value(line)
	case strings.HasPrefix(line, "enabled:"):
		node.Guard.Enabled = value(line) == "true"
	case strings.HasPrefix(line, "max_disk_percent:"):
		node.Guard.MaxDiskPercent = atoi(value(line))
	case strings.HasPrefix(line, "max_memory_percent:"):
		node.Guard.MaxMemoryPercent = atoi(value(line))
	case strings.HasPrefix(line, "max_load1:"):
		node.Guard.MaxLoad1, _ = strconv.ParseFloat(value(line), 64)
	}
}

func applyAppField(app *App, line string) error {
	switch {
	case strings.HasPrefix(line, "image:"):
		app.Image = value(line)
	case strings.HasPrefix(line, "domain:"):
		app.Domain = value(line)
	case strings.HasPrefix(line, "port:"):
		app.Port = atoi(value(line))
	case strings.HasPrefix(line, "prefer_node:"):
		app.PreferNode = value(line)
	case strings.HasPrefix(line, "allow_workers:"):
		app.AllowWorkers = value(line) == "true"
	case strings.HasPrefix(line, "cpu:"):
		app.CPU = atoi(value(line))
	case strings.HasPrefix(line, "memory_mb:"):
		app.MemoryMB = atoi(value(line))
	case strings.HasPrefix(line, "health_path:"):
		app.HealthPath = value(line)
	case strings.HasPrefix(line, "manage_dns:"):
		app.ManageDNS = value(line) == "true"
	case strings.HasPrefix(line, "managed_credentials:"):
		app.ManagedCredentials = value(line) == "true"
	case strings.HasPrefix(line, "secret_env:"):
		app.SecretEnv = value(line) == "true"
	case strings.HasPrefix(line, "env_json:"):
		if err := json.Unmarshal([]byte(rawValue(line)), &app.Env); err != nil {
			return fmt.Errorf("invalid env_json for app %q", app.Name)
		}
	}
	return nil
}

func parseState(raw string) State {
	state := State{Nodes: map[string]NodeState{}, Apps: map[string]AppState{}}
	var section string
	var current string
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == "nodes:" || trimmed == "apps:" {
			section = strings.TrimSuffix(trimmed, ":")
			current = ""
			continue
		}
		if strings.HasPrefix(trimmed, "- name:") {
			current = strings.TrimSpace(strings.TrimPrefix(trimmed, "- name:"))
			if section == "nodes" {
				state.Nodes[current] = NodeState{}
			}
			if section == "apps" {
				state.Apps[current] = AppState{}
			}
			continue
		}
		if current == "" {
			continue
		}
		if section == "nodes" {
			node := state.Nodes[current]
			if strings.HasPrefix(trimmed, "frozen:") {
				node.Frozen = value(trimmed) == "true"
			}
			if strings.HasPrefix(trimmed, "draining:") {
				node.Draining = value(trimmed) == "true"
			}
			if strings.HasPrefix(trimmed, "joined:") {
				node.Joined = value(trimmed) == "true"
			}
			if strings.HasPrefix(trimmed, "reserved_for:") {
				node.ReservedFor = value(trimmed)
			}
			state.Nodes[current] = node
		}
		if section == "apps" {
			app := state.Apps[current]
			if strings.HasPrefix(trimmed, "node:") {
				app.Node = value(trimmed)
			}
			if strings.HasPrefix(trimmed, "status:") {
				app.Status = value(trimmed)
			}
			if strings.HasPrefix(trimmed, "dns_status:") {
				app.DNSStatus = value(trimmed)
			}
			if strings.HasPrefix(trimmed, "dns_message:") {
				app.DNSMessage = value(trimmed)
			}
			state.Apps[current] = app
		}
	}
	return state
}

func formatState(state State) string {
	var b strings.Builder
	b.WriteString("nodes:\n")
	for _, name := range sortedNodeStateNames(state) {
		node := state.Nodes[name]
		b.WriteString(fmt.Sprintf("  - name: %s\n", name))
		b.WriteString(fmt.Sprintf("    frozen: %t\n", node.Frozen))
		b.WriteString(fmt.Sprintf("    draining: %t\n", node.Draining))
		b.WriteString(fmt.Sprintf("    joined: %t\n", node.Joined))
		b.WriteString(fmt.Sprintf("    reserved_for: %s\n", node.ReservedFor))
	}
	b.WriteString("apps:\n")
	for _, name := range sortedAppStateNames(state) {
		app := state.Apps[name]
		b.WriteString(fmt.Sprintf("  - name: %s\n", name))
		b.WriteString(fmt.Sprintf("    node: %s\n", app.Node))
		b.WriteString(fmt.Sprintf("    status: %s\n", app.Status))
		b.WriteString(fmt.Sprintf("    dns_status: %s\n", app.DNSStatus))
		b.WriteString(fmt.Sprintf("    dns_message: %s\n", app.DNSMessage))
	}
	return b.String()
}

func sortedNodeStateNames(state State) []string {
	names := make([]string, 0, len(state.Nodes))
	for name := range state.Nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedAppStateNames(state State) []string {
	names := make([]string, 0, len(state.Apps))
	for name := range state.Apps {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func formatConfig(cfg Config) string {
	var b strings.Builder
	if cfg.Name == "" {
		cfg.Name = "personal-compute-pool"
	}
	b.WriteString(fmt.Sprintf("name: %s\n\n", cfg.Name))
	b.WriteString("nodes:\n")
	for _, node := range cfg.Nodes {
		b.WriteString(fmt.Sprintf("  - name: %s\n", node.Name))
		b.WriteString(fmt.Sprintf("    role: %s\n", node.Role))
		b.WriteString(fmt.Sprintf("    provider: %s\n", node.Provider))
		b.WriteString(fmt.Sprintf("    cost_mode: %s\n", node.CostMode))
		b.WriteString(fmt.Sprintf("    placement: %s\n", node.Placement))
		b.WriteString(fmt.Sprintf("    public_ip: %s\n", node.PublicIP))
		b.WriteString(fmt.Sprintf("    ssh_user: %s\n", node.SSHUser))
		b.WriteString(fmt.Sprintf("    ssh_key: %s\n", node.SSHKey))
		b.WriteString(fmt.Sprintf("    overlay_ip: %s\n", node.OverlayIP))
		b.WriteString("    guard:\n")
		b.WriteString(fmt.Sprintf("      enabled: %t\n", node.Guard.Enabled))
		b.WriteString(fmt.Sprintf("      max_disk_percent: %d\n", node.Guard.MaxDiskPercent))
		b.WriteString(fmt.Sprintf("      max_memory_percent: %d\n", node.Guard.MaxMemoryPercent))
		b.WriteString(fmt.Sprintf("      max_load1: %.1f\n", node.Guard.MaxLoad1))
	}
	b.WriteString("\napps:\n")
	for _, app := range cfg.Apps {
		app = appWithDefaults(app)
		b.WriteString(fmt.Sprintf("  - name: %s\n", app.Name))
		b.WriteString(fmt.Sprintf("    image: %s\n", app.Image))
		b.WriteString(fmt.Sprintf("    domain: %s\n", app.Domain))
		b.WriteString(fmt.Sprintf("    port: %d\n", app.Port))
		b.WriteString("    placement:\n")
		b.WriteString(fmt.Sprintf("      prefer_node: %s\n", app.PreferNode))
		b.WriteString(fmt.Sprintf("      allow_workers: %t\n", app.AllowWorkers))
		b.WriteString("    resources:\n")
		b.WriteString(fmt.Sprintf("      cpu: %d\n", app.CPU))
		b.WriteString(fmt.Sprintf("      memory_mb: %d\n", app.MemoryMB))
		b.WriteString(fmt.Sprintf("    health_path: %s\n", app.HealthPath))
		b.WriteString(fmt.Sprintf("    manage_dns: %t\n", app.ManageDNS))
		b.WriteString(fmt.Sprintf("    secret_env: %t\n", app.SecretEnv))
		if app.ManagedCredentials {
			b.WriteString("    managed_credentials: true\n")
		}
		if len(app.Env) != 0 {
			raw, _ := json.Marshal(app.Env)
			b.WriteString(fmt.Sprintf("    env_json: %s\n", raw))
		}
	}
	return b.String()
}

func value(line string) string {
	parts := strings.SplitN(line, ":", 2)
	if len(parts) != 2 {
		return ""
	}
	return strings.Trim(strings.TrimSpace(parts[1]), `"`)
}

func rawValue(line string) string {
	parts := strings.SplitN(line, ":", 2)
	if len(parts) != 2 {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func atoi(raw string) int {
	n, _ := strconv.Atoi(raw)
	return n
}

const defaultConfig = `name: personal-compute-pool

nodes:
  - name: oracle-main
    role: control-plane
    provider: oracle
    cost_mode: free_tier_primary
    placement: preferred
    public_ip: 140.245.5.201
    ssh_user: ubuntu
    ssh_key: ~/.ssh/keys/openclaw-oracle.key
    overlay_ip: 10.44.0.1
    guard:
      enabled: true
      max_disk_percent: 80
      max_memory_percent: 85
      max_load1: 3.5

apps:
  - name: sample-api
    image: traefik/whoami:v1.11.0
    domain: api.sankalpjha.dev
    port: 80
    placement:
      prefer_node: oracle-main
      allow_workers: true
    resources:
      cpu: 500
      memory_mb: 512
    health_path: /
    manage_dns: false
`

const defaultState = `nodes:
  - name: oracle-main
    frozen: false
    draining: false
apps: []
`

// MarkAppManagedCredentials prevents newer local/disabled agents from silently
// deploying an opted-in app without its last applied credential references.
func (s Store) MarkAppManagedCredentials(name string) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, _, err := s.load()
	if err != nil {
		return err
	}
	found := false
	for i := range cfg.Apps {
		if cfg.Apps[i].Name == name {
			cfg.Apps[i].ManagedCredentials = true
			found = true
		}
	}
	if !found {
		return fmt.Errorf("unknown app %q", name)
	}
	return s.replaceFile("config.yaml", []byte(formatConfig(cfg)))
}

// CredentialDeploymentMarker identifies an unfinished credential deployment in the operator store.
func (s Store) CredentialDeploymentMarker(app string) string {
	return filepath.Join(s.dir, ".credential-deploy-"+app)
}
