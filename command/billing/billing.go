// Package billing is `openvicloud billing`: what your resources cost this month, and your invoices. Read only: an
// invoice is paid on the portal (titan-ops features/cli/design.md#money-is-read-only).
package billing

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
)

func New(deps *command.Deps) *cobra.Command {
	billing := &cobra.Command{
		Use:   "billing",
		Short: "What your resources cost, and your invoices (pay an invoice on the portal)",
	}
	invoice := &cobra.Command{Use: "invoice", Short: "Your monthly invoices"}
	invoice.AddCommand(newInvoiceList(deps), newInvoiceGet(deps))
	billing.AddCommand(newSummary(deps), invoice)
	return billing
}

func newSummary(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "summary",
		Short: "Show what your resources cost so far this month",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsBillingGetTenantBillingSummaryEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			summary := response.JSON200
			fields := []output.Field{
				{Name: "Month", Value: output.Text(summary.Month)},
				{Name: "Total", Value: output.Number(summary.TotalCost)},
				{Name: "Compute", Value: output.Number(summary.ComputeCost)},
				{Name: "Storage", Value: output.Number(summary.StorageCost)},
				{Name: "Function", Value: output.Number(summary.FunctionCost)},
				{Name: "Currency", Value: output.Text(summary.Currency)},
			}
			if summary.PerVm != nil {
				for _, line := range *summary.PerVm {
					fields = append(fields, output.Field{Name: "VM " + output.Text(line.VmName), Value: output.Number(line.TotalCost)})
				}
			}
			if summary.PerFunction != nil {
				for _, line := range *summary.PerFunction {
					fields = append(fields, output.Field{Name: "Function " + output.Text(line.Name), Value: output.Number(line.TotalCost)})
				}
			}
			return deps.Printer.Object(fields, summary)
		},
	}
}

func newInvoiceList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your invoices",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsBillingListTenantInvoicesEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			invoices := *response.JSON200
			rows := [][]string{}
			for _, invoice := range invoices {
				rows = append(rows, []string{output.Text(invoice.Id), period(invoice.PeriodYear, invoice.PeriodMonth), output.Word(invoice.Status),
					output.Number(invoice.Total), output.Text(invoice.Currency), output.Time(invoice.DueAt), output.Time(invoice.PaidAt)})
			}
			return deps.Printer.Table([]string{"ID", "PERIOD", "STATUS", "TOTAL", "CURRENCY", "DUE", "PAID"}, rows, invoices)
		},
	}
}

func newInvoiceGet(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "get <invoice id>",
		Short: "Show one invoice and its lines",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsBillingGetTenantInvoiceEndpointWithResponse(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			invoice := response.JSON200
			fields := []output.Field{
				{Name: "ID", Value: output.Text(invoice.Id)},
				{Name: "Period", Value: period(invoice.PeriodYear, invoice.PeriodMonth)},
				{Name: "Status", Value: output.Word(invoice.Status)},
				{Name: "Total", Value: output.Number(invoice.Total)},
				{Name: "Currency", Value: output.Text(invoice.Currency)},
				{Name: "Issued", Value: output.Time(invoice.IssuedAt)},
				{Name: "Due", Value: output.Time(invoice.DueAt)},
				{Name: "Paid", Value: output.Time(invoice.PaidAt)},
			}
			if invoice.Items != nil {
				for _, item := range *invoice.Items {
					fields = append(fields, output.Field{Name: output.Text(item.ResourceType) + " " + output.Text(item.ResourceName), Value: output.Number(item.Amount)})
				}
			}
			return deps.Printer.Object(fields, invoice)
		},
	}
}

// period writes an invoice's month as 2026-11.
func period(year *int32, month *int32) string {
	if year == nil || month == nil {
		return ""
	}
	return fmt.Sprintf("%d-%02d", *year, *month)
}
