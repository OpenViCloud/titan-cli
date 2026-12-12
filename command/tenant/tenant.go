// Package tenant is `openvicloud tenant`: your tenant, its members and what was done in it.
package tenant

import (
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
)

func New(deps *command.Deps) *cobra.Command {
	tenant := &cobra.Command{
		Use:   "tenant",
		Short: "The tenant you belong to",
	}
	tenant.AddCommand(newGet(deps), newMembers(deps), newActivity(deps))
	return tenant
}

func newGet(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "get",
		Short: "Show your tenant: status and quota",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsTenantGetTenantEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			tenant := response.JSON200
			fields := []output.Field{
				{Name: "ID", Value: text(tenant.Id)},
				{Name: "Name", Value: text(tenant.Name)},
				{Name: "Status", Value: status(tenant.Status)},
				{Name: "Max VMs", Value: number(tenant.MaxVms)},
				{Name: "Max networks", Value: number(tenant.MaxNetworks)},
				{Name: "Created", Value: date(tenant.CreatedAt)},
			}
			return deps.Printer.Object(fields, tenant)
		},
	}
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func status(value *api.TenantStatus) string {
	if value == nil {
		return ""
	}
	return string(*value)
}

func number(value *int32) string {
	if value == nil {
		return ""
	}
	return strconv.Itoa(int(*value))
}

func date(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func newMembers(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "members",
		Short: "List the users of your tenant",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsTenantListMembersEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			members := *response.JSON200
			rows := [][]string{}
			for _, member := range members {
				rows = append(rows, []string{text(member.Id), text(member.KeycloakUserId), date(member.JoinedAt)})
			}
			return deps.Printer.Table([]string{"ID", "USER ID", "JOINED"}, rows, members)
		},
	}
}

func newActivity(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "activity",
		Short: "List the 20 newest things done in your tenant",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsActivityGetActivityEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			events := *response.JSON200
			rows := [][]string{}
			for _, event := range events {
				rows = append(rows, []string{date(event.CreatedAt), text(event.Action), text(event.ResourceType), text(event.ResourceName)})
			}
			return deps.Printer.Table([]string{"AT", "ACTION", "RESOURCE TYPE", "RESOURCE"}, rows, events)
		},
	}
}
