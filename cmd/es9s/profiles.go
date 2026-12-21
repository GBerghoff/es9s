package main

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

func newProfileCmd(rt *cliRuntime) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Manage saved cluster profiles in the es9s config file",
		Example: `  es9s profile list
  es9s profile add prod --url https://es.internal:9200 -u elastic --password-env ES_PROD_PASSWORD --use
  es9s profile add cloud --cloud-id "prod:..." --api-key-env ES_CLOUD_API_KEY
  es9s profile add aws-es --url https://search-logs.us-east-1.es.amazonaws.com --aws-sigv4
  es9s profile use prod`,
	}

	cmd.AddCommand(newProfileListCmd(rt))
	cmd.AddCommand(newProfileShowCmd(rt))
	cmd.AddCommand(newProfileAddCmd(rt))
	cmd.AddCommand(newProfileUseCmd(rt))
	cmd.AddCommand(newProfileRmCmd(rt))
	return cmd
}

func profileDisplayEndpoint(p config.Profile) string {
	if strings.TrimSpace(p.URL) != "" {
		return redact.URL(p.URL)
	}
	if strings.TrimSpace(p.CloudID) != "" {
		if parsed, err := config.ParseCloudID(p.CloudID); err == nil {
			return redact.URL(parsed)
		}
		return p.CloudID
	}
	return ""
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
				return rt.writeJSON(map[string]any{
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
				_, _ = fmt.Fprintf(rt.output(), "%s %-16s %s\n", marker, redact.SanitizeInline(name), redact.SanitizeInline(profileDisplayEndpoint(p)))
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
				return rt.writeJSON(map[string]any{
					"name":    name,
					"active":  name == file.ActiveProfile,
					"profile": red,
				})
			}
			_, werr := fmt.Fprint(rt.output(), formatProfileShowText(name, name == file.ActiveProfile, prof, red))
			return werr
		},
	}
}

func formatProfileShowText(name string, active bool, prof, red config.Profile) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "Profile:  %s (active=%v)\nURL:      %s\n",
		redact.SanitizeInline(name), active, redact.SanitizeInline(red.URL))
	if red.CloudID != "" {
		_, _ = fmt.Fprintf(&b, "CloudID:  %s\n", redact.SanitizeInline(red.CloudID))
	}
	_, _ = fmt.Fprintf(&b, "User:     %s\nPass:     %s\n",
		redact.SanitizeInline(red.User), redact.Secret(prof.Password))
	if red.PasswordEnv != "" {
		_, _ = fmt.Fprintf(&b, "PassEnv:  %s\n", redact.SanitizeInline(red.PasswordEnv))
	}
	_, _ = fmt.Fprintf(&b, "APIKey:   %s\n", redact.Secret(prof.APIKey))
	if red.APIKeyEnv != "" {
		_, _ = fmt.Fprintf(&b, "KeyEnv:   %s\n", redact.SanitizeInline(red.APIKeyEnv))
	}
	_, _ = fmt.Fprintf(&b, "Bearer:   %s\n", redact.Secret(prof.Bearer))
	if red.BearerEnv != "" {
		_, _ = fmt.Fprintf(&b, "TokenEnv: %s\n", redact.SanitizeInline(red.BearerEnv))
	}
	if red.AWSSigV4 {
		_, _ = fmt.Fprintf(&b, "AWSSigV4: true (region=%s service=%s profile=%s)\n",
			redact.SanitizeInline(red.AWSRegion), redact.SanitizeInline(red.AWSService), redact.SanitizeInline(red.AWSProfile))
	}
	_, _ = fmt.Fprintf(&b, "CACert:   %s\n", redact.SanitizeInline(red.CACert))
	if red.Cert != "" || red.Key != "" {
		_, _ = fmt.Fprintf(&b, "Cert:     %s\nKey:      %s\n",
			redact.SanitizeInline(red.Cert), redact.SanitizeInline(red.Key))
	}
	if len(red.Headers) > 0 {
		hKeys := make([]string, 0, len(red.Headers))
		for k := range red.Headers {
			hKeys = append(hKeys, k)
		}
		sort.Strings(hKeys)
		for _, k := range hKeys {
			_, _ = fmt.Fprintf(&b, "Header:   %s: %s\n", redact.SanitizeInline(k), redact.RedactedValue)
		}
	}
	_, _ = fmt.Fprintf(&b, "Insecure: %v\nTimeout:  %s\n", red.Insecure, redact.SanitizeInline(red.Timeout))
	return b.String()
}

type profileAddOpts struct {
	makeUse     bool
	passwordEnv string
	apiKeyEnv   string
	bearerEnv   string
}

func newProfileAddCmd(rt *cliRuntime) *cobra.Command {
	var opts profileAddOpts

	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Save or update a cluster profile using connection flags (--url, --cloud-id, --api-key-env, etc.)",
		Example: `  es9s profile add prod --url https://es.internal:9200 -u elastic --password-env ES_PROD_PASSWORD --use
  es9s profile add cloud --cloud-id "prod:dXMtZWFzdC0x..." --api-key-env ES_CLOUD_API_KEY
  es9s profile add sso --url https://es-gateway.internal:9200 --bearer-env ES_BEARER_TOKEN
  es9s profile add aws-es --url https://search-logs.us-east-1.es.amazonaws.com --aws-sigv4 --aws-profile prod`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			prof, err := rt.buildProfileForSave(cmd, opts)
			if err != nil {
				return err
			}
			resolved, err := validateProfileForSave(name, prof, rt.env)
			if err != nil {
				return err
			}

			cfgPath, err := rt.effectiveConfigPath()
			if err != nil {
				return err
			}
			file, err := config.Load(cfgPath)
			if err != nil {
				return err
			}

			file.Profiles[name] = prof
			if opts.makeUse || file.ActiveProfile == "" {
				file.ActiveProfile = name
			}
			if err := config.Save(cfgPath, file); err != nil {
				return err
			}
			if cmd.Flags().Changed("password") && rt.password != "" && rt.stderr != nil {
				_, _ = fmt.Fprintln(rt.stderr, "warning: saving plaintext password in config.yaml (and shell history); prefer --password-env VAR_NAME or --api-key-env VAR_NAME")
			}
			if rt.useJSON() {
				return rt.writeJSON(map[string]any{
					"saved":  name,
					"active": file.ActiveProfile == name,
					"path":   cfgPath,
				})
			}
			_, werr := fmt.Fprintf(rt.output(), "Saved profile %q (%s)\n", redact.SanitizeInline(name), redact.SanitizeInline(redact.URL(resolved.URL)))
			return werr
		},
	}

	cmd.Flags().BoolVar(&opts.makeUse, "use", false, "Set as active profile")
	cmd.Flags().StringVar(&opts.passwordEnv, "password-env", "", "Environment variable name holding basic auth password")
	cmd.Flags().StringVar(&opts.apiKeyEnv, "api-key-env", "", "Environment variable name holding API key")
	cmd.Flags().StringVar(&opts.bearerEnv, "bearer-env", "", "Environment variable name holding bearer token")
	return cmd
}

func (rt *cliRuntime) buildProfileForSave(cmd *cobra.Command, opts profileAddOpts) (config.Profile, error) {
	if strings.TrimSpace(rt.url) == "" && strings.TrimSpace(rt.cloudID) == "" {
		return config.Profile{}, exitcode.New(exitcode.BadRequest, "--url or --cloud-id is required when adding a profile", nil)
	}
	if rawURL := strings.TrimSpace(rt.url); rawURL != "" {
		parseTarget := rawURL
		if !strings.Contains(parseTarget, "://") {
			parseTarget = "https://" + parseTarget
		}
		if u, err := url.Parse(parseTarget); err == nil && u.User != nil {
			return config.Profile{}, exitcode.New(
				exitcode.BadRequest,
				"refusing to save inline credentials in --url; pass --user with --password-env or --password-stdin",
				nil,
			)
		}
	}
	authVals, err := rt.resolveAuthWithStdin(cmd)
	if err != nil {
		return config.Profile{}, err
	}
	if authVals.passwordSet && strings.TrimSpace(opts.passwordEnv) != "" {
		return config.Profile{}, exitcode.New(exitcode.BadRequest, "cannot combine --password and --password-env", nil)
	}
	if authVals.apiKeySet && strings.TrimSpace(opts.apiKeyEnv) != "" {
		return config.Profile{}, exitcode.New(exitcode.BadRequest, "cannot combine --api-key and --api-key-env", nil)
	}
	if authVals.bearerSet && strings.TrimSpace(opts.bearerEnv) != "" {
		return config.Profile{}, exitcode.New(exitcode.BadRequest, "cannot combine --bearer and --bearer-env", nil)
	}

	parsedHeaders, err := config.ParseHeaders(rt.headers)
	if err != nil {
		return config.Profile{}, err
	}

	prof := config.Profile{
		URL:         strings.TrimSpace(rt.url),
		CloudID:     strings.TrimSpace(rt.cloudID),
		User:        rt.user,
		Password:    authVals.password,
		PasswordEnv: strings.TrimSpace(opts.passwordEnv),
		APIKey:      authVals.apiKey,
		APIKeyEnv:   strings.TrimSpace(opts.apiKeyEnv),
		Bearer:      authVals.bearer,
		BearerEnv:   strings.TrimSpace(opts.bearerEnv),
		AWSSigV4:    rt.awsSigV4,
		AWSRegion:   strings.TrimSpace(rt.awsRegion),
		AWSService:  strings.TrimSpace(rt.awsService),
		AWSProfile:  strings.TrimSpace(rt.awsProfile),
		CACert:      rt.cacert,
		Cert:        strings.TrimSpace(rt.cert),
		Key:         strings.TrimSpace(rt.key),
		Headers:     parsedHeaders,
		Insecure:    rt.insecure,
		Timeout:     rt.timeout,
	}

	authFamilies := 0
	for _, active := range []bool{
		prof.User != "" || prof.Password != "" || prof.PasswordEnv != "",
		prof.APIKey != "" || prof.APIKeyEnv != "",
		prof.Bearer != "" || prof.BearerEnv != "",
		prof.AWSSigV4,
	} {
		if active {
			authFamilies++
		}
	}
	if authFamilies > 1 {
		return config.Profile{}, exitcode.New(
			exitcode.BadRequest,
			"conflicting authentication flags: specify only one of basic auth, API key, bearer token, or --aws-sigv4",
			nil,
		)
	}
	return prof, nil
}

func validateProfileForSave(name string, prof config.Profile, baseEnv func(string) string) (config.Resolved, error) {
	valEnv := func(k string) string {
		switch k {
		case prof.PasswordEnv, prof.APIKeyEnv, prof.BearerEnv:
			if k != "" {
				return "__validate_placeholder__"
			}
		case "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_CONFIG_FILE", "AWS_PROFILE":
			if baseEnv != nil {
				return baseEnv(k)
			}
		}
		return ""
	}
	return config.Resolve(&config.File{
		ActiveProfile: name,
		Profiles:      map[string]config.Profile{name: prof},
	}, valEnv, config.Overrides{})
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
				return rt.writeJSON(map[string]any{"active_profile": name})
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
				return rt.writeJSON(map[string]any{
					"removed":        name,
					"active_profile": file.ActiveProfile,
				})
			}
			_, werr := fmt.Fprintf(rt.output(), "Removed profile %q\n", redact.SanitizeInline(name))
			return werr
		},
	}
}
