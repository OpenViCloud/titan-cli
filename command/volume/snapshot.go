package volume

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

// newSnapshot is `volume snapshot`: copies of a volume at one moment, kept with the volume; a restore makes a new
// volume from one (titan-ops features/volume/design.md#volume-snapshot).
func newSnapshot(deps *command.Deps) *cobra.Command {
	snapshot := &cobra.Command{
		Use:   "snapshot",
		Short: "Snapshots of a volume",
	}
	snapshot.AddCommand(newSnapshotList(deps), newSnapshotCreate(deps), newSnapshotDelete(deps), newSnapshotRestore(deps))
	return snapshot
}

func newSnapshotList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list <volume name or id>",
		Short: "List the snapshots of a volume",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			volume, err := Resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			snapshots, err := listSnapshots(cmd.Context(), client, *volume.Id)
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
		Use:   "create <volume name or id> <snapshot name>",
		Short: "Take a snapshot of a volume",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			volume, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			name := args[1]
			params := &api.TitanInfrastructureEndpointsVolumeSnapshotsCreateVolumeSnapshotEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			var created *api.CreateVolumeSnapshotCommandResult
			err = command.SendAgainWhileLost(deps.Clock, http.StatusAccepted, func() (*http.Response, []byte, error) {
				response, err := client.TitanInfrastructureEndpointsVolumeSnapshotsCreateVolumeSnapshotEndpointWithResponse(ctx, *volume.Id, params, api.CreateVolumeSnapshotBody{Name: name})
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
				deps.Printer.Message("Creating snapshot %s of volume %s.", name, output.Text(volume.Name))
				return deps.Printer.Object([]output.Field{{Name: "ID", Value: id}}, created)
			}
			deps.Printer.Message("Creating snapshot %s of volume %s, waiting until it is Available...", name, output.Text(volume.Name))
			last, err := settleSnapshot(ctx, deps, client, volume, id, name, api.VolumeSnapshotStatusCreating, flags.timeout)
			if err != nil {
				return err
			}
			if last == nil {
				return fmt.Errorf("snapshot %s is no longer listed: the request did not complete", name)
			}
			if last.RequestFailureReason != nil {
				return fmt.Errorf("the request for snapshot %s failed: %s", name, *last.RequestFailureReason)
			}
			if *last.Status != api.VolumeSnapshotStatusAvailable {
				return fmt.Errorf("snapshot %s is %s, not Available: the request did not complete", name, output.Word(last.Status))
			}
			return printSnapshot(deps, last)
		},
	}
	flags.add(create)
	return create
}

func newSnapshotDelete(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	var yes bool
	remove := &cobra.Command{
		Use:   "delete <volume name or id> <snapshot name or id>",
		Short: "Delete a snapshot of a volume",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			volume, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			snapshot, err := resolveSnapshot(ctx, client, volume, args[1])
			if err != nil {
				return err
			}
			name := output.Text(snapshot.Name)
			if !yes && !deps.Confirm(fmt.Sprintf("Delete snapshot %s of volume %s?", name, output.Text(volume.Name))) {
				return fmt.Errorf("the snapshot was not deleted")
			}
			response, err := client.TitanInfrastructureEndpointsVolumeSnapshotsDeleteVolumeSnapshotEndpointWithResponse(ctx, *volume.Id, *snapshot.Id)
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
			last, err := settleSnapshot(ctx, deps, client, volume, *snapshot.Id, name, api.VolumeSnapshotStatusDeleting, flags.timeout)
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

func newSnapshotRestore(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	restore := &cobra.Command{
		Use:   "restore <volume name or id> <snapshot name or id> <new volume name>",
		Short: "Make a new volume from a snapshot (the volume itself is left as it is)",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			volume, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			snapshot, err := resolveSnapshot(ctx, client, volume, args[1])
			if err != nil {
				return err
			}
			name := args[2]
			params := &api.TitanInfrastructureEndpointsVolumeSnapshotsRestoreVolumeSnapshotEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			var created *api.RestoreVolumeSnapshotCommandResult
			err = command.SendAgainWhileLost(deps.Clock, http.StatusAccepted, func() (*http.Response, []byte, error) {
				response, err := client.TitanInfrastructureEndpointsVolumeSnapshotsRestoreVolumeSnapshotEndpointWithResponse(ctx, *volume.Id, *snapshot.Id, params, api.RestoreVolumeSnapshotBody{Name: name})
				if err != nil {
					return nil, nil, err
				}
				created = response.JSON202
				return response.HTTPResponse, response.Body, nil
			})
			if err != nil {
				return err
			}
			id := *created.NewVolumeId
			if !flags.wait {
				deps.Printer.Message("Restoring snapshot %s into new volume %s.", output.Text(snapshot.Name), name)
				return deps.Printer.Object([]output.Field{{Name: "ID", Value: id}}, created)
			}
			deps.Printer.Message("Restoring snapshot %s into new volume %s, waiting until it is Available...", output.Text(snapshot.Name), name)
			restored, err := waitUntilCreated(ctx, deps, client, id, name, flags.timeout)
			if err != nil {
				return err
			}
			return printVolume(deps, restored)
		},
	}
	flags.add(restore)
	return restore
}

// settleSnapshot reads the snapshot like settle reads a volume: a snapshot also keeps the reason of its last failed
// request until a request ends done.
func settleSnapshot(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, volume api.VolumeQueryResult, id string, name string, busy api.VolumeSnapshotStatus, timeout time.Duration) (*api.VolumeSnapshotQueryResult, error) {
	read := func(ctx context.Context) (*api.VolumeSnapshotQueryResult, error) {
		snapshots, err := listSnapshots(ctx, client, *volume.Id)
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
	last, err := command.Settle(ctx, deps.Clock, timeout, read, func(snapshot *api.VolumeSnapshotQueryResult) bool {
		return snapshot.Status == nil || *snapshot.Status == busy
	})
	if errors.Is(err, wait.ErrTimeout) {
		return nil, fmt.Errorf("snapshot %s is still %s after %s, check it with `openvicloud volume snapshot list %s`",
			name, output.Word(last.Status), timeout, output.Text(volume.Name))
	}
	return last, err
}

func printSnapshot(deps *command.Deps, snapshot *api.VolumeSnapshotQueryResult) error {
	fields := []output.Field{
		{Name: "ID", Value: output.Text(snapshot.Id)},
		{Name: "Name", Value: output.Text(snapshot.Name)},
		{Name: "Status", Value: output.Word(snapshot.Status)},
		{Name: "Created", Value: output.Time(snapshot.CreatedAt)},
	}
	return deps.Printer.Object(fields, snapshot)
}

func listSnapshots(ctx context.Context, client *api.ClientWithResponses, volumeId string) ([]api.VolumeSnapshotQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsVolumeSnapshotsListVolumeSnapshotsEndpointWithResponse(ctx, volumeId)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

func resolveSnapshot(ctx context.Context, client *api.ClientWithResponses, volume api.VolumeQueryResult, nameOrId string) (api.VolumeSnapshotQueryResult, error) {
	snapshots, err := listSnapshots(ctx, client, *volume.Id)
	if err != nil {
		return api.VolumeSnapshotQueryResult{}, err
	}
	for _, snapshot := range snapshots {
		if snapshot.Id == nil {
			continue
		}
		if *snapshot.Id == nameOrId || (snapshot.Name != nil && *snapshot.Name == nameOrId) {
			return snapshot, nil
		}
	}
	volumeName := output.Text(volume.Name)
	return api.VolumeSnapshotQueryResult{}, fmt.Errorf("no snapshot named %q on volume %s: see `openvicloud volume snapshot list %s`", nameOrId, volumeName, volumeName)
}
