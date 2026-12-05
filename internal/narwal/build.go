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

// stage is one FROM block of a Dockerfile: its own rootfs, its own image
// configuration, and a name when the Dockerfile gives it one (FROM ... AS build).
type stage struct {
	name   string
	rootfs string // the directory being built
	cfg    imageConfig
	dir    string // the staging directory; rootfs lives inside it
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
			for k, v := range parseEnvPairs(args) {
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
			if err := os.MkdirAll(filepath.Join(cur.rootfs, dir), 0o755); err != nil {
				cleanup()
				return "", err
			}
		case "COPY":
			if err := doCopy(args, ctxDir, cur.rootfs, stages, ig); err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: COPY: %w", in.line, err)
			}
		case "RUN":
			fmt.Fprintf(stdout, "Step %d/%d: RUN %s\n", step, total, args)
			env := append([]string{}, cfg.Config.Env...)
			cwd := cfg.Config.WorkingDir
			if cwd == "" {
				cwd = "/"
			}
			if err := runInRootfs(cur.rootfs, args, env, cwd, cfg.Config.User, opts.Net, stdin, stdout, stderr); err != nil {
				cleanup()
				return "", fmt.Errorf("line %d: RUN %s: %w", in.line, args, err)
			}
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
		case "EXPOSE", "LABEL", "MAINTAINER":
			// Accepted and recorded nowhere the runtime reads: a box starts from
			// CMD/ENTRYPOINT and its ports come from "run -p". Refusing them would
			// break Dockerfiles that are otherwise fine.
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
		cleanup()
		return "", fmt.Errorf("an image named %s exists already; remove it with narwal rmi or build under another tag", name)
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

// doCopy copies into a stage's rootfs: from the build context, or with
// --from=NAME from an earlier stage or from an image in the store. Globs and
// several sources follow docker: the destination must be a directory then.
func doCopy(args, ctxDir, rootfs string, stages map[string]*stage, ig *ignoreList) error {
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

	destPath := filepath.Join(rootfs, dest)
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
					}
					continue
				}
				if err := copyTreeFiltered(m, target, base, ig); err != nil {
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

// copyTreeFiltered copies a tree and skips what .dockerignore excludes. An
// excluded directory is pruned, so a rule covers its whole content without
// visiting every file.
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
