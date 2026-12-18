package main

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/diff"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
)

type diffCmdFlags struct {
	leftProfile  string
	rightProfile string
	leftURL      string
	rightURL     string
	ccs          bool
	opts         diff.Options
}

func newDiffCmd(rt *cliRuntime) *cobra.Command {
	var flags diffCmdFlags

	cmd := &cobra.Command{
		Use:   "diff <left> <right>",
		Short: "Compare field mappings and effective settings across indices, aliases, or clusters",
		Long: `Compare flattened field mappings and non-volatile index settings between two targets.
Targets may reside on the same cluster (e.g. 'payments-v1 payments-v2'), across saved
profiles via inline 'profile:index' shorthand or --left-profile/--right-profile, or
across arbitrary cluster endpoints via --left-url/--right-url.

Exit codes: 0=identical (or --exit-zero), 1=differences detected.`,
		Example: `  es9s diff payments-v1 payments-v2
  es9s diff staging:payments-write prod:payments-write --short
  es9s diff payments payments --left-profile staging --right-profile prod --json
  es9s diff logs-v1 logs-v2 --left-url http://localhost:9200 --right-url http://localhost:9201
  es9s diff payments-v1 payments-v2 --mappings-only --exit-zero`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDiff(cmd, rt, args, flags)
		},
	}

	cmd.Flags().StringVar(&flags.leftProfile, "left-profile", "", "Saved profile name for the <left> target")
	cmd.Flags().StringVar(&flags.rightProfile, "right-profile", "", "Saved profile name for the <right> target")
	cmd.Flags().StringVar(&flags.leftURL, "left-url", "", "Cluster base URL for the <left> target")
	cmd.Flags().StringVar(&flags.rightURL, "right-url", "", "Cluster base URL for the <right> target")
	cmd.Flags().BoolVar(&flags.ccs, "ccs", false, "Treat 'prefix:index' targets as Cross-Cluster Search indices rather than saved profiles")
	cmd.Flags().BoolVar(&flags.opts.MappingsOnly, "mappings-only", false, "Compare field mappings only (skip settings)")
	cmd.Flags().BoolVar(&flags.opts.SettingsOnly, "settings-only", false, "Compare effective index settings only (skip mappings)")
	cmd.Flags().BoolVar(&flags.opts.ExitZero, "exit-zero", false, "Always exit 0 even when differences exist")

	_ = cmd.RegisterFlagCompletionFunc("left-profile", rt.completeProfileNames)
	_ = cmd.RegisterFlagCompletionFunc("right-profile", rt.completeProfileNames)

	return cmd
}

func runDiff(cmd *cobra.Command, rt *cliRuntime, args []string, df diffCmdFlags) error {
	if err := df.opts.Validate(); err != nil {
		return err
	}

	cfgPath, err := rt.effectiveConfigPath()
	if err != nil {
		return exitcode.New(exitcode.BadRequest, "resolve config path", err)
	}
	file, err := config.Load(cfgPath)
	if err != nil {
		return err
	}

	authVals, err := rt.resolveAuthWithStdin(cmd)
	if err != nil {
		return err
	}
	globalOv := rt.globalOverrides(cmd, authVals)

	leftSide, rightSide, err := diff.ResolveSides(
		file,
		rt.env,
		globalOv,
		diff.SideInput{
			SideName:    "left",
			RawTarget:   args[0],
			ProfileFlag: df.leftProfile,
			URLFlag:     df.leftURL,
			CCS:         df.ccs,
		},
		diff.SideInput{
			SideName:    "right",
			RawTarget:   args[1],
			ProfileFlag: df.rightProfile,
			URLFlag:     df.rightURL,
			CCS:         df.ccs,
		},
	)
	if err != nil {
		return err
	}

	leftClient, err := client.NewWithEnv(leftSide.Config, rt.env)
	if err != nil {
		return err
	}
	defer leftClient.Close()

	rightClient, err := client.NewWithEnv(rightSide.Config, rt.env)
	if err != nil {
		return err
	}
	defer rightClient.Close()

	timeout := max(leftSide.Config.Timeout, rightSide.Config.Timeout)
	if timeout <= 0 {
		timeout = config.DefaultTimeout
	}
	baseCtx := cmd.Context()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, timeout)
	defer cancel()

	rep, err := diff.Compare(
		ctx,
		diff.Target{
			Client:             leftClient,
			Label:              leftSide.Label,
			Profile:            leftSide.Profile,
			Index:              leftSide.Index,
			UnmatchedCCSPrefix: leftSide.UnmatchedCCSPrefix,
		},
		diff.Target{
			Client:             rightClient,
			Label:              rightSide.Label,
			Profile:            rightSide.Profile,
			Index:              rightSide.Index,
			UnmatchedCCSPrefix: rightSide.UnmatchedCCSPrefix,
		},
		df.opts,
	)
	if err != nil {
		return err
	}

	if err := writeDiffReport(rt, rep); err != nil {
		return err
	}
	if rep.ExitCode != exitcode.OK {
		return exitcode.New(rep.ExitCode, "", nil)
	}
	return nil
}

func (rt *cliRuntime) globalOverrides(cmd *cobra.Command, authVals stdinResolvedAuth) config.Overrides {
	flags := cmd.Flags()
	return config.Overrides{
		Profile:       rt.profile,
		URL:           rt.url,
		CloudID:       rt.cloudID,
		User:          rt.user,
		UserSet:       flags.Changed("user"),
		Password:      authVals.password,
		PasswordSet:   authVals.passwordSet,
		APIKey:        authVals.apiKey,
		APIKeySet:     authVals.apiKeySet,
		Bearer:        authVals.bearer,
		BearerSet:     authVals.bearerSet,
		AWSSigV4:      rt.awsSigV4,
		AWSSigV4Set:   flags.Changed("aws-sigv4"),
		AWSRegion:     rt.awsRegion,
		AWSService:    rt.awsService,
		AWSProfile:    rt.awsProfile,
		CACert:        rt.cacert,
		Cert:          rt.cert,
		Key:           rt.key,
		Headers:       rt.headers,
		Insecure:      rt.insecure,
		InsecureSet:   flags.Changed("insecure"),
		Timeout:       rt.timeout,
		AllowWrite:    rt.allowWrite,
		AllowWriteSet: flags.Changed("allow-write"),
	}
}

func writeDiffReport(rt *cliRuntime, rep *diff.Report) error {
	if rt.useJSON() {
		return render.WriteJSON(rt.output(), rep)
	}
	if rt.shortFlag {
		_, err := rt.output().Write([]byte(render.DiffShort(rep, rt.styles())))
		return err
	}
	_, err := rt.output().Write([]byte(render.DiffText(rep, rt.styles())))
	return err
}
