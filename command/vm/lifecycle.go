package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/command/catalog"
	"github.com/OpenViCloud/titan-cli/command/sshkey"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

// maxUserDataBytes is the API's limit on userData, in UTF-8 bytes (titan-ops features/vm/design.md#vm-create-flow).
const maxUserDataBytes = 32768

const (
	pollInterval   = 5 * time.Second
	defaultTimeout = 10 * time.Minute
	// A create whose answer was lost (no answer, 502/503/504) is sent again with the same Idempotency-Key, so the
	// server makes one VM however many times it arrives (titan-ops architecture/http-contract.md#idempotency-key).
	createAttempts = 3
	retryPause     = 2 * time.Second
)

// goal is what a request ends in: once the VM is settled (no request waiting on it), reached says whether it got
// there (titan-ops features/cli/design.md#vm-wait).
type goal struct {
	want    string
	reached func(status api.VmStatus) bool
	// anyReasonFails: a new VM carries no failure reason until its create gives up, and the VM may still go on to
	// Running after that (the instance exists, the reconciler reads it), so a reason ends the wait as a failure.
	// Not for start or stop: a reason left by an earlier request stays until a later one succeeds.
	anyReasonFails bool
}

var (
	running = goal{want: "Running or Ready", reached: func(status api.VmStatus) bool {
		return status == api.VmStatusRunning || status == api.VmStatusReady
	}}
	createdGoal = goal{want: running.want, reached: running.reached, anyReasonFails: true}
	stopped     = goal{want: "Stopped", reached: func(status api.VmStatus) bool {
		return status == api.VmStatusStopped
	}}
	deleted = goal{want: "deleted", reached: func(status api.VmStatus) bool {
		return status == api.VmStatusDeleted
	}}
)

// settled says no request waits on the VM and its status is not Unknown: an Incus word, or NotFound, Failed, Deleted.
// Unknown is waited out like a pending request (the next observation replaces it), and so is a status word the CLI
// does not know: the API may add words without breaking /v1.
func settled(vm *api.VmQueryResult) bool {
	if vm.Status == nil {
		return false
	}
	switch *vm.Status {
	case api.VmStatusRunning, api.VmStatusReady, api.VmStatusStopped, api.VmStatusFrozen, api.VmStatusError,
		api.VmStatusNotFound, api.VmStatusFailed, api.VmStatusDeleted:
		return true
	}
	return false
}

type waitFlags struct {
	wait    bool
	timeout time.Duration
}

func (w *waitFlags) add(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&w.wait, "wait", false, "wait until the request is done")
	cmd.Flags().DurationVar(&w.timeout, "timeout", defaultTimeout, "how long --wait waits")
}

func newList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your VMs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			vms, err := list(cmd.Context(), client)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, vm := range vms {
				rows = append(rows, []string{output.Text(vm.Name), output.Text(vm.Id), output.Text(vm.ClusterId),
					output.Word(vm.Status), output.Text(vm.IpAddress)})
			}
			return deps.Printer.Table([]string{"NAME", "ID", "CLUSTER", "STATUS", "IPV4"}, rows, vms)
		},
	}
}

func newGet(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "get <vm name or id>",
		Short: "Show one VM",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			id, _, err := resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			vm, err := get(cmd.Context(), client, id)
			if err != nil {
				return err
			}
			return printVm(deps, vm)
		},
	}
}

func newCreate(deps *command.Deps) *cobra.Command {
	var cluster, network, template, size, userDataFile string
	var sshKeys []string
	var diskSizeGb int32
	var consolePasswordStdin bool
	var flags waitFlags
	create := &cobra.Command{
		Use:   "create <name> --cluster <cluster> --network <network> --template <template> --size <size>",
		Short: "Create a VM",
		Long: "Create a VM. Network, template, size and SSH keys are given by name or id: see `openvicloud template list`,\n" +
			"`openvicloud size list`, `openvicloud ssh-key list`. Without an SSH key you cannot log in over SSH (add one later\n" +
			"with `vm add-ssh-key`); the Console tab of the portal opens a shell on the running VM with no key or password.\n" +
			"--user-data takes cloud-init user data from a file, never from the command line: it is typically several\n" +
			"lines and too long for a shell argument.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			body := api.CreateVmCommand{Name: args[0], ClusterId: &cluster}
			if consolePasswordStdin {
				password, err := readConsolePassword(deps.Stdin)
				if err != nil {
					return err
				}
				body.ConsolePassword = &password
			}
			if userDataFile != "" {
				userData, err := readUserData(userDataFile)
				if err != nil {
					return err
				}
				body.UserData = &userData
			}
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			body.NetworkId, err = resolveNetwork(ctx, client, network)
			if err != nil {
				return err
			}
			body.TemplateId, err = resolveTemplate(ctx, client, cluster, template)
			if err != nil {
				return err
			}
			body.VmOfferingId, err = resolveSize(ctx, client, size)
			if err != nil {
				return err
			}
			keyIds := []string{}
			for _, nameOrId := range sshKeys {
				key, err := sshkey.Resolve(ctx, client, nameOrId)
				if err != nil {
					return err
				}
				keyIds = append(keyIds, *key.Id)
			}
			if len(keyIds) > 0 {
				body.SshKeyIds = &keyIds
			}
			if diskSizeGb > 0 {
				body.DiskSizeGb = &diskSizeGb
			}
			created, err := createVm(ctx, deps, client, body)
			if err != nil {
				return err
			}
			id := *created.VmId
			if !flags.wait {
				deps.Printer.Message("Creating VM %s.", body.Name)
				return deps.Printer.Object([]output.Field{{Name: "ID", Value: id}}, created)
			}
			deps.Printer.Message("Creating VM %s, waiting until it is %s...", body.Name, createdGoal.want)
			vm, err := waitFor(ctx, deps, client, id, body.Name, createdGoal, flags.timeout)
			if err != nil {
				return err
			}
			return printVm(deps, vm)
		},
	}
	create.Flags().StringVar(&cluster, "cluster", "", "cluster id (see `openvicloud cluster list`)")
	create.Flags().StringVar(&network, "network", "", "network name or id, in that cluster")
	create.Flags().StringVar(&template, "template", "", "template name or id (see `openvicloud template list`)")
	create.Flags().StringVar(&size, "size", "", "size name or id (see `openvicloud size list`)")
	create.Flags().StringArrayVar(&sshKeys, "ssh-key", nil, "SSH key name or id to install; repeat for several keys")
	create.Flags().Int32Var(&diskSizeGb, "disk-size", 0, "disk size in GB (default: the template's)")
	create.Flags().BoolVar(&consolePasswordStdin, "console-password-stdin", false,
		"deprecated, the portal's console asks for no password: read a password (12 to 72 characters) from stdin and set it for user ubuntu in the VM")
	create.Flags().StringVar(&userDataFile, "user-data", "",
		"file holding cloud-init user data, sent exactly as written; at most 32768 bytes of UTF-8")
	for _, name := range []string{"cluster", "network", "template", "size"} {
		create.MarkFlagRequired(name)
	}
	flags.add(create)
	return create
}

// readConsolePassword takes all of stdin less one line end: the password never goes on the command line, where other
// users of the machine and the shell history see it (titan-ops features/vm/design.md#console-password).
func readConsolePassword(stdin io.Reader) (string, error) {
	contents, err := io.ReadAll(stdin)
	if err != nil {
		return "", fmt.Errorf("reading the console password from stdin: %w", err)
	}
	password := strings.TrimSuffix(string(contents), "\n")
	password = strings.TrimSuffix(password, "\r")
	if password == "" {
		return "", errors.New("no console password on stdin: pipe it in, e.g. `openvicloud vm create ... --console-password-stdin < password.txt`")
	}
	return password, nil
}

// readUserData takes the exact bytes of file as cloud-init user data. The API stores and returns userData
// verbatim and limits it to maxUserDataBytes of UTF-8 (titan-ops features/vm/design.md#vm-create-flow); checking
// the limit here, before any request, avoids a validation round trip for a file that was always too big.
func readUserData(file string) (string, error) {
	content, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("cannot read the user data file %s: %w", file, err)
	}
	if len(content) > maxUserDataBytes {
		return "", fmt.Errorf("the user data file %s is %d bytes, more than the %d byte limit", file, len(content), maxUserDataBytes)
	}
	// encoding/json replaces invalid UTF-8 with U+FFFD when it marshals a string, which would silently send
	// something other than the file's exact content.
	if !utf8.Valid(content) {
		return "", fmt.Errorf("the user data file %s is not valid UTF-8", file)
	}
	return string(content), nil
}

// createVm sends the create, again with the same key while its answer is lost.
func createVm(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, body api.CreateVmCommand) (*api.CreateVmCommandResult, error) {
	params := &api.TitanInfrastructureEndpointsVmCreateVmEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
	var lastErr error
	for attempt := 1; attempt <= createAttempts; attempt++ {
		if attempt > 1 {
			deps.Clock.Sleep(retryPause)
		}
		response, err := client.TitanInfrastructureEndpointsVmCreateVmEndpointWithResponse(ctx, params, body)
		if err != nil {
			lastErr = err
			continue
		}
		if response.JSON202 != nil {
			return response.JSON202, nil
		}
		lastErr = output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
		answerLost := response.StatusCode() == http.StatusBadGateway || response.StatusCode() == http.StatusServiceUnavailable ||
			response.StatusCode() == http.StatusGatewayTimeout
		if !answerLost {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

func newRename(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "rename <vm name or id> <new name>",
		Short: "Rename a VM",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			id, name, err := resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			// UpdateVmBody also carries stopTimeoutSeconds (titan-ops features/vm/design.md#vm-stop-timeout); the CLI
			// has no flag for it yet, so this PATCH only ever sets the name.
			newName := args[1]
			response, err := client.TitanInfrastructureEndpointsVmUpdateVmEndpointWithResponse(cmd.Context(), id, api.UpdateVmBody{Name: &newName})
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusNoContent {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			deps.Printer.Message("VM %s renamed to %s.", name, args[1])
			return nil
		},
	}
}

// request is stop, start or delete: one call that answers 202, then optionally the wait for its goal.
type request struct {
	verb  string
	short string
	goal  goal
	send  func(ctx context.Context, client *api.ClientWithResponses, id string) (*http.Response, []byte, error)
}

func newRequest(deps *command.Deps, r request) *cobra.Command {
	var flags waitFlags
	var yes bool
	cmd := &cobra.Command{
		Use:   r.verb + " <vm name or id>",
		Short: r.short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			id, name, err := resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			isDelete := r.verb == "delete"
			if isDelete && !yes && !deps.Confirm(fmt.Sprintf("Delete VM %s (%s)? Its disk is deleted with it.", name, id)) {
				return fmt.Errorf("the VM was not deleted")
			}
			httpResponse, responseBody, err := r.send(ctx, client, id)
			if err != nil {
				return err
			}
			if httpResponse.StatusCode != http.StatusAccepted {
				return output.Explain(api.ProblemOf(httpResponse, responseBody))
			}
			if !flags.wait {
				deps.Printer.Message("Request to %s VM %s sent.", r.verb, name)
				return nil
			}
			deps.Printer.Message("Request to %s VM %s sent, waiting until it is %s...", r.verb, name, r.goal.want)
			vm, err := waitFor(ctx, deps, client, id, name, r.goal, flags.timeout)
			if err != nil {
				return err
			}
			if isDelete {
				deps.Printer.Message("VM %s deleted.", name)
				return nil
			}
			return printVm(deps, vm)
		},
	}
	flags.add(cmd)
	if r.verb == "delete" {
		cmd.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	}
	return cmd
}

func newStart(deps *command.Deps) *cobra.Command {
	return newRequest(deps, request{verb: "start", short: "Start a stopped (or resume a frozen) VM", goal: running,
		send: func(ctx context.Context, client *api.ClientWithResponses, id string) (*http.Response, []byte, error) {
			response, err := client.TitanInfrastructureEndpointsVmStartVmEndpointWithResponse(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			return response.HTTPResponse, response.Body, nil
		}})
}

func newStop(deps *command.Deps) *cobra.Command {
	return newRequest(deps, request{verb: "stop", short: "Stop a VM (its disk stays, compute is no longer billed)", goal: stopped,
		send: func(ctx context.Context, client *api.ClientWithResponses, id string) (*http.Response, []byte, error) {
			response, err := client.TitanInfrastructureEndpointsVmStopVmEndpointWithResponse(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			return response.HTTPResponse, response.Body, nil
		}})
}

func newDelete(deps *command.Deps) *cobra.Command {
	return newRequest(deps, request{verb: "delete", short: "Delete a VM and its disk", goal: deleted,
		send: func(ctx context.Context, client *api.ClientWithResponses, id string) (*http.Response, []byte, error) {
			response, err := client.TitanInfrastructureEndpointsVmDeleteVmEndpointWithResponse(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			return response.HTTPResponse, response.Body, nil
		}})
}

// waitFor reads the VM until it is settled, then says whether the request reached its goal. A deleted VM may answer
// 404 instead of status Deleted; the VM it returns is then nil.
func waitFor(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, id string, name string, g goal, timeout time.Duration) (*api.VmQueryResult, error) {
	var last *api.VmQueryResult
	gone := false
	err := wait.Until(ctx, deps.Clock, timeout, pollInterval, func(ctx context.Context) (bool, error) {
		response, err := client.TitanInfrastructureEndpointsVmGetVmEndpointWithResponse(ctx, id)
		if err != nil {
			return false, err
		}
		if response.StatusCode() == http.StatusNotFound {
			gone = true
			return true, nil
		}
		if response.JSON200 == nil {
			return false, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
		}
		last = response.JSON200
		if g.anyReasonFails && last.RequestFailureReason != nil {
			return true, nil
		}
		return settled(last), nil
	})
	if errors.Is(err, wait.ErrTimeout) {
		return nil, fmt.Errorf("VM %s is still %s after %s, check it with `openvicloud vm get %s`",
			name, output.Word(last.Status), timeout, name)
	}
	if err != nil {
		return nil, err
	}
	if gone {
		if g.reached(api.VmStatusDeleted) {
			return nil, nil
		}
		return nil, fmt.Errorf("VM %s no longer exists", name)
	}
	if g.anyReasonFails && last.RequestFailureReason != nil {
		return nil, fmt.Errorf("the request for VM %s failed: %s", name, *last.RequestFailureReason)
	}
	if g.reached(*last.Status) {
		return last, nil
	}
	if last.RequestFailureReason != nil {
		return nil, fmt.Errorf("the request for VM %s failed: %s", name, *last.RequestFailureReason)
	}
	if *last.Status == api.VmStatusNotFound {
		return nil, fmt.Errorf("VM %s is NotFound, not %s: Incus no longer has its instance", name, g.want)
	}
	return nil, fmt.Errorf("VM %s is %s, not %s: the request did not complete", name, output.Word(last.Status), g.want)
}

func list(ctx context.Context, client *api.ClientWithResponses) ([]api.VmQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsVmListVmsEndpointWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

func get(ctx context.Context, client *api.ClientWithResponses, id string) (*api.VmQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsVmGetVmEndpointWithResponse(ctx, id)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return response.JSON200, nil
}

func printVm(deps *command.Deps, vm *api.VmQueryResult) error {
	fields := []output.Field{
		{Name: "ID", Value: output.Text(vm.Id)},
		{Name: "Name", Value: output.Text(vm.Name)},
		{Name: "Cluster", Value: output.Text(vm.ClusterId)},
		{Name: "Status", Value: output.Word(vm.Status)},
		{Name: "IPv4", Value: output.Text(vm.IpAddress)},
		{Name: "Public IPv6", Value: output.Text(vm.PublicIpv6Address)},
		{Name: "Network", Value: output.Text(vm.NetworkId)},
		{Name: "Size", Value: output.Text(vm.VmOfferingId)},
		{Name: "Template", Value: output.Text(vm.TemplateId)},
		{Name: "Disk GB", Value: output.Int(vm.DiskSizeGb)},
		{Name: "Created", Value: output.Time(vm.CreatedAt)},
	}
	if vm.RequestFailureReason != nil {
		fields = append(fields, output.Field{Name: "Request failed", Value: *vm.RequestFailureReason})
	}
	return deps.Printer.Object(fields, vm)
}

func resolveNetwork(ctx context.Context, client *api.ClientWithResponses, nameOrId string) (string, error) {
	response, err := client.TitanInfrastructureEndpointsNetworkListNetworksEndpointWithResponse(ctx)
	if err != nil {
		return "", err
	}
	if response.JSON200 == nil {
		return "", output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	for _, network := range *response.JSON200 {
		if network.Id == nil {
			continue
		}
		if *network.Id == nameOrId || (network.Name != nil && *network.Name == nameOrId) {
			return *network.Id, nil
		}
	}
	return "", fmt.Errorf("no network named %q in your tenant: see your networks on the portal", nameOrId)
}

func resolveTemplate(ctx context.Context, client *api.ClientWithResponses, cluster string, nameOrId string) (string, error) {
	templates, err := catalog.Templates(ctx, client, cluster)
	if err != nil {
		return "", err
	}
	for _, template := range templates {
		if template.Id == nil {
			continue
		}
		if *template.Id == nameOrId || (template.Name != nil && *template.Name == nameOrId) {
			return *template.Id, nil
		}
	}
	return "", fmt.Errorf("no template named %q in cluster %s: see `openvicloud template list --cluster %s`", nameOrId, cluster, cluster)
}

func resolveSize(ctx context.Context, client *api.ClientWithResponses, nameOrId string) (string, error) {
	sizes, err := catalog.Sizes(ctx, client)
	if err != nil {
		return "", err
	}
	for _, size := range sizes {
		if size.Id == nil {
			continue
		}
		if *size.Id == nameOrId || (size.Name != nil && *size.Name == nameOrId) {
			return *size.Id, nil
		}
	}
	return "", fmt.Errorf("no size named %q: see `openvicloud size list`", nameOrId)
}
