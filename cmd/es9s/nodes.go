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
	)

	cmd := &cobra.Command{
		Use:   "nodes",
		Short: "Inspect cluster nodes, thread-pool queues/rejections, and hot threads",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			if threadPools && hotThreads {
				nodes, err := fetchFilteredNodes(ctx, c, nodeName)
				if err != nil {
					return err
				}
				pools, err := c.CatThreadPool(ctx, nodeName)
				if err != nil {
					return err
				}
				hot, err := c.NodeHotThreads(ctx, nodeName)
				if err != nil {
					return err
				}
				if rt.useJSON() {
					return render.WriteJSON(rt.stdout, map[string]any{
						"nodes":        nodes,
						"thread_pools": pools,
						"hot_threads":  hot,
					})
				}
				st := rt.styles()
				out := render.NodesText(nodes, st) + "\n" + render.ThreadPoolsText(pools, st) + "\n" + render.HotThreadsText(hot, st)
				_, werr := cmd.OutOrStdout().Write([]byte(out))
				return werr
			}

			if threadPools {
				pools, err := c.CatThreadPool(ctx, nodeName)
				if err != nil {
					return err
				}
				if rt.useJSON() {
					return render.WriteJSON(rt.stdout, pools)
				}
				_, werr := cmd.OutOrStdout().Write([]byte(render.ThreadPoolsText(pools, rt.styles())))
				return werr
			}

			if hotThreads {
				hot, err := c.NodeHotThreads(ctx, nodeName)
				if err != nil {
					return err
				}
				if rt.useJSON() {
					return render.WriteJSON(rt.stdout, hot)
				}
				_, werr := cmd.OutOrStdout().Write([]byte(render.HotThreadsText(hot, rt.styles())))
				return werr
			}

			nodes, err := fetchFilteredNodes(ctx, c, nodeName)
			if err != nil {
				return err
			}
			if rt.useJSON() {
				return render.WriteJSON(rt.stdout, nodes)
			}
			_, werr := cmd.OutOrStdout().Write([]byte(render.NodesText(nodes, rt.styles())))
			return werr
		},
	}

	cmd.Flags().StringVar(&nodeName, "node", "", "Filter output to a specific node name")
	cmd.Flags().BoolVar(&threadPools, "thread-pools", false, "Inspect _cat/thread_pool queue and rejected counts")
	cmd.Flags().BoolVar(&hotThreads, "hot-threads", false, "Inspect _nodes/hot_threads CPU stacks")
	return cmd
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
