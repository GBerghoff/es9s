package main

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"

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
		Short: "List snapshot repositories, SLM policies, uncovered user indices, and recent snapshots",
		Long: `List registered snapshot repositories, Snapshot Lifecycle Management (SLM) policy
status, uncovered user indices, and recent or failed cluster snapshots.
Uncovered user indices are computed when listing all repositories without --failed.`,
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

			var (
				allRepos []client.SnapshotRepo
				reposErr error
				slmInfo  *client.SLMInfo
				allIdx   []client.IndexInfo
				wg       sync.WaitGroup
			)
			wantUncovered := targetRepo == "" && !failedOnly
			wg.Add(2)
			go func() {
				defer wg.Done()
				allRepos, reposErr = c.SnapshotRepos(ctx)
			}()
			go func() {
				defer wg.Done()
				slmInfo, _ = c.SLMDetails(ctx)
			}()
			if wantUncovered {
				wg.Add(1)
				go func() {
					defer wg.Done()
					allIdx, _ = c.CatIndices(ctx, "")
				}()
			}
			wg.Wait()

			if reposErr != nil {
				return reposErr
			}

			repos := allRepos
			if targetRepo != "" {
				repos = filterSnapshotRepos(allRepos, targetRepo)
				if isExplicitSingleRepo(targetRepo) && len(repos) == 0 {
					return exitcode.New(exitcode.BadRequest, fmt.Sprintf("snapshot repository %q not found", targetRepo), nil)
				}
			}

			var allSnaps []client.SnapshotInfo
			if len(repos) > 0 {
				allSnaps, err = c.SnapshotsForRepos(ctx, repos)
				if err != nil {
					return err
				}
			}

			snaps := allSnaps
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
			res.SLM = slmInfo
			if wantUncovered {
				res.UncoveredIndices = computeUncoveredUserIndices(allIdx, allSnaps)
			}
			if rt.useJSON() {
				return rt.writeJSON(res)
			}
			if rt.shortFlag {
				_, werr := rt.output().Write([]byte(render.SnapshotsShortResult(res, rt.styles())))
				return werr
			}
			_, werr := rt.output().Write([]byte(render.SnapshotsTextResult(res, rt.styles())))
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

func computeUncoveredUserIndices(indices []client.IndexInfo, snaps []client.SnapshotInfo) []string {
	if len(indices) == 0 {
		return nil
	}
	var userIndices []string
	for _, idx := range indices {
		name := strings.TrimSpace(idx.Index)
		if name == "" || client.IsSystemIndex(name) {
			continue
		}
		userIndices = append(userIndices, name)
	}
	if len(userIndices) == 0 {
		return nil
	}
	if len(snaps) == 0 {
		sort.Strings(userIndices)
		return userIndices
	}

	hasAnyDetail := false
	covered := make(map[string]bool)
	coveredStreams := make(map[string]bool)
	for _, s := range snaps {
		if len(s.IndexNames) > 0 || len(s.DataStreams) > 0 {
			hasAnyDetail = true
		}
		upper := strings.ToUpper(strings.TrimSpace(s.Status))
		if upper != "SUCCESS" && upper != "PARTIAL" {
			continue
		}
		failedInSnap := make(map[string]bool, len(s.Failures)+len(s.FailedIndices))
		for _, f := range s.Failures {
			failedInSnap[strings.TrimSpace(f.Index)] = true
		}
		for _, fi := range s.FailedIndices {
			failedInSnap[strings.TrimSpace(fi)] = true
		}
		for _, idxName := range s.IndexNames {
			if !failedInSnap[idxName] {
				covered[idxName] = true
			}
		}
		for _, ds := range s.DataStreams {
			if cleanDS := strings.TrimSpace(ds); cleanDS != "" {
				coveredStreams[cleanDS] = true
			}
		}
	}
	if !hasAnyDetail {
		return nil
	}

	var uncovered []string
	for _, name := range userIndices {
		if covered[name] || isBackedByCoveredDataStream(name, coveredStreams) {
			continue
		}
		uncovered = append(uncovered, name)
	}
	sort.Strings(uncovered)
	return uncovered
}

func isBackedByCoveredDataStream(indexName string, coveredStreams map[string]bool) bool {
	if len(coveredStreams) == 0 || !strings.HasPrefix(indexName, ".ds-") {
		return false
	}
	for ds := range coveredStreams {
		if strings.HasPrefix(indexName, ".ds-"+ds+"-") {
			return true
		}
	}
	return false
}
