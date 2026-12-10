//go:build linux

package narwal

import (
	"bufio"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"
)

// exec and attach: the two endpoints that hand a connection over instead of
// answering it. Both end in code that already exists - execInBox (the same one
// "narwal exec" uses) and the box's log file - so a tool that runs a command
// gets the box's own answer, not a second implementation's guess.

// apiExecSession is one docker exec: created, started once, then asked for its
// exit code. It lives as long as the server, like docker's.
type apiExecSession struct {
	ID      string
	Box     string
	Argv    []string
	Env     []string
	User    string
	Workdir string
	Stdin   bool
	// Tty asks for a terminal on the command. The API has none of its own, so
	// the size comes from ConsoleSize in the start body and a client that wants
	// to resize opens a new exec (docker's clients do the same with Tty).
	Tty bool

	mu       sync.Mutex
	running  bool
	exitCode int
	done     bool
}

func (e *apiExecSession) finish(code int) {
	e.mu.Lock()
	e.running, e.done, e.exitCode = false, true, code
	e.mu.Unlock()
}

// apiFrameWriter turns whatever it is given into docker's stream frames.
type apiFrameWriter struct {
	w io.Writer
}

func (f apiFrameWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := apiWriteFrameErr(f.w, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

type apiExecBody struct {
	Cmd          []string `json:"Cmd"`
	Env          []string `json:"Env"`
	User         string   `json:"User"`
	WorkingDir   string   `json:"WorkingDir"`
	AttachStdin  bool     `json:"AttachStdin"`
	AttachStdout bool     `json:"AttachStdout"`
	AttachStderr bool     `json:"AttachStderr"`
	Tty          bool     `json:"Tty"`
	Detach       bool     `json:"Detach"`
}

// serveExecCreate records what the tool wants to run; nothing runs yet.
func (s *apiServer) serveExecCreate(w http.ResponseWriter, r *http.Request, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	var body apiExecBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, http.StatusBadRequest, fmt.Sprintf("the exec body is not readable: %v", err))
		return
	}
	if len(body.Cmd) == 0 {
		apiError(w, http.StatusBadRequest, "the exec request names no Cmd")
		return
	}
	st, err := readBoxState(dir)
	if err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if boxPhase(dir, st) != "running" {
		apiError(w, http.StatusConflict, fmt.Sprintf("Container %s is not running", filepath.Base(dir)))
		return
	}
	sess := &apiExecSession{
		ID: newID(), Box: filepath.Base(dir), Argv: body.Cmd,
		Env: body.Env, User: body.User, Workdir: body.WorkingDir, Stdin: body.AttachStdin,
		Tty: body.Tty,
	}
	s.mu.Lock()
	if s.execs == nil {
		s.execs = map[string]*apiExecSession{}
	}
	s.execs[sess.ID] = sess
	s.mu.Unlock()
	apiJSONStatus(w, http.StatusCreated, map[string]string{"Id": sess.ID})
}

// serveExecStart runs the command. Attached, it hands the connection over and
// streams the output in frames; detached, it answers at once.
func (s *apiServer) serveExecStart(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	sess := s.execs[id]
	s.mu.Unlock()
	if sess == nil {
		apiError(w, http.StatusNotFound, fmt.Sprintf("No such exec instance: %s", id))
		return
	}
	var body struct {
		Detach bool `json:"Detach"`
		Tty    bool `json:"Tty"`
		// ConsoleSize is [rows, columns]; docker's clients send it with Tty.
		ConsoleSize [2]uint16 `json:"ConsoleSize"`
	}
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&body)
	}
	if body.Tty && !sess.Tty {
		apiError(w, http.StatusBadRequest, "this exec was created without a Tty, so starting it with Tty would change its stream halfway. Create it with Tty")
		return
	}
	sess.mu.Lock()
	already := sess.done || sess.running
	sess.running = true
	sess.mu.Unlock()
	if already {
		apiError(w, http.StatusConflict, "exec instance has already been started")
		return
	}

	if body.Detach {
		go func() {
			code, _ := execInBox(sess.Box, sess.Argv, sess.Env, sess.User, sess.Workdir, nil, io.Discard, io.Discard, execTTY{On: sess.Tty})
			sess.finish(code)
		}()
		w.WriteHeader(http.StatusOK)
		return
	}

	conn, brw, err := apiHijack(w)
	if err != nil {
		sess.finish(1)
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer conn.Close()
	var stdin io.Reader
	if sess.Stdin {
		stdin = brw
	}
	// With a terminal there is no multiplexing: docker's tty stream is the raw
	// bytes both ways, and a frame header would land in the client's terminal.
	var out io.Writer = apiFrameWriter{conn}
	if sess.Tty {
		out = conn
	}
	code, err := execInBox(sess.Box, sess.Argv, sess.Env, sess.User, sess.Workdir,
		stdin, out, out, execTTY{On: sess.Tty, Rows: body.ConsoleSize[0], Cols: body.ConsoleSize[1]})
	if err != nil {
		// The connection is already handed over; the message goes into the
		// stream as docker does it, after the frames.
		fmt.Fprintf(apiFrameWriter{conn}, "narwal: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	sess.finish(code)
}

// serveExecInspect answers the exit code, which is what a tool polls.
func (s *apiServer) serveExecInspect(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	sess := s.execs[id]
	s.mu.Unlock()
	if sess == nil {
		apiError(w, http.StatusNotFound, fmt.Sprintf("No such exec instance: %s", id))
		return
	}
	sess.mu.Lock()
	running, code := sess.running && !sess.done, sess.exitCode
	sess.mu.Unlock()
	entrypoint, args := "", []string{}
	if len(sess.Argv) > 0 {
		entrypoint, args = sess.Argv[0], sess.Argv[1:]
	}
	apiJSON(w, map[string]any{
		"ID": id, "Running": running, "ExitCode": code, "ContainerID": sess.Box,
		"ProcessConfig": map[string]any{
			"entrypoint": entrypoint, "arguments": args, "tty": sess.Tty,
			"user": sess.User, "privileged": false,
		},
		"OpenStdin": sess.Stdin, "OpenStderr": true, "OpenStdout": true,
		// docker only sets this once the process ended without a code; narwal
		// always has one.
		"CanRemove": false, "DetachKeys": "", "Pid": 0,
	})
}

// serveAttach hands the connection over and streams the box's log in frames,
// from the beginning, until the box ends. stdin is refused: a box that runs in
// the background has no pipe to feed, and pretending otherwise would swallow a
// tool's input silently.
func (s *apiServer) serveAttach(w http.ResponseWriter, r *http.Request, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	st, err := readBoxState(dir)
	if err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if truthy(r.URL.Query().Get("stream")) && truthy(r.URL.Query().Get("stdin")) {
		apiError(w, http.StatusBadRequest, "a narwal box has no stdin to attach: it runs with /dev/null. Attach without stdin, or use exec for a command that reads input")
		return
	}
	conn, _, err := apiHijack(w)
	if err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer conn.Close()
	// docker's attach answers the upgrade at once and only then waits for a box
	// that is still just created: the CLI attaches *before* it starts the box
	// (run.go: attachContainer sits above ContainerStart), so a handler that
	// waited first and hijacked later would deadlock the two (measured
	// 08.12.2026: "docker run" hung, the box stayed created).
	for boxPhase(dir, st) == "created" {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
		if st, err = readBoxState(dir); err != nil {
			return
		}
	}
	defer conn.Close()
	f, err := os.Open(filepath.Join(dir, "log"))
	if err != nil && !os.IsNotExist(err) {
		return
	}
	if f != nil {
		defer f.Close()
	}
	buf := make([]byte, 32*1024)
	for {
		if f != nil {
			n, err := f.Read(buf)
			if n > 0 {
				if apiWriteFrameErr(conn, buf[:n]) != nil {
					return
				}
			}
			if err != nil && err != io.EOF {
				return
			}
		}
		if _, done := readExitCode(dir); done {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// apiMaybeGunzip unwraps a gzipped archive body; a plain tar is handed back
// unchanged, and the two magic bytes are enough to tell them apart.
func apiMaybeGunzip(r io.Reader) (io.Reader, error) {
	br := bufio.NewReader(r)
	magic, err := br.Peek(2)
	if err != nil {
		if err == io.EOF {
			return br, nil
		}
		return nil, err
	}
	if magic[0] == 0x1f && magic[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, err
		}
		return zr, nil
	}
	return br, nil
}

// serveArchive answers docker's copy-out (GET) and copy-in (PUT): a tar stream
// in and out of the box's filesystem. It reuses the same path resolution as
// "narwal cp", so a path can never leave the box.
func (s *apiServer) serveArchive(w http.ResponseWriter, r *http.Request, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	name := filepath.Base(dir)
	inside := r.URL.Query().Get("path")
	if inside == "" {
		inside = "/"
	}
	switch r.Method {
	case http.MethodGet:
		root, _, err := resolveSide(name, inside, false)
		if err != nil {
			apiError(w, http.StatusNotFound, err.Error())
			return
		}
		full, err := pathIn(root, inside)
		if err != nil {
			apiError(w, http.StatusBadRequest, err.Error())
			return
		}
		info, err := os.Stat(full)
		if err != nil {
			apiError(w, http.StatusNotFound, fmt.Sprintf("Could not find the file %s in container %s", inside, name))
			return
		}
		stat, _ := json.Marshal(map[string]any{
			"name":       path.Base(inside),
			"size":       info.Size(),
			"mode":       int(info.Mode().Perm()),
			"mtime":      info.ModTime().Format(time.RFC3339Nano),
			"linkTarget": "",
		})
		w.Header().Set("Content-Type", "application/x-tar")
		w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString(stat))
		w.WriteHeader(http.StatusOK)
		if err := tarOut(full, w); err != nil {
			// The header is out; nothing left but to end the stream.
			return
		}
	case http.MethodPut:
		// Writing goes into the box's writable layer, the same place "narwal
		// cp NAME:/path" writes to.
		root, _, err := resolveSide(name, inside, true)
		if err != nil {
			apiError(w, http.StatusNotFound, err.Error())
			return
		}
		full, err := pathIn(root, inside)
		if err != nil {
			apiError(w, http.StatusBadRequest, err.Error())
			return
		}
		// docker accepts a gzipped tar here, and a tool that builds its
		// archive with a gzip writer (testcontainers does) sends one: without
		// this the tar reader sees a gzip header and answers "unexpected EOF"
		// (measured 08.12.2026).
		body, err := apiMaybeGunzip(r.Body)
		if err != nil {
			apiError(w, http.StatusBadRequest, fmt.Sprintf("archive %s: %v", inside, err))
			return
		}
		if err := tarIn(body, full); err != nil {
			fmt.Fprintf(s.logFile(), "narwal api: archive %s (len %d, %v): %v\n", full, r.ContentLength, r.TransferEncoding, err)
			apiError(w, http.StatusInternalServerError, fmt.Sprintf("archive %s: %v", inside, err))
			return
		}
		w.WriteHeader(http.StatusOK)
	default:
		apiError(w, http.StatusMethodNotAllowed, "archive is GET or PUT")
	}
}
