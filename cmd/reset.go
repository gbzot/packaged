package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/spf13/cobra"
)

var resetCmd = &cobra.Command{
	Use:   "reset",
	Short: "Remove config file, logs, and systemd service/timer",
	RunE:  runReset,
}

func init() {
	rootCmd.AddCommand(resetCmd)
}

func runReset(cmd *cobra.Command, args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("packaged reset must be run as root (try: sudo packaged reset)")
	}

	out := cmd.OutOrStdout()

	// Stop and disable systemd units (ignore errors if they are not active/enabled)
	for _, unit := range []string{"packaged.timer", "packaged.service"} {
		_ = exec.Command("systemctl", "disable", "--now", unit).Run()
	}

	// Remove systemd unit files, log file, and config directory
	targets := []string{
	filepath.Join(systemdSystemDir, "packaged.service"),
	filepath.Join(systemdSystemDir, "packaged.timer"),
	systemLogPath,
	defaultConfigDir,
	installedBinPath,
}

	for _, path := range targets {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(out, "[SKIP]    %s (not found)\n", path)
			continue
		}

		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove %s: %w", path, err)
		}
		fmt.Fprintf(out, "[REMOVED] %s\n", path)
	}

	// Reload systemd so it drops the removed units
	if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w", err)
	}
	fmt.Fprintf(out, "[OK]      systemd daemon reloaded\n")

	return nil
}
