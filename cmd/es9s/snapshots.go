package main

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
)

func newSnapshotsCmd(rt *cliRuntime) *cobra.Command {
	var (
		repo       string
		failedOnly bool
		limit      int
	)

	cmd := &cobra.Command{
		Use:   "snapshots [repository]",
		Short: "List snapshot repositories and recent cluster snapshots",
		Example: `  es9s snapshots
  es9s snapshots prod-s3 --limit 10
  es9s snapshots --failed --short
  es9s snapshots --repo prod-s3 --json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 0 {
				return exitcode.New(exitcode.BadRequest, "--limit must be >= 0", nil)
			}
			targetRepo, err := resolveTargetFlagOrArg(cmd, args, "repo", repo)
			if err != nil {
				return err
			}

			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			defer c.Close()

			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			allRepos, err := c.SnapshotRepos(ctx)
			if err != nil {
				return err
			}

			repos := allRepos
			if targetRepo != "" {
				repos = filterSnapshotRepos(allRepos, targetRepo)
				if isExplicitSingleRepo(targetRepo) && len(repos) == 0 {
					return exitcode.New(exitcode.BadRequest, fmt.Sprintf("snapshot repository %q not found", targetRepo), nil)
				}
			}

			var snaps []client.SnapshotInfo
			if len(repos) > 0 {
				snaps, err = c.SnapshotsForRepos(ctx, repos)
				if err != nil {
					return err
				}
			}

			if failedOnly {
				filtered := make([]client.SnapshotInfo, 0, len(snaps))
				for _, s := range snaps {
					if render.IsFailedSnapshotStatus(s.Status) {
						filtered = append(filtered, s)
					}
				}
				snaps = filtered
			}

			client.SortSnapshotsNewestFirst(snaps)
			if limit > 0 && len(snaps) > limit {
				snaps = snaps[:limit]
			}

			res := render.NewSnapshotsResult(repos, snaps)
			if rt.useJSON() {
				return render.WriteJSON(rt.output(), res)
			}
			if rt.shortFlag {
				_, werr := rt.output().Write([]byte(render.SnapshotsShort(res.Repositories, res.Snapshots, rt.styles())))
				return werr
			}
			_, werr := rt.output().Write([]byte(render.SnapshotsText(res.Repositories, res.Snapshots, rt.styles())))
			return werr
		},
	}

	cmd.Flags().StringVar(&repo, "repo", "", "Optional snapshot repository name or pattern")
	cmd.Flags().BoolVar(&failedOnly, "failed", false, "Show only FAILED, PARTIAL, or INCOMPATIBLE snapshots")
	cmd.Flags().IntVar(&limit, "limit", 25, "Maximum snapshots to return (0 for all)")
	return cmd
}

func isExplicitSingleRepo(target string) bool {
	trimmed := strings.TrimSpace(target)
	return trimmed != "" && trimmed != "_all" && !strings.ContainsAny(trimmed, "*?[,")
}

func filterSnapshotRepos(repos []client.SnapshotRepo, target string) []client.SnapshotRepo {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" || trimmed == "_all" || trimmed == "*" {
		return repos
	}
	patterns := strings.Split(trimmed, ",")
	out := make([]client.SnapshotRepo, 0, len(repos))
	for _, r := range repos {
		if matchAnyRepoPattern(r.Name, patterns) {
			out = append(out, r)
		}
	}
	return out
}

func matchAnyRepoPattern(repoName string, patterns []string) bool {
	cand := strings.ToLower(strings.TrimSpace(repoName))
	for _, p := range patterns {
		pat := strings.ToLower(strings.TrimSpace(p))
		if pat == "" {
			continue
		}
		if pat == "_all" || pat == "*" || cand == pat {
			return true
		}
		if strings.ContainsAny(pat, "*?[") {
			if ok, err := path.Match(pat, cand); err == nil && ok {
				return true
			}
		}
	}
	return false
}
