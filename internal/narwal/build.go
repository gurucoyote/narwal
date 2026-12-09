//go:build linux

package narwal

import (
	"archive/tar"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// buildOptions is what "narwal build" was asked to do.
type buildOptions struct {
	Tag       string            // -t, the name the image gets in the store
	File      string            // -f, the Dockerfile (default "Dockerfile")
	Context   string            // the build context, default "."
	Net       string            // network for RUN steps
	BuildArgs map[string]string // --build-arg
	NoCache   bool              // --no-cache: run every step, store nothing
	Target    string            // --target: stop after this stage
}

// runBuild parses "narwal build" and builds the image.
func runBuild(args []string, stdin, stdout, stderr *os.File) int {
	opts := buildOptions{File: "Dockerfile", Context: ".", Net: "pasta", BuildArgs: map[string]string{}}
	var rest []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-t" || args[i] == "--tag":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal build: -t needs a name")
				return 2
			}
			opts.Tag = args[i+1]
			i++
		case args[i] == "-f" || args[i] == "--file":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal build: -f needs a path")
				return 2
			}
			opts.File = args[i+1]
			i++
		case args[i] == "--net":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal build: --net needs a mode (none, boxnet or pasta)")
				return 2
			}
			opts.Net = args[i+1]
			i++
		case args[i] == "--target":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal build: --target needs a stage name")
				return 2
			}
			opts.Target = args[i+1]
			i++
		case args[i] == "--no-cache":
			opts.NoCache = true
		case args[i] == "--build-arg":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal build: --build-arg needs NAME=VALUE")
				return 2
			}
			k, v, ok := strings.Cut(args[i+1], "=")
			if !ok {
				// "docker build --build-arg NAME" takes the value from the
				// environment; an agent will expect the same.
				k, v = args[i+1], os.Getenv(args[i+1])
			}
			opts.BuildArgs[k] = v
			i++
		case strings.HasPrefix(args[i], "-"):
			fmt.Fprintf(stderr, "narwal build: unknown flag %q\n", args[i])
			return 2
		default:
			rest = append(rest, args[i])
		}
	}
	if len(rest) > 0 {
		opts.Context = rest[0]
		rest = rest[1:]
	}
	if len(rest) > 0 {
		fmt.Fprintf(stderr, "narwal build: unexpected argument %q\n", rest[0])
		return 2
	}
	if opts.Net != "none" && opts.Net != "boxnet" && opts.Net != "pasta" {
		fmt.Fprintf(stderr, "narwal build: --net %q is not supported (none, boxnet or pasta)\n", opts.Net)
		return 2
	}
	ctxDir, err := filepath.Abs(opts.Context)
	if err != nil {
		fmt.Fprintf(stderr, "narwal build: %v\n", err)
		return 1
	}
	if _, err := os.Stat(ctxDir); err != nil {
		fmt.Fprintf(stderr, "narwal build: context %s: %v\n", opts.Context, err)
		return 1
	}
	filePath := opts.File
	if !filepath.IsAbs(filePath) {
		filePath = filepath.Join(ctxDir, filePath)
	}
	f, err := os.Open(filePath)
	if err != nil {
		fmt.Fprintf(stderr, "narwal build: %v\n", err)
		return 1
	}
	ins, err := parseDockerfile(f)
	f.Close()
	if err != nil {
		fmt.Fprintf(stderr, "narwal build: %s: %v\n", filepath.Base(filePath), err)
		return 1
	}

	id, err := buildImage(ins, opts, ctxDir, stdin, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "narwal build: %v\n", err)
		return 1
	}
	name := opts.Tag
	if name == "" {
		name = "built/" + id[:12] + ":latest"
	}
	fmt.Fprintf(stdout, "Built %s (id %s)\n", name, id[:12])
	return 0
}

// stage is one FROM block of a Dockerfile: its own rootfs, its own image
// configuration, and a name when the Dockerfile gives it one (FROM ... AS build).
type stage struct {
	name   string
	rootfs string // the directory being built
	cfg    imageConfig
	dir    string // the staging directory; rootfs lives inside it
	chain  string // hash of everything that produced this stage so far
}

// buildImage walks the instructions stage by stage and produces the store entry.
// Every stage builds in its own staging directory that is moved into place at the
// end, so a failed build leaves no half image behind. Only the last stage becomes
// the image; the earlier ones are only there for COPY --from.
func buildImage(ins []instruction, opts buildOptions, ctxDir string, stdin, stdout, stderr *os.File) (string, error) {
	// ARG before the first FROM is global and may be used by FROM itself.
	vars := map[string]string{}
	for k, v := range opts.BuildArgs {
		vars[k] = v
	}
	firstFrom := -1
	for i, in := range ins {
		if in.name == "FROM" {
			firstFrom = i
			break
		}
	}
	if firstFrom < 0 {
		return "", fmt.Errorf("the Dockerfile has no FROM")
	}
	if opts.Target != "" {
		end, err := stageEnd(ins, opts.Target)
		if err != nil {
			return "", err
		}
		ins = ins[:end]
	}
	for _, in := range ins[:firstFrom] {
		if in.name != "ARG" {
			continue
		}
		name, def, hasDefault := strings.Cut(in.args, "=")
		name = strings.TrimSpace(name)
		if _, given := vars[name]; given {
			continue
		}
		if hasDefault {
			vars[name] = expandArgs(strings.TrimSpace(def), vars)
		} else {
			vars[name] = ""
		}
	}

	// What COPY may see is decided once: the context's .dockerignore.
	ig, err := loadDockerignore(ctxDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(storeRoot(), "build"), 0o755); err != nil {
		return "", err
	}
	stages := map[string]*stage{}
	var order []*stage
	cleanup := func() {
		for _, st := range order {
			os.RemoveAll(st.dir)
		}
	}

	cacheOn := !opts.NoCache && cacheWritable()
	if !opts.NoCache && !cacheOn {
		fmt.Fprintf(stderr, "narwal build: the build cache is not writable, every step runs\n")
	}

	step, total := 0, len(ins)
	stageIdx := -1
	var cur *stage
	for i := 0; i < len(ins); i++ {
		in := ins[i]
		step++
		args := expandArgs(in.args, vars)
		if in.name == "FROM" {
			base, name := splitFrom(args)
			if base == "" || strings.Contains(base, " ") {
				cleanup()
				return "", fmt.Errorf("line %d: FROM takes one image", in.line)
			}
			st := &stage{name: name}
			dir, err := os.MkdirTemp(filepath.Join(storeRoot(), "build"), "stage-")
			if err != nil {
				cleanup()
				return "", err
			}
			st.dir = dir
			st.rootfs = filepath.Join(dir, "rootfs")
			if err := os.MkdirAll(st.rootfs, 0o755); err != nil {
				cleanup()
				return "", err
			}
			st.cfg.Architecture, st.cfg.OS = "amd64", "linux"
			if prev, ok := stages[base]; ok {
				// FROM <stage>: continue on the earlier stage's filesystem.
				if err := copyTreeKeepLinks(prev.rootfs, st.rootfs); err != nil {
					cleanup()
					return "", fmt.Errorf("line %d: FROM %s: %w", in.line, base, err)
				}
				st.cfg = prev.cfg
				st.chain = prev.chain
			} else {
				baseDir, err := imageForBuild(base, stderr)
				if err != nil {
					cleanup()
					return "", fmt.Errorf("line %d: %w", in.line, err)
				}
				if err := copyTreeKeepLinks(filepath.Join(baseDir, "rootfs"), st.rootfs); err != nil {
					cleanup()
					return "", fmt.Errorf("line %d: copy the base image: %w", in.line, err)
				}
				if c, err := readImageConfig(baseDir); err == nil {
					st.cfg.Architecture, st.cfg.OS = c.Architecture, c.OS
					st.cfg.Config = c.Config
				}
				st.chain = baseChain(filepath.Join(baseDir, "rootfs"))
			}
			stageIdx++
			fmt.Fprintf(stdout, "Step %d/%d: FROM %s\n", step, total, args)
			if name != "" {
				stages[name] = st
			}
			cur = st
			order = append(order, st)
			continue
		}
		if cur == nil {
			cleanup()
			return "", fmt.Errorf("line %d: %s before any FROM", in.line, in.name)
		}
		cfg := &cur.cfg
		envIndex := map[string]int{}
		for k, kv := range cfg.Config.Env {
			if key, _, ok := strings.Cut(kv, "="); ok {
				envIndex[key] = k
			}
		}
		// docker prints every instruction as a step, metadata ones included;
		// printing only FROM and RUN made the output look like it skipped
		// anything that did not start a box.
		fmt.Fprintf(stdout, "Step %d/%d: %s %s\n", step, total, in.name, strings.TrimSpace(args))
		switch in.name {
		case "ARG":
			name, def, hasDefault := strings.Cut(args, "=")
			name = strings.TrimSpace(name)
			if _, given := opts.BuildArgs[name]; given {
				continue
			}
			if hasDefault {
				vars[name] = expandArgs(strings.TrimSpace(def), vars)
			} else if _, ok := vars[name]; !ok {
				vars[name] = ""
			}
		case "ENV":
			pairs, err := parseEnvPairs(args)
			if err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: ENV: %w", in.line, err)
			}
			for k, v := range pairs {
				if idx, ok := envIndex[k]; ok {
					cfg.Config.Env[idx] = k + "=" + v
				} else {
					envIndex[k] = len(cfg.Config.Env)
					cfg.Config.Env = append(cfg.Config.Env, k+"="+v)
				}
				vars[k] = v
			}
		case "WORKDIR":
			dir := args
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(cfg.Config.WorkingDir, dir)
			}
			cfg.Config.WorkingDir = dir
			if err := ensureDir(cur.rootfs, dir, 0o755); err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: WORKDIR: %w", in.line, err)
			}
		case "COPY":
			written, err := doCopy(args, ctxDir, cur.rootfs, stages, ig)
			if err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: COPY: %w", in.line, err)
			}
			// What landed is part of the key, so a changed source file invalidates
			// every RUN behind it. The step itself is not cached yet: a COPY is
			// cheap next to the RUN it protects.
			cur.chain = nextChain(cur.chain, stepKey(cur.chain, "COPY "+args+" "+hashPaths(cur.rootfs, written)))
		case "ADD":
			written, err := doAdd(args, ctxDir, cur.rootfs, stages, ig, stdout)
			if err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: ADD: %w", in.line, err)
			}
			cur.chain = nextChain(cur.chain, stepKey(cur.chain, "ADD "+args+" "+hashPaths(cur.rootfs, written)))
		case "RUN":
			key := stepKey(cur.chain, "RUN "+args)

			if cacheOn {
				if layer, ok := cacheLookup(key); ok {
					if err := extractLayer(layer, cur.rootfs); err == nil {
						fmt.Fprintf(stdout, "--> Using cache\n")
						cur.chain = nextChain(cur.chain, key)
						continue
					} else {
						fmt.Fprintf(stderr, "narwal build: cache entry for step %d is not usable (%v), rebuilding it\n", step, err)
					}
				}
			}
			env := append([]string{}, cfg.Config.Env...)
			cwd := cfg.Config.WorkingDir
			if cwd == "" {
				cwd = "/"
			}
			argv, err := parseCmdArg(args)
			if err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: RUN: %w", in.line, err)
			}
			upper, done, err := runInRootfs(cur.rootfs, argv, env, cwd, cfg.Config.User, opts.Net, stdin, stdout, stderr)
			if err != nil {
				done()
				cleanup()
				return "", fmt.Errorf("line %d: RUN %s: %w", in.line, args, err)
			}
			if cacheOn {
				layer := filepath.Join(cur.dir, "step.tar")
				if err := writeUpperTar(upper, layer); err != nil {
					fmt.Fprintf(stderr, "narwal build: step %d is not cached (%v)\n", step, err)
				} else if err := cacheStore(key, "run", args, layer); err != nil {
					fmt.Fprintf(stderr, "narwal build: step %d is not cached (%v)\n", step, err)
				}
				os.Remove(layer)
			}
			done()
			cur.chain = nextChain(cur.chain, key)
		case "CMD":
			argv, err := parseCmdArg(args)
			if err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: CMD: %w", in.line, err)
			}
			cfg.Config.Cmd = argv
		case "ENTRYPOINT":
			argv, err := parseCmdArg(args)
			if err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: ENTRYPOINT: %w", in.line, err)
			}
			cfg.Config.Entrypoint = argv
		case "USER":
			cfg.Config.User = args
		case "EXPOSE":
			// The runtime does not read these - a box's ports come from "run -p"
			// - but docker records them, and inspect is where they are looked
			// for, so they go into the image config the same way.
			for _, port := range strings.Fields(args) {
				if !strings.Contains(port, "/") {
					port += "/tcp"
				}
				if cfg.Config.ExposedPorts == nil {
					cfg.Config.ExposedPorts = map[string]struct{}{}
				}
				cfg.Config.ExposedPorts[port] = struct{}{}
			}
		case "LABEL":
			pairs, err := parseEnvPairs(args)
			if err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: LABEL: %w", in.line, err)
			}
			if cfg.Config.Labels == nil {
				cfg.Config.Labels = map[string]string{}
			}
			for k, v := range pairs {
				cfg.Config.Labels[k] = v
			}
		case "MAINTAINER":
			cfg.Author = args
		case "HEALTHCHECK":
			hc, err := parseHealthcheck(args, in.line)
			if err != nil {
				cleanup()
				return "", err
			}
			cfg.Config.Healthcheck = hc
		}
		// Every instruction that did not advance the chain itself still moves it:
		// a changed ENV or WORKDIR has to invalidate the RUN behind it, even
		// though the instruction itself is too cheap to cache.
		if in.name != "RUN" && in.name != "COPY" && in.name != "ADD" {
			cur.chain = nextChain(cur.chain, stepKey(cur.chain, in.name+" "+args))
		}

	}
	if cur == nil {
		cleanup()
		return "", fmt.Errorf("the Dockerfile has no FROM")
	}

	// The last stage is the image; everything before it was there to be copied
	// from and is thrown away now.
	id := randomID()
	dest := ""
	name := opts.Tag
	key := id
	if name != "" {
		r, err := parseRef(name)
		if err != nil {
			cleanup()
			return "", err
		}
		key = r.key()
	}
	dest = imageDir(key)
	if _, err := os.Stat(dest); err == nil {
		// docker and podman replace a tag in place; refusing to build over an
		// existing name broke every loop that rebuilt and started again.
		if used, box := imageInUse(dest); used {
			cleanup()
			return "", fmt.Errorf("image %s is used by box %q; remove the box first", name, box)
		}
		if err := os.RemoveAll(dest); err != nil {
			cleanup()
			return "", err
		}
	}
	cur.cfg.RootFS.DiffIDs = []string{"sha256:" + id}
	b, err := json.MarshalIndent(cur.cfg, "", "  ")
	if err != nil {
		cleanup()
		return "", err
	}
	if err := os.WriteFile(filepath.Join(cur.dir, "image.json"), append(b, '\n'), 0o644); err != nil {
		cleanup()
		return "", err
	}
	os.MkdirAll(imagesDir(), 0o755)
	for _, st := range order {
		if st == cur {
			continue
		}
		os.RemoveAll(st.dir)
	}
	if err := os.Rename(cur.dir, dest); err != nil {
		os.RemoveAll(cur.dir)
		return "", err
	}
	if name != "" {
		os.WriteFile(filepath.Join(dest, "ref"), []byte(name+"\n"), 0o644)
	}
	os.WriteFile(filepath.Join(dest, "manifest-digest"), []byte(id+"\n"), 0o644)
	return id, nil
}

// splitFrom reads "FROM IMAGE [AS NAME]" (case-insensitive "as").
func splitFrom(args string) (base, name string) {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return "", ""
	}
	base = fields[0]
	for i := 1; i+1 < len(fields); i++ {
		if strings.EqualFold(fields[i], "AS") {
			name = fields[i+1]
			break
		}
	}
	return base, name
}

// imageForBuild finds the base image in the store and pulls it when it is not
// there: a build that starts with FROM alpine is useless if it stops to ask.
func imageForBuild(name string, stderr *os.File) (string, error) {
	r, err := parseRef(name)
	if err != nil {
		return "", err
	}
	dir := imageDirResolved(r.key())
	if fileExists(filepath.Join(dir, "image.json")) {
		return dir, nil
	}
	fmt.Fprintf(stderr, "narwal build: pulling %s\n", name)
	dir, err = pull(name, stderr)
	if err != nil {
		return "", fmt.Errorf("base image %s: %w", name, err)
	}
	return dir, nil
}

// runInRootfs runs one RUN step: the box gets the build's rootfs, the image's
// environment and working directory, and its writes are merged back into the
// rootfs afterwards. path is the only thing that leaves the overlay behind.
func runInRootfs(rootfs string, argv []string, env []string, cwd, user, netMode string, stdin, stdout, stderr *os.File) (upper string, done func(), err error) {
	dir, err := os.MkdirTemp(filepath.Join(storeRoot(), "build"), "run-")
	if err != nil {
		if err := os.MkdirAll(filepath.Join(storeRoot(), "build"), 0o755); err != nil {
			return "", func() {}, err
		}
		if dir, err = os.MkdirTemp(filepath.Join(storeRoot(), "build"), "run-"); err != nil {
			return "", func() {}, err
		}
	}
	// The caller decides when the box directory goes away: the upper layer is
	// what a RUN produced, and the build cache reads it before that happens.
	done = func() { os.RemoveAll(dir) }
	spec := runSpec{
		Rootfs:   rootfs,
		BoxDir:   dir,
		Argv:     argv,
		Env:      env,
		Cwd:      cwd,
		Hostname: "narwal-build",
		Net:      netMode,
		User:     user,
	}
	boxName := ""
	if netMode == "boxnet" {
		// The RUN step is a box like any other and needs an address from a
		// network that exists; without one the first RUN failed with an empty
		// interface name.
		netName := defaultNetName
		if _, err := os.Stat(netConfigPath(netName)); err != nil {
			return "", done, fmt.Errorf("--net boxnet: no network %q is configured; run \"narwal net-init\" once as root", netName)
		}
		reconcileNet(netName)
		boxName = "build-" + filepath.Base(dir)
		ip, err := allocateOn(netName, boxName)
		if err != nil {
			return "", done, err
		}
		spec.NetName, spec.NetIP = netName, ip
		// setupRoot mounts this file over /etc/hosts; an empty one keeps a
		// build step from warning about a mount target that is not there.
		if err := os.WriteFile(filepath.Join(dir, hostsFileName), nil, 0o644); err != nil {
			return "", done, err
		}
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return "", done, err
	}
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), b, 0o644); err != nil {
		return "", done, err
	}
	// autoRM stays off on purpose: the overlay's upper directory is what the RUN
	// step produced, and removing the box directory would throw it away before it
	// is merged (measured: /app/stamp.txt was missing from the built image).
	code := launch(dir, boxName, "", netMode, spec.Argv, false, false, "", true, stdin, stdout, stderr)
	upper = filepath.Join(dir, "upper")
	if err := applyUpper(upper, rootfs); err != nil {
		return upper, done, fmt.Errorf("collect what RUN wrote: %w", err)
	}
	if code != 0 {
		return upper, done, fmt.Errorf("exit code %d", code)
	}
	return upper, done, nil
}

// writeUpperTar stores what one RUN changed. Whiteout files are kept as they are,
// because extractLayer reads them back exactly the way applyUpper does.
func writeUpperTar(upper, outPath string) error {
	if _, err := os.Stat(upper); err != nil {
		return nil
	}
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	defer tw.Close()
	return filepath.WalkDir(upper, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == upper {
			return nil
		}
		rel, err := filepath.Rel(upper, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		if info.Mode()&os.ModeCharDevice != 0 {
			// The cache is read back by extractLayer, which knows whiteouts only in
			// the ".wh." spelling. Writing the device name as-is would leave a
			// device node where a deleted file belongs.
			hdr := &tar.Header{
				Typeflag: tar.TypeReg,
				Name:     filepath.ToSlash(path.Join(path.Dir(rel), ".wh."+d.Name())),
				Mode:     0o644,
				Size:     0,
				ModTime:  info.ModTime(),
			}
			return tw.WriteHeader(hdr)
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if d.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(tw, in)
		return err
	})
}

// hashPaths fingerprints files that a COPY wrote, so that a changed source file
// invalidates the steps behind it.
func hashPaths(rootfs string, rel []string) string {
	sorted := append([]string{}, rel...)
	sort.Strings(sorted)
	h := sha256.New()
	for _, p := range sorted {
		full := filepath.Join(rootfs, p)
		filepath.WalkDir(full, func(sub string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			relPath, err := filepath.Rel(rootfs, sub)
			if err != nil {
				return nil
			}
			fmt.Fprintf(h, "%s\x00%s\x00", relPath, info.Mode().String())
			if info.Mode().IsRegular() {
				if sum, size, err := hashFile(sub); err == nil {
					fmt.Fprintf(h, "%s\x00%d\x00", sum, size)
				}
			}
			return nil
		})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// applyUpper merges an overlay upper directory into a plain tree the way a
// commit does: whiteouts delete, everything else replaces or adds. The build
// rootfs is never a mount, so the merged result has to be written out here.
func applyUpper(upper, rootfs string) error {
	if _, err := os.Stat(upper); err != nil {
		return nil
	}
	var dirs []string
	err := filepath.WalkDir(upper, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == upper {
			return nil
		}
		rel, err := filepath.Rel(upper, path)
		if err != nil {
			return err
		}
		base := d.Name()
		if strings.HasPrefix(base, ".wh.") {
			if base == ".wh..wh..opq" {
				// Opaque directory: everything from the lower layer is gone.
				entries, err := os.ReadDir(filepath.Join(rootfs, filepath.Dir(rel)))
				if err != nil && !os.IsNotExist(err) {
					return err
				}
				for _, e := range entries {
					os.RemoveAll(filepath.Join(rootfs, filepath.Dir(rel), e.Name()))
				}
				return nil
			}
			target := filepath.Join(rootfs, filepath.Dir(rel), strings.TrimPrefix(base, ".wh."))
			os.RemoveAll(target)
			return nil
		}
		target := filepath.Join(rootfs, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		// overlayfs may record a deletion either as ".wh.<name>" or as a
		// character device 0:0 under the original name (measured 05.12.2026:
		// "open .../upper/etc/alpine-release: no such device"). Both mean the
		// file is gone.
		if info.Mode()&os.ModeCharDevice != 0 {
			os.RemoveAll(target)
			return nil
		}
		switch {
		case d.IsDir():
			dirs = append(dirs, target)
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			os.RemoveAll(target)
			return os.Symlink(link, target)
		default:
			return copyFileMode(path, target, info.Mode().Perm())
		}
	})
	if err != nil {
		return err
	}
	// Directories last, deepest first: their timestamps and modes survive only
	// if nothing writes into them afterwards.
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		if info, err := os.Stat(d); err == nil {
			os.Chmod(d, info.Mode().Perm())
		}
	}
	return nil
}

// doCopy copies into a stage's rootfs: from the build context, or with
// --from=NAME from an earlier stage or from an image in the store. Globs and
// several sources follow docker: the destination must be a directory then.
func doCopy(args, ctxDir, rootfs string, stages map[string]*stage, ig *ignoreList) ([]string, error) {
	var written []string
	err := doCopyInto(args, ctxDir, rootfs, stages, ig, &written)
	return written, err
}

func doCopyInto(args, ctxDir, rootfs string, stages map[string]*stage, ig *ignoreList, written *[]string) error {
	fields := strings.Fields(args)
	var uid, gid = -1, -1
	from := ""
	for len(fields) > 0 && strings.HasPrefix(fields[0], "--") {
		flag := fields[0]
		fields = fields[1:]
		if v, ok := strings.CutPrefix(flag, "--chown="); ok {
			u, gs, ok := strings.Cut(v, ":")
			if !ok {
				return fmt.Errorf("--chown needs user:group")
			}
			n, err := strconv.Atoi(u)
			if err != nil {
				return fmt.Errorf("--chown %q: only numeric ids are supported", v)
			}
			m, err := strconv.Atoi(gs)
			if err != nil {
				return fmt.Errorf("--chown %q: only numeric ids are supported", v)
			}
			uid, gid = n, m
		}
		if v, ok := strings.CutPrefix(flag, "--from="); ok {
			from = v
		}
	}
	if len(fields) < 2 {
		return fmt.Errorf("needs a source and a destination")
	}
	srcs, dest := fields[:len(fields)-1], fields[len(fields)-1]

	// Where the sources come from: the context, an earlier stage, or an image.
	srcRoot := ctxDir
	srcLabel := "the build context"
	if from != "" {
		if st, ok := stages[from]; ok {
			srcRoot, srcLabel = st.rootfs, "stage "+from
		} else {
			baseDir, err := imageForBuild(from, os.Stderr)
			if err != nil {
				return fmt.Errorf("no stage named %q in this Dockerfile, and no image of that name: %w", from, err)
			}
			srcRoot, srcLabel = filepath.Join(baseDir, "rootfs"), "image "+from
		}
	}

	destPath, err := pathInside(rootfs, dest)
	if err != nil {
		return err
	}
	destIsDir := strings.HasSuffix(dest, "/")
	if info, err := os.Stat(destPath); err == nil && info.IsDir() {
		destIsDir = true
	}
	if len(srcs) > 1 && !destIsDir {
		return fmt.Errorf("several sources need a directory as destination")
	}
	for _, src := range srcs {
		// A source that ends in "/" means "the contents of this directory", the
		// same reading docker has: COPY /out/ /app/ puts the files in /app, not a
		// directory /app/out (measured 04.12.2026).
		contentsOnly := strings.HasSuffix(src, "/")
		matches, err := filepath.Glob(filepath.Join(srcRoot, strings.TrimSuffix(src, "/")))
		if err != nil {
			return err
		}
		if len(matches) == 0 {
			return fmt.Errorf("%s: no such file in %s", src, srcLabel)
		}
		kept := matches[:0]
		var dropped []string
		for _, m := range matches {
			rel, err := filepath.Rel(srcRoot, m)
			if err != nil {
				return err
			}
			if from == "" && ig.ignored(rel, isDirOf(m)) {
				dropped = append(dropped, rel)
				continue
			}
			kept = append(kept, m)
		}
		matches = kept
		if len(matches) == 0 {
			return fmt.Errorf("%s: excluded by .dockerignore", strings.Join(dropped, ", "))
		}
		for _, m := range matches {
			rel, err := filepath.Rel(srcRoot, m)
			if err != nil {
				return err
			}
			if strings.HasPrefix(rel, "..") {
				return fmt.Errorf("%s is outside %s", src, srcLabel)
			}
			target := destPath
			if destIsDir {
				target = filepath.Join(destPath, filepath.Base(m))
			}
			if info, err := os.Stat(m); err == nil && info.IsDir() {
				base := ""
				if from == "" {
					if rel, err := filepath.Rel(srcRoot, m); err == nil {
						base = rel
					}
				}
				if contentsOnly {
					entries, err := os.ReadDir(m)
					if err != nil {
						return err
					}
					for _, e := range entries {
						if base == "" && ig.ignored(e.Name(), e.IsDir()) {
							continue
						}
						if err := copyTreeFiltered(filepath.Join(m, e.Name()), filepath.Join(destPath, e.Name()), path.Join(base, e.Name()), ig); err != nil {
							return err
						}
						if rel, err := filepath.Rel(rootfs, filepath.Join(destPath, e.Name())); err == nil {
							*written = append(*written, rel)
						}
					}
					continue
				}
				if err := copyTreeFiltered(m, target, base, ig); err != nil {
					return err
				}
				if rel, err := filepath.Rel(rootfs, target); err == nil {
					*written = append(*written, rel)
				}
			} else if err := copyFileMode(m, target, 0o644); err != nil {
				return err
			}
			if rel, err := filepath.Rel(rootfs, target); err == nil {
				*written = append(*written, rel)
			}
			if uid >= 0 || gid >= 0 {
				chownTree(target, uid, gid)
			}
		}
	}
	return nil
}

func chownTree(path string, uid, gid int) {
	filepath.Walk(path, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		os.Lchown(p, uid, gid)
		return nil
	})
}

// parseEnvPairs reads "A=1 B=2" as docker does: every word is one assignment,
// and a word without "=" continues the previous value (that form is rare and
// refused here rather than guessed).
func parseEnvPairs(args string) (map[string]string, error) {
	out := map[string]string{}
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return out, fmt.Errorf("needs NAME=VALUE")
	}
	// The old form "ENV NAME value with spaces" sets one variable to the rest of
	// the line. docker still accepts it, and an agent writes it.
	if !strings.Contains(fields[0], "=") {
		if len(fields) < 2 {
			return out, fmt.Errorf("%s has no value", fields[0])
		}
		out[fields[0]] = strings.TrimSpace(strings.TrimPrefix(args, fields[0]))
		return out, nil
	}
	for _, f := range fields {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			return nil, fmt.Errorf("%s is not NAME=VALUE", f)
		}
		out[k] = strings.Trim(v, `"'`)
	}
	return out, nil
}

// parseCmdArg reads both forms docker allows: the JSON array and the shell
// form, which becomes /bin/sh -c.
func parseCmdArg(args string) ([]string, error) {
	s := strings.TrimSpace(args)
	if strings.HasPrefix(s, "[") {
		var out []string
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			return nil, fmt.Errorf("not a JSON array: %w", err)
		}
		return out, nil
	}
	if s == "" {
		return nil, fmt.Errorf("is empty")
	}
	return []string{"/bin/sh", "-c", s}, nil
}

// copyTree copies a directory tree, keeping modes and symlinks. The build's
// base image and a COPY of a directory both need it.
func copyTreeKeepLinks(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
				return err
			}
			return os.Chmod(target, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			os.RemoveAll(target)
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyFileMode(path, target, info.Mode().Perm())
		default:
			// Device nodes and sockets in an image are not copied: mknod needs a
			// capability the base image's /dev does not need to keep.
			return nil
		}
	})
}

// copyTreeFiltered copies a tree and skips what .dockerignore excludes. An
// excluded directory is pruned, so a rule covers its whole content without
// visiting every file.
// stageEnd returns the index just past the stage called name, so --target can
// build that stage and leave the rest of the Dockerfile out.
func stageEnd(ins []instruction, name string) (int, error) {
	for i, in := range ins {
		if in.name != "FROM" {
			continue
		}
		_, stageName := splitFrom(in.args)
		if !strings.EqualFold(stageName, name) {
			continue
		}
		for j := i + 1; j < len(ins); j++ {
			if ins[j].name == "FROM" {
				return j, nil
			}
		}
		return len(ins), nil
	}
	return 0, fmt.Errorf("--target %q: no stage of that name in the Dockerfile", name)
}

// doAdd is COPY plus two docker habits: a URL is fetched, and a local archive is
// unpacked into the destination.
func doAdd(args, ctxDir, rootfs string, stages map[string]*stage, ig *ignoreList, stdout *os.File) ([]string, error) {
	fields := strings.Fields(args)
	uid, gid := -1, -1
	for len(fields) > 0 && strings.HasPrefix(fields[0], "--") {
		flag := fields[0]
		fields = fields[1:]
		if v, ok := strings.CutPrefix(flag, "--chown="); ok {
			u, g, ok := strings.Cut(v, ":")
			if !ok {
				return nil, fmt.Errorf("--chown needs user:group")
			}
			n, err := strconv.Atoi(u)
			if err != nil {
				return nil, fmt.Errorf("--chown %q: only numeric ids are supported", v)
			}
			m, err := strconv.Atoi(g)
			if err != nil {
				return nil, fmt.Errorf("--chown %q: only numeric ids are supported", v)
			}
			uid, gid = n, m
		}
	}
	if len(fields) < 2 {
		return nil, fmt.Errorf("needs a source and a destination")
	}
	srcs, dest := fields[:len(fields)-1], fields[len(fields)-1]
	destPath, err := pathInside(rootfs, dest)
	if err != nil {
		return nil, err
	}
	// A destination that ends in "/" or already exists as a directory takes the
	// file inside it; otherwise the destination is the file itself. The first
	// version always made a directory, so "ADD url /netz/seite.txt" produced
	// /netz/seite.txt/seite.txt (measured 05.12.2026).
	destIsDir := strings.HasSuffix(dest, "/")
	if info, err := os.Stat(destPath); err == nil && info.IsDir() {
		destIsDir = true
	}
	var written []string
	for _, src := range srcs {
		var local []string
		if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
			tmp, err := fetchURL(src, stdout)
			if err != nil {
				return nil, err
			}
			// The download is a build temporary; the old code left every
			// build/add-* file behind.
			defer os.Remove(tmp)
			local = []string{tmp}
		} else {
			matches, err := filepath.Glob(filepath.Join(ctxDir, src))
			if err != nil {
				return nil, err
			}
			if len(matches) == 0 {
				return nil, fmt.Errorf("%s: no such file in the build context", src)
			}
			// ADD reads from the context like COPY: no ".." and no file the
			// .dockerignore excluded (the old code did neither).
			kept := make([]string, 0, len(matches))
			for _, m := range matches {
				rel, err := filepath.Rel(ctxDir, m)
				if err != nil {
					return nil, err
				}
				if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					return nil, fmt.Errorf("%s is outside the build context", src)
				}
				if ig != nil && ig.ignored(rel, isDirOf(m)) {
					continue
				}
				kept = append(kept, m)
			}
			if len(kept) == 0 {
				return nil, fmt.Errorf("%s: excluded by .dockerignore", src)
			}
			local = kept
		}
		for _, m := range local {
			if isArchive(m) {
				if err := os.MkdirAll(destPath, 0o755); err != nil {
					return nil, err
				}
				if err := extractArchive(m, destPath); err != nil {
					return nil, fmt.Errorf("%s: %w", filepath.Base(m), err)
				}
				if rel, err := filepath.Rel(rootfs, destPath); err == nil {
					written = append(written, rel)
				}
				if uid >= 0 || gid >= 0 {
					chownTree(destPath, uid, gid)
				}
				continue
			}
			target := destPath
			if destIsDir {
				target = filepath.Join(destPath, filepath.Base(m))
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return nil, err
			}
			if err := copyFileMode(m, target, 0o644); err != nil {
				return nil, err
			}
			if rel, err := filepath.Rel(rootfs, target); err == nil {
				written = append(written, rel)
			}
			if uid >= 0 || gid >= 0 {
				chownTree(target, uid, gid)
			}
		}
	}
	return written, nil
}

// fetchURL downloads into a temporary file, because ADD's source has to become a
// real path before it can be copied or unpacked.
func fetchURL(url string, stdout *os.File) (string, error) {
	fmt.Fprintf(stdout, "ADD %s\n", url)
	resp, err := http.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("%s: %s", url, resp.Status)
	}
	f, err := os.CreateTemp(filepath.Join(storeRoot(), "build"), "add-")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.Copy(f, resp.Body); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// isArchive looks at the first bytes, not at the extension: a tarball named .bin
// is still a tarball, and ADD in docker unpacks by content.
func isArchive(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		return true // gzip
	}
	if len(head) >= 262 && string(head[257:262]) == "ustar" {
		return true
	}
	if len(head) >= 4 && string(head[:4]) == "\xfd7zXZ" {
		return true
	}
	return false
}

func extractArchive(src, destDir string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = f
	head := make([]byte, 2)
	if n, _ := io.ReadFull(f, head); n == 2 && head[0] == 0x1f && head[1] == 0x8b {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		zr, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer zr.Close()
		r = zr
	} else if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return untarAll(r, destDir)
}

// isDirOf reports whether a matched path is a directory, so that directory-only
// rules ("build/") are applied with the right knowledge.
func isDirOf(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.IsDir()
}

func copyTreeFiltered(src, dst, base string, ig *ignoreList) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		ctxRel := rel
		if base != "" {
			ctxRel = path.Join(base, rel)
		}
		// The entry itself is checked even when it is the root of this copy: a
		// negated rule has to be able to drop a single file (measured: logs/a.log
		// survived COPY logs/ until this check ran for rel ".").
		if ig.ignored(ctxRel, d.IsDir()) {
			if d.IsDir() && rel != "." {
				return filepath.SkipDir
			}
			if rel == "." {
				return nil
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
				return err
			}
			return os.Chmod(target, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			os.RemoveAll(target)
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyFileMode(p, target, info.Mode().Perm())
		default:
			return nil
		}
	})
}

func copyFileMode(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	os.Remove(dst)
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}

func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%032x", os.Getpid())
	}
	return hex.EncodeToString(b)
}

// runRmi removes an image from the store. A build tool needs this: without it a
// second build of the same tag is refused and there is no way out.
func runRmi(args []string, stdout, stderr *os.File) int {
	if !onlyWords("rmi", args, stderr) {
		return 2
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "narwal rmi: name an image")
		return 2
	}
	for _, name := range args {
		dir := ""
		if r, err := parseRef(name); err == nil {
			d := imageDir(r.key())
			// A tag written by "narwal tag" is a directory of its own that only
			// points at the data: removing the tag must not remove the image.
			if fileExists(filepath.Join(d, "alias")) {
				if err := os.RemoveAll(d); err != nil {
					fmt.Fprintf(stderr, "narwal rmi: %v\n", err)
					return 1
				}
				fmt.Fprintln(stdout, name)
				continue
			}
			if fileExists(filepath.Join(d, "image.json")) {
				dir = d
			}
		}
		if dir == "" {
			// A bare id (or its first characters) is what "narwal images" prints.
			entries, _ := os.ReadDir(imagesDir())
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), name) || strings.HasPrefix(strings.TrimPrefix(e.Name(), "docker_io_library_"), name) {
					p := filepath.Join(imagesDir(), e.Name())
					if fileExists(filepath.Join(p, "alias")) {
						os.RemoveAll(p)
						continue
					}
					dir = p
					break
				}
			}
		}
		if dir == "" {
			fmt.Fprintf(stderr, "narwal rmi: no image %q\n", name)
			return 1
		}
		// A running or stopped box still points at this rootfs.
		if used, box := imageInUse(dir); used {
			fmt.Fprintf(stderr, "narwal rmi: image %q is used by box %q; remove the box first\n", name, box)
			return 1
		}
		// Tags that point at this image would be left dangling.
		removeAliasesOf(dir)
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(stderr, "narwal rmi: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, name)
	}
	return 0
}

// removeAliasesOf deletes the tag directories that point at dir, so that no
// "narwal images" entry keeps naming an image that is gone.
func removeAliasesOf(dir string) {
	entries, err := os.ReadDir(imagesDir())
	if err != nil {
		return
	}
	base := filepath.Base(dir)
	for _, e := range entries {
		p := filepath.Join(imagesDir(), e.Name())
		if p == dir {
			continue
		}
		b, err := os.ReadFile(filepath.Join(p, "alias"))
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(b)) == base {
			os.RemoveAll(p)
		}
	}
}

// imageInUse reports whether any box in the store was started from this image.
func imageInUse(dir string) (bool, string) {
	entries, err := os.ReadDir(boxesDir())
	if err != nil {
		return false, ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		spec, ok := readSpecOf(filepath.Join(boxesDir(), e.Name()))
		if !ok {
			continue
		}
		if spec.Rootfs == filepath.Join(dir, "rootfs") {
			return true, e.Name()
		}
	}
	return false, ""
}

// parseDockerfileFile opens a Dockerfile by path and parses it. build and compose
// both read one, and the open/close/parse order should be written once.
func parseDockerfileFile(path string) ([]instruction, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseDockerfile(f)
}
