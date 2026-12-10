package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var checkCmd = &cobra.Command{
	Use:   "check",
	Short: "Check if the configuration file exists",
	RunE:  checkConfigExists,
}

func init() {
	rootCmd.AddCommand(checkCmd)
}

func checkConfigExists(cmd *cobra.Command, args []string) error {
	path := viper.ConfigFileUsed()
	if path == "" {
		return errors.New("config file not found (expected at $HOME/.packaged/config.json)")
	}

	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("config file is inaccessible: %w", err)
	}

	fmt.Fprintf(cmd.OutOrStdout(), "Config file found: %s\n", path)
	return nil

}
