//go:build linux

package narwal

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// inspectBox is one entry of "narwal inspect", shaped like docker inspect: a
// document per object, with State, Config and Mounts.
type inspectBox struct {
	ID      string         `json:"Id"`
	Name    string         `json:"Name"`
	Created string         `json:"Created"`
	Path    string         `json:"Path"`
	Args    []string       `json:"Args"`
	Image   string         `json:"Image"`
	ImageID string         `json:"ImageId"`
	State   inspectState   `json:"State"`
	Config  inspectBoxCfg  `json:"Config"`
	Mounts  []inspectMount `json:"Mounts"`
	Network inspectNetwork `json:"NetworkSettings"`
}

type inspectState struct {
	Status     string `json:"Status"`
	Running    bool   `json:"Running"`
	Paused     bool   `json:"Paused"`
	Restarting bool   `json:"Restarting"`
	OOMKilled  bool   `json:"OOMKilled"`
	Dead       bool   `json:"Dead"`
	Pid        int    `json:"Pid"`
	ExitCode   int    `json:"ExitCode"`
	StartedAt  string `json:"StartedAt"`
	FinishedAt string `json:"FinishedAt"`
	// Health is docker's State.Health; nil when the box has no healthcheck.
	Health *inspectHealth `json:"Health,omitempty"`
}

// inspectHealth and inspectHealthLog use Docker's key names, because an agent
// reads them with docker's own SDK and decodes into its struct.
type inspectHealth struct {
	Status        string             `json:"Status"`
	FailingStreak int                `json:"FailingStreak"`
	Log           []inspectHealthLog `json:"Log"`
}

type inspectHealthLog struct {
	Start    string `json:"Start"`
	End      string `json:"End"`
	ExitCode int    `json:"ExitCode"`
	Output   string `json:"Output"`
}

// inspectHealthOf reads the box's report; a box without one gets a nil, so the
// field disappears instead of claiming "healthy".
func inspectHealthOf(dir string) *inspectHealth {
	r, err := readHealth(dir)
	if err != nil || r == nil {
		return nil
	}
	out := &inspectHealth{Status: r.Status, FailingStreak: r.FailingStreak, Log: []inspectHealthLog{}}
	for _, p := range r.Log {
		out.Log = append(out.Log, inspectHealthLog{
			Start:    p.Start.Format(time.RFC3339Nano),
			End:      p.End.Format(time.RFC3339Nano),
			ExitCode: p.Exit,
			Output:   p.Output,
		})
	}
	return out
}

type inspectBoxCfg struct {
	Hostname   string            `json:"Hostname"`
	Env        []string          `json:"Env"`
	Cmd        []string          `json:"Cmd"`
	WorkingDir string            `json:"WorkingDir"`
	Labels     map[string]string `json:"Labels,omitempty"`
}

type inspectMount struct {
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
	Mode        string `json:"Mode"`
	RW          bool   `json:"RW"`
	Type        string `json:"Type"`
}

type inspectNetwork struct {
	NetworkMode string `json:"NetworkMode"`
}

type inspectImage struct {
	ID       string         `json:"Id"`
	RepoTags []string       `json:"RepoTags"`
	Digest   string         `json:"Digest"`
	Created  string         `json:"Created"`
	Size     string         `json:"Size"`
	Config   inspectImgCfg  `json:"Config"`
	RootFS   map[string]any `json:"RootFS"`
}

type inspectImgCfg struct {
	Env          []string            `json:"Env"`
	Cmd          []string            `json:"Cmd"`
	Entrypoint   []string            `json:"Entrypoint"`
	WorkingDir   string              `json:"WorkingDir"`
	User         string              `json:"User,omitempty"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	Labels       map[string]string   `json:"Labels,omitempty"`
	Healthcheck  *imageHealthcheck   `json:"Healthcheck,omitempty"`
}

// runInspect is "narwal inspect NAME|IMAGE".
func runInspect(args []string, stdout, stderr *os.File) int {
	if !onlyWords("inspect", args, stderr) {
		return 2
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, "narwal inspect: usage: narwal inspect NAME|IMAGE")
		return 2
	}
	name := args[0]

	if dir := boxDir(name); dirExists(dir) {
		if doc, ok := inspectOneBox(dir, name); ok {
			return printDoc(stdout, stderr, doc)
		}
		fmt.Fprintf(stderr, "narwal inspect: %s has no status\n", name)
		return 1
	}
	if r, err := parseRef(name); err == nil {
		if doc, ok := inspectOneImage(r); ok {
			return printDoc(stdout, stderr, doc)
		}
	}
	fmt.Fprintf(stderr, "narwal inspect: no such box or image %q\n", name)
	return 1
}

func printDoc(stdout, stderr *os.File, doc any) int {
	b, err := json.MarshalIndent(doc, "", "    ")
	if err != nil {
		fmt.Fprintf(stderr, "narwal inspect: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, string(b))
	return 0
}

func inspectOneBox(dir, name string) (inspectBox, bool) {
	st, err := readBoxState(dir)
	if err != nil {
		return inspectBox{}, false
	}
	if st.Name == "" {
		st.Name = name
	}
	spec, _ := readSpecOf(dir)
	code, done := readExitCode(dir)
	running := !done && boxAlive(st.PID)
	pid := st.PID
	status := "running"
	if !running {
		pid = 0
		status = "exited"
	}
	if boxPhase(dir, st) == "created" {
		status = "created"
	}
	mounts := make([]inspectMount, 0, len(spec.Mounts))
	for _, m := range spec.Mounts {
		mode := "rw"
		if m.ReadOnly {
			mode = "ro"
		}
		mounts = append(mounts, inspectMount{
			Source: m.Src, Destination: m.Dst, Mode: mode,
			RW: !m.ReadOnly, Type: "bind",
		})
	}
	argv := st.Argv
	path, rest := "", []string{}
	if len(argv) > 0 {
		path, rest = argv[0], argv[1:]
	}
	doc := inspectBox{
		ID:      boxID(st),
		Name:    "/" + st.Name,
		Created: st.Created.Format(time.RFC3339Nano),
		Path:    path,
		Args:    rest,
		Image:   st.Image,
		ImageID: st.ImageID,
		State: inspectState{
			Status: status, Running: running, Pid: pid, ExitCode: code,
			StartedAt:  st.Created.Format(time.RFC3339Nano),
			FinishedAt: finishedAt(st, running),
			Health:     inspectHealthOf(dir),
		},
		Config: inspectBoxCfg{
			Hostname: spec.Hostname, Env: spec.Env, Cmd: argv, WorkingDir: spec.Cwd,
			Labels: spec.Labels,
		},
		Mounts:  mounts,
		Network: inspectNetwork{NetworkMode: netName(spec.Net)},
	}
	return doc, true
}

func finishedAt(st boxState, running bool) string {
	if running {
		return "0001-01-01T00:00:00Z"
	}
	return st.Created.Format(time.RFC3339Nano)
}

func inspectOneImage(r ref) (inspectImage, bool) {
	dir := imageDirResolved(r.key())
	cfgBytes, err := os.ReadFile(filepath.Join(dir, "image.json"))
	if err != nil {
		return inspectImage{}, false
	}
	var cfg struct {
		Config struct {
			Env          []string            `json:"Env"`
			Cmd          []string            `json:"Cmd"`
			Entrypoint   []string            `json:"Entrypoint"`
			WorkingDir   string              `json:"WorkingDir"`
			User         string              `json:"User"`
			ExposedPorts map[string]struct{} `json:"ExposedPorts"`
			Labels       map[string]string   `json:"Labels"`
			Healthcheck  *imageHealthcheck   `json:"Healthcheck"`
		} `json:"config"`
	}
	if err := json.Unmarshal(cfgBytes, &cfg); err != nil {
		return inspectImage{}, false
	}
	digest := readTrimmed(filepath.Join(dir, "manifest-digest"))
	refLine := readRefLine(imageDir(r.key()))
	if refLine == "" {
		refLine = readRefLine(dir)
	}
	if refLine == "" {
		refLine = r.String()
	}
	size := dirSize(filepath.Join(dir, "rootfs"))
	return inspectImage{
		ID:       shortID(digest),
		RepoTags: []string{refLine},
		Digest:   digest,
		Created:  fileTime(filepath.Join(dir, "image.json")).Format(time.RFC3339Nano),
		Size:     humanSize(size),
		Config: inspectImgCfg{
			Env: cfg.Config.Env, Cmd: cfg.Config.Cmd,
			Entrypoint: cfg.Config.Entrypoint, WorkingDir: cfg.Config.WorkingDir,
			User:         cfg.Config.User,
			ExposedPorts: cfg.Config.ExposedPorts,
			Labels:       cfg.Config.Labels,
			Healthcheck:  cfg.Config.Healthcheck,
		},
		RootFS: map[string]any{"Type": "layers", "Layers": []string{}},
	}, true
}
