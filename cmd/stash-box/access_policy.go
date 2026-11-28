package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/viper"

	"github.com/stashapp/stash-box/internal/config"
)

// runAccessExport is dispatched before the server flags are parsed. It opens
// no database and never writes the config file.
func runAccessExport(args []string) {
	fs := flag.NewFlagSet("access export", flag.ExitOnError)
	configPath := fs.String("config_file", "", "location of the config file")
	output := fs.String("output", "", "write the policy here instead of stdout")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if err := initAccessExplainConfig(*configPath); err != nil {
		fmt.Fprintf(os.Stderr, "access export: %v\n", err)
		os.Exit(1)
	}

	w := io.Writer(os.Stdout)
	if *output != "" {
		f, err := os.Create(*output)
		if err != nil {
			fmt.Fprintf(os.Stderr, "access export: %v\n", err)
			os.Exit(1)
		}
		defer f.Close()
		w = f
	}
	if err := config.MarshalAccessPolicy(w, config.AccessPolicyFromConfig()); err != nil {
		fmt.Fprintf(os.Stderr, "access export: %v\n", err)
		os.Exit(1)
	}
}

// runAccessImport validates before touching the config file. Dry-run writes
// no bytes anywhere; apply validates again after the write and restores the
// backup if the written file fails server validation.
func runAccessImport(args []string) {
	fs := flag.NewFlagSet("access import", flag.ExitOnError)
	configPath := fs.String("config_file", "", "location of the config file to update")
	policyPath := fs.String("policy", "", "policy document to import")
	dryRun := fs.Bool("dry-run", false, "print current and candidate policies without writing")
	apply := fs.Bool("apply", false, "back up and update only the policy keys")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if *policyPath == "" || *dryRun == *apply {
		fmt.Fprintln(os.Stderr, "usage: access import -policy FILE (-dry-run | -apply) [-config_file FILE]")
		os.Exit(2)
	}
	data, err := os.ReadFile(*policyPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "access import: %v\n", err)
		os.Exit(1)
	}
	p, err := config.ParseAccessPolicy(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "access import: %v\n", err)
		os.Exit(1)
	}
	if err := executeAccessImport(*configPath, p, *apply, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "access import: %v\n", err)
		os.Exit(1)
	}
}

func executeAccessImport(configPath string, p config.AccessPolicy, apply bool, out io.Writer) error {
	if err := config.ValidateAccessPolicy(p); err != nil {
		return err
	}
	if err := initAccessExplainConfig(configPath); err != nil {
		return err
	}
	path := viper.ConfigFileUsed()
	if path == "" {
		return fmt.Errorf("no config file to import into")
	}
	if !apply {
		if _, err := fmt.Fprintln(out, "--- current"); err != nil {
			return err
		}
		if err := config.MarshalAccessPolicy(out, config.AccessPolicyFromConfig()); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(out, "+++ candidate"); err != nil {
			return err
		}
		return config.MarshalAccessPolicy(out, p)
	}

	original, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	backup := fmt.Sprintf("%s.pre-access-import-%s", path, time.Now().UTC().Format("20060102T150405Z"))
	if err := os.WriteFile(backup, original, 0o600); err != nil {
		return err
	}

	setPolicyValues(p)
	if err := viper.WriteConfig(); err != nil {
		return err
	}
	// Validate the bytes on disk, not the in-memory viper state.
	if err := initAccessExplainConfig(path); err != nil {
		_ = os.WriteFile(path, original, 0o600)
		return fmt.Errorf("imported policy failed validation; backup restored: %w", err)
	}
	return nil
}

func setPolicyValues(p config.AccessPolicy) {
	viper.Set("instance_id", p.InstanceID)
	viper.Set("public_access", p.PublicAccess)
	viper.Set("age_gate", p.AgeGate)
	viper.Set("access.enabled", p.Access.Enabled)
	viper.Set("access.forced_tier", p.Access.ForcedTier)
	viper.Set("access.forced_tier_reason", p.Access.ForcedTierReason)
	viper.Set("access.forced_tier_until", p.Access.ForcedTierUntil)
	viper.Set("access.activity_signal", p.Access.ActivitySignal)
	viper.Set("access.window_days", p.Access.WindowDays)
	viper.Set("access.dwell_days", p.Access.DwellDays)

	raw, err := json.Marshal(p.AccessTiers)
	if err != nil {
		// AccessTierConfig is a flat struct of scalars; this cannot fail.
		panic(err)
	}
	var rows []map[string]interface{}
	if err := json.Unmarshal(raw, &rows); err != nil {
		panic(err)
	}
	viper.Set("access_tiers", rows)
}
