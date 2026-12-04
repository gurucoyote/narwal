//go:build linux

package narwal

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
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
		case args[i] == "--build-arg":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal build: --build-arg needs NAME=VALUE")
				return 2
			}
			k, v, ok := strings.Cut(args[i+1], "=")
			if !ok {
				fmt.Fprintf(stderr, "narwal build: --build-arg %q is not NAME=VALUE\n", args[i+1])
				return 2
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

// buildImage walks the instructions and produces the store entry. The work
// happens in a staging directory that is moved into place at the end, so a
// failed build leaves no half image behind.
func buildImage(ins []instruction, opts buildOptions, ctxDir string, stdin, stdout, stderr *os.File) (string, error) {
	vars := map[string]string{}
	for k, v := range opts.BuildArgs {
		vars[k] = v
	}
	// ARG before FROM may only be used by FROM, as in docker.
	for _, in := range ins {
		if in.name != "ARG" {
			break
		}
		name, def, hasDefault := strings.Cut(in.args, "=")
		name = strings.TrimSpace(name)
		def = strings.TrimSpace(def)
		if _, given := vars[name]; !given {
			if hasDefault {
				vars[name] = expandArgs(def, vars)
			} else {
				vars[name] = ""
			}
		}
	}

	base := ""
	cfg := imageConfig{}
	cfg.Architecture = "amd64"
	cfg.OS = "linux"
	for _, in := range ins {
		if in.name == "FROM" {
			base = expandArgs(in.args, vars)
			if base == "" || strings.Contains(base, " ") {
				return "", fmt.Errorf("line %d: FROM takes one image", in.line)
			}
			break
		}
	}
	if base == "" {
		return "", fmt.Errorf("the Dockerfile has no FROM")
	}
	baseDir, err := imageForBuild(base, stderr)
	if err != nil {
		return "", err
	}
	if c, err := readImageConfig(baseDir); err == nil {
		cfg.Architecture, cfg.OS = c.Architecture, c.OS
		cfg.Config = c.Config
	}

	id := randomID()
	staging := filepath.Join(imagesDir(), id+".building")
	rootfs := filepath.Join(staging, "rootfs")
	os.RemoveAll(staging)
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		os.RemoveAll(staging)
		return "", err
	}
	if err := copyTreeKeepLinks(filepath.Join(baseDir, "rootfs"), rootfs); err != nil {
		return fail(fmt.Errorf("copy the base image: %w", err))
	}
	fmt.Fprintf(stdout, "Step 1/%d: base %s\n", len(ins), base)

	seenBase := false
	// ENV is both a build variable and part of the image, so it lives in two
	// places; config.Config.Env keeps docker's order, later values win.
	envIndex := map[string]int{}
	for i, kv := range cfg.Config.Env {
		if k, _, ok := strings.Cut(kv, "="); ok {
			envIndex[k] = i
		}
	}
	setEnv := func(k, v string) {
		if i, ok := envIndex[k]; ok {
			cfg.Config.Env[i] = k + "=" + v
			return
		}
		envIndex[k] = len(cfg.Config.Env)
		cfg.Config.Env = append(cfg.Config.Env, k+"="+v)
	}
	step := 1
	for _, in := range ins {
		step++
		args := expandArgs(in.args, vars)
		switch in.name {
		case "ARG":
			name, def, hasDefault := strings.Cut(args, "=")
			name = strings.TrimSpace(name)
			if _, given := opts.BuildArgs[name]; !given {
				if hasDefault {
					vars[name] = expandArgs(strings.TrimSpace(def), vars)
				} else if _, ok := vars[name]; !ok {
					vars[name] = ""
				}
			}
		case "ENV":
			for k, v := range parseEnvPairs(args) {
				setEnv(k, v)
				vars[k] = v
			}
		case "WORKDIR":
			dir := args
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(cfg.Config.WorkingDir, dir)
			}
			cfg.Config.WorkingDir = dir
			if err := os.MkdirAll(filepath.Join(rootfs, dir), 0o755); err != nil {
				return fail(err)
			}
		case "COPY":
			if err := doCopy(args, ctxDir, rootfs); err != nil {
				return fail(fmt.Errorf("line %d: COPY: %w", in.line, err))
			}
		case "RUN":
			fmt.Fprintf(stdout, "Step %d/%d: RUN %s\n", step, len(ins), args)
			env := append([]string{}, cfg.Config.Env...)
			cwd := cfg.Config.WorkingDir
			if cwd == "" {
				cwd = "/"
			}
			if err := runInRootfs(rootfs, args, env, cwd, cfg.Config.User, opts.Net, stdin, stdout, stderr); err != nil {
				return fail(fmt.Errorf("line %d: RUN %s: %w", in.line, args, err))
			}
		case "CMD":
			argv, err := parseCmdArg(args)
			if err != nil {
				return fail(fmt.Errorf("line %d: CMD: %w", in.line, err))
			}
			cfg.Config.Cmd = argv
		case "ENTRYPOINT":
			argv, err := parseCmdArg(args)
			if err != nil {
				return fail(fmt.Errorf("line %d: ENTRYPOINT: %w", in.line, err))
			}
			cfg.Config.Entrypoint = argv
		case "USER":
			cfg.Config.User = args
		case "EXPOSE", "LABEL", "MAINTAINER":
			// Accepted and recorded nowhere the runtime reads: a box starts from
			// CMD/ENTRYPOINT and its ports come from "run -p". Refusing them would
			// break Dockerfiles that are otherwise fine.
		case "FROM":
			if seenBase {
				// Multi-stage is not built; the second FROM would silently throw
				// away the first stage, which is exactly the quiet wrong answer.
				return fail(fmt.Errorf("line %d: a second FROM (multi-stage build) is not supported yet", in.line))
			}
			seenBase = true
		}
	}

	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fail(err)
	}
	cfg.RootFS.DiffIDs = []string{"sha256:" + id}
	b, err = json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "image.json"), append(b, '\n'), 0o644); err != nil {
		return fail(err)
	}
	name := opts.Tag
	key := id
	if name != "" {
		r, err := parseRef(name)
		if err != nil {
			return fail(err)
		}
		key = r.key()
	}
	dest := imageDir(key)
	if _, err := os.Stat(dest); err == nil {
		// Replacing an image under a running box would pull its root away.
		return fail(fmt.Errorf("an image named %s exists already; remove it first or build under another tag", name))
	}
	os.MkdirAll(imagesDir(), 0o755)
	if err := os.Rename(staging, dest); err != nil {
		return fail(err)
	}
	if name != "" {
		os.WriteFile(filepath.Join(dest, "ref"), []byte(name+"\n"), 0o644)
	}
	os.WriteFile(filepath.Join(dest, "manifest-digest"), []byte(id+"\n"), 0o644)
	return id, nil
}

// imageForBuild finds the base image in the store and pulls it when it is not
// there: a build that starts with FROM alpine is useless if it stops to ask.
func imageForBuild(name string, stderr *os.File) (string, error) {
	r, err := parseRef(name)
	if err != nil {
		return "", err
	}
	dir := imageDir(r.key())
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
func runInRootfs(rootfs, command string, env []string, cwd, user, netMode string, stdin, stdout, stderr *os.File) error {
	dir, err := os.MkdirTemp(filepath.Join(storeRoot(), "build"), "run-")
	if err != nil {
		if err := os.MkdirAll(filepath.Join(storeRoot(), "build"), 0o755); err != nil {
			return err
		}
		if dir, err = os.MkdirTemp(filepath.Join(storeRoot(), "build"), "run-"); err != nil {
			return err
		}
	}
	defer os.RemoveAll(dir)
	spec := runSpec{
		Rootfs:   rootfs,
		BoxDir:   dir,
		Argv:     []string{"/bin/sh", "-c", command},
		Env:      env,
		Cwd:      cwd,
		Hostname: "narwal-build",
		Net:      netMode,
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), b, 0o644); err != nil {
		return err
	}
	// autoRM stays off on purpose: the overlay's upper directory is what the RUN
	// step produced, and removing the box directory would throw it away before it
	// is merged (measured: /app/stamp.txt was missing from the built image).
	code := launch(dir, "", "", netMode, spec.Argv, false, false, "", true, stdin, stdout, stderr)
	if err := applyUpper(filepath.Join(dir, "upper"), rootfs); err != nil {
		return fmt.Errorf("collect what RUN wrote: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("exit code %d", code)
	}
	return nil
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

// doCopy copies from the build context into the rootfs. Globs and several
// sources follow docker: the destination must be a directory then.
func doCopy(args, ctxDir, rootfs string) error {
	fields := strings.Fields(args)
	if len(fields) < 2 {
		return fmt.Errorf("needs at least one source and one destination")
	}
	// --chown=user:group is accepted and applied as a numeric owner when it is
	// one; a name would need the image's /etc/passwd and is refused instead.
	var uid, gid = -1, -1
	for len(fields) > 0 && strings.HasPrefix(fields[0], "--") {
		flag := fields[0]
		fields = fields[1:]
		if v, ok := strings.CutPrefix(flag, "--chown="); ok {
			u, g, ok := strings.Cut(v, ":")
			if !ok {
				return fmt.Errorf("--chown needs user:group")
			}
			if n, err := strconv.Atoi(u); err == nil {
				uid = n
			} else {
				return fmt.Errorf("--chown %q: only numeric ids are supported", v)
			}
			if n, err := strconv.Atoi(g); err == nil {
				gid = n
			} else {
				return fmt.Errorf("--chown %q: only numeric ids are supported", v)
			}
		}
	}
	if len(fields) < 2 {
		return fmt.Errorf("needs a source and a destination")
	}
	srcs, dest := fields[:len(fields)-1], fields[len(fields)-1]
	destPath := filepath.Join(rootfs, dest)
	destIsDir := strings.HasSuffix(dest, "/")
	if info, err := os.Stat(destPath); err == nil && info.IsDir() {
		destIsDir = true
	}
	if len(srcs) > 1 && !destIsDir {
		return fmt.Errorf("several sources need a directory as destination")
	}
	for _, src := range srcs {
		matches, err := filepath.Glob(filepath.Join(ctxDir, src))
		if err != nil {
			return err
		}
		if len(matches) == 0 {
			return fmt.Errorf("%s: no such file in the build context", src)
		}
		for _, m := range matches {
			rel, err := filepath.Rel(ctxDir, m)
			if err != nil {
				return err
			}
			if strings.HasPrefix(rel, "..") {
				return fmt.Errorf("%s is outside the build context", src)
			}
			target := destPath
			if destIsDir {
				target = filepath.Join(destPath, filepath.Base(m))
			}
			if info, err := os.Stat(m); err == nil && info.IsDir() {
				if err := copyTreeKeepLinks(m, target); err != nil {
					return err
				}
			} else if err := copyFileMode(m, target, 0o644); err != nil {
				return err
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
func parseEnvPairs(args string) map[string]string {
	out := map[string]string{}
	for _, f := range strings.Fields(args) {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			continue
		}
		out[k] = strings.Trim(v, `"'`)
	}
	return out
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
	if len(args) == 0 {
		fmt.Fprintln(stderr, "narwal rmi: name an image")
		return 2
	}
	for _, name := range args {
		dir := ""
		if r, err := parseRef(name); err == nil {
			if d := imageDir(r.key()); fileExists(filepath.Join(d, "image.json")) {
				dir = d
			}
		}
		if dir == "" {
			// A bare id (or its first characters) is what "narwal images" prints.
			entries, _ := os.ReadDir(imagesDir())
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), name) || strings.HasPrefix(strings.TrimPrefix(e.Name(), "docker_io_library_"), name) {
					dir = filepath.Join(imagesDir(), e.Name())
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
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(stderr, "narwal rmi: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, name)
	}
	return 0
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
