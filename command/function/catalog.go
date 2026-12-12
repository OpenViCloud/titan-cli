package function

import (
	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
)

func newRuntime(deps *command.Deps) *cobra.Command {
	runtime := &cobra.Command{Use: "runtime", Short: "Languages a function can run in"}
	runtime.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List the runtimes and when their support ends",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsCatalogListFunctionRuntimesEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			runtimes := *response.JSON200
			rows := [][]string{}
			for _, runtime := range runtimes {
				ends := ""
				if runtime.SupportEndsOn != nil {
					ends = runtime.SupportEndsOn.String()
				}
				rows = append(rows, []string{output.Text(runtime.Name), ends})
			}
			return deps.Printer.Table([]string{"NAME", "SUPPORT ENDS"}, rows, runtimes)
		},
	})
	return runtime
}

func newSize(deps *command.Deps) *cobra.Command {
	size := &cobra.Command{Use: "size", Short: "How much memory and CPU a function gets, and its price"}
	size.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List the function sizes and their price per hour (VND)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsCatalogListFunctionSizesEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			sizes := *response.JSON200
			rows := [][]string{}
			for _, size := range sizes {
				rows = append(rows, []string{output.Int(size.MemoryMiB), output.Int(size.CpuMillicores), output.Number(size.PricePerHour)})
			}
			return deps.Printer.Table([]string{"MEMORY MIB", "CPU MILLICORES", "PRICE/HOUR"}, rows, sizes)
		},
	})
	return size
}
