package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

func newCompletionCmd(rt *cliRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "completion <bash|zsh|fish|powershell>",
		Short: "Generate shell completion scripts for bash, zsh, fish, or powershell",
		Long: `Generate shell completion scripts for es9s.
Completion generation runs offline without requiring a TTY or cluster connection,
and includes dynamic completion for saved profile names.`,
		Example: `  es9s completion bash > /etc/bash_completion.d/es9s
  source <(es9s completion zsh)
  es9s completion fish > ~/.config/fish/completions/es9s.fish
  es9s completion powershell | Out-String | Invoke-Expression`,
		ValidArgs: []string{"bash", "zsh", "fish", "powershell"},
		Args:      cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := rt.output()
			switch strings.ToLower(strings.TrimSpace(args[0])) {
			case "bash":
				return cmd.Root().GenBashCompletionV2(out, true)
			case "zsh":
				return cmd.Root().GenZshCompletion(out)
			case "fish":
				return cmd.Root().GenFishCompletion(out, true)
			case "powershell", "pwsh":
				return cmd.Root().GenPowerShellCompletionWithDesc(out)
			default:
				return exitcode.New(
					exitcode.BadRequest,
					fmt.Sprintf("unsupported shell %q (expected bash, zsh, fish, or powershell)", args[0]),
					nil,
				)
			}
		},
	}
}

func registerCompletions(rootCmd *cobra.Command, rt *cliRuntime) {
	_ = rootCmd.RegisterFlagCompletionFunc("profile", rt.completeProfileNames)

	for _, sub := range rootCmd.Commands() {
		if sub.Name() != "profile" {
			continue
		}
		for _, psub := range sub.Commands() {
			switch psub.Name() {
			case "show", "use", "rm":
				psub.ValidArgsFunction = func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
					if len(args) > 0 {
						return nil, cobra.ShellCompDirectiveNoFileComp
					}
					return rt.completeProfileNames(cmd, args, toComplete)
				}
			}
		}
	}
}

func (rt *cliRuntime) completeProfileNames(cmd *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	cfgPath := strings.TrimSpace(rt.configPath)
	if cfgPath == "" && cmd != nil {
		if v, err := cmd.Root().PersistentFlags().GetString("config"); err == nil && strings.TrimSpace(v) != "" {
			cfgPath = strings.TrimSpace(v)
		}
	}
	if cfgPath == "" {
		resolvedPath, err := rt.effectiveConfigPath()
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		cfgPath = resolvedPath
	}

	file, err := config.Load(cfgPath)
	if err != nil || file == nil || len(file.Profiles) == 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}

	names := make([]string, 0, len(file.Profiles))
	for name := range file.Profiles {
		if strings.HasPrefix(name, toComplete) {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	completions := make([]string, 0, len(names))
	for _, name := range names {
		safeName := redact.SanitizeInline(name)
		red := file.Profiles[name].Redacted()
		safeURL := redact.SanitizeInline(strings.TrimSpace(red.URL))
		if safeURL != "" {
			completions = append(completions, fmt.Sprintf("%s\t%s", safeName, safeURL))
		} else {
			completions = append(completions, safeName)
		}
	}
	return completions, cobra.ShellCompDirectiveNoFileComp
}
