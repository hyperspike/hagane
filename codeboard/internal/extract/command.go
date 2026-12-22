package extract

import (
	"path"
	"regexp"
	"strings"
)

// Command kinds CommandTargets recognises.
const (
	CommandScript     = "script"     // ./scripts/x.sh, sh scripts/x.sh, python3 tools/y.py
	CommandPackage    = "package"    // go build ./cmd/x (a directory)
	CommandDockerfile = "dockerfile" // docker build -f deploy/Dockerfile .
)

// CommandTarget is a repository path a shell command runs or builds, as
// written: relative to the directory the command runs in. For a
// Dockerfile, Context is the build context directory, when the command
// names a literal one.
type CommandTarget struct {
	Kind, Path string
	Context    string
	// Images are the tags a Dockerfile is built with (-t, --tag).
	Images []string
}

var (
	interpreters = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "python": true,
		"python3": true, "node": true, "ruby": true, "perl": true, "deno": true, "bun": true}
	goBuilds     = map[string]bool{"build": true, "run": true, "install": true, "test": true, "generate": true, "vet": true}
	commandSplit = regexp.MustCompile(`&&|\|\||[;|]`)
	envAssign    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	scriptExt    = regexp.MustCompile(`\.(sh|bash|py|js|mjs|ts|rb|pl)$`)
)

// dockerValueFlags are docker build options that take a value.
var dockerValueFlags = map[string]bool{"-f": true, "--file": true, "-t": true, "--tag": true, "--build-arg": true,
	"--target": true, "--platform": true, "--label": true, "--secret": true, "--ssh": true, "--cache-from": true,
	"--cache-to": true, "-o": true, "--output": true, "--progress": true, "--network": true, "--add-host": true,
	"--iidfile": true, "--metadata-file": true, "--builder": true, "--build-context": true, "--annotation": true,
	"--attest": true, "--allow": true, "--shm-size": true, "--ulimit": true, "--cgroup-parent": true, "-m": true,
	"--memory": true}

// dockerBuild reads `[buildx|image] build [options] CONTEXT`: the -f file
// and the context, as written.
func dockerBuild(args []string) (file, ctx string, tags []string) {
	if len(args) > 0 && (args[0] == "buildx" || args[0] == "image") {
		args = args[1:]
	}
	if len(args) == 0 || args[0] != "build" {
		return "", "", nil
	}
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-f" || a == "--file":
			if i+1 < len(args) {
				file = args[i+1]
			}
			i++
		case strings.HasPrefix(a, "--file="):
			file = strings.TrimPrefix(a, "--file=")
		case a == "-t" || a == "--tag":
			if i+1 < len(args) {
				tags = append(tags, strings.Trim(args[i+1], `"'`))
			}
			i++
		case strings.HasPrefix(a, "--tag="):
			tags = append(tags, strings.Trim(strings.TrimPrefix(a, "--tag="), `"'`))
		case strings.HasPrefix(a, "-f") && len(a) > 2 && !strings.HasPrefix(a, "--"):
			file = a[2:]
		case dockerValueFlags[a]:
			i++
		case strings.HasPrefix(a, "-"):
		case ctx == "":
			ctx = strings.Trim(a, `"'`)
		}
	}
	return file, ctx, tags
}

// literal reports a word without variables, globs or URLs.
func literal(w string) bool {
	return w != "" && w != "-" && !strings.ContainsAny(w, "$*?[`{") && !strings.Contains(w, "://")
}

// CommandTargets recognises what a shell command line runs in the
// repository: scripts, run directly or through an interpreter, Go packages
// built, run or tested, and Dockerfiles built. Words with variables or
// globs are not paths. Recipes, RUN lines and run blocks share it.
func CommandTargets(line string) []CommandTarget {
	var out []CommandTarget
	for _, cmd := range commandSplit.Split(line, -1) {
		f := strings.Fields(cmd)
		for len(f) > 0 && (envAssign.MatchString(f[0]) || f[0] == "exec" || f[0] == "time" || f[0] == "sudo" ||
			f[0] == "command" || f[0] == "env") {
			f = f[1:]
		}
		if len(f) == 0 {
			continue
		}
		add := func(kind, p string) {
			p = strings.Trim(p, `"'`)
			if p == "" || strings.ContainsAny(p, "$*?[`{") || path.IsAbs(p) {
				return
			}
			out = append(out, CommandTarget{Kind: kind, Path: path.Clean(p)})
		}
		switch {
		case interpreters[f[0]]:
			for _, a := range f[1:] {
				if a == "-c" || a == "-m" {
					break
				}
				if !strings.HasPrefix(a, "-") {
					if strings.Contains(a, "/") || scriptExt.MatchString(a) {
						add(CommandScript, a)
					}
					break
				}
			}
		case f[0] == "go" && len(f) > 1 && goBuilds[f[1]]:
			for _, a := range f[2:] {
				if strings.HasPrefix(a, "./") && a != "./..." {
					add(CommandPackage, strings.TrimSuffix(a, "/..."))
				}
			}
		case (f[0] == "docker" || f[0] == "podman") && len(f) > 1 && (f[1] == "build" || f[1] == "buildx" || f[1] == "image"):
			file, ctx, tags := dockerBuild(f[1:])
			if ctx != "" && !literal(ctx) {
				ctx = ""
			}
			if file == "" && ctx != "" {
				file = path.Join(ctx, "Dockerfile")
			}
			if file != "" && literal(file) && !path.IsAbs(file) {
				t := CommandTarget{Kind: CommandDockerfile, Path: path.Clean(strings.Trim(file, `"'`))}
				if ctx != "" {
					t.Context = path.Clean(ctx)
				}
				for _, tag := range tags {
					if literal(tag) {
						t.Images = append(t.Images, tag)
					}
				}
				out = append(out, t)
			}
		case strings.HasPrefix(f[0], "./") || strings.HasPrefix(f[0], "../") ||
			strings.Contains(f[0], "/") && scriptExt.MatchString(f[0]):
			add(CommandScript, f[0])
		}
	}
	return out
}

// Program commands are graph nodes of kind CommandKind: a subcommand of a
// command-line program (a Go cobra command), qualified by its path from
// the program, "voucher admin rotate". A shell command line elsewhere
// names one through Ref.Command; see commandLinks.
const CommandKind = "command"

var commandWordRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

// CommandName reports whether s can be a command's name.
func CommandName(s string) bool { return len(s) <= 64 && commandWordRe.MatchString(s) }

// commandWords are the words of each simple command in line, with leading
// variable assignments and wrappers (sudo, exec, env) dropped, the
// program as its base name, and words in quotes unquoted.
func commandWords(line string) [][]string {
	var out [][]string
	for _, cmd := range commandSplit.Split(line, -1) {
		f := strings.Fields(cmd)
		for len(f) > 0 && (envAssign.MatchString(f[0]) || f[0] == "exec" || f[0] == "time" || f[0] == "sudo" ||
			f[0] == "command" || f[0] == "env" || f[0] == "$" || f[0] == "nohup") {
			f = f[1:]
		}
		if len(f) == 0 {
			continue
		}
		for i := range f {
			f[i] = strings.Trim(f[i], `"',[]`)
		}
		f[0] = path.Base(f[0])
		out = append(out, f)
	}
	return out
}
