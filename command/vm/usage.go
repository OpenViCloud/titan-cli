package vm

import (
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
)

const mebibyte = 1 << 20

func newCost(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "cost <vm name or id>",
		Short: "Show what a VM cost so far this month",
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
			response, err := client.TitanInfrastructureEndpointsBillingGetVmCostEndpointWithResponse(cmd.Context(), vmId)
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			cost := response.JSON200
			fields := []output.Field{
				{Name: "Month", Value: output.Text(cost.Month)},
				{Name: "Total", Value: output.Number(cost.TotalCost)},
				{Name: "Currency", Value: output.Text(cost.Currency)},
			}
			if cost.Breakdown != nil {
				for _, line := range *cost.Breakdown {
					fields = append(fields, output.Field{Name: output.Time(line.Bucket) + " " + output.Text(line.UsageType), Value: output.Number(line.Cost)})
				}
			}
			return deps.Printer.Object(fields, cost)
		},
	}
}

func newMetrics(deps *command.Deps) *cobra.Command {
	var timeRange string
	metrics := &cobra.Command{
		Use:   "metrics <vm name or id>",
		Short: "Show a VM's CPU, memory and disk over time",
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
			params := &api.TitanInfrastructureEndpointsVmGetVmMetricsEndpointParams{Range: &timeRange}
			response, err := client.TitanInfrastructureEndpointsVmGetVmMetricsEndpointWithResponse(cmd.Context(), vmId, params)
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			metrics := response.JSON200
			rows := [][]string{}
			if metrics.Points != nil {
				for _, point := range *metrics.Points {
					rows = append(rows, []string{output.Time(point.At), decimal(point.CpuPercent), mebibytes(point.MemoryUsedBytes),
						mebibytes(point.MemoryTotalBytes), mebibytes(point.RootFsUsedBytes), mebibytes(point.RootFsSizeBytes),
						decimal(point.DiskReadBytesPerSecond), decimal(point.DiskWriteBytesPerSecond)})
				}
			}
			headers := []string{"AT", "CPU %", "MEMORY USED MB", "MEMORY MB", "DISK USED MB", "DISK MB", "READ B/S", "WRITE B/S"}
			return deps.Printer.Table(headers, rows, metrics)
		},
	}
	metrics.Flags().StringVar(&timeRange, "range", "1h", "how far back: 1h, 24h or 7d")
	return metrics
}

func newKeyAdditions(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "key-additions <vm name or id>",
		Short: "List the requests to add SSH keys to a VM (see `vm add-ssh-key`)",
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
			response, err := client.TitanInfrastructureEndpointsVmKeyAdditionsListKeyAdditionsEndpointWithResponse(cmd.Context(), vmId)
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			additions := *response.JSON200
			rows := [][]string{}
			for _, addition := range additions {
				keys := 0
				if addition.SshKeyIds != nil {
					keys = len(*addition.SshKeyIds)
				}
				restart := "no"
				if addition.RestartNeeded != nil && *addition.RestartNeeded {
					restart = "yes"
				}
				rows = append(rows, []string{output.Text(addition.Id), output.Word(addition.Status), strconv.Itoa(keys), restart,
					output.Time(addition.CreatedAt), output.Text(addition.RequestFailureReason)})
			}
			return deps.Printer.Table([]string{"ID", "STATUS", "KEYS", "RESTART NEEDED", "CREATED", "FAILURE"}, rows, additions)
		},
	}
}

func decimal(value *float64) string {
	if value == nil {
		return ""
	}
	return strings.TrimSuffix(strconv.FormatFloat(*value, 'f', 1, 64), ".0")
}

func mebibytes(value *int64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(*value/mebibyte, 10)
}
