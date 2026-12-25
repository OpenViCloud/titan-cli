// Package function is `openvicloud function`: OVC Function deploys, their logs, secrets and URL keys (titan-ops
// features/ovc-function/design.md, features/cli/design.md).
//
// A function is deployed as a version (a zip plus its config, or the config alone with `--from-version`) and then made
// the running one; both steps and the wait for Active are `function deploy`. Secret values and URL keys never travel on
// the command line.
package function

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

const (
	pollInterval   = 5 * time.Second
	defaultTimeout = 10 * time.Minute
	// A request whose answer was lost (no answer, 502/503/504) is sent again with the same Idempotency-Key, so the
	// server does it once however many times it arrives (titan-ops architecture/http-contract.md#idempotency-key).
	sendAttempts = 3
	retryPause   = 2 * time.Second
)

func New(deps *command.Deps) *cobra.Command {
	function := &cobra.Command{
		Use:   "function",
		Short: "Your functions (OVC Function)",
	}
	function.AddCommand(newList(deps), newGet(deps), newDeploy(deps), newDelete(deps), newLogs(deps), newVersions(deps),
		newSecret(deps), newKey(deps), newHostname(deps), newRuntime(deps), newSize(deps))
	return function
}

func newList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your functions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			functions, err := list(cmd.Context(), client)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, f := range functions {
				rows = append(rows, []string{output.Text(f.Name), output.Text(f.Id), output.Text(f.ClusterId),
					output.Word(f.Status), output.Text(f.Url)})
			}
			return deps.Printer.Table([]string{"NAME", "ID", "CLUSTER", "STATUS", "URL"}, rows, functions)
		},
	}
}

func newGet(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "get <function name or id>",
		Short: "Show one function",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			found, err := resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			f, err := get(cmd.Context(), client, *found.Id)
			if err != nil {
				return err
			}
			return printFunction(deps, f)
		},
	}
}

func newDelete(deps *command.Deps) *cobra.Command {
	var yes, waitFlag bool
	var timeout time.Duration
	remove := &cobra.Command{
		Use:   "delete <function name or id>",
		Short: "Delete a function and its URL",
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
			if !yes && !deps.Confirm(fmt.Sprintf("Delete function %s (%s)? Its URL stops working.", name, id)) {
				return fmt.Errorf("the function was not deleted")
			}
			response, err := client.TitanInfrastructureEndpointsFunctionDeleteFunctionEndpointWithResponse(ctx, id)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusAccepted {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			if !waitFlag {
				deps.Printer.Message("Request to delete function %s sent.", name)
				return nil
			}
			deps.Printer.Message("Request to delete function %s sent, waiting until it is deleted...", name)
			_, err = waitFor(ctx, deps, client, id, name, baselineOf(&found), target{
				want:     "deleted",
				isDelete: true,
				ready: func(f *api.FunctionQueryResult, seenDeploying bool) bool {
					return f.Status != nil && *f.Status == api.FunctionStatusDeleted
				},
			}, timeout)
			if err != nil {
				return err
			}
			deps.Printer.Message("Function %s deleted.", name)
			return nil
		},
	}
	remove.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	remove.Flags().BoolVar(&waitFlag, "wait", false, "wait until the function is deleted")
	remove.Flags().DurationVar(&timeout, "timeout", defaultTimeout, "how long --wait waits")
	return remove
}

// logWindow is how far back the API keeps log lines (titan-ops features/ovc-function/design.md).
const logWindow = 7 * 24 * time.Hour

var sinceText = regexp.MustCompile(`^([0-9]+)([smhd])$`)

// parseSince is the start of the log window: a length of time back from now (15m, 1h, 24h, 7d) or an RFC 3339
// time.
func parseSince(text string, now time.Time) (time.Time, error) {
	if match := sinceText.FindStringSubmatch(text); match != nil {
		count, err := strconv.ParseInt(match[1], 10, 32)
		if err != nil || count == 0 {
			return time.Time{}, fmt.Errorf("--since %q: use a length such as 15m, 1h, 24h or 7d, or an RFC 3339 time", text)
		}
		unit := map[string]time.Duration{"s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[match[2]]
		// Checked in counts, so a huge count never reaches the multiplication, which would overflow a Duration.
		if count > int64(logWindow/unit) {
			return time.Time{}, fmt.Errorf("--since %q is further back than the 7 days the API keeps: use 7d or less", text)
		}
		return now.Add(-time.Duration(count) * unit), nil
	}
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, fmt.Errorf("--since %q: use a length such as 15m, 1h, 24h or 7d, or an RFC 3339 time", text)
	}
	return at, nil
}

func newLogs(deps *command.Deps) *cobra.Command {
	var since string
	var limit int32
	logs := &cobra.Command{
		Use:   "logs <function name or id>",
		Short: "Show the log lines of a function, newest first",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			params := &api.TitanInfrastructureEndpointsFunctionGetFunctionLogsEndpointParams{}
			if cmd.Flags().Changed("since") {
				at, err := parseSince(since, deps.Clock.Now())
				if err != nil {
					return err
				}
				params.Since = &at
			}
			if cmd.Flags().Changed("limit") {
				if limit < 1 {
					return fmt.Errorf("--limit must be a positive number")
				}
				params.Limit = &limit
			}
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			found, err := resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			response, err := client.TitanInfrastructureEndpointsFunctionGetFunctionLogsEndpointWithResponse(ctx, *found.Id, params)
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			lines := *response.JSON200
			if deps.Printer.Format == output.FormatJson {
				return deps.Printer.Object(nil, lines)
			}
			for _, line := range lines {
				fmt.Fprintf(deps.Printer.Out, "%s %s %s\n", output.Time(line.Time), plainText(output.Text(line.Stream)), plainText(output.Text(line.Message)))
			}
			return nil
		},
	}
	logs.Flags().StringVar(&since, "since", "", "only lines newer than this: a length such as 15m, 1h, 24h, 7d (a length is at most 7 days), or an RFC 3339 time (default: the API's window)")
	logs.Flags().Int32Var(&limit, "limit", 0, "at most this many lines (default: the API's limit)")
	return logs
}

// plainText makes text from a function safe to print on a terminal and one line long: a control character other than
// tab (C0, DEL, C1) is shown as an escape instead of being sent to the terminal, so a line cannot move the cursor,
// recolour the screen or forge a second record.
func plainText(text string) string {
	var out strings.Builder
	for _, r := range text {
		switch {
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\r':
			out.WriteString(`\r`)
		case r == '\t':
			out.WriteRune(r)
		case r < 0x80 && unicode.IsControl(r):
			fmt.Fprintf(&out, `\x%02x`, r)
		case unicode.IsControl(r):
			fmt.Fprintf(&out, `\u%04x`, r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func newVersions(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "versions <function name or id>",
		Short: "List the kept versions of a function, newest first",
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
			response, err := client.TitanInfrastructureEndpointsFunctionListFunctionVersionsEndpointWithResponse(ctx, *found.Id)
			if err != nil {
				return err
			}
			if response.JSON200 == nil {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			versions := *response.JSON200
			rows := [][]string{}
			for _, v := range versions {
				rows = append(rows, []string{output.Int(v.Number), output.Text(v.Id), versionState(&found, v.Id), output.Text(v.Runtime),
					output.Int(v.MemoryMiB), output.Int(v.TimeoutSeconds), output.Int(v.CronTimeoutSeconds), output.Int(v.MinInstances), output.Int(v.MaxInstances), output.Text(v.Schedule), output.Time(v.CreatedAt)})
			}
			return deps.Printer.Table([]string{"NUMBER", "ID", "STATE", "RUNTIME", "MEMORY MIB", "TIMEOUT S", "RUN TIMEOUT S", "MIN", "MAX", "SCHEDULE", "CREATED"}, rows, versions)
		},
	}
}

// versionState says whether a version is the one running or the one being deployed.
func versionState(f *api.FunctionQueryResult, versionId *string) string {
	if versionId == nil {
		return "-"
	}
	if f.RunningVersionId != nil && *f.RunningVersionId == *versionId {
		return "running"
	}
	if f.DeployingVersionId != nil && *f.DeployingVersionId == *versionId {
		return "deploying"
	}
	return "-"
}

func printFunction(deps *command.Deps, f *api.FunctionQueryResult) error {
	fields := []output.Field{
		{Name: "ID", Value: output.Text(f.Id)},
		{Name: "Name", Value: output.Text(f.Name)},
		{Name: "Cluster", Value: output.Text(f.ClusterId)},
		{Name: "Status", Value: output.Word(f.Status)},
		{Name: "URL", Value: output.Text(f.Url)},
		{Name: "Running version", Value: output.Text(f.RunningVersionId)},
		{Name: "Deploying version", Value: output.Text(f.DeployingVersionId)},
		{Name: "Auth mode", Value: output.Text(f.AuthMode)},
		{Name: "Key version", Value: output.Int(f.KeyVersion)},
		{Name: "Created", Value: output.Time(f.CreatedAt)},
	}
	if f.RequestFailureReason != nil {
		fields = append(fields, output.Field{Name: "Request failed", Value: *f.RequestFailureReason})
	}
	return deps.Printer.Object(fields, f)
}

func list(ctx context.Context, client *api.ClientWithResponses) ([]api.FunctionQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsFunctionListFunctionsEndpointWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

func get(ctx context.Context, client *api.ClientWithResponses, id string) (*api.FunctionQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsFunctionGetFunctionEndpointWithResponse(ctx, id)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return response.JSON200, nil
}

// find is the function of the tenant whose id or name is nameOrId; found is false when there is none.
func find(ctx context.Context, client *api.ClientWithResponses, nameOrId string) (found api.FunctionQueryResult, ok bool, err error) {
	functions, err := list(ctx, client)
	if err != nil {
		return api.FunctionQueryResult{}, false, err
	}
	for _, f := range functions {
		if f.Id == nil {
			continue
		}
		if *f.Id == nameOrId || (f.Name != nil && *f.Name == nameOrId) {
			return f, true, nil
		}
	}
	return api.FunctionQueryResult{}, false, nil
}

func resolve(ctx context.Context, client *api.ClientWithResponses, nameOrId string) (api.FunctionQueryResult, error) {
	f, ok, err := find(ctx, client, nameOrId)
	if err != nil {
		return api.FunctionQueryResult{}, err
	}
	if !ok {
		return api.FunctionQueryResult{}, fmt.Errorf("no function named %q in your tenant: see `openvicloud function list`", nameOrId)
	}
	return f, nil
}

// failure is the request failure a function carried before a command sent its request. A failed request leaves its
// reason on the function until a later one succeeds, so a wait must tell a failure of its own request from this one.
type failure struct {
	reason *string
	at     *time.Time
}

func baselineOf(f *api.FunctionQueryResult) failure {
	return failure{reason: f.RequestFailureReason, at: f.RequestFailedAt}
}

// newFailure is the reason of a failure that is not the baseline.
func (b failure) newFailure(f *api.FunctionQueryResult) (string, bool) {
	if f.RequestFailureReason == nil || *f.RequestFailureReason == "" {
		return "", false
	}
	sameReason := b.reason != nil && *b.reason == *f.RequestFailureReason
	sameTime := (b.at == nil && f.RequestFailedAt == nil) || (b.at != nil && f.RequestFailedAt != nil && b.at.Equal(*f.RequestFailedAt))
	if sameReason && sameTime {
		return "", false
	}
	return *f.RequestFailureReason, true
}

// endedError is a wait that ended because the function's request did not end where it was meant to: it failed, or the
// function ended in another state. A timeout, or a read that failed, is not one: the request may still be running.
// requestFailed tells the request itself failed with a reason, as opposed to the function ending in another state.
type endedError struct {
	message       string
	requestFailed bool
}

func (e *endedError) Error() string { return e.message }

func ended(format string, args ...any) error {
	return &endedError{message: fmt.Sprintf(format, args...)}
}

// target is what a wait ends in. ready is told whether the function was seen Deploying: a key change on a running
// function ends Active again, and the first read may still show the Active from before.
type target struct {
	want     string
	ready    func(f *api.FunctionQueryResult, seenDeploying bool) bool
	isDelete bool
}

// waitFor reads the function until it reaches the target. A reason the request failed with (not one the function
// already had), a status the request cannot end in, or the function leaving Deploying without reaching the target
// is an error; so is running out of timeout (the request keeps going).
func waitFor(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, id string, name string, before failure, t target, timeout time.Duration) (*api.FunctionQueryResult, error) {
	var last, reached *api.FunctionQueryResult
	seenDeploying := false
	gone := false
	err := wait.Until(ctx, deps.Clock, timeout, pollInterval, func(ctx context.Context) (bool, error) {
		response, err := client.TitanInfrastructureEndpointsFunctionGetFunctionEndpointWithResponse(ctx, id)
		if err != nil {
			return false, err
		}
		if response.StatusCode() == http.StatusNotFound && t.isDelete {
			gone = true
			return true, nil
		}
		if response.JSON200 == nil {
			return false, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
		}
		f := response.JSON200
		last = f
		if reason, failed := before.newFailure(f); failed {
			return false, &endedError{message: fmt.Sprintf("the request for function %s failed: %s", name, reason), requestFailed: true}
		}
		if t.ready(f, seenDeploying) {
			reached = f
			return true, nil
		}
		status := api.FunctionStatus("")
		if f.Status != nil {
			status = *f.Status
		}
		switch status {
		case api.FunctionStatusDeploying:
			seenDeploying = true
		case api.FunctionStatusDeleting:
			if !t.isDelete {
				return false, ended("function %s is being deleted", name)
			}
		case api.FunctionStatusDeleted, api.FunctionStatusNotFound:
			return false, ended("function %s is %s, not %s", name, status, t.want)
		default:
			if seenDeploying && !t.isDelete {
				return false, ended("function %s is %s, not %s: the request did not complete", name, status, t.want)
			}
		}
		return false, nil
	})
	if errors.Is(err, wait.ErrTimeout) {
		return nil, fmt.Errorf("function %s is still %s after %s, check it with `openvicloud function get %s`",
			name, output.Word(last.Status), timeout, name)
	}
	if err != nil {
		return nil, err
	}
	if gone {
		return nil, nil
	}
	return reached, nil
}

// retryLost runs send up to sendAttempts times while it says the answer was lost; the caller sends the same
// Idempotency-Key every time.
func retryLost(ctx context.Context, deps *command.Deps, send func() (lost bool, err error)) error {
	var last error
	for attempt := 1; attempt <= sendAttempts; attempt++ {
		if attempt > 1 {
			deps.Clock.Sleep(retryPause)
		}
		lost, err := send()
		if err == nil {
			return nil
		}
		last = err
		if !lost || ctx.Err() != nil {
			return err
		}
	}
	return last
}

// answerLost says the request may have reached the server without its answer reaching us.
func answerLost(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}
