package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

const (
	systemdSystemDir = "/etc/systemd/system"
	systemLogPath    = "/var/log/packaged.log"
)

var initCmd = &cobra.Command{
	Use:   "init",
	Short: "Initialize packaged",
	RunE:  runInit,
}

func init() {
	rootCmd.AddCommand(initCmd)
}

func runInit(cmd *cobra.Command, args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("packaged init must be run as root (try: sudo packaged init)")
	}

	out := cmd.OutOrStdout()

	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}

	packagedDir := filepath.Join(home, ".packaged")
	if err := os.MkdirAll(packagedDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", packagedDir, err)
	}

	//Create default config.json if it does not exist
	configPath := filepath.Join(packagedDir, "config.json")
	if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
		defaultCfg := Config{
			Kubernetes: KubernetesConfig{
				Kubeconfig:  "$KUBECONFIG",
				Cluster:     "",
				Namespace:   "default",
				Deployments: []string{},
			},
			Packages: map[string]string{},
		}

		data, err := json.MarshalIndent(defaultCfg, "", "    ")
		if err != nil {
			return fmt.Errorf("marshal default config: %w", err)
		}
		if err := os.WriteFile(configPath, append(data, '\n'), 0o644); err != nil {
			return fmt.Errorf("write config file: %w", err)
		}
		fmt.Fprintf(out, "[CREATED] %s\n", configPath)
	} else if err != nil {
		return fmt.Errorf("check config file: %w", err)
	} else {
		fmt.Fprintf(out, "[EXISTS]  %s\n", configPath)
	}

	//Resolve absolute path to the current packaged binary
	execPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	execPath, err = filepath.EvalSymlinks(execPath)
	if err != nil {
		return fmt.Errorf("eval symlinks for executable: %w", err)
	}

	//Capture KUBECONFIG if set, since systemd does not load shell profiles
	envLine := ""
	if kubeconfig, ok := os.LookupEnv("KUBECONFIG"); ok && kubeconfig != "" {
		envLine = fmt.Sprintf("Environment=\"KUBECONFIG=%s\"\n", kubeconfig)
	}


	servicePath := filepath.Join(systemdSystemDir, "packaged.service")
	serviceContent := fmt.Sprintf(`[Unit]
Description=Packaged Kubernetes container package sync
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
%sExecStart=%s sync --config %s
StandardOutput=append:%s
StandardError=append:%s
`, envLine, execPath, configPath, systemLogPath, systemLogPath)

	if err := os.WriteFile(servicePath, []byte(serviceContent), 0o644); err != nil {
		return fmt.Errorf("write service file: %w", err)
	}
	fmt.Fprintf(out, "[CREATED] %s\n", servicePath)

	timerPath := filepath.Join(systemdSystemDir, "packaged.timer")
	timerContent := `[Unit]
Description=Run packaged sync every 15 minutes

[Timer]
OnBootSec=5min
OnUnitActiveSec=15min
Persistent=true
Unit=packaged.service

[Install]
WantedBy=timers.target
`
	if err := os.WriteFile(timerPath, []byte(timerContent), 0o644); err != nil {
		return fmt.Errorf("write timer file: %w", err)
	}
	fmt.Fprintf(out, "[CREATED] %s\n", timerPath)

	fmt.Fprintf(out, "\nLogs will be written to: %s\n", systemLogPath)
	fmt.Fprintf(out, "Enable and start the timer with:\n")
	fmt.Fprintf(out, "  sudo systemctl daemon-reload\n")
	fmt.Fprintf(out, "  sudo systemctl enable --now packaged.timer\n")

	return nil
}
