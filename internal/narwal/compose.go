//go:build linux

package narwal

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// composeProject is the part of a compose.yaml narwal understands. The reader is
// strict: a key it does not know is an error with its path, because a silently
// ignored key builds something other than what the file says.
type composeProject struct {
	Version  string                    `yaml:"version,omitempty"`
	Name     string                    `yaml:"name,omitempty"`
	Services map[string]composeService `yaml:"services"`
	Networks map[string]composeNetwork `yaml:"networks,omitempty"`
	Volumes  map[string]map[string]any `yaml:"volumes,omitempty"`
}

type composeService struct {
	Image         string              `yaml:"image,omitempty"`
	Build         *composeBuild       `yaml:"build,omitempty"`
	Command       composeStringList   `yaml:"command,omitempty"`
	Entrypoint    composeStringList   `yaml:"entrypoint,omitempty"`
	Environment   composeEnv          `yaml:"environment,omitempty"`
	Labels        composeEnv          `yaml:"labels,omitempty"`
	Ports         []string            `yaml:"ports,omitempty"`
	Volumes       []string            `yaml:"volumes,omitempty"`
	Networks      composeStringList   `yaml:"networks,omitempty"`
	DependsOn     composeDepends      `yaml:"depends_on,omitempty"`
	Healthcheck   *composeHealthcheck `yaml:"healthcheck,omitempty"`
	Restart       string              `yaml:"restart,omitempty"`
	ContainerName string              `yaml:"container_name,omitempty"`
	WorkingDir    string              `yaml:"working_dir,omitempty"`
	User          string              `yaml:"user,omitempty"`
	Hostname      string              `yaml:"hostname,omitempty"`
	Profiles      []string            `yaml:"profiles,omitempty"`
	// Tty is docker's tty: true. A compose box runs detached, so a terminal
	// would have no reader; the field is known so a file that sets it is
	// answered in words instead of "field tty not found".
	Tty bool `yaml:"tty,omitempty"`
	// StdinOpen is docker's stdin_open. A detached box runs with /dev/null on
	// stdin, which is exactly what docker's compose does with it, so the field
	// changes nothing and is accepted for parity.
	StdinOpen bool `yaml:"stdin_open,omitempty"`
	// Deploy is handled before the strict reader runs (see loadCompose); the
	// field stays out of the struct so a valid deploy is never silently read.
	// Deploy is cluster placement (Swarm). narwal does not run one; a file that
	// asks for it is refused with a pointer to docker instead of quietly
	// ignored, because a silently ignored key builds something else than the
	// file says.
	Deploy *struct{} `yaml:"deploy,omitempty"`
}

type composeBuild struct {
	Context    string `yaml:"context,omitempty"`
	Dockerfile string `yaml:"dockerfile,omitempty"`
}

// composeDepends is depends_on in both forms: the short list (condition
// service_started) and the mapping with a condition per service.
type composeDepends map[string]string

func (d *composeDepends) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.SequenceNode:
		var list []string
		if err := n.Decode(&list); err != nil {
			return err
		}
		*d = composeDepends{}
		for _, name := range list {
			(*d)[name] = "service_started"
		}
		return nil
	case yaml.MappingNode:
		var m map[string]struct {
			Condition string `yaml:"condition,omitempty"`
		}
		if err := n.Decode(&m); err != nil {
			return err
		}
		*d = composeDepends{}
		for name, v := range m {
			cond := v.Condition
			if cond == "" {
				cond = "service_started"
			}
			(*d)[name] = cond
		}
		return nil
	}
	return fmt.Errorf("want a list or a mapping with conditions")
}

func (d composeDepends) names() []string {
	out := make([]string, 0, len(d))
	for name := range d {
		out = append(out, name)
	}
	return out
}

// composeHealthcheck is the health check a service declares. The test runs
// inside the box, exactly as docker runs it, and the result is polled while up
// is starting the project - never afterwards, because a watcher that reads
// forever is something nobody can switch off.
type composeHealthcheck struct {
	Test        composeStringList `yaml:"test,omitempty"`
	Interval    string            `yaml:"interval,omitempty"`
	Timeout     string            `yaml:"timeout,omitempty"`
	Retries     int               `yaml:"retries,omitempty"`
	StartPeriod string            `yaml:"start_period,omitempty"`
	Disable     bool              `yaml:"disable,omitempty"`
}

type composeNetwork struct {
	External bool   `yaml:"external,omitempty"`
	Driver   string `yaml:"driver,omitempty"`
}

// composeStringList accepts both "a" and ["a","b"], the way compose does.
type composeStringList []string

func (l *composeStringList) UnmarshalYAML(n *yaml.Node) error {
	var one string
	if err := n.Decode(&one); err == nil {
		*l = composeStringList{one}
		return nil
	}
	var many []string
	if err := n.Decode(&many); err != nil {
		return fmt.Errorf("want a string or a list of strings: %w", err)
	}
	*l = many
	return nil
}

// composeEnv accepts both the mapping form and the "KEY=VALUE" list form. The
// result is one ordered list of assignments, later entries winning.
type composeEnv []string

func (e *composeEnv) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.MappingNode:
		var m map[string]*string
		if err := n.Decode(&m); err != nil {
			return err
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if v := m[k]; v != nil {
				*e = append(*e, k+"="+*v)
			} else {
				// A null value means "take it from the caller's environment",
				// which is compose's reading and costs nothing to keep.
				if v, ok := os.LookupEnv(k); ok {
					*e = append(*e, k+"="+v)
				}
			}
		}
		return nil
	case yaml.SequenceNode:
		var list []string
		if err := n.Decode(&list); err != nil {
			return err
		}
		*e = append(*e, list...)
		return nil
	}
	return fmt.Errorf("want a mapping or a list of KEY=VALUE")
}

// loadCompose reads and checks a compose file. The checks are the ones that keep
// a later "up" from failing halfway: a service without image or build, a
// depends_on naming something that is not there, a port or volume with the wrong
// shape.
func loadCompose(path string) (*composeProject, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// deploy is caught before the strict reader runs: with KnownFields it would
	// report "field replicas not found" instead of the honest answer below.
	var raw struct {
		Services map[string]struct {
			Deploy *yaml.Node `yaml:"deploy,omitempty"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(b, &raw); err == nil {
		for name, svc := range raw.Services {
			if svc.Deploy != nil {
				return nil, fmt.Errorf("service %q: deploy is cluster placement and narwal does not run clusters; use docker instead", name)
			}
		}
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var p composeProject
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if len(p.Services) == 0 {
		return nil, fmt.Errorf("%s: no services", filepath.Base(path))
	}
	// tty: true is read, not ignored - and then refused, because compose starts
	// its services detached and a terminal without a reader stalls the program
	// as soon as it writes more than the pty buffer holds. The check sits after
	// the decode because a yaml.Node cannot hold a scalar (measured 10.12.2026:
	// "cannot unmarshal !!bool `true` into yaml.Node", and the whole pre-pass
	// was skipped without a word).
	for name, svc := range p.Services {
		if svc.Tty {
			return nil, fmt.Errorf("service %q: tty: true needs an attached terminal, and compose starts services detached - a terminal nobody reads stalls the program. Use \"narwal run -t\" for an interactive box; attaching a terminal to a running box is not implemented yet", name)
		}
	}
	names := make([]string, 0, len(p.Services))
	for name := range p.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	// Every one of these names becomes a directory or a file under the store;
	// a ".." in compose.yaml used to create them outside it.
	if p.Name != "" {
		if err := validName("project", p.Name); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
	}
	for _, name := range names {
		if err := validName("service", name); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		if c := p.Services[name].ContainerName; c != "" {
			if err := validName("container_name", c); err != nil {
				return nil, fmt.Errorf("service %q: %w", name, err)
			}
		}
	}
	for _, name := range names {
		svc := p.Services[name]
		if svc.Image == "" && svc.Build == nil {
			return nil, fmt.Errorf("service %q: needs image or build", name)
		}
		for _, dep := range svc.DependsOn.names() {
			if _, ok := p.Services[dep]; !ok {
				return nil, fmt.Errorf("service %q: depends_on %q, which is not a service here", name, dep)
			}
		}
		for _, port := range svc.Ports {
			if _, _, err := parsePortSpec(port); err != nil {
				return nil, fmt.Errorf("service %q: port %q: %w", name, port, err)
			}
		}
		for _, vol := range svc.Volumes {
			if !strings.Contains(vol, ":") {
				return nil, fmt.Errorf("service %q: volume %q: want source:target", name, vol)
			}
		}
		for _, netName := range svc.Networks {
			if len(p.Networks) > 0 {
				if _, ok := p.Networks[netName]; !ok {
					return nil, fmt.Errorf("service %q: network %q is not declared", name, netName)
				}
			}
		}
	}
	return &p, nil
}

// parsePortSpec reads "8080:80", "8080:80/tcp" and the short "80" form.
func parsePortSpec(spec string) (host, box string, err error) {
	s := strings.TrimSpace(spec)
	proto := ""
	if i := strings.IndexByte(s, '/'); i >= 0 {
		proto = s[i+1:]
		s = s[:i]
		if proto != "tcp" && proto != "" {
			return "", "", fmt.Errorf("only tcp is supported (got %q)", proto)
		}
	}
	parts := strings.Split(s, ":")
	switch len(parts) {
	case 1:
		return "", parts[0], nil
	case 2:
		return parts[0], parts[1], nil
	}
	return "", "", fmt.Errorf("want HOST:BOX")
}

// composePath picks the file: --file wins, then compose.yaml, then
// docker-compose.yml, which is what an agent will have written.
// skipProfiles removes services whose profile was not selected; the result
// drives which services a run sees, the same for up and ps.
func skipProfiles(p *composeProject, selected []string) map[string]bool {
	skip := map[string]bool{}
	for name, svc := range p.Services {
		if len(svc.Profiles) > 0 && !profileActive(svc.Profiles, selected) {
			skip[name] = true
		}
	}
	return skip
}

func composePath(given string) (string, error) {
	if given != "" {
		return given, nil
	}
	for _, name := range []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"} {
		if _, err := os.Stat(name); err == nil {
			return name, nil
		}
	}
	return "", fmt.Errorf("no compose.yaml in this directory (name one with -f)")
}

// runCompose is the entry point. "config" prints the plan it read; up and down
// come next and are refused until they exist, so nothing pretends to run.
func runCompose(args []string, stdin, stdout, stderr *os.File) int {
	action := ""
	file := ""
	var rest []string
	var post []string
	for i := 0; i < len(args); i++ {
		// After "exec" everything is the command: its flags are not ours, and
		// the way docker compose exec reads it is the same.
		if action == "exec" {
			rest = append(rest, args[i:]...)
			break
		}
		switch {
		case args[i] == "-f" || args[i] == "--file":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal compose: -f needs a path")
				return 2
			}
			file = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--format=") || strings.HasPrefix(args[i], "--rmi="):
			post = append(post, args[i])
		case args[i] == "--profile":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal compose: --profile needs a name")
				return 2
			}
			post = append(post, "--profile", args[i+1])
			i++
		case args[i] == "-d" || args[i] == "--detach" || args[i] == "--force" || args[i] == "--force-recreate" || args[i] == "--force-reload" || args[i] == "--remove-orphans" || args[i] == "--no-build" || args[i] == "--build" || args[i] == "--rmi":
			post = append(post, args[i])
		case strings.HasPrefix(args[i], "-"):
			fmt.Fprintf(stderr, "narwal compose: unknown flag %q\n", args[i])
			return 2
		default:
			if action == "" {
				action = args[i]
			} else {
				rest = append(rest, args[i])
			}
		}
	}
	if action == "" {
		fmt.Fprintln(stderr, "narwal compose: name a command (config)")
		return 2
	}
	path, err := composePath(file)
	if err != nil {
		fmt.Fprintf(stderr, "narwal compose: %v\n", err)
		return 1
	}
	project, err := loadCompose(path)
	if err != nil {
		fmt.Fprintf(stderr, "narwal compose: %v\n", err)
		return 1
	}
	rest = append(rest, post...)
	source := filepath.Dir(path)
	if abs, err := filepath.Abs(source); err == nil {
		source = abs
	}
	detach, force, noBuild, orphans := false, false, false, false
	var profiles []string
	rmi := ""
	jsonOut := ""
	services := ""
	for idx := 0; idx < len(rest); idx++ {
		a := rest[idx]
		switch a {
		case "--profile":
			if idx+1 >= len(rest) {
				fmt.Fprintln(stderr, "narwal compose: --profile needs a name")
				return 2
			}
			profiles = append(profiles, rest[idx+1])
			idx++
		case "-d", "--detach":
			detach = true
		case "--force", "--force-recreate", "--force-reload":
			// docker calls this --force-recreate; --force-reload is the name
			// people type, and both are accepted here.
			force = true
		case "--remove-orphans":
			orphans = true
		case "--no-build":
			noBuild = true
		case "--rmi":
			rmi = "local"
		default:
			if strings.HasPrefix(a, "--rmi=") {
				rmi = strings.TrimPrefix(a, "--rmi=")
			}
			if strings.HasPrefix(a, "--format=") {
				jsonOut = strings.TrimPrefix(a, "--format=")
			}
		}
	}
	_ = services
	switch action {
	case "config":
		return composeConfig(project, path, stdout)
	case "up":
		if !detach {
			fmt.Fprintln(stderr, "narwal compose: up starts the services detached and returns; following them (docker's up without -d) is not implemented, use -d for docker's spelling")
		}
		return runComposeUp(project, source, force, noBuild, orphans, profiles, stdout, stderr)
	case "down":
		return runComposeDown(project, rmi, stdout, stderr)
	case "ps":
		return runComposePs(project, profiles, jsonOut, stdout, stderr)
	case "logs":
		// "logs" takes an optional service name as its first argument.
		return runComposeLogs(project, firstArg(rest), stdout, stderr)
	case "exec":
		if firstArg(rest) == "" {
			fmt.Fprintln(stderr, "narwal compose: exec needs a service and a command")
			return 2
		}
		return runComposeExec(project, firstArg(rest), rest[1:], stdin, stdout, stderr)
	}
	fmt.Fprintf(stderr, "narwal compose: %q is not a command (config, up, down, ps)\n", action)
	return 2
}

// firstArg returns the first non-flag argument, "" when there is none.
func firstArg(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

// composeConfig prints what was understood, in a stable order, so a wrong file
// shows up before anything starts.
func composeConfig(p *composeProject, path string, stdout *os.File) int {
	out, err := yaml.Marshal(p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "narwal compose: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "# %s\n%s", path, out)
	return 0
}
