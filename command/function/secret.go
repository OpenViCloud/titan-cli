package function

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
)

func newSecret(deps *command.Deps) *cobra.Command {
	secret := &cobra.Command{
		Use:   "secret",
		Short: "Secrets your functions read as environment variables",
	}
	secret.AddCommand(newSecretSet(deps), newSecretList(deps), newSecretDelete(deps))
	return secret
}

func newSecretSet(deps *command.Deps) *cobra.Command {
	var valueStdin bool
	set := &cobra.Command{
		Use:   "set <name> --value-stdin",
		Short: "Create a secret, or add a new version to it, with the value read from stdin",
		Long: "Create a function secret, or add a new version to the one with this name. The value is all of stdin less one\n" +
			"trailing line end; it is never taken from the command line, where other users of the machine and your shell\n" +
			"history can see it. For example:\n" +
			"  printf %s \"$DB_PASSWORD\" | openvicloud function secret set db-password --value-stdin\n" +
			"The version number is printed. A deployed function keeps the version it was deployed with: deploy again to\n" +
			"use a new one.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !valueStdin {
				return fmt.Errorf("the value is read from stdin: pass --value-stdin and pipe it in, e.g. `printf %%s \"$VALUE\" | openvicloud function secret set %s --value-stdin`", args[0])
			}
			value, err := readStdinValue(deps.Stdin, "secret value")
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			name := args[0]
			secrets, err := listSecrets(ctx, client)
			if err != nil {
				return err
			}
			if hasSecret(secrets, name) {
				params := &api.TitanInfrastructureEndpointsFunctionSecretAddFunctionSecretVersionEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
				response, err := client.TitanInfrastructureEndpointsFunctionSecretAddFunctionSecretVersionEndpointWithResponse(ctx, name, params,
					api.AddFunctionSecretVersionBody{Value: &value})
				if err != nil {
					return err
				}
				if response.JSON201 == nil {
					return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
				}
				deps.Printer.Message("Added a version to secret %s.", name)
				return printVersion(deps, response.JSON201.Version, response.JSON201)
			}
			params := &api.TitanInfrastructureEndpointsFunctionSecretCreateFunctionSecretEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			response, err := client.TitanInfrastructureEndpointsFunctionSecretCreateFunctionSecretEndpointWithResponse(ctx, params,
				api.CreateFunctionSecretCommand{Name: &name, Value: &value})
			if err != nil {
				return err
			}
			if response.JSON201 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			deps.Printer.Message("Created secret %s.", name)
			return printVersion(deps, response.JSON201.Version, response.JSON201)
		},
	}
	set.Flags().BoolVar(&valueStdin, "value-stdin", false, "read the value from stdin")
	return set
}

func printVersion(deps *command.Deps, version *int32, value any) error {
	return deps.Printer.Object([]output.Field{{Name: "Version", Value: output.Int(version)}}, value)
}

// readStdinValue takes all of stdin less one line end ("\n", then "\r"): the value never goes on the command line
// (titan-ops features/cli/design.md#vm-lifecycle, the same rule as the console password).
func readStdinValue(stdin io.Reader, what string) (string, error) {
	contents, err := io.ReadAll(stdin)
	if err != nil {
		return "", fmt.Errorf("reading the %s from stdin: %w", what, err)
	}
	value := strings.TrimSuffix(string(contents), "\n")
	value = strings.TrimSuffix(value, "\r")
	if value == "" {
		return "", fmt.Errorf("no %s on stdin: pipe it in, e.g. `printf %%s \"$VALUE\" | openvicloud function secret set <name> --value-stdin`", what)
	}
	return value, nil
}

func hasSecret(secrets []api.FunctionSecretQueryResult, name string) bool {
	for _, secret := range secrets {
		if secret.Name != nil && *secret.Name == name {
			return true
		}
	}
	return false
}

func listSecrets(ctx context.Context, client *api.ClientWithResponses) ([]api.FunctionSecretQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsFunctionSecretListFunctionSecretsEndpointWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

func newSecretList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your function secrets (the API never returns a value)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			secrets, err := listSecrets(cmd.Context(), client)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, secret := range secrets {
				users := []string{}
				if secret.UsedBy != nil {
					for _, use := range *secret.UsedBy {
						users = append(users, output.Text(use.FunctionName))
					}
				}
				usedBy := "-"
				if len(users) > 0 {
					usedBy = strings.Join(users, ", ")
				}
				rows = append(rows, []string{output.Text(secret.Name), output.Int(secret.LatestVersion), output.Time(secret.CreatedAt), usedBy})
			}
			return deps.Printer.Table([]string{"NAME", "LATEST VERSION", "CREATED", "USED BY"}, rows, secrets)
		},
	}
}

func newSecretDelete(deps *command.Deps) *cobra.Command {
	var yes bool
	remove := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a function secret and all its versions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			name := args[0]
			if !yes && !deps.Confirm(fmt.Sprintf("Delete function secret %s with all its versions?", name)) {
				return fmt.Errorf("the secret was not deleted")
			}
			response, err := client.TitanInfrastructureEndpointsFunctionSecretDeleteFunctionSecretEndpointWithResponse(ctx, name)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusNoContent {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			deps.Printer.Message("Secret %s deleted.", name)
			return nil
		},
	}
	remove.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return remove
}
