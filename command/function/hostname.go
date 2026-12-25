package function

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
)

// newHostname is `function hostname`: the customer's own hostnames on a function, each pointed at the function by a
// CNAME record (titan-ops features/ovc-function/design.md#function-custom-domain).
func newHostname(deps *command.Deps) *cobra.Command {
	hostname := &cobra.Command{
		Use:   "hostname",
		Short: "Your own hostnames on a function (a CNAME record points each at the function)",
	}
	hostname.AddCommand(newHostnameList(deps), newHostnameAdd(deps), newHostnameDelete(deps))
	return hostname
}

func newHostnameList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list <function name or id>",
		Short: "List the hostnames of a function",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			found, err := resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			hostnames, err := listHostnames(ctx, client, *found.Id)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, h := range hostnames {
				rows = append(rows, []string{output.Text(h.Hostname), output.Text(h.Id), output.Word(h.Status), output.Text(h.CnameTarget)})
			}
			return deps.Printer.Table([]string{"HOSTNAME", "ID", "STATUS", "CNAME TARGET"}, rows, hostnames)
		},
	}
}

func newHostnameAdd(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "add <function name or id> <hostname>",
		Short: "Add your own hostname to a function, then point a CNAME record for it at the target printed",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			found, err := resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			name, id := output.Text(found.Name), *found.Id
			params := &api.TitanInfrastructureEndpointsFunctionAddFunctionHostnameEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			body := api.AddFunctionHostnameBody{Hostname: args[1]}
			var created *api.AddFunctionHostnameCommandResult
			err = command.SendAgainWhileLost(deps.Clock, http.StatusCreated, func() (*http.Response, []byte, error) {
				response, err := client.TitanInfrastructureEndpointsFunctionAddFunctionHostnameEndpointWithResponse(ctx, id, params, body)
				if err != nil {
					return nil, nil, err
				}
				created = response.JSON201
				return response.HTTPResponse, response.Body, nil
			})
			if err != nil {
				return err
			}
			// The answer of the add holds only the id: the CNAME target is read from the list.
			hostnames, err := listHostnames(ctx, client, id)
			if err != nil {
				return err
			}
			for _, h := range hostnames {
				if h.Id == nil || created.HostnameId == nil || *h.Id != *created.HostnameId {
					continue
				}
				if h.CnameTarget != nil {
					deps.Printer.Message("Adding hostname %s to function %s: point a CNAME record for %s at %s.", output.Text(h.Hostname), name,
						output.Text(h.Hostname), *h.CnameTarget)
				} else {
					deps.Printer.Message("Adding hostname %s to function %s.", output.Text(h.Hostname), name)
				}
				return printHostname(deps, &h)
			}
			deps.Printer.Message("Adding hostname %s to function %s.", args[1], name)
			return deps.Printer.Object([]output.Field{{Name: "ID", Value: output.Text(created.HostnameId)}}, created)
		},
	}
}

func newHostnameDelete(deps *command.Deps) *cobra.Command {
	var yes bool
	remove := &cobra.Command{
		Use:   "delete <function name or id> <hostname or id>",
		Short: "Remove a hostname from a function",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			found, err := resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			name, id := output.Text(found.Name), *found.Id
			hostnames, err := listHostnames(ctx, client, id)
			if err != nil {
				return err
			}
			// The API stores a hostname lower-case without a trailing dot, so the name is matched the same way.
			wanted := strings.TrimSuffix(strings.ToLower(args[1]), ".")
			var picked *api.FunctionHostnameQueryResult
			for i, h := range hostnames {
				if h.Id != nil && (*h.Id == args[1] || (h.Hostname != nil && *h.Hostname == wanted)) {
					picked = &hostnames[i]
					break
				}
			}
			if picked == nil {
				return fmt.Errorf("no hostname %q on function %s: see `openvicloud function hostname list %s`", args[1], name, name)
			}
			hostname := output.Text(picked.Hostname)
			if !yes && !deps.Confirm(fmt.Sprintf("Delete hostname %s of function %s?", hostname, name)) {
				return fmt.Errorf("the hostname was not deleted")
			}
			response, err := client.TitanInfrastructureEndpointsFunctionDeleteFunctionHostnameEndpointWithResponse(ctx, id, *picked.Id)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			deps.Printer.Message("Request to delete hostname %s of function %s sent.", hostname, name)
			return nil
		},
	}
	remove.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return remove
}

func printHostname(deps *command.Deps, h *api.FunctionHostnameQueryResult) error {
	fields := []output.Field{
		{Name: "ID", Value: output.Text(h.Id)},
		{Name: "Hostname", Value: output.Text(h.Hostname)},
		{Name: "Status", Value: output.Word(h.Status)},
		{Name: "CNAME target", Value: output.Text(h.CnameTarget)},
	}
	return deps.Printer.Object(fields, h)
}

func listHostnames(ctx context.Context, client *api.ClientWithResponses, functionId string) ([]api.FunctionHostnameQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsFunctionListFunctionHostnamesEndpointWithResponse(ctx, functionId)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}
