package main

import (
	"fmt"

	"github.com/pflag/pflag"
)

func main() {
	fs := pflag.NewFlagSet("x", 0)
	// Not viper: a flag set's getter.
	s, _ := fs.GetString("vault.addr")
	fmt.Println(s)
}
