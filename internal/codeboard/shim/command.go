package shim

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// KindCommand is a command preamble (docs/design/everyday.md, D13): one
// of hags' commands, run by the daemon in the preamble's Dir with its Env,
// its output streamed back as Frames.
const KindCommand = "command"

// MaxStdin bounds what a command preamble carries of the shim's stdin.
const MaxStdin = 512 << 10

// Frame is one line of a command's output after the daemon's reply: some
// stdout, some stderr, or, last, the exit code.
type Frame struct {
	Out  string `json:"o,omitempty"`
	Err  string `json:"e,omitempty"`
	Exit *int   `json:"exit,omitempty"`
}

// FrameWriter writes one stream of a command's output as frames.
type FrameWriter struct {
	W      func(Frame) error
	Stderr bool
}

func (f FrameWriter) Write(b []byte) (int, error) {
	for at := 0; at < len(b); {
		n := min(len(b)-at, 64<<10)
		fr := Frame{Out: string(b[at : at+n])}
		if f.Stderr {
			fr = Frame{Err: fr.Out}
		}
		if err := f.W(fr); err != nil {
			return at, err
		}
		at += n
	}
	return len(b), nil
}

// DaemonPathsFor is DefaultDaemonPaths for another program's daemon:
// name ("hags") in place of "codeboard".
func DaemonPathsFor(name string) (DaemonPaths, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return DaemonPaths{}, err
	}
	conf, err := os.UserConfigDir()
	if err != nil {
		return DaemonPaths{}, err
	}
	dir := ""
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" && filepath.IsAbs(rt) {
		dir = filepath.Join(rt, name)
	} else if runtime.GOOS == "darwin" {
		dir = filepath.Join(cache, name, "run")
	}
	if dir == "" || len(filepath.Join(dir, "daemon.sock")) > maxSocketPath {
		dir = filepath.Join(os.TempDir(), name+"-"+strconv.Itoa(os.Getuid()))
	}
	return DaemonPathsIn(dir, filepath.Join(cache, name, "daemon.log"), filepath.Join(conf, name, "client.json")), nil
}

// Command has the daemon run args in c.Dir, starting it when needed, and
// copies its output to stdout and stderr. It returns the command's exit
// code, or a *FallbackError when the command should run in process.
func Command(c Config, args []string, stdin []byte, stderr io.Writer) (int, error) {
	if len(stdin) > MaxStdin {
		return 0, fmt.Errorf("stdin is over %d KiB", MaxStdin>>10)
	}
	conn, err := Dial(c, true)
	if err != nil {
		return 0, &FallbackError{Reason: err.Error()}
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReaderSize(conn, 128<<10)
	reply, err := exchange(conn, br, Preamble{Protocol: Protocol, Kind: KindCommand, Build: c.Build, Dir: c.Dir, Env: c.Env, Args: args, Stdin: stdin})
	if err != nil {
		return 0, &FallbackError{Reason: err.Error()}
	}
	if !reply.OK {
		switch reply.Code {
		case ReplyProtocol, ReplyUpgrade, ReplyDraining, ReplyInvalid:
			return 0, &FallbackError{Reason: reply.Code + ": " + reply.Error}
		}
		return 0, errors.New(reply.Error)
	}
	_ = conn.SetDeadline(time.Time{})
	for {
		var f Frame
		if err := ReadLine(br, &f); err != nil {
			return 1, fmt.Errorf("the daemon stopped answering: %w", err)
		}
		switch {
		case f.Exit != nil:
			return *f.Exit, nil
		case f.Err != "":
			_, _ = io.WriteString(stderr, f.Err)
		default:
			_, _ = io.WriteString(c.Stdout, f.Out)
		}
	}
}

// CommandReadsStdin reports whether a hags command line reads stdin: a
// flag's value of "-", or 'auth login' (a token piped in). At a terminal,
// 'auth login' reads none: it signs in in a browser instead.
func CommandReadsStdin(args []string, stdin io.Reader) bool {
	if len(args) >= 2 && args[0] == "auth" && args[1] == "login" {
		if f, ok := stdin.(*os.File); ok {
			if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
				return false
			}
		}
		return true
	}
	for _, a := range args {
		if a == "-" || strings.HasSuffix(a, "=-") {
			return true
		}
	}
	return false
}
