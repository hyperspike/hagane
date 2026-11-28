package main

import (
	"os"

	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{Use: "widget", Short: "Manage widgets"}

var syncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Sync widgets",
	Run: func(cmd *cobra.Command, args []string) {
		_ = os.Getenv("WIDGET_HOME")
	},
}

func init() { rootCmd.AddCommand(syncCmd) }

func main() { _ = rootCmd.Execute() }
