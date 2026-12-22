package main

import "github.com/spf13/cobra"

func newAdminCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "admin", Short: "Administration"}
	cmd.AddCommand(&cobra.Command{Use: "rotate [flags]", Short: "Rotate keys", RunE: runRotate})
	return cmd
}

func runRotate(cmd *cobra.Command, args []string) error { return nil }
