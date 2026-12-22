package main

import "github.com/spf13/cobra"

var rootCmd = &cobra.Command{Use: "voucher", Short: "The voucher server"}

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the server",
	Run: func(cmd *cobra.Command, args []string) {
		serve()
	},
}

func init() {
	rootCmd.AddCommand(newAdminCmd(), serveCmd)
}

func serve() {}

func main() { _ = rootCmd.Execute() }
