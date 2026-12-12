// Package network is `openvicloud network`: the tenant's networks, and the firewall rules that say what may come in
// to and go out of each (titan-ops features/network/design.md#network-lifecycle).
package network

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

const (
	pollInterval   = 5 * time.Second
	defaultTimeout = 10 * time.Minute
)

func New(deps *command.Deps) *cobra.Command {
	network := &cobra.Command{
		Use:   "network",
		Short: "Your networks and their firewall rules",
	}
	network.AddCommand(newList(deps), newGet(deps), newCreate(deps), newRename(deps), newDelete(deps), newRule(deps))
	return network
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
		Short: "List your networks",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			networks, err := List(cmd.Context(), client)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, network := range networks {
				rows = append(rows, []string{output.Text(network.Name), output.Text(network.Id), output.Text(network.ClusterId),
					output.Word(network.Status), output.Text(network.Cidr), output.Text(network.PublicIpv6Subnet),
					output.Text(network.DefaultIngressPolicy), output.Text(network.DefaultEgressPolicy)})
			}
			return deps.Printer.Table([]string{"NAME", "ID", "CLUSTER", "STATUS", "CIDR", "PUBLIC IPV6", "INGRESS", "EGRESS"}, rows, networks)
		},
	}
}

func newGet(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "get <network name or id>",
		Short: "Show one network",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			network, err := Resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			return printNetwork(deps, &network)
		},
	}
}

func newCreate(deps *command.Deps) *cobra.Command {
	var cluster, cidr, ingress, egress string
	var ipv6 bool
	var flags waitFlags
	create := &cobra.Command{
		Use:   "create <name> --cluster <cluster>",
		Short: "Create a network",
		Long: "Create a network. Without --ingress and --egress the API's defaults apply: traffic coming in is denied and\n" +
			"traffic going out is allowed, until you add firewall rules with `openvicloud network rule add`. --ipv6 gives\n" +
			"the network a public IPv6 range, so its VMs can be reached from the Internet where a rule allows it.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			body := api.CreateNetworkCommand{Name: args[0], ClusterId: cluster}
			if ingress != "" {
				policy, err := parsePolicy("--ingress", ingress)
				if err != nil {
					return err
				}
				body.DefaultIngressPolicy = &policy
			}
			if egress != "" {
				policy, err := parsePolicy("--egress", egress)
				if err != nil {
					return err
				}
				body.DefaultEgressPolicy = &policy
			}
			if cidr != "" {
				body.Cidr = &cidr
			}
			if ipv6 {
				body.EnablePublicIpv6 = &ipv6
			}
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			params := &api.TitanInfrastructureEndpointsNetworkCreateNetworkEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			var created *api.CreateNetworkCommandResult
			err = command.SendAgainWhileLost(deps.Clock, http.StatusAccepted, func() (*http.Response, []byte, error) {
				response, err := client.TitanInfrastructureEndpointsNetworkCreateNetworkEndpointWithResponse(ctx, params, body)
				if err != nil {
					return nil, nil, err
				}
				created = response.JSON202
				return response.HTTPResponse, response.Body, nil
			})
			if err != nil {
				return err
			}
			id := *created.NetworkId
			if !flags.wait {
				deps.Printer.Message("Creating network %s.", body.Name)
				return deps.Printer.Object([]output.Field{{Name: "ID", Value: id}}, created)
			}
			deps.Printer.Message("Creating network %s, waiting until it is Created...", body.Name)
			network, err := waitUntilCreated(ctx, deps, client, id, body.Name, flags.timeout)
			if err != nil {
				return err
			}
			return printNetwork(deps, network)
		},
	}
	create.Flags().StringVar(&cluster, "cluster", "", "cluster id (see `openvicloud cluster list`)")
	create.Flags().StringVar(&cidr, "cidr", "", "private IPv4 range, e.g. 10.0.5.0/24 (default: the cluster picks one)")
	create.Flags().BoolVar(&ipv6, "ipv6", false, "give the network a public IPv6 range")
	create.Flags().StringVar(&ingress, "ingress", "", "allow or deny traffic coming in that no rule allows (default: deny)")
	create.Flags().StringVar(&egress, "egress", "", "allow or deny traffic going out that no rule allows (default: allow)")
	create.MarkFlagRequired("cluster")
	flags.add(create)
	return create
}

// parsePolicy reads allow or deny. The API takes the policy as a number (0 Allow, 1 Deny), but answers it as a word.
func parsePolicy(flag string, word string) (api.FirewallPolicy, error) {
	switch strings.ToLower(word) {
	case "allow":
		return api.FirewallPolicyAllow, nil
	case "deny":
		return api.FirewallPolicyDeny, nil
	}
	return 0, fmt.Errorf("%s %q: want allow or deny", flag, word)
}

func newRename(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "rename <network name or id> <new name>",
		Short: "Rename a network",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			network, err := Resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsNetworkRenameNetworkEndpointWithResponse(cmd.Context(), *network.Id, api.RenameNetworkRequest{Name: args[1]})
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusNoContent {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			deps.Printer.Message("Network %s renamed to %s.", output.Text(network.Name), args[1])
			return nil
		},
	}
}

func newDelete(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	var yes bool
	remove := &cobra.Command{
		Use:   "delete <network name or id>",
		Short: "Delete a network (its VMs and load balancers must be deleted first)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			network, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			name := output.Text(network.Name)
			if !yes && !deps.Confirm(fmt.Sprintf("Delete network %s (%s)? Its firewall rules are deleted with it.", name, *network.Id)) {
				return fmt.Errorf("the network was not deleted")
			}
			response, err := client.TitanInfrastructureEndpointsNetworkDeleteNetworkEndpointWithResponse(ctx, *network.Id)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if !flags.wait {
				deps.Printer.Message("Request to delete network %s sent.", name)
				return nil
			}
			deps.Printer.Message("Request to delete network %s sent, waiting until it is deleted...", name)
			if err := waitUntilDeleted(ctx, deps, client, *network.Id, name, flags.timeout); err != nil {
				return err
			}
			deps.Printer.Message("Network %s deleted.", name)
			return nil
		},
	}
	flags.add(remove)
	remove.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return remove
}

// waitUntilCreated reads the network until its create is over. A new network carries no failure reason until its
// create gives up, so a reason ends the wait as a failure; so does Errored or Unavailable (an Incus word other than
// Created, Pending or Unknown), NotFound, Failed, Deleted. Creating, Pending, Unknown and a word the CLI does not know
// are waited out: the next observation replaces them, and the API may add words without breaking /v1.
func waitUntilCreated(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, id string, name string, timeout time.Duration) (*api.NetworkQueryResult, error) {
	var last *api.NetworkQueryResult
	err := wait.Until(ctx, deps.Clock, timeout, pollInterval, func(ctx context.Context) (bool, error) {
		network, err := get(ctx, client, id)
		if err != nil {
			return false, err
		}
		last = network
		if last.RequestFailureReason != nil {
			return true, nil
		}
		if last.Status == nil {
			return false, nil
		}
		switch *last.Status {
		case api.NetworkStatusCreated, api.NetworkStatusErrored, api.NetworkStatusUnavailable, api.NetworkStatusNotFound,
			api.NetworkStatusFailed, api.NetworkStatusDeleted:
			return true, nil
		}
		return false, nil
	})
	if errors.Is(err, wait.ErrTimeout) {
		return nil, fmt.Errorf("network %s is still %s after %s, check it with `openvicloud network get %s`",
			name, output.Word(last.Status), timeout, name)
	}
	if err != nil {
		return nil, err
	}
	if last.RequestFailureReason != nil {
		return nil, fmt.Errorf("the request for network %s failed: %s", name, *last.RequestFailureReason)
	}
	if *last.Status != api.NetworkStatusCreated {
		return nil, fmt.Errorf("network %s is %s, not Created: the request did not complete", name, output.Word(last.Status))
	}
	return last, nil
}

// waitUntilDeleted reads the network until it is no longer Deleting: Deleted or 404 is done. A delete that gives up
// leaves the network in the Incus word the report carries, else the one it held, else Unknown, with the reason; while
// Deleting, the reason of an earlier failure may still show, so it is read only once the wait is over.
func waitUntilDeleted(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, id string, name string, timeout time.Duration) error {
	var last *api.NetworkQueryResult
	gone := false
	err := wait.Until(ctx, deps.Clock, timeout, pollInterval, func(ctx context.Context) (bool, error) {
		response, err := client.TitanInfrastructureEndpointsNetworkGetNetworkEndpointWithResponse(ctx, id)
		if err != nil {
			return false, err
		}
		if response.StatusCode() == http.StatusNotFound {
			gone = true
			return true, nil
		}
		if response.JSON200 == nil {
			return false, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
		}
		last = response.JSON200
		if last.Status == nil {
			return false, nil
		}
		return *last.Status != api.NetworkStatusDeleting, nil
	})
	if errors.Is(err, wait.ErrTimeout) {
		return fmt.Errorf("network %s is still %s after %s, check it with `openvicloud network get %s`",
			name, output.Word(last.Status), timeout, name)
	}
	if err != nil {
		return err
	}
	if gone || *last.Status == api.NetworkStatusDeleted {
		return nil
	}
	if last.RequestFailureReason != nil {
		return fmt.Errorf("the request to delete network %s failed: %s", name, *last.RequestFailureReason)
	}
	return fmt.Errorf("network %s is %s, not deleted: the request did not complete", name, output.Word(last.Status))
}

func get(ctx context.Context, client *api.ClientWithResponses, id string) (*api.NetworkQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsNetworkGetNetworkEndpointWithResponse(ctx, id)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return response.JSON200, nil
}

func printNetwork(deps *command.Deps, network *api.NetworkQueryResult) error {
	fields := []output.Field{
		{Name: "ID", Value: output.Text(network.Id)},
		{Name: "Name", Value: output.Text(network.Name)},
		{Name: "Cluster", Value: output.Text(network.ClusterId)},
		{Name: "Status", Value: output.Word(network.Status)},
		{Name: "CIDR", Value: output.Text(network.Cidr)},
		{Name: "Gateway", Value: output.Text(network.Gateway)},
		{Name: "Public IPv6", Value: output.Text(network.PublicIpv6Subnet)},
		{Name: "Ingress", Value: output.Text(network.DefaultIngressPolicy)},
		{Name: "Egress", Value: output.Text(network.DefaultEgressPolicy)},
		{Name: "Created", Value: output.Time(network.CreatedAt)},
	}
	if network.RequestFailureReason != nil {
		fields = append(fields, output.Field{Name: "Request failed", Value: *network.RequestFailureReason})
	}
	return deps.Printer.Object(fields, network)
}

func List(ctx context.Context, client *api.ClientWithResponses) ([]api.NetworkQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsNetworkListNetworksEndpointWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

// Resolve finds the tenant's network whose id or name is nameOrId.
func Resolve(ctx context.Context, client *api.ClientWithResponses, nameOrId string) (api.NetworkQueryResult, error) {
	networks, err := List(ctx, client)
	if err != nil {
		return api.NetworkQueryResult{}, err
	}
	for _, network := range networks {
		if network.Id == nil {
			continue
		}
		if *network.Id == nameOrId || (network.Name != nil && *network.Name == nameOrId) {
			return network, nil
		}
	}
	return api.NetworkQueryResult{}, fmt.Errorf("no network named %q in your tenant: see `openvicloud network list`", nameOrId)
}
