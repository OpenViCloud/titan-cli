package vm

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

// newSnapshot is `vm snapshot`: copies of a VM's disk at one moment; a revert puts the VM back to one
// (titan-ops features/vm/design.md#vm-snapshot).
func newSnapshot(deps *command.Deps) *cobra.Command {
	snapshot := &cobra.Command{
		Use:   "snapshot",
		Short: "Snapshots of a VM",
	}
	snapshot.AddCommand(newSnapshotList(deps), newSnapshotCreate(deps), newSnapshotDelete(deps), newSnapshotRevert(deps))
	return snapshot
}

func newSnapshotList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list <vm name or id>",
		Short: "List the snapshots of a VM",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			vmId, _, err := Resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			snapshots, err := listSnapshots(cmd.Context(), client, vmId)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, snapshot := range snapshots {
				rows = append(rows, []string{output.Text(snapshot.Name), output.Text(snapshot.Id), output.Word(snapshot.Status),
					output.Time(snapshot.CreatedAt)})
			}
			return deps.Printer.Table([]string{"NAME", "ID", "STATUS", "CREATED"}, rows, snapshots)
		},
	}
}

func newSnapshotCreate(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	create := &cobra.Command{
		Use:   "create <vm name or id> <snapshot name>",
		Short: "Take a snapshot of a VM",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			vmId, vmName, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			name := args[1]
			params := &api.TitanInfrastructureEndpointsVmSnapshotsCreateSnapshotEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			var created *api.CreateVmSnapshotCommandResult
			err = command.SendAgainWhileLost(deps.Clock, http.StatusAccepted, func() (*http.Response, []byte, error) {
				response, err := client.TitanInfrastructureEndpointsVmSnapshotsCreateSnapshotEndpointWithResponse(ctx, vmId, params, api.CreateSnapshotBody{Name: name})
				if err != nil {
					return nil, nil, err
				}
				created = response.JSON202
				return response.HTTPResponse, response.Body, nil
			})
			if err != nil {
				return err
			}
			id := *created.SnapshotId
			if !flags.wait {
				deps.Printer.Message("Creating snapshot %s of VM %s.", name, vmName)
				return deps.Printer.Object([]output.Field{{Name: "ID", Value: id}}, created)
			}
			deps.Printer.Message("Creating snapshot %s of VM %s, waiting until it is Available...", name, vmName)
			last, err := settleSnapshot(ctx, deps, client, vmId, vmName, id, name, api.VmSnapshotStatusCreating, flags)
			if err != nil {
				return err
			}
			if last == nil {
				return fmt.Errorf("snapshot %s is no longer listed: the request did not complete", name)
			}
			if last.RequestFailureReason != nil {
				return fmt.Errorf("the request for snapshot %s failed: %s", name, *last.RequestFailureReason)
			}
			if *last.Status != api.VmSnapshotStatusAvailable {
				return fmt.Errorf("snapshot %s is %s, not Available: the request did not complete", name, output.Word(last.Status))
			}
			return deps.Printer.Object([]output.Field{
				{Name: "ID", Value: output.Text(last.Id)},
				{Name: "Name", Value: output.Text(last.Name)},
				{Name: "Status", Value: output.Word(last.Status)},
				{Name: "Created", Value: output.Time(last.CreatedAt)},
			}, last)
		},
	}
	flags.add(create)
	return create
}

func newSnapshotDelete(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	var yes bool
	remove := &cobra.Command{
		Use:   "delete <vm name or id> <snapshot name or id>",
		Short: "Delete a snapshot of a VM",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			vmId, vmName, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			snapshot, err := resolveSnapshot(ctx, client, vmId, vmName, args[1])
			if err != nil {
				return err
			}
			name := output.Text(snapshot.Name)
			if !yes && !deps.Confirm(fmt.Sprintf("Delete snapshot %s of VM %s?", name, vmName)) {
				return fmt.Errorf("the snapshot was not deleted")
			}
			response, err := client.TitanInfrastructureEndpointsVmSnapshotsDeleteSnapshotEndpointWithResponse(ctx, vmId, *snapshot.Id)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if !flags.wait {
				deps.Printer.Message("Request to delete snapshot %s sent.", name)
				return nil
			}
			deps.Printer.Message("Request to delete snapshot %s sent, waiting until it is deleted...", name)
			last, err := settleSnapshot(ctx, deps, client, vmId, vmName, *snapshot.Id, name, api.VmSnapshotStatusDeleting, flags)
			if err != nil {
				return err
			}
			if last == nil {
				deps.Printer.Message("Snapshot %s deleted.", name)
				return nil
			}
			if last.RequestFailureReason != nil {
				return fmt.Errorf("the request to delete snapshot %s failed: %s", name, *last.RequestFailureReason)
			}
			return fmt.Errorf("snapshot %s is %s, not deleted: the request did not complete", name, output.Word(last.Status))
		},
	}
	flags.add(remove)
	remove.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return remove
}

func newSnapshotRevert(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	var yes bool
	revert := &cobra.Command{
		Use:   "revert <vm name or id> <snapshot name or id>",
		Short: "Put a VM back to a snapshot",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			vmId, vmName, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			snapshot, err := resolveSnapshot(ctx, client, vmId, vmName, args[1])
			if err != nil {
				return err
			}
			name := output.Text(snapshot.Name)
			if !yes && !deps.Confirm(fmt.Sprintf("Revert VM %s to snapshot %s? What the VM wrote after the snapshot is lost.", vmName, name)) {
				return fmt.Errorf("the VM was not reverted")
			}
			response, err := client.TitanInfrastructureEndpointsVmSnapshotsRevertSnapshotEndpointWithResponse(ctx, vmId, *snapshot.Id)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if !flags.wait {
				deps.Printer.Message("Request to revert VM %s to snapshot %s sent.", vmName, name)
				return nil
			}
			deps.Printer.Message("Request to revert VM %s to snapshot %s sent, waiting until it is done...", vmName, name)
			last, err := settleSnapshot(ctx, deps, client, vmId, vmName, *snapshot.Id, name, api.VmSnapshotStatusReverting, flags)
			if err != nil {
				return err
			}
			if last == nil {
				return fmt.Errorf("snapshot %s is no longer listed: the request did not complete", name)
			}
			if last.RequestFailureReason != nil {
				return fmt.Errorf("the request to revert VM %s failed: %s", vmName, *last.RequestFailureReason)
			}
			if *last.Status != api.VmSnapshotStatusAvailable {
				return fmt.Errorf("snapshot %s is %s, not Available: the request did not complete", name, output.Word(last.Status))
			}
			deps.Printer.Message("VM %s reverted to snapshot %s.", vmName, name)
			return nil
		},
	}
	flags.add(revert)
	revert.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return revert
}

// settleSnapshot reads the snapshot until it is no longer listed or no longer in busy, and returns the last read, nil
// when no longer listed. A snapshot keeps the reason of its last failed request until a request ends done, so while
// busy an earlier reason may show; once settled, a reason is this request's failure.
func settleSnapshot(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, vmId string, vmName string, id string, name string, busy api.VmSnapshotStatus, flags waitFlags) (*api.VmSnapshotQueryResult, error) {
	read := func(ctx context.Context) (*api.VmSnapshotQueryResult, error) {
		snapshots, err := listSnapshots(ctx, client, vmId)
		if err != nil {
			return nil, err
		}
		for i := range snapshots {
			if snapshots[i].Id != nil && *snapshots[i].Id == id {
				return &snapshots[i], nil
			}
		}
		return nil, nil
	}
	last, err := command.Settle(ctx, deps.Clock, flags.timeout, read, func(snapshot *api.VmSnapshotQueryResult) bool {
		return snapshot.Status == nil || *snapshot.Status == busy
	})
	if errors.Is(err, wait.ErrTimeout) {
		return nil, fmt.Errorf("snapshot %s is still %s after %s, check it with `openvicloud vm snapshot list %s`",
			name, output.Word(last.Status), flags.timeout, vmName)
	}
	return last, err
}

func listSnapshots(ctx context.Context, client *api.ClientWithResponses, vmId string) ([]api.VmSnapshotQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsVmSnapshotsListSnapshotsEndpointWithResponse(ctx, vmId)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

func resolveSnapshot(ctx context.Context, client *api.ClientWithResponses, vmId string, vmName string, nameOrId string) (api.VmSnapshotQueryResult, error) {
	snapshots, err := listSnapshots(ctx, client, vmId)
	if err != nil {
		return api.VmSnapshotQueryResult{}, err
	}
	for _, snapshot := range snapshots {
		if snapshot.Id == nil {
			continue
		}
		if *snapshot.Id == nameOrId || (snapshot.Name != nil && *snapshot.Name == nameOrId) {
			return snapshot, nil
		}
	}
	return api.VmSnapshotQueryResult{}, fmt.Errorf("no snapshot named %q on VM %s: see `openvicloud vm snapshot list %s`", nameOrId, vmName, vmName)
}
