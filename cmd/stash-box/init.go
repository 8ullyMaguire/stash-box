package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/service/monetization"
	"github.com/stashapp/stash-box/pkg/logger"
	"github.com/stashapp/stash-box/pkg/utils"
)

func initConfig(configFilePath *string) {
	if *configFilePath != "" {
		dir, name := parseConfigFilePath(*configFilePath)
		viper.SetConfigName(name)
		viper.AddConfigPath(dir)
	} else {
		viper.SetConfigName(config.GetConfigName())
		viper.AddConfigPath(".")
	}

	err := viper.ReadInConfig()
	newConfig := false
	if err != nil {
		newConfig = true
		defaultConfigFilePath := config.GetDefaultConfigFilePath()
		if *configFilePath != "" {
			defaultConfigFilePath = *configFilePath
		}

		_ = utils.Touch(defaultConfigFilePath)
		if err = viper.ReadInConfig(); err != nil {
			panic(err)
		}
	}

	if err = config.InitializeDefaults(); err != nil {
		panic(err)
	}

	initEnvs()

	if err = viper.ReadInConfig(); err != nil {
		panic(err)
	}

	if err := viper.BindPFlags(pflag.CommandLine); err != nil {
		logger.Infof("failed to bind flags: %s", err.Error())
	}

	if err = config.Initialize(); err != nil {
		panic(err)
	}

	if newConfig {
		fmt.Printf(`
A new config file has been generated at %s.
The database connection string has been defaulted to: %s
Please ensure this database is created and available, or change the connection string in the configuration file, then rerun stash-box.`,
			viper.GetViper().ConfigFileUsed(), config.GetDatabasePath())
		os.Exit(0)
	}

	// THE MONETIZATION POSTURE IS REFUSED, NOT WARNED ABOUT (plan phase 15, spec §18). A configuration that
	// states two contradictory things -- a stream switched on while the switch is off, a stream this tree
	// cannot sell, a "higher API limit" that is not higher -- would otherwise run in one posture while its
	// file said the other, and the operator would have no way to tell which. This is the one place a config
	// error of that kind can stop the process, and it does, naming the key or the stream.
	if err := monetization.Validate(); err != nil {
		fmt.Printf("Monetization is configured inconsistently: %s\n", err)
		os.Exit(1)
	}

	missingEmail := config.GetMissingEmailSettings()
	if len(missingEmail) > 0 {
		fmt.Printf("require_activation is true but required email settings are missing (%s): "+
			"set email_host and email_from, or set require_activation to false\n",
			strings.Join(missingEmail, ", "))
		os.Exit(1)
	}

	missingAutocert := config.GetMissingAutocertSettings()
	if len(missingAutocert) > 0 {
		fmt.Printf("Autocert is enabled, but the following required settings are missing: %s\n", strings.Join(missingAutocert, ", "))
		os.Exit(1)
	}

	if err := config.ValidateAccess(); err != nil {
		fmt.Printf("Invalid access policy: %s\n", err)
		os.Exit(1)
	}
}

func parseConfigFilePath(configFilePath string) (string, string) {
	dir := filepath.Dir(configFilePath)
	name := filepath.Base(configFilePath)
	extension := filepath.Ext(configFilePath)
	name = strings.TrimSuffix(name, extension)
	return dir, name
}

func initEnvs() {
	viper.SetEnvPrefix("stash_box")
	viper.AutomaticEnv()
	_ = viper.BindEnv("host")
	_ = viper.BindEnv("port")
	_ = viper.BindEnv("database")
	// instance_id, bound because SETTING IT VIA THE ENVIRONMENT OTHERWISE SILENTLY DOES NOT WORK.
	//
	// `AutomaticEnv` + `SetEnvPrefix` above make `viper.GetString("instance_id")` read
	// STASH_BOX_INSTANCE_ID, which is why the first version of this seemed fine -- and it is not:
	// `viper.Unmarshal(&C)` does NOT consult AutomaticEnv for a key that was never bound or defaulted,
	// so the value reached nobody. The symptom is a federation endpoint that answers 503 "set
	// `instance_id` in the config" to an operator who has just set exactly that. Found by writing the
	// live walk (scripts/walk-12b-live.py), which starts this binary with the variable in its
	// environment -- the third time in this programme that a rule turned out to be unreachable until
	// something tried to use it.
	_ = viper.BindEnv("instance_id")
}
