package main

import (
	"context"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/render"
)

func newNodesCmd(rt *cliRuntime) *cobra.Command {
	var (
		nodeName    string
		threadPools bool
		hotThreads  bool
		activeOnly  bool
	)

	cmd := &cobra.Command{
		Use:   "nodes",
		Short: "Inspect cluster nodes, thread-pool queues/rejections, and hot threads",
		Example: `  es9s nodes
  es9s nodes --thread-pools --active --json
  es9s nodes --hot-threads`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			switch {
			case threadPools && hotThreads:
				return runNodesCombined(ctx, c, rt, nodeName, activeOnly)
			case threadPools:
				return runNodesThreadPools(ctx, c, rt, nodeName, activeOnly)
			case hotThreads:
				return runNodesHotThreads(ctx, c, rt, nodeName)
			default:
				return runNodesSummary(ctx, c, rt, nodeName)
			}
		},
	}

	cmd.Flags().StringVar(&nodeName, "node", "", "Filter output to a specific node name")
	cmd.Flags().BoolVar(&threadPools, "thread-pools", false, "Inspect _cat/thread_pool queue and rejected counts")
	cmd.Flags().BoolVar(&hotThreads, "hot-threads", false, "Inspect _nodes/hot_threads CPU stacks")
	cmd.Flags().BoolVar(&activeOnly, "active", false, "With --thread-pools, include only pools with active, queued, or rejected tasks")
	return cmd
}

func filterActiveThreadPools(pools []client.ThreadPoolInfo) []client.ThreadPoolInfo {
	out := make([]client.ThreadPoolInfo, 0, len(pools))
	for _, tp := range pools {
		if tp.Active > 0 || tp.Queue > 0 || tp.Rejected > 0 {
			out = append(out, tp)
		}
	}
	return out
}

func runNodesCombined(ctx context.Context, c *client.Client, rt *cliRuntime, nodeName string, activeOnly bool) error {
	nodes, err := fetchFilteredNodes(ctx, c, nodeName)
	if err != nil {
		return err
	}
	pools, err := c.CatThreadPool(ctx, nodeName)
	if err != nil {
		return err
	}
	if activeOnly {
		pools = filterActiveThreadPools(pools)
	}
	hot, err := c.NodeHotThreads(ctx, nodeName)
	if err != nil {
		return err
	}
	if rt.useJSON() {
		return render.WriteJSON(rt.output(), map[string]any{
			"nodes":        nodes,
			"thread_pools": pools,
			"hot_threads":  hot,
		})
	}
	st := rt.styles()
	if rt.shortFlag {
		out := render.NodesShort(nodes, st) + "\n" + render.ThreadPoolsShort(pools, st) + "\n" + render.HotThreadsShort(hot, st)
		_, werr := rt.output().Write([]byte(out))
		return werr
	}
	out := render.NodesText(nodes, st) + "\n" + render.ThreadPoolsText(pools, st) + "\n" + render.HotThreadsText(hot, st)
	_, werr := rt.output().Write([]byte(out))
	return werr
}

func runNodesThreadPools(ctx context.Context, c *client.Client, rt *cliRuntime, nodeName string, activeOnly bool) error {
	pools, err := c.CatThreadPool(ctx, nodeName)
	if err != nil {
		return err
	}
	if activeOnly {
		pools = filterActiveThreadPools(pools)
	}
	return writeFormattedOutput(rt, pools, render.ThreadPoolsShort(pools, rt.styles()), render.ThreadPoolsText(pools, rt.styles()))
}

func runNodesHotThreads(ctx context.Context, c *client.Client, rt *cliRuntime, nodeName string) error {
	hot, err := c.NodeHotThreads(ctx, nodeName)
	if err != nil {
		return err
	}
	return writeFormattedOutput(rt, hot, render.HotThreadsShort(hot, rt.styles()), render.HotThreadsText(hot, rt.styles()))
}

func runNodesSummary(ctx context.Context, c *client.Client, rt *cliRuntime, nodeName string) error {
	nodes, err := fetchFilteredNodes(ctx, c, nodeName)
	if err != nil {
		return err
	}
	return writeFormattedOutput(rt, nodes, render.NodesShort(nodes, rt.styles()), render.NodesText(nodes, rt.styles()))
}

func writeFormattedOutput(rt *cliRuntime, jsonVal any, shortText, fullText string) error {
	if rt.useJSON() {
		return render.WriteJSON(rt.output(), jsonVal)
	}
	if rt.shortFlag {
		_, err := rt.output().Write([]byte(shortText))
		return err
	}
	_, err := rt.output().Write([]byte(fullText))
	return err
}

func fetchFilteredNodes(ctx context.Context, c *client.Client, nodeFilter string) ([]client.NodeInfo, error) {
	nodes, err := c.CatNodes(ctx)
	if err != nil {
		return nil, err
	}
	shards, _ := c.CatShards(ctx, "")
	counts := make(map[string]int, len(nodes))
	for _, sh := range shards {
		if sh.Node != "" {
			counts[sh.Node]++
		}
	}

	filter := strings.TrimSpace(nodeFilter)
	out := make([]client.NodeInfo, 0, len(nodes))
	for i := range nodes {
		nodes[i].ShardCount = counts[nodes[i].Name]
		if filter != "" && !strings.EqualFold(nodes[i].Name, filter) {
			continue
		}
		out = append(out, nodes[i])
	}
	return out, nil
}
