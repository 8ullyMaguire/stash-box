package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/viper"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/gates"
	"github.com/stashapp/stash-box/internal/service/access"
)

type explainInput struct {
	InstanceID  string
	Rules       access.Rules
	Current     int
	MAU         int
	Enforcement access.Enforcement
}

// runAccessExplain is dispatched before the server's pflag set is parsed. It
// intentionally opens no database and changes no tier state: an operator
// instrument must be safe to run against a live host.
func runAccessExplain(args []string) {
	fs := flag.NewFlagSet("access explain", flag.ExitOnError)
	configPath := fs.String("config_file", "", "location of the config file")
	mau := fs.Int("mau", -1, "dry-run MAU to feed the tier algorithm")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if err := initAccessExplainConfig(*configPath); err != nil {
		fmt.Fprintf(os.Stderr, "access explain: %v\n", err)
		os.Exit(1)
	}

	in := explainInput{
		InstanceID:  config.GetInstanceID(),
		Rules:       access.CurrentRules(),
		Current:     access.Current(),
		MAU:         *mau,
		Enforcement: access.CurrentEnforcement(),
	}
	if err := writeAccessExplain(os.Stdout, in); err != nil {
		fmt.Fprintf(os.Stderr, "access explain: %v\n", err)
		os.Exit(1)
	}
}

// initAccessExplainConfig reads the operator's file without ever writing it.
// The server's initConfig ends in config.InitializeDefaults(), whose last act is
// viper.WriteConfig(); using it here would silently rewrite the live config as a
// side effect of a read-only diagnostic.
func initAccessExplainConfig(path string) error {
	viper.Reset()
	if path != "" {
		viper.SetConfigFile(path)
	} else {
		viper.SetConfigName(config.GetConfigName())
		viper.AddConfigPath(".")
	}
	if err := viper.ReadInConfig(); err != nil {
		return err
	}
	if err := config.Initialize(); err != nil {
		return err
	}
	return config.ValidateAccess()
}

func writeAccessExplain(w io.Writer, in explainInput) error {
	id := in.InstanceID
	if id == "" {
		id = "(undeclared)"
	}
	if _, err := fmt.Fprintf(w, "instance_id: %s\n", id); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "activity_signal: %s\n", in.Rules.Signal); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "window_days: %d\n", in.Rules.WindowDays); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "dwell_days: %d\n", in.Rules.DwellDays); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "tier_source: %s\n", in.Rules.Source); err != nil {
		return err
	}

	parts := make([]string, 0, len(in.Rules.Boundaries))
	for _, b := range in.Rules.Boundaries {
		parts = append(parts, strconv.Itoa(b.Up)+"/"+strconv.Itoa(b.Down))
	}
	if _, err := fmt.Fprintf(w, "boundaries: %s\n", strings.Join(parts, ", ")); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "current_tier: %d (%s)\n",
		in.Current, access.TierName(in.Current)); err != nil {
		return err
	}
	if in.MAU >= 0 {
		if _, err := fmt.Fprintf(w, "dry_run_mau: %d\n", in.MAU); err != nil {
			return err
		}
		candidate := access.CandidateTier(in.Current, in.MAU, in.Rules.Boundaries)
		if _, err := fmt.Fprintf(w, "candidate_tier: %d (%s)\n",
			candidate, access.TierName(candidate)); err != nil {
			return err
		}
	}

	var enforced []string
	for name, gate := range gates.Snapshot() {
		if gate.Enforced {
			enforced = append(enforced, name)
		}
	}
	sort.Strings(enforced)
	_, err := fmt.Fprintf(w, "enforced: %s\n", strings.Join(enforced, ", "))
	return err
}
