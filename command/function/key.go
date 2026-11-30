package function

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
)

// keyShape is the key the API accepts: "ovcf_" and 43 characters of unpadded base64url (32 random bytes).
var keyShape = regexp.MustCompile(`^ovcf_[A-Za-z0-9_-]{43}$`)

// newKeyValue mints a key. The control plane keeps only its SHA-256 and never sees how it was made (titan-ops
// features/ovc-function/design.md#function-url).
func newKeyValue() (string, error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("cannot make a key: %w", err)
	}
	return "ovcf_" + base64.RawURLEncoding.EncodeToString(random), nil
}

func newKey(deps *command.Deps) *cobra.Command {
	key := &cobra.Command{
		Use:   "key",
		Short: "Lock a function's URL with a key (callers send it in the X-Function-Key header)",
	}
	key.AddCommand(newKeySet(deps), newKeyRemove(deps))
	return key
}

func newKeySet(deps *command.Deps) *cobra.Command {
	var keyStdin, noWait bool
	var timeout time.Duration
	set := &cobra.Command{
		Use:   "set <function name or id> [--key-stdin]",
		Short: "Lock a function's URL with a new key (replaces the current one)",
		Long: "Lock a function's URL with a key: calls without the header X-Function-Key set to it get 401 and do not run the\n" +
			"function. The CLI makes the key and prints it on stdout, once: OpenViCloud keeps only a hash of it, so it cannot\n" +
			"be shown again. With --key-stdin the key is read from stdin instead (`ovcf_` and 43 characters of A-Z a-z 0-9 - _)\n" +
			"and is not printed. Setting a key on a running function redeploys it, so the command waits until the function is\n" +
			"Active again (--no-wait to return at once). Runtimes that do not check a key (Go) are refused.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			var value string
			var err error
			if keyStdin {
				value, err = readStdinValue(deps.Stdin, "key")
				if err != nil {
					return err
				}
				if !keyShape.MatchString(value) {
					return fmt.Errorf("the key on stdin must be `ovcf_` followed by 43 characters of A-Z a-z 0-9 - _")
				}
			} else {
				value, err = newKeyValue()
				if err != nil {
					return err
				}
			}
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			found, err := resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			name, id := output.Text(found.Name), *found.Id
			params := &api.TitanInfrastructureEndpointsFunctionSetFunctionKeyEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			var result *api.SetFunctionKeyCommandResult
			err = retryLost(ctx, deps, func() (bool, error) {
				response, err := client.TitanInfrastructureEndpointsFunctionSetFunctionKeyEndpointWithResponse(ctx, id, params, api.SetFunctionKeyBody{Key: &value})
				if err != nil {
					return true, err
				}
				if response.JSON201 == nil {
					return answerLost(response.StatusCode()), output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
				}
				result = response.JSON201
				return false, nil
			})
			if err != nil {
				return err
			}
			// Printed before the wait: a wait that fails must not take the only copy of the key with it.
			if err := printKey(deps, value, result, keyStdin); err != nil {
				return err
			}
			if !keyStdin {
				deps.Printer.Message("This key cannot be shown again: OpenViCloud keeps only a hash of it. Callers send it in the X-Function-Key header.")
			}
			// A function that has never run a version stores the key at once: there is no deploy to wait for.
			if noWait || found.RunningVersionId == nil {
				return nil
			}
			version := result.Version
			deps.Printer.Message("Function %s is redeploying with the key, waiting until it is Active...", name)
			_, err = waitFor(ctx, deps, client, id, name, baselineOf(&found), target{
				want: "Active with the new key",
				ready: func(f *api.FunctionQueryResult, seenDeploying bool) bool {
					if f.Status == nil || *f.Status != api.FunctionStatusActive {
						return false
					}
					keyIsNew := version != nil && f.KeyVersion != nil && *f.KeyVersion == *version
					return keyIsNew || seenDeploying
				},
			}, timeout)
			return keyNotApplied(err, name)
		},
	}
	set.Flags().BoolVar(&keyStdin, "key-stdin", false, "read the key from stdin instead of making one")
	set.Flags().BoolVar(&noWait, "no-wait", false, "do not wait for the function to be Active again")
	set.Flags().DurationVar(&timeout, "timeout", defaultTimeout, "how long to wait for the function to be Active")
	return set
}

// keyNotApplied adds to a wait that ended what the customer needs to know. When the deploy of the key change failed,
// the key change did not happen. The other endings (deleted, in another state) say nothing about the key, so the
// suffix only points at the function. A timeout or a failed read is left as it is, as the request may still be running.
func keyNotApplied(err error, name string) error {
	var failed *endedError
	if !errors.As(err, &failed) {
		return err
	}
	if !failed.requestFailed {
		return fmt.Errorf("%w; check the function with 'function get'", err)
	}
	return fmt.Errorf("%w; the key change was not applied: function %s keeps its previous key setting", err, name)
}

// printKey is the result of key set. Made keys are the result: the key alone on stdout in a table (so
// KEY=$(openvicloud function key set f) works), with its version under -o json. A key the customer supplied is
// already theirs, so only its version is printed.
func printKey(deps *command.Deps, value string, result *api.SetFunctionKeyCommandResult, supplied bool) error {
	if supplied {
		return printVersion(deps, result.Version, result)
	}
	if deps.Printer.Format == output.FormatJson {
		return deps.Printer.Object(nil, map[string]any{"key": value, "version": result.Version})
	}
	_, err := fmt.Fprintln(deps.Printer.Out, value)
	return err
}

func newKeyRemove(deps *command.Deps) *cobra.Command {
	var noWait bool
	var timeout time.Duration
	remove := &cobra.Command{
		Use:   "remove <function name or id>",
		Short: "Make a function's URL public again",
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
			name, id := output.Text(found.Name), *found.Id
			response, err := client.TitanInfrastructureEndpointsFunctionRemoveFunctionKeyEndpointWithResponse(ctx, id)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if noWait || found.RunningVersionId == nil {
				deps.Printer.Message("Request to remove the key of function %s sent.", name)
				return nil
			}
			deps.Printer.Message("Request to remove the key of function %s sent, waiting until it is Active...", name)
			_, err = waitFor(ctx, deps, client, id, name, baselineOf(&found), target{
				want: "Active without the key",
				ready: func(f *api.FunctionQueryResult, seenDeploying bool) bool {
					if f.Status == nil || *f.Status != api.FunctionStatusActive {
						return false
					}
					return f.KeyVersion == nil || seenDeploying
				},
			}, timeout)
			if err != nil {
				return keyNotApplied(err, name)
			}
			deps.Printer.Message("The URL of function %s is public again.", name)
			return nil
		},
	}
	remove.Flags().BoolVar(&noWait, "no-wait", false, "do not wait for the function to be Active again")
	remove.Flags().DurationVar(&timeout, "timeout", defaultTimeout, "how long to wait for the function to be Active")
	return remove
}
