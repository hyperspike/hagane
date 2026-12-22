package main

import (
	"fmt"

	"example.com/lib"
	"github.com/spf13/cobra"
	"golang.org/x/text/language"
)

func main() {
	fmt.Println(lib.Name, language.English, cobra.Command{})
}
