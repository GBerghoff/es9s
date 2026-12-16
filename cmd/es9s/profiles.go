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
		Short: "Manage saved cluster profiles in ~/.config/es9s/config.yaml",
	}

	cmd.AddCommand(newProfileListCmd(rt))
	cmd.AddCommand(newProfileShowCmd(rt))
	cmd.AddCommand(newProfileAddCmd(rt))
	cmd.AddCommand(newProfileUseCmd(rt))
	return cmd
}

func newProfileListCmd(rt *cliRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List saved profiles (credentials redacted)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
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
				return render.WriteJSON(rt.stdout, map[string]any{
					"active_profile": file.ActiveProfile,
					"profiles":       redactedProfiles,
				})
			}

			if len(names) == 0 {
				_, werr := fmt.Fprintln(rt.stdout, "No profiles configured.")
				return werr
			}
			for _, name := range names {
				marker := " "
				if name == file.ActiveProfile {
					marker = "*"
				}
				p := redactedProfiles[name]
				_, _ = fmt.Fprintf(rt.stdout, "%s %-16s %s\n", marker, name, p.URL)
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
		RunE: func(cmd *cobra.Command, args []string) error {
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
				return render.WriteJSON(rt.stdout, map[string]any{
					"name":    name,
					"active":  name == file.ActiveProfile,
					"profile": red,
				})
			}
			_, _ = fmt.Fprintf(rt.stdout, "Profile: %s (active=%v)\nURL:     %s\nUser:    %s\nPass:    %s\nAPIKey:  %s\nBearer:  %s\nCACert:  %s\nInsecure:%v\n",
				name, name == file.ActiveProfile, red.URL, red.User,
				redact.Secret(prof.Password), redact.Secret(prof.APIKey), redact.Secret(prof.Bearer),
				red.CACert, red.Insecure)
			return nil
		},
	}
}

func newProfileAddCmd(rt *cliRuntime) *cobra.Command {
	var (
		pURL      string
		pUser     string
		pPass     string
		pAPIKey   string
		pBearer   string
		pCACert   string
		pInsecure bool
		pTimeout  string
		makeUse   bool
	)

	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Save or update a cluster profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if pURL == "" {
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
				URL:      pURL,
				User:     pUser,
				Password: pPass,
				APIKey:   pAPIKey,
				Bearer:   pBearer,
				CACert:   pCACert,
				Insecure: pInsecure,
				Timeout:  pTimeout,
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
				return render.WriteJSON(rt.stdout, map[string]any{
					"saved":  name,
					"active": file.ActiveProfile == name,
					"path":   cfgPath,
				})
			}
			_, _ = fmt.Fprintf(rt.stdout, "Saved profile %q (%s)\n", name, redact.URL(pURL))
			return nil
		},
	}

	cmd.Flags().StringVar(&pURL, "profile-url", "", "Cluster URL for this profile")
	// Allow --url on root flag to populate profile URL too if --profile-url omitted.
	cmd.PreRun = func(c *cobra.Command, _ []string) {
		if pURL == "" && rt.url != "" {
			pURL = rt.url
		}
		if pUser == "" && rt.user != "" {
			pUser = rt.user
		}
		if pPass == "" && rt.password != "" {
			pPass = rt.password
		}
		if pAPIKey == "" && rt.apiKey != "" {
			pAPIKey = rt.apiKey
		}
		if pBearer == "" && rt.bearer != "" {
			pBearer = rt.bearer
		}
		if pCACert == "" && rt.cacert != "" {
			pCACert = rt.cacert
		}
		if !pInsecure && rt.insecure {
			pInsecure = true
		}
		if pTimeout == "" && rt.timeout != "" {
			pTimeout = rt.timeout
		}
	}
	cmd.Flags().StringVar(&pUser, "profile-user", "", "Basic auth username")
	cmd.Flags().StringVar(&pPass, "profile-password", "", "Basic auth password")
	cmd.Flags().StringVar(&pAPIKey, "profile-api-key", "", "API key")
	cmd.Flags().StringVar(&pBearer, "profile-bearer", "", "Bearer token")
	cmd.Flags().StringVar(&pCACert, "profile-cacert", "", "CA certificate path")
	cmd.Flags().BoolVar(&pInsecure, "profile-insecure", false, "Skip TLS verification")
	cmd.Flags().StringVar(&pTimeout, "profile-timeout", "", "Request timeout")
	cmd.Flags().BoolVar(&makeUse, "use", false, "Set as active profile")
	return cmd
}

func newProfileUseCmd(rt *cliRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "use <name>",
		Short: "Set the active cluster profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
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
				return render.WriteJSON(rt.stdout, map[string]any{"active_profile": name})
			}
			_, _ = fmt.Fprintf(rt.stdout, "Active profile set to %q\n", name)
			return nil
		},
	}
}
