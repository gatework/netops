package cachecmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/inventory"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/store/snapshot"
	"github.com/gatework/netops/v2/term"
)

// Factory constructs evidence commands using the application's environment resolver.
type Factory func(func(*cobra.Command) (Scope, error)) *cobra.Command

// Snapshots exposes immutable evidence sets recorded by cache import.
func Snapshots(resolve func(*cobra.Command) (Scope, error)) *cobra.Command {
	parent := &cobra.Command{Use: "snapshot", Short: "查看固定证据集"}
	list := &cobra.Command{Use: "list", Short: "列出环境中的快照 ID", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		s, err := resolve(cmd)
		if err != nil {
			return err
		}
		ids, err := snapshot.SetIDsAt(s.Profile.Storage().Snapshots)
		if err != nil {
			return err
		}
		if jsonOutput(cmd) {
			return cli.WriteCommandResult(cmd, ids, nil)
		}
		for _, id := range ids {
			if _, err = fmt.Fprintln(cmd.OutOrStdout(), id); err != nil {
				return err
			}
		}
		return nil
	}}
	show := &cobra.Command{Use: "show ID", Short: "核对快照的设备、证据摘要与完整性", Args: func(cmd *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(1)(cmd, args); err != nil {
			return err
		}
		return cli.ValidateSnapshotID(args[0])
	}, RunE: func(cmd *cobra.Command, args []string) error {
		s, err := resolve(cmd)
		if err != nil {
			return err
		}
		set, err := snapshot.OpenSetAt(cmd.Context(), s.Profile.Storage().Snapshots, args[0])
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: 找不到快照 %s", cli.ErrNoData, args[0])
		}
		if err != nil {
			return err
		}
		if set.Manifest.Environment != s.Profile.Name {
			return errors.New("快照环境不匹配")
		}
		return showSet(cmd.Context(), cmd, set)
	}}
	parent.AddCommand(list, show)
	return parent
}

type checkedMember struct {
	snapshot.Member
	Integrity string `json:"integrity"`
}

func showSet(ctx context.Context, cmd *cobra.Command, set *snapshot.Set) error {
	doc := struct {
		snapshot.Manifest
		Members []checkedMember `json:"members"`
	}{set.Manifest, make([]checkedMember, 0, len(set.Manifest.Members))}
	var incomplete error
	table := term.NewTable("设备", "地址", "导入状态", "正文校验", "摘要")
	for _, m := range set.Manifest.Members {
		if err := ctx.Err(); err != nil {
			return err
		}
		integrity := "unavailable"
		if m.Status == "available" || m.Status == "partial" {
			err := set.VerifyMember(ctx, m.Device.Mgmt)
			switch {
			case err == nil:
				integrity = "verified"
			case ctx.Err() != nil:
				return ctx.Err()
			case errors.Is(err, fs.ErrNotExist):
				integrity = "missing"
			case errors.Is(err, snapshot.ErrCorrupt):
				integrity = "corrupt"
			default:
				integrity = "unreadable"
			}
			if err != nil {
				incomplete = cli.ErrNoData
			}
		}
		doc.Members = append(doc.Members, checkedMember{m, integrity})
		table.Add(m.Device.ID, m.Device.Mgmt.String(), m.Status, integrity, string(m.Digest))
	}
	if jsonOutput(cmd) {
		return errors.Join(incomplete, cli.WriteCommandResult(cmd, doc, nil))
	}
	_, err := table.Render(cmd.OutOrStdout(), 0)
	return errors.Join(incomplete, err)
}

// Pinned resolves a snapshot ID in its named environment before replay.
func Pinned(ctx context.Context, env bootstrap.Env, selected, configured, id string) (*snapshot.Set, error) {
	if err := cli.ValidateSnapshotID(id); err != nil {
		return nil, err
	}
	profile, err := env.ReadEnvironment(ctx, selected, configured)
	if err != nil {
		return nil, err
	}
	if profile == nil {
		return nil, fmt.Errorf("%w: 请先指定快照所属环境", cli.ErrUsage)
	}
	members, err := inventory.ReadFile(ctx, profile.Inventory)
	if err != nil {
		return nil, err
	}
	return snapshot.OpenBoundSetAt(ctx, profile.Storage().Snapshots, profile.Name, id, members)
}
