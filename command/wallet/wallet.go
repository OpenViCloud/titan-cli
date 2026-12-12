// Package wallet is `openvicloud wallet`: your balance, its statement and your top-ups. Read only: a top-up is asked
// for on the portal (titan-ops features/cli/design.md#money-is-read-only).
package wallet

import (
	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
)

func New(deps *command.Deps) *cobra.Command {
	wallet := &cobra.Command{
		Use:   "wallet",
		Short: "Your balance and top-ups (top up on the portal)",
	}
	topup := &cobra.Command{Use: "topup", Short: "Money you added to your wallet"}
	topup.AddCommand(newTopupList(deps))
	wallet.AddCommand(newGet(deps), newStatement(deps), topup)
	return wallet
}

func newGet(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "get",
		Short: "Show your balance",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsWalletGetWalletEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			wallet := response.JSON200
			return deps.Printer.Object([]output.Field{
				{Name: "Balance", Value: output.Number(wallet.Balance)},
				{Name: "Currency", Value: output.Text(wallet.Currency)},
			}, wallet)
		},
	}
}

func newStatement(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "statement",
		Short: "List every movement of your wallet, with the running balance",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsWalletGetWalletStatementEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			statement := response.JSON200
			deps.Printer.Message("Opening balance %s, closing balance %s (%s).", output.Number(statement.OpeningBalance),
				output.Number(statement.ClosingBalance), output.Text(statement.Currency))
			rows := [][]string{}
			if statement.Lines != nil {
				for _, line := range *statement.Lines {
					rows = append(rows, []string{output.Time(line.At), output.Text(line.Type), output.Number(line.Amount), output.Number(line.RunningBalance)})
				}
			}
			return deps.Printer.Table([]string{"AT", "TYPE", "AMOUNT", "BALANCE"}, rows, statement)
		},
	}
}

func newTopupList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your top-ups",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsTopUpListMyTopUpsEndpointWithResponse(cmd.Context())
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			topups := *response.JSON200
			rows := [][]string{}
			for _, topup := range topups {
				rows = append(rows, []string{output.Text(topup.Id), output.Time(topup.CreatedAt), output.Number(topup.Amount),
					output.Text(topup.Currency), output.Word(topup.Status), output.Text(topup.PaymentRef)})
			}
			return deps.Printer.Table([]string{"ID", "CREATED", "AMOUNT", "CURRENCY", "STATUS", "PAYMENT REF"}, rows, topups)
		},
	}
}
