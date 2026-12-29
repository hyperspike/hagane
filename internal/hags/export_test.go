package hags

// Command is one of the table's commands, for the tests.
type Command struct {
	Group, Sub string
	Flags      []string // as typed: --name, or -X
}

// Commands is the command table, with each command's flags.
func Commands() []Command {
	out := make([]Command, 0, len(commands))
	for _, k := range commands {
		c := Command{Group: k.group, Sub: k.sub}
		for _, f := range flagsOf(k) {
			c.Flags = append(c.Flags, f.spelling())
		}
		out = append(out, c)
	}
	return out
}
