package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/naming"
)

const (
	systemdSystemDir = "/etc/systemd/system"
	systemLogPath    = "/var/log/packaged.log"
	installedBinPath = "/usr/bin/packaged"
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

	packagedDir := defaultConfigDir
	if err := os.MkdirAll(packagedDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", packagedDir, err)
	}

	if err := installBinary(); err != nil {
		return err
	}
	fmt.Fprintf(out, "[INSTALLED] %s\n", installedBinPath)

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
`, envLine, installedBinPath, configPath, systemLogPath, systemLogPath)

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
	fmt.Fprintf(out, "You can now edit the configuration file (%s) with your credentials and packages\n", configPath)
	fmt.Fprintf(out, "Enable and start the timer with:\n")
	fmt.Fprintf(out, "  sudo systemctl daemon-reload\n")
	fmt.Fprintf(out, "  sudo systemctl enable --now packaged.timer\n")

	return nil
}

// installBinary copies the current executable to installedBinPath with 0755 permissions.
// Copying (rather than renaming) ensures SELinux applies the proper bin_t context on Fedora.
func installBinary() error {
	srcPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	srcPath, err = filepath.EvalSymlinks(srcPath)
	if err != nil {
		return fmt.Errorf("eval symlinks: %w", err)
	}

	if srcPath == installedBinPath {
		return nil
	}

	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open source binary: %w", err)
	}
	defer src.Close()

	// Write to a temp file in the destination directory first, then rename for atomic replacement
	tmpPath := installedBinPath + ".tmp"
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("create temp binary: %w", err)
	}

	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("copy binary: %w", err)
	}
	if err := dst.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("close temp binary: %w", err)
	}

	if err := os.Rename(tmpPath, installedBinPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("install binary to %s: %w", installedBinPath, err)
	}

	return nil
}
