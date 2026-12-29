package hags

import (
	"fmt"
	"strings"
)

// --- shell completion ------------------------------------------------------

// completion prints shell's completion script, made from the command
// table: the commands, their subcommands, and each one's flags.
func (c *cmd) completion(args []string, shell string) error {
	fs := c.flags("completion "+shell, false, false)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var s string
	switch shell {
	case "bash":
		s = bashCompletion()
	case "zsh":
		s = zshCompletion()
	default:
		s = fishCompletion()
	}
	_, err := fmt.Fprint(c.Stdout, s)
	return err
}

// tree is the table as completion needs it: the groups in order, each
// group's subcommands, and each command's flags by "group sub" (or
// "group" alone, for one without subcommands).
type tree struct {
	groups []string
	subs   map[string][]string
	flags  map[string][]cliFlag
}

func commandTree() tree {
	t := tree{flags: map[string][]cliFlag{}}
	t.groups, t.subs = groups()
	for _, k := range commands {
		t.flags[strings.TrimSpace(k.group+" "+k.sub)] = flagsOf(k)
	}
	return t
}

func spellings(fs []cliFlag) string {
	s := make([]string, 0, len(fs))
	for _, f := range fs {
		s = append(s, f.spelling())
	}
	return strings.Join(s, " ")
}

func bashCompletion() string {
	t := commandTree()
	var b strings.Builder
	b.WriteString(`# bash completion for hags. Load it with: source <(hags completion bash)
_hags() {
    local cur=${COMP_WORDS[COMP_CWORD]} key
    COMPREPLY=()
    if [[ $COMP_CWORD -eq 1 ]]; then
        COMPREPLY=($(compgen -W "help ` + strings.Join(t.groups, " ") + `" -- "$cur"))
        return
    fi
    case ${COMP_WORDS[1]} in
`)
	for _, g := range t.groups {
		if subs := t.subs[g]; len(subs) > 0 {
			fmt.Fprintf(&b, "    %s)\n        if [[ $COMP_CWORD -eq 2 ]]; then\n            COMPREPLY=($(compgen -W %q -- \"$cur\"))\n            return\n        fi\n        key=\"%s ${COMP_WORDS[2]}\" ;;\n",
				g, strings.Join(subs, " "), g)
		} else {
			fmt.Fprintf(&b, "    %s) key=%s ;;\n", g, g)
		}
	}
	b.WriteString(`    *) return ;;
    esac
    [[ $cur == -* ]] || return
    case $key in
`)
	for _, g := range t.groups {
		for _, k := range keys(t, g) {
			if fs := t.flags[k]; len(fs) > 0 {
				fmt.Fprintf(&b, "    %q) COMPREPLY=($(compgen -W %q -- \"$cur\")) ;;\n", k, spellings(fs))
			}
		}
	}
	b.WriteString(`    esac
}
complete -o default -F _hags hags
`)
	return b.String()
}

// keys is group's commands' keys in t.flags.
func keys(t tree, group string) []string {
	if len(t.subs[group]) == 0 {
		return []string{group}
	}
	out := make([]string, 0, len(t.subs[group]))
	for _, s := range t.subs[group] {
		out = append(out, group+" "+s)
	}
	return out
}

func zshCompletion() string {
	t := commandTree()
	var b strings.Builder
	b.WriteString(`#compdef hags
# zsh completion for hags. Load it with: source <(hags completion zsh),
# or save it as _hags in a directory on $fpath.
compdef _hags hags

_hags() {
    local key
    if (( CURRENT == 2 )); then
        compadd -- help ` + strings.Join(t.groups, " ") + `
        return
    fi
    case $words[2] in
`)
	for _, g := range t.groups {
		if subs := t.subs[g]; len(subs) > 0 {
			fmt.Fprintf(&b, "    %s)\n        if (( CURRENT == 3 )); then\n            compadd -- %s\n            return\n        fi\n        key=\"%s $words[3]\" ;;\n",
				g, strings.Join(subs, " "), g)
		} else {
			fmt.Fprintf(&b, "    %s) key=%s ;;\n", g, g)
		}
	}
	b.WriteString(`    *) return ;;
    esac
    if [[ $PREFIX != -* ]]; then
        _files
        return
    fi
    case $key in
`)
	for _, g := range t.groups {
		for _, k := range keys(t, g) {
			if fs := t.flags[k]; len(fs) > 0 {
				fmt.Fprintf(&b, "    %q) compadd -- %s ;;\n", k, spellings(fs))
			}
		}
	}
	b.WriteString(`    esac
}

if [ "$funcstack[1]" = "_hags" ]; then
    _hags "$@"
fi
`)
	return b.String()
}

// fishQuote is s in fish's single quotes.
func fishQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func fishCompletion() string {
	t := commandTree()
	var b strings.Builder
	b.WriteString("# fish completion for hags. Load it with: hags completion fish | source,\n")
	b.WriteString("# or save it as ~/.config/fish/completions/hags.fish.\n")
	fmt.Fprintf(&b, "complete -c hags -f -n __fish_use_subcommand -a %s\n", fishQuote("help "+strings.Join(t.groups, " ")))
	for _, g := range t.groups {
		subs := t.subs[g]
		if len(subs) > 0 {
			all := strings.Join(subs, " ")
			fmt.Fprintf(&b, "complete -c hags -f -n %s -a %s\n", fishQuote("__fish_seen_subcommand_from "+g+"; and not __fish_seen_subcommand_from "+all), fishQuote(all))
		}
		for _, k := range keys(t, g) {
			cond := "__fish_seen_subcommand_from " + g
			if sub, ok := strings.CutPrefix(k, g+" "); ok {
				cond += "; and __fish_seen_subcommand_from " + sub
			}
			for _, f := range t.flags[k] {
				opt := "-l " + f.name
				if len(f.name) == 1 {
					opt = "-s " + f.name
				}
				if !f.isBool {
					opt += " -r"
				}
				if f.usage != "" {
					opt += " -d " + fishQuote(f.usage)
				}
				fmt.Fprintf(&b, "complete -c hags -n %s %s\n", fishQuote(cond), opt)
			}
		}
	}
	return b.String()
}
