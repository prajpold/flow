package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/prajpold/flow/internal/api"
)

func (a *app) sandboxCommand() *cobra.Command {
	var force bool
	reset := command("reset [--force]", "creates the sandbox again and rebuilds the tasks from flow's clones", 0, 0,
		func(ctx context.Context, _ []string) error { return a.sandboxReset(ctx, force) })
	reset.Flags().BoolVar(&force, "force", false, "drops work that is only in the sandbox")
	return group("sandbox", "shows, stops or rebuilds the sandbox shared by all tasks",
		command("status", "shows the resources and the tasks of the sandbox", 0, 0, a.sandboxStatus),
		command("stop", "stops the sandbox when no task works", 0, 0, a.sandboxStop),
		reset,
	)
}

func (a *app) sandboxStatus(ctx context.Context, _ []string) error {
	var s api.SandboxStatus
	if err := a.call(ctx, api.CallSandbox, nil, &s); err != nil {
		return err
	}
	switch {
	case !s.Found && len(s.Tasks) > 0:
		fmt.Fprintln(a.out, "The sandbox is gone. Build it again with its tasks: flow sandbox reset")
	case !s.Found:
		fmt.Fprintln(a.out, "There is no sandbox yet. The first flow plan or flow login creates it.")
	default:
		i := s.Info
		fmt.Fprintf(a.out, "Sandbox %s: %s\n", i.Name, s.State)
		fmt.Fprintf(a.out, "  %s of memory, %d CPUs, disks of %s and %s for Docker, Claude Code %s\n", i.Memory, i.CPUs, i.Disk, i.DockerDisk, i.ClaudeVersion)
		if s.Free > 0 {
			fmt.Fprintf(a.out, "  %d GB of disk space is free\n", s.Free>>30)
		}
		if s.Changed {
			fmt.Fprintln(a.out, "  The configuration has other resources. Use them with: flow sandbox reset")
		}
	}
	working := map[string]bool{}
	for _, slug := range s.Working {
		working[slug] = true
	}
	for _, st := range s.Tasks {
		mark := " "
		if working[st.Slug] {
			mark = "*"
		}
		fmt.Fprintf(a.out, "%s %s  %s  ports from %d\n", mark, st.Slug, st.Label(), st.PortBase)
	}
	return nil
}

func (a *app) sandboxStop(ctx context.Context, _ []string) error {
	if err := a.needTerminal("sandbox stop"); err != nil {
		return err
	}
	if err := a.confirm(ctx, "Stop the sandbox? Everything that runs in it ends, files stay."); err != nil {
		return err
	}
	if err := a.result(ctx, api.KindSandboxStop, nil, nil); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "The sandbox is stopped. The next work starts it again.")
	return nil
}

func (a *app) sandboxReset(ctx context.Context, force bool) error {
	if err := a.needTerminal("sandbox reset"); err != nil {
		return err
	}
	question := "Remove the sandbox and build it again? Imported commits stay, packages installed by hand and Docker data are lost."
	if force {
		question = "Remove the sandbox together with all changes and commits that flow did not import, and build it again?"
	}
	if err := a.confirm(ctx, question); err != nil {
		return err
	}
	if err := a.result(ctx, api.KindSandboxReset, api.Forced{Force: force}, nil); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "The sandbox is ready.")
	return nil
}
