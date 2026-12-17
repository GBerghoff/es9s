package main

import (
	"context"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/render"
)

func newTasksCmd(rt *cliRuntime) *cobra.Command {
	var (
		nodeName string
		action   string
	)

	cmd := &cobra.Command{
		Use:   "tasks",
		Short: "List running cluster tasks sorted longest-first",
		Example: `  es9s tasks
  es9s tasks --action search --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			tasks, err := c.CatTasks(ctx)
			if err != nil {
				return err
			}

			nodeFilter := strings.TrimSpace(nodeName)
			actionFilter := strings.ToLower(strings.TrimSpace(action))
			filtered := make([]client.TaskInfo, 0, len(tasks))
			for _, t := range tasks {
				if nodeFilter != "" && !strings.EqualFold(t.Node, nodeFilter) {
					continue
				}
				if actionFilter != "" && !strings.Contains(strings.ToLower(t.Action), actionFilter) {
					continue
				}
				filtered = append(filtered, t)
			}

			if rt.useJSON() {
				return render.WriteJSON(rt.output(), filtered)
			}
			if rt.shortFlag {
				_, werr := rt.output().Write([]byte(render.TasksShort(filtered, rt.styles())))
				return werr
			}
			_, werr := rt.output().Write([]byte(render.TasksText(filtered, rt.styles())))
			return werr
		},
	}

	cmd.Flags().StringVar(&nodeName, "node", "", "Filter tasks to a specific node name")
	cmd.Flags().StringVar(&action, "action", "", "Filter tasks by action substring (e.g. search, reindex)")
	return cmd
}
