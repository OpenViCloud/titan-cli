// Package volume is `openvicloud volume`: the tenant's volumes, disks of their own that a VM of the same cluster
// mounts, and their snapshots (titan-ops features/volume/design.md#volume-independent-resource).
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
	vmcmd "github.com/OpenViCloud/titan-cli/command/vm"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

const defaultTimeout = 10 * time.Minute

func New(deps *command.Deps) *cobra.Command {
	volume := &cobra.Command{
		Use:   "volume",
		Short: "Your volumes and their snapshots",
	}
	volume.AddCommand(newList(deps), newCreate(deps), newAttach(deps), newDetach(deps), newDelete(deps), newOffering(deps), newSnapshot(deps))
	return volume
}

type waitFlags struct {
	wait    bool
	timeout time.Duration
}

func (w *waitFlags) add(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&w.wait, "wait", false, "wait until the request is done")
	cmd.Flags().DurationVar(&w.timeout, "timeout", defaultTimeout, "how long --wait waits")
}

func newList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your volumes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			volumes, err := list(cmd.Context(), client)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, volume := range volumes {
				rows = append(rows, []string{output.Text(volume.Name), output.Text(volume.Id), output.Text(volume.ClusterId),
					output.Word(volume.Status), output.Int(volume.SizeGb), output.Text(volume.VolumeOfferingId),
					output.Text(volume.CurrentAttachedVmId)})
			}
			return deps.Printer.Table([]string{"NAME", "ID", "CLUSTER", "STATUS", "SIZE GB", "OFFERING", "ATTACHED TO"}, rows, volumes)
		},
	}
}

func newOffering(deps *command.Deps) *cobra.Command {
	offering := &cobra.Command{
		Use:   "offering",
		Short: "The volume offerings you can create a volume from",
	}
	offering.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List the volume offerings and their price",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			offerings, err := listOfferings(cmd.Context(), client)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, offering := range offerings {
				rows = append(rows, []string{output.Text(offering.Id), output.Text(offering.Name), output.Number(offering.PricePerGbPerHour)})
			}
			return deps.Printer.Table([]string{"ID", "NAME", "PRICE PER GB PER HOUR"}, rows, offerings)
		},
	})
	return offering
}

func newCreate(deps *command.Deps) *cobra.Command {
	var cluster, offering string
	var size int32
	var flags waitFlags
	create := &cobra.Command{
		Use:   "create <name> --cluster <cluster> --offering <offering> --size <GB>",
		Short: "Create a volume",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			offeringId, err := resolveOffering(ctx, client, offering)
			if err != nil {
				return err
			}
			body := api.CreateVolumeCommand{Name: args[0], ClusterId: cluster, VolumeOfferingId: offeringId, SizeGb: &size}
			params := &api.TitanInfrastructureEndpointsVolumeCreateVolumeEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			var created *api.CreateVolumeCommandResult
			err = command.SendAgainWhileLost(deps.Clock, http.StatusAccepted, func() (*http.Response, []byte, error) {
				response, err := client.TitanInfrastructureEndpointsVolumeCreateVolumeEndpointWithResponse(ctx, params, body)
				if err != nil {
					return nil, nil, err
				}
				created = response.JSON202
				return response.HTTPResponse, response.Body, nil
			})
			if err != nil {
				return err
			}
			id := *created.VolumeId
			if !flags.wait {
				deps.Printer.Message("Creating volume %s.", body.Name)
				return deps.Printer.Object([]output.Field{{Name: "ID", Value: id}}, created)
			}
			deps.Printer.Message("Creating volume %s, waiting until it is Available...", body.Name)
			volume, err := waitUntilCreated(ctx, deps, client, id, body.Name, flags.timeout)
			if err != nil {
				return err
			}
			return printVolume(deps, volume)
		},
	}
	create.Flags().StringVar(&cluster, "cluster", "", "cluster id (see `openvicloud cluster list`)")
	create.Flags().StringVar(&offering, "offering", "", "volume offering name or id (see `openvicloud volume offering list`)")
	create.Flags().Int32Var(&size, "size", 0, "size in GB")
	create.MarkFlagRequired("cluster")
	create.MarkFlagRequired("offering")
	create.MarkFlagRequired("size")
	flags.add(create)
	return create
}

func newAttach(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	attach := &cobra.Command{
		Use:   "attach <volume name or id> <VM name or id>",
		Short: "Attach a volume to a VM of the same cluster",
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
			vmId, vmName, err := vmcmd.Resolve(ctx, client, args[1])
			if err != nil {
				return err
			}
			name := output.Text(volume.Name)
			response, err := client.TitanInfrastructureEndpointsVolumeAttachVolumeEndpointWithResponse(ctx, *volume.Id, api.AttachVolumeBody{VmId: vmId})
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if !flags.wait {
				deps.Printer.Message("Request to attach volume %s to %s sent.", name, vmName)
				return nil
			}
			deps.Printer.Message("Request to attach volume %s to %s sent, waiting until it is attached...", name, vmName)
			last, err := settle(ctx, deps, client, *volume.Id, name, api.VolumeStatusAttaching, flags.timeout)
			if err != nil {
				return err
			}
			if last.RequestFailureReason != nil {
				return fmt.Errorf("the request to attach volume %s failed: %s", name, *last.RequestFailureReason)
			}
			if last.CurrentAttachedVmId == nil || *last.CurrentAttachedVmId != vmId {
				return fmt.Errorf("volume %s is not attached to %s: the request did not complete", name, vmName)
			}
			deps.Printer.Message("Volume %s attached to %s.", name, vmName)
			return nil
		},
	}
	flags.add(attach)
	return attach
}

func newDetach(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	detach := &cobra.Command{
		Use:   "detach <volume name or id>",
		Short: "Detach a volume from its VM",
		Args:  cobra.ExactArgs(1),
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
			name := output.Text(volume.Name)
			response, err := client.TitanInfrastructureEndpointsVolumeDetachVolumeEndpointWithResponse(ctx, *volume.Id)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if !flags.wait {
				deps.Printer.Message("Request to detach volume %s sent.", name)
				return nil
			}
			deps.Printer.Message("Request to detach volume %s sent, waiting until it is detached...", name)
			last, err := settle(ctx, deps, client, *volume.Id, name, api.VolumeStatusDetaching, flags.timeout)
			if err != nil {
				return err
			}
			if last.RequestFailureReason != nil {
				return fmt.Errorf("the request to detach volume %s failed: %s", name, *last.RequestFailureReason)
			}
			if last.CurrentAttachedVmId != nil {
				return fmt.Errorf("volume %s is still attached: the request did not complete", name)
			}
			deps.Printer.Message("Volume %s detached.", name)
			return nil
		},
	}
	flags.add(detach)
	return detach
}

func newDelete(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	var yes bool
	remove := &cobra.Command{
		Use:   "delete <volume name or id>",
		Short: "Delete a volume (detach it and delete its snapshots first)",
		Args:  cobra.ExactArgs(1),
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
			name := output.Text(volume.Name)
			if !yes && !deps.Confirm(fmt.Sprintf("Delete volume %s (%s)? Its data is lost.", name, *volume.Id)) {
				return fmt.Errorf("the volume was not deleted")
			}
			response, err := client.TitanInfrastructureEndpointsVolumeDeleteVolumeEndpointWithResponse(ctx, *volume.Id)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if !flags.wait {
				deps.Printer.Message("Request to delete volume %s sent.", name)
				return nil
			}
			deps.Printer.Message("Request to delete volume %s sent, waiting until it is deleted...", name)
			last, err := settle(ctx, deps, client, *volume.Id, name, api.VolumeStatusDeleting, flags.timeout)
			if err != nil {
				return err
			}
			if last == nil {
				deps.Printer.Message("Volume %s deleted.", name)
				return nil
			}
			if last.RequestFailureReason != nil {
				return fmt.Errorf("the request to delete volume %s failed: %s", name, *last.RequestFailureReason)
			}
			return fmt.Errorf("volume %s is %s, not deleted: the request did not complete", name, output.Word(last.Status))
		},
	}
	flags.add(remove)
	remove.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return remove
}

// settle reads the volume until it is no longer listed or no longer in the status of the request it waits on (busy),
// and returns the last read, nil when no longer listed. A volume keeps the reason of its last failed request until a
// request ends done, so while busy an earlier reason may show; once settled, a reason is this request's failure
// (titan-ops features/volume/design.md#volume-failure-states).
func settle(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, id string, name string, busy api.VolumeStatus, timeout time.Duration) (*api.VolumeQueryResult, error) {
	read := func(ctx context.Context) (*api.VolumeQueryResult, error) { return find(ctx, client, id) }
	last, err := command.Settle(ctx, deps.Clock, timeout, read, func(volume *api.VolumeQueryResult) bool {
		return volume.Status == nil || *volume.Status == busy
	})
	if errors.Is(err, wait.ErrTimeout) {
		return nil, fmt.Errorf("volume %s is still %s after %s, check it with `openvicloud volume list`", name, output.Word(last.Status), timeout)
	}
	return last, err
}

// waitUntilCreated waits for the create of a volume, a new one or a snapshot's restore, until it is Available.
func waitUntilCreated(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, id string, name string, timeout time.Duration) (*api.VolumeQueryResult, error) {
	last, err := settle(ctx, deps, client, id, name, api.VolumeStatusCreating, timeout)
	if err != nil {
		return nil, err
	}
	if last == nil {
		return nil, fmt.Errorf("volume %s is no longer listed: the request did not complete", name)
	}
	if last.RequestFailureReason != nil {
		return nil, fmt.Errorf("the request for volume %s failed: %s", name, *last.RequestFailureReason)
	}
	if *last.Status != api.VolumeStatusAvailable {
		return nil, fmt.Errorf("volume %s is %s, not Available: the request did not complete", name, output.Word(last.Status))
	}
	return last, nil
}

func printVolume(deps *command.Deps, volume *api.VolumeQueryResult) error {
	fields := []output.Field{
		{Name: "ID", Value: output.Text(volume.Id)},
		{Name: "Name", Value: output.Text(volume.Name)},
		{Name: "Cluster", Value: output.Text(volume.ClusterId)},
		{Name: "Status", Value: output.Word(volume.Status)},
		{Name: "Size GB", Value: output.Int(volume.SizeGb)},
		{Name: "Offering", Value: output.Text(volume.VolumeOfferingId)},
		{Name: "Attached to", Value: output.Text(volume.CurrentAttachedVmId)},
		{Name: "Created", Value: output.Time(volume.CreatedAt)},
	}
	if volume.RequestFailureReason != nil {
		fields = append(fields, output.Field{Name: "Request failed", Value: *volume.RequestFailureReason})
	}
	return deps.Printer.Object(fields, volume)
}

func list(ctx context.Context, client *api.ClientWithResponses) ([]api.VolumeQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsVolumeListVolumesEndpointWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

// find reads the volume of the list whose id is id; nil when the list no longer has it (the API has no route for one
// volume, and its list leaves out deleted volumes).
func find(ctx context.Context, client *api.ClientWithResponses, id string) (*api.VolumeQueryResult, error) {
	volumes, err := list(ctx, client)
	if err != nil {
		return nil, err
	}
	for i := range volumes {
		if volumes[i].Id != nil && *volumes[i].Id == id {
			return &volumes[i], nil
		}
	}
	return nil, nil
}

// Resolve finds the tenant's volume whose id or name is nameOrId.
func Resolve(ctx context.Context, client *api.ClientWithResponses, nameOrId string) (api.VolumeQueryResult, error) {
	volumes, err := list(ctx, client)
	if err != nil {
		return api.VolumeQueryResult{}, err
	}
	for _, volume := range volumes {
		if volume.Id == nil {
			continue
		}
		if *volume.Id == nameOrId || (volume.Name != nil && *volume.Name == nameOrId) {
			return volume, nil
		}
	}
	return api.VolumeQueryResult{}, fmt.Errorf("no volume named %q in your tenant: see `openvicloud volume list`", nameOrId)
}

func listOfferings(ctx context.Context, client *api.ClientWithResponses) ([]api.VolumeOfferingQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsCatalogListVolumeOfferingsEndpointWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

// resolveOffering finds the volume offering whose id or name is nameOrId, before the create is sent.
func resolveOffering(ctx context.Context, client *api.ClientWithResponses, nameOrId string) (string, error) {
	offerings, err := listOfferings(ctx, client)
	if err != nil {
		return "", err
	}
	for _, offering := range offerings {
		if offering.Id == nil {
			continue
		}
		if *offering.Id == nameOrId || (offering.Name != nil && *offering.Name == nameOrId) {
			return *offering.Id, nil
		}
	}
	return "", fmt.Errorf("no volume offering named %q: see `openvicloud volume offering list`", nameOrId)
}
