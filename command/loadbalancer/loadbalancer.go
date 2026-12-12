// Package loadbalancer is `openvicloud load-balancer`: an address on a network (the VIP) that spreads TCP or UDP
// traffic over VMs of that network (titan-ops features/load-balancer/design.md#lb-resource-model).
package loadbalancer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	networkcmd "github.com/OpenViCloud/titan-cli/command/network"
	vmcmd "github.com/OpenViCloud/titan-cli/command/vm"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

const defaultTimeout = 10 * time.Minute

const listenerForm = "<protocol>:<port>[:<target port>]"

func New(deps *command.Deps) *cobra.Command {
	lb := &cobra.Command{
		Use:   "load-balancer",
		Short: "Your load balancers",
	}
	lb.AddCommand(newList(deps), newGet(deps), newCreate(deps), newUpdate(deps), newRename(deps), newDelete(deps))
	return lb
}

type waitFlags struct {
	wait    bool
	timeout time.Duration
}

func (w *waitFlags) add(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&w.wait, "wait", false, "wait until the request is done")
	cmd.Flags().DurationVar(&w.timeout, "timeout", defaultTimeout, "how long --wait waits")
}

// specFlags are the listeners and backends of a create or an update; an update replaces both lists.
type specFlags struct {
	listeners []string
	backends  []string
}

func (s *specFlags) add(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&s.listeners, "listener", nil, "a port to listen on, "+listenerForm+", e.g. tcp:80:8080 (repeat for more)")
	cmd.Flags().StringArrayVar(&s.backends, "backend", nil, "a VM name or id to send traffic to (repeat for more)")
	cmd.MarkFlagRequired("listener")
	cmd.MarkFlagRequired("backend")
}

// read checks every listener before any request, then finds each backend VM.
func (s *specFlags) read(ctx context.Context, client *api.ClientWithResponses) ([]api.LoadBalancerListenerInput, []api.LoadBalancerBackendInput, error) {
	listeners := []api.LoadBalancerListenerInput{}
	for _, text := range s.listeners {
		listener, err := parseListener(text)
		if err != nil {
			return nil, nil, err
		}
		listeners = append(listeners, listener)
	}
	backends := []api.LoadBalancerBackendInput{}
	for _, nameOrId := range s.backends {
		id, _, err := vmcmd.Resolve(ctx, client, nameOrId)
		if err != nil {
			return nil, nil, err
		}
		backends = append(backends, api.LoadBalancerBackendInput{VmId: &id})
	}
	return listeners, backends, nil
}

// parseListener reads <protocol>:<port>[:<target port>]; the target port is the port when left out. The API takes
// the protocol as the word TCP or UDP.
func parseListener(text string) (api.LoadBalancerListenerInput, error) {
	parts := strings.Split(text, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return api.LoadBalancerListenerInput{}, fmt.Errorf("--listener %q: want %s", text, listenerForm)
	}
	protocol := strings.ToUpper(parts[0])
	if protocol != "TCP" && protocol != "UDP" {
		return api.LoadBalancerListenerInput{}, fmt.Errorf("--listener %q: the protocol is tcp or udp", text)
	}
	port, err := parsePort(text, parts[1])
	if err != nil {
		return api.LoadBalancerListenerInput{}, err
	}
	target := port
	if len(parts) == 3 {
		target, err = parsePort(text, parts[2])
		if err != nil {
			return api.LoadBalancerListenerInput{}, err
		}
	}
	return api.LoadBalancerListenerInput{Protocol: &protocol, Port: &port, TargetPort: &target}, nil
}

func parsePort(listener string, text string) (int32, error) {
	port, err := strconv.Atoi(text)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("--listener %q: a port is 1 to 65535", listener)
	}
	return int32(port), nil
}

func newList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your load balancers",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			lbs, err := list(cmd.Context(), client)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, lb := range lbs {
				backends := 0
				if lb.Backends != nil {
					backends = len(*lb.Backends)
				}
				rows = append(rows, []string{output.Text(lb.Name), output.Text(lb.Id), output.Text(lb.NetworkId), output.Word(lb.Status),
					output.Text(lb.Vip), strings.Join(listenerTexts(lb.Listeners), ", "), strconv.Itoa(backends)})
			}
			return deps.Printer.Table([]string{"NAME", "ID", "NETWORK", "STATUS", "VIP", "LISTENERS", "BACKENDS"}, rows, lbs)
		},
	}
}

func newGet(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "get <load balancer name or id>",
		Short: "Show one load balancer",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			lb, err := Resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			read, err := get(cmd.Context(), client, *lb.Id)
			if err != nil {
				return err
			}
			return printLoadBalancer(deps, read)
		},
	}
}

func newCreate(deps *command.Deps) *cobra.Command {
	var network string
	var spec specFlags
	var flags waitFlags
	create := &cobra.Command{
		Use:   "create <name> --network <network> --listener <listener>... --backend <VM>...",
		Short: "Create a load balancer",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			listeners, backends, err := spec.read(ctx, client)
			if err != nil {
				return err
			}
			net, err := networkcmd.Resolve(ctx, client, network)
			if err != nil {
				return err
			}
			body := api.CreateLoadBalancerCommand{Name: args[0], NetworkId: *net.Id, Listeners: &listeners, Backends: &backends}
			params := &api.TitanInfrastructureEndpointsLoadBalancerCreateLoadBalancerEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			var created *api.CreateLoadBalancerCommandResult
			err = command.SendAgainWhileLost(deps.Clock, http.StatusAccepted, func() (*http.Response, []byte, error) {
				response, err := client.TitanInfrastructureEndpointsLoadBalancerCreateLoadBalancerEndpointWithResponse(ctx, params, body)
				if err != nil {
					return nil, nil, err
				}
				created = response.JSON202
				return response.HTTPResponse, response.Body, nil
			})
			if err != nil {
				return err
			}
			id := *created.LoadBalancerId
			if !flags.wait {
				deps.Printer.Message("Creating load balancer %s.", body.Name)
				return deps.Printer.Object([]output.Field{{Name: "ID", Value: id}}, created)
			}
			deps.Printer.Message("Creating load balancer %s, waiting until it is Available...", body.Name)
			lb, err := waitUntilAvailable(ctx, deps, client, id, body.Name, api.LoadBalancerStatusCreating, flags.timeout)
			if err != nil {
				return err
			}
			return printLoadBalancer(deps, lb)
		},
	}
	create.Flags().StringVar(&network, "network", "", "network name or id (see `openvicloud network list`)")
	create.MarkFlagRequired("network")
	spec.add(create)
	flags.add(create)
	return create
}

func newUpdate(deps *command.Deps) *cobra.Command {
	var spec specFlags
	var flags waitFlags
	update := &cobra.Command{
		Use:   "update <load balancer name or id> --listener <listener>... --backend <VM>...",
		Short: "Replace the listeners and backends of a load balancer",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			listeners, backends, err := spec.read(ctx, client)
			if err != nil {
				return err
			}
			lb, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			name := output.Text(lb.Name)
			response, err := client.TitanInfrastructureEndpointsLoadBalancerUpdateLoadBalancerEndpointWithResponse(ctx, *lb.Id,
				api.UpdateLoadBalancerBody{Listeners: &listeners, Backends: &backends})
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusNoContent {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if !flags.wait {
				deps.Printer.Message("Request to update load balancer %s sent.", name)
				return nil
			}
			deps.Printer.Message("Request to update load balancer %s sent, waiting until it is Available...", name)
			read, err := waitUntilAvailable(ctx, deps, client, *lb.Id, name, api.LoadBalancerStatusUpdating, flags.timeout)
			if err != nil {
				return err
			}
			return printLoadBalancer(deps, read)
		},
	}
	spec.add(update)
	flags.add(update)
	return update
}

func newRename(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "rename <load balancer name or id> <new name>",
		Short: "Rename a load balancer",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			lb, err := Resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsLoadBalancerRenameLoadBalancerEndpointWithResponse(cmd.Context(), *lb.Id, api.RenameLoadBalancerBody{Name: args[1]})
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusNoContent {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			deps.Printer.Message("Load balancer %s renamed to %s.", output.Text(lb.Name), args[1])
			return nil
		},
	}
}

func newDelete(deps *command.Deps) *cobra.Command {
	var flags waitFlags
	var yes bool
	remove := &cobra.Command{
		Use:   "delete <load balancer name or id>",
		Short: "Delete a load balancer (its VMs are left as they are)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			lb, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			name := output.Text(lb.Name)
			if !yes && !deps.Confirm(fmt.Sprintf("Delete load balancer %s (%s)?", name, *lb.Id)) {
				return fmt.Errorf("the load balancer was not deleted")
			}
			response, err := client.TitanInfrastructureEndpointsLoadBalancerDeleteLoadBalancerEndpointWithResponse(ctx, *lb.Id)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if !flags.wait {
				deps.Printer.Message("Request to delete load balancer %s sent.", name)
				return nil
			}
			deps.Printer.Message("Request to delete load balancer %s sent, waiting until it is deleted...", name)
			last, err := settle(ctx, deps, client, *lb.Id, name, api.LoadBalancerStatusDeleting, flags.timeout)
			if err != nil {
				return err
			}
			if last == nil || *last.Status == api.LoadBalancerStatusDeleted {
				deps.Printer.Message("Load balancer %s deleted.", name)
				return nil
			}
			if last.RequestFailureReason != nil {
				return fmt.Errorf("the request to delete load balancer %s failed: %s", name, *last.RequestFailureReason)
			}
			return fmt.Errorf("load balancer %s is %s, not deleted: the request did not complete", name, output.Word(last.Status))
		},
	}
	flags.add(remove)
	remove.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return remove
}

// settle reads the load balancer until it is gone (404) or no longer in busy, and returns the last read, nil when
// gone. A load balancer keeps the reason of its last failed request until a request ends done, so while busy an
// earlier reason may show; once settled, a reason is this request's failure, unless a delete took over the request.
func settle(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, id string, name string, busy api.LoadBalancerStatus, timeout time.Duration) (*api.LoadBalancerQueryResult, error) {
	read := func(ctx context.Context) (*api.LoadBalancerQueryResult, error) {
		response, err := client.TitanInfrastructureEndpointsLoadBalancerGetLoadBalancerEndpointWithResponse(ctx, id)
		if err != nil {
			return nil, err
		}
		if response.StatusCode() == http.StatusNotFound {
			return nil, nil
		}
		if response.JSON200 == nil {
			return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
		}
		return response.JSON200, nil
	}
	last, err := command.Settle(ctx, deps.Clock, timeout, read, func(lb *api.LoadBalancerQueryResult) bool {
		return lb.Status == nil || *lb.Status == busy
	})
	if errors.Is(err, wait.ErrTimeout) {
		return nil, fmt.Errorf("load balancer %s is still %s after %s, check it with `openvicloud load-balancer get %s`",
			name, output.Word(last.Status), timeout, name)
	}
	return last, err
}

// waitUntilAvailable waits for a create or an update (busy) until the load balancer is Available.
func waitUntilAvailable(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, id string, name string, busy api.LoadBalancerStatus, timeout time.Duration) (*api.LoadBalancerQueryResult, error) {
	last, err := settle(ctx, deps, client, id, name, busy, timeout)
	if err != nil {
		return nil, err
	}
	if last == nil {
		return nil, fmt.Errorf("load balancer %s is gone: the request did not complete", name)
	}
	// A delete replaces a waiting update and keeps the last failure, so the reason here would not be this request's.
	if *last.Status == api.LoadBalancerStatusDeleting || *last.Status == api.LoadBalancerStatusDeleted {
		return nil, fmt.Errorf("load balancer %s is %s: a delete took over the request", name, output.Word(last.Status))
	}
	if last.RequestFailureReason != nil {
		return nil, fmt.Errorf("the request for load balancer %s failed: %s", name, *last.RequestFailureReason)
	}
	if *last.Status != api.LoadBalancerStatusAvailable {
		return nil, fmt.Errorf("load balancer %s is %s, not Available: the request did not complete", name, output.Word(last.Status))
	}
	return last, nil
}

func listenerTexts(listeners *[]api.LoadBalancerListenerQueryResult) []string {
	texts := []string{}
	if listeners == nil {
		return texts
	}
	for _, l := range *listeners {
		texts = append(texts, fmt.Sprintf("%s %s->%s", output.Text(l.Protocol), output.Int(l.Port), output.Int(l.TargetPort)))
	}
	return texts
}

func printLoadBalancer(deps *command.Deps, lb *api.LoadBalancerQueryResult) error {
	backends := []string{}
	if lb.Backends != nil {
		for _, b := range *lb.Backends {
			backends = append(backends, output.Text(b.VmId))
		}
	}
	fields := []output.Field{
		{Name: "ID", Value: output.Text(lb.Id)},
		{Name: "Name", Value: output.Text(lb.Name)},
		{Name: "Network", Value: output.Text(lb.NetworkId)},
		{Name: "Cluster", Value: output.Text(lb.ClusterId)},
		{Name: "Status", Value: output.Word(lb.Status)},
		{Name: "VIP", Value: output.Text(lb.Vip)},
		{Name: "Listeners", Value: strings.Join(listenerTexts(lb.Listeners), ", ")},
		{Name: "Backends", Value: strings.Join(backends, ", ")},
		{Name: "Created", Value: output.Time(lb.CreatedAt)},
	}
	if lb.RequestFailureReason != nil {
		fields = append(fields, output.Field{Name: "Request failed", Value: *lb.RequestFailureReason})
	}
	return deps.Printer.Object(fields, lb)
}

func get(ctx context.Context, client *api.ClientWithResponses, id string) (*api.LoadBalancerQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsLoadBalancerGetLoadBalancerEndpointWithResponse(ctx, id)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return response.JSON200, nil
}

func list(ctx context.Context, client *api.ClientWithResponses) ([]api.LoadBalancerQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsLoadBalancerListLoadBalancersEndpointWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

// Resolve finds the tenant's load balancer whose id or name is nameOrId.
func Resolve(ctx context.Context, client *api.ClientWithResponses, nameOrId string) (api.LoadBalancerQueryResult, error) {
	lbs, err := list(ctx, client)
	if err != nil {
		return api.LoadBalancerQueryResult{}, err
	}
	for _, lb := range lbs {
		if lb.Id == nil {
			continue
		}
		if *lb.Id == nameOrId || (lb.Name != nil && *lb.Name == nameOrId) {
			return lb, nil
		}
	}
	return api.LoadBalancerQueryResult{}, fmt.Errorf("no load balancer named %q in your tenant: see `openvicloud load-balancer list`", nameOrId)
}
