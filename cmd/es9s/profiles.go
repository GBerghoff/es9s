package main

import (
	"fmt"
	"sort"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

func newProfileCmd(rt *cliRuntime) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Manage saved cluster profiles in the es9s config file",
		Example: `  es9s profile list
  es9s profile add prod --url https://es.internal:9200 -u elastic -p secret --use
  es9s profile use prod`,
	}

	cmd.AddCommand(newProfileListCmd(rt))
	cmd.AddCommand(newProfileShowCmd(rt))
	cmd.AddCommand(newProfileAddCmd(rt))
	cmd.AddCommand(newProfileUseCmd(rt))
	cmd.AddCommand(newProfileRmCmd(rt))
	return cmd
}

func newProfileListCmd(rt *cliRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List saved profiles (credentials redacted)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			cfgPath, err := rt.effectiveConfigPath()
			if err != nil {
				return err
			}
			file, err := config.Load(cfgPath)
			if err != nil {
				return err
			}

			redactedProfiles := make(map[string]config.Profile, len(file.Profiles))
			names := make([]string, 0, len(file.Profiles))
			for k, p := range file.Profiles {
				redactedProfiles[k] = p.Redacted()
				names = append(names, k)
			}
			sort.Strings(names)

			if rt.useJSON() {
				return render.WriteJSON(rt.output(), map[string]any{
					"active_profile": file.ActiveProfile,
					"profiles":       redactedProfiles,
				})
			}

			if len(names) == 0 {
				_, werr := fmt.Fprintln(rt.output(), "No profiles configured.")
				return werr
			}
			for _, name := range names {
				marker := " "
				if name == file.ActiveProfile {
					marker = "*"
				}
				p := redactedProfiles[name]
				_, _ = fmt.Fprintf(rt.output(), "%s %-16s %s\n", marker, redact.SanitizeInline(name), redact.SanitizeInline(p.URL))
			}
			return nil
		},
	}
}

func newProfileShowCmd(rt *cliRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "show [name]",
		Short: "Show a profile with secrets redacted",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			cfgPath, err := rt.effectiveConfigPath()
			if err != nil {
				return err
			}
			file, err := config.Load(cfgPath)
			if err != nil {
				return err
			}

			name := file.ActiveProfile
			if len(args) == 1 {
				name = args[0]
			}
			if name == "" {
				return exitcode.New(exitcode.BadRequest, "no profile name specified and no active_profile set", nil)
			}
			prof, ok := file.Profiles[name]
			if !ok {
				return exitcode.New(exitcode.BadRequest, fmt.Sprintf("profile %q not found", name), nil)
			}
			red := prof.Redacted()

			if rt.useJSON() {
				return render.WriteJSON(rt.output(), map[string]any{
					"name":    name,
					"active":  name == file.ActiveProfile,
					"profile": red,
				})
			}
			_, werr := fmt.Fprintf(rt.output(), "Profile:  %s (active=%v)\nURL:      %s\nUser:     %s\nPass:     %s\nAPIKey:   %s\nBearer:   %s\nCACert:   %s\nInsecure: %v\nTimeout:  %s\n",
				redact.SanitizeInline(name), name == file.ActiveProfile,
				redact.SanitizeInline(red.URL), redact.SanitizeInline(red.User),
				redact.Secret(prof.Password), redact.Secret(prof.APIKey), redact.Secret(prof.Bearer),
				redact.SanitizeInline(red.CACert), red.Insecure, redact.SanitizeInline(red.Timeout))
			return werr
		},
	}
}

func newProfileAddCmd(rt *cliRuntime) *cobra.Command {
	var makeUse bool

	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Save or update a cluster profile using connection flags (--url, -u, -p, etc.)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			name := args[0]
			if rt.url == "" {
				return exitcode.New(exitcode.BadRequest, "--url is required when adding a profile", nil)
			}
			cfgPath, err := rt.effectiveConfigPath()
			if err != nil {
				return err
			}
			file, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			prof := config.Profile{
				URL:      rt.url,
				User:     rt.user,
				Password: rt.password,
				APIKey:   rt.apiKey,
				Bearer:   rt.bearer,
				CACert:   rt.cacert,
				Insecure: rt.insecure,
				Timeout:  rt.timeout,
			}
			// Validate configuration prior to saving.
			if _, err := config.Resolve(&config.File{
				ActiveProfile: name,
				Profiles:      map[string]config.Profile{name: prof},
			}, nil, config.Overrides{}); err != nil {
				return err
			}

			file.Profiles[name] = prof
			if makeUse || file.ActiveProfile == "" {
				file.ActiveProfile = name
			}
			if err := config.Save(cfgPath, file); err != nil {
				return err
			}
			if rt.useJSON() {
				return render.WriteJSON(rt.output(), map[string]any{
					"saved":  name,
					"active": file.ActiveProfile == name,
					"path":   cfgPath,
				})
			}
			_, werr := fmt.Fprintf(rt.output(), "Saved profile %q (%s)\n", redact.SanitizeInline(name), redact.SanitizeInline(redact.URL(rt.url)))
			return werr
		},
	}

	cmd.Flags().BoolVar(&makeUse, "use", false, "Set as active profile")
	return cmd
}

func newProfileUseCmd(rt *cliRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "use <name>",
		Short: "Set the active cluster profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			name := args[0]
			cfgPath, err := rt.effectiveConfigPath()
			if err != nil {
				return err
			}
			file, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			if _, ok := file.Profiles[name]; !ok {
				return exitcode.New(exitcode.BadRequest, fmt.Sprintf("profile %q not found", name), nil)
			}
			file.ActiveProfile = name
			if err := config.Save(cfgPath, file); err != nil {
				return err
			}
			if rt.useJSON() {
				return render.WriteJSON(rt.output(), map[string]any{"active_profile": name})
			}
			_, werr := fmt.Fprintf(rt.output(), "Active profile set to %q\n", redact.SanitizeInline(name))
			return werr
		},
	}
}

func newProfileRmCmd(rt *cliRuntime) *cobra.Command {
	return &cobra.Command{
		Use:     "rm <name>",
		Aliases: []string{"remove", "delete"},
		Short:   "Remove a saved cluster profile",
		Args:    cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			name := args[0]
			cfgPath, err := rt.effectiveConfigPath()
			if err != nil {
				return err
			}
			file, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			if _, ok := file.Profiles[name]; !ok {
				return exitcode.New(exitcode.BadRequest, fmt.Sprintf("profile %q not found", name), nil)
			}
			delete(file.Profiles, name)
			if file.ActiveProfile == name {
				file.ActiveProfile = ""
			}
			if err := config.Save(cfgPath, file); err != nil {
				return err
			}
			if rt.useJSON() {
				return render.WriteJSON(rt.output(), map[string]any{
					"removed":        name,
					"active_profile": file.ActiveProfile,
				})
			}
			_, werr := fmt.Fprintf(rt.output(), "Removed profile %q\n", redact.SanitizeInline(name))
			return werr
		},
	}
}
