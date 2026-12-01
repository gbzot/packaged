package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"errors"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var cfgFile string
var Version = "1.0.0"

// rootCmd represents the base command when called without any subcommands
var rootCmd = &cobra.Command{
	Use:   "packaged",
	Short: "like etcd, but for packages",
	Long: `packaged makes sure that all of your containers within a deployment in Kubernetes are running consistent package versions.
Like etcd, this is achieved by an implementation of the RCA (Raft Consensus Algorithm).

Everything is controlled by a singular configuration file located in $HOME/.packaged/config.json`,
	Version: Version,
	// Uncomment the following line if your bare application
	// has an action associated with it:
	//Run: func(cmd *cobra.Command, args []string) { },
}

// Execute adds all child commands to the root command and sets flags appropriately.
// This is called by main.main(). It only needs to happen once to the rootCmd.
func Execute() {
	err := rootCmd.Execute()
	if err != nil {
		os.Exit(1)
	}
}

func init() {
	cobra.OnInitialize(initConfig)
	rootCmd.CompletionOptions.DisableDefaultCmd = true
	// Here you will define your flags and configuration settings.
	// Cobra supports persistent flags, which, if defined here,
	// will be global for your application.

	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file ($HOME/.packaged/config.json)")

	// Cobra also supports local flags, which will only run
	// when this action is called directly.
	//rootCmd.Flags().BoolP("toggle", "t", false, "Help message for toggle")
}

// initConfig reads in config file and ENV variables if set.
func initConfig() {
	if cfgFile != "" {
		// Use config file from the flag.
		viper.SetConfigFile(cfgFile)
	} else {
		// Find home directory.
		home, err := os.UserHomeDir()
		cobra.CheckErr(err)

		packagedDir := filepath.Join(home, ".packaged")
		viper.AddConfigPath(packagedDir)
		viper.SetConfigType("json")
		viper.SetConfigName("config")
	}

	viper.SetEnvPrefix("PACKAGED_CONFIG")
	viper.AutomaticEnv()

	if err := viper.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		// Only ignore "not found" if the user didn't explicitly pass --config
		if cfgFile == "" && errors.As(err, &notFound) {
			return
		}
		cobra.CheckErr(fmt.Errorf("failed to read config: %w", err))
	}

	fmt.Fprintln(os.Stderr, "Using config file:", viper.ConfigFileUsed())
}
