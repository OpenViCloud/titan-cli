package function

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
)

const (
	// maxZipBytes is the API's limit on the code part (titan-ops features/ovc-function/design.md#code-limits).
	maxZipBytes = 50 << 20
)

// The default 30 second timeout of the HTTP client is too short for the largest zip on a slow line. A variable so a
// test can shorten it.
var uploadTimeout = 10 * time.Minute

type deployFlags struct {
	zip, runtime, handler, schedule, cluster string
	memory, functionTimeout                  int32
	env, secrets                             []string
	timeout                                  time.Duration
}

func newDeploy(deps *command.Deps) *cobra.Command {
	var flags deployFlags
	deploy := &cobra.Command{
		Use:   "deploy <name> --zip <file> --runtime <runtime>",
		Short: "Upload a new version of a function and make it the running one",
		Long: "Deploy a function: create it if it does not exist yet, upload the zip as a new version, make that version the\n" +
			"running one, and wait until the function is Active. The function's URL is printed on stdout.\n" +
			"The zip is at most 50 MiB. Config is the version's own: a deploy that leaves --memory or --function-timeout out gets\n" +
			"the API's defaults, not the previous version's values. --timeout is how long the command waits, not a setting of\n" +
			"the function.\n" +
			"A secret is named by the environment variable it fills: --secret DB_PASSWORD=db-password:3 (a version number, or\n" +
			"`latest`, the default). Create secrets with `openvicloud function secret set`; their values are never on the\n" +
			"command line.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDeploy(cmd, deps, args[0], &flags)
		},
	}
	deploy.Flags().StringVar(&flags.zip, "zip", "", "the function's code as a zip file, at most 50 MiB")
	deploy.Flags().StringVar(&flags.runtime, "runtime", "", "the runtime of the code, as the portal lists it")
	deploy.Flags().StringVar(&flags.handler, "handler", "", "the entry point, for example main.handler (Go has none)")
	deploy.Flags().Int32Var(&flags.memory, "memory", 0, "memory in MiB (default: the API's)")
	deploy.Flags().Int32Var(&flags.functionTimeout, "function-timeout", 0, "seconds a call of the function may run (default: the API's)")
	deploy.Flags().StringVar(&flags.schedule, "schedule", "", "run on a schedule instead of on a URL call: five cron fields, in UTC")
	deploy.Flags().StringArrayVar(&flags.env, "env", nil, "an environment variable, KEY=VALUE; repeat for several")
	deploy.Flags().StringArrayVar(&flags.secrets, "secret", nil, "a secret as an environment variable, ENV=secret-name[:version]; repeat for several")
	deploy.Flags().StringVar(&flags.cluster, "cluster", "", "function cluster name or id, when the function is created and there is more than one")
	deploy.Flags().DurationVar(&flags.timeout, "timeout", defaultTimeout, "how long to wait for the function to be Active")
	deploy.MarkFlagRequired("zip")
	deploy.MarkFlagRequired("runtime")
	return deploy
}

func runDeploy(cmd *cobra.Command, deps *command.Deps, name string, flags *deployFlags) error {
	ctx := cmd.Context()
	if flags.timeout <= 0 {
		return fmt.Errorf("--timeout must be a positive duration, such as 5m")
	}
	zipSize, err := checkZip(flags.zip)
	if err != nil {
		return err
	}
	config, err := buildConfig(cmd, flags)
	if err != nil {
		return err
	}
	configJson, err := json.Marshal(config)
	if err != nil {
		return err
	}
	body, err := newUploadBody(flags.zip, zipSize, configJson)
	if err != nil {
		return err
	}

	client, err := deps.Client(ctx)
	if err != nil {
		return err
	}
	existing, exists, err := find(ctx, client, name)
	if err != nil {
		return err
	}
	var before failure
	var id string
	if exists {
		id = *existing.Id
		before = baselineOf(&existing)
	} else {
		cluster, err := chooseCluster(ctx, client, flags.cluster)
		if err != nil {
			return err
		}
		deps.Printer.Message("Creating function %s in cluster %s.", name, cluster)
		id, err = createFunction(ctx, client, name, cluster)
		if err != nil {
			return err
		}
	}

	deps.Printer.Message("Uploading %s (%d bytes) as a new version of %s...", filepath.Base(flags.zip), zipSize, name)
	versionId, err := uploadVersion(ctx, deps, id, body)
	if err != nil {
		return err
	}

	deployResponse, err := client.TitanInfrastructureEndpointsFunctionDeployFunctionEndpointWithResponse(ctx, id, api.DeployFunctionBody{VersionId: versionId})
	if err != nil {
		return err
	}
	if deployResponse.StatusCode() != http.StatusAccepted {
		return output.Explain(api.ProblemOf(deployResponse.HTTPResponse, deployResponse.Body))
	}
	deps.Printer.Message("Deploying version %s, waiting until function %s is Active...", versionId, name)
	deployed, err := waitFor(ctx, deps, client, id, name, before, target{
		want: "Active on the new version",
		ready: func(f *api.FunctionQueryResult, seenDeploying bool) bool {
			return f.Status != nil && *f.Status == api.FunctionStatusActive &&
				f.RunningVersionId != nil && *f.RunningVersionId == versionId
		},
	}, flags.timeout)
	if err != nil {
		return err
	}
	if deps.Printer.Format == output.FormatJson {
		return deps.Printer.Object(nil, deployed)
	}
	if deployed.Url == nil || *deployed.Url == "" {
		deps.Printer.Message("Function %s is Active; it has no URL.", name)
		return nil
	}
	fmt.Fprintln(deps.Printer.Out, *deployed.Url)
	return nil
}

// checkZip refuses a missing, empty or too large zip before any request, and returns its size.
func checkZip(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("cannot read the zip %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("the zip %s is not a file", path)
	}
	if info.Size() == 0 {
		return 0, fmt.Errorf("the zip %s is empty", path)
	}
	if info.Size() > maxZipBytes {
		return 0, fmt.Errorf("the zip %s is %d bytes, more than the %d byte (50 MiB) limit", path, info.Size(), int64(maxZipBytes))
	}
	return info.Size(), nil
}

// versionConfig is the config part of the upload. A field the customer left out is not sent, so the API's default
// applies.
type versionConfig struct {
	Runtime        string                                           `json:"runtime"`
	Handler        *string                                          `json:"handler,omitempty"`
	MemoryMiB      *int32                                           `json:"memoryMiB,omitempty"`
	TimeoutSeconds *int32                                           `json:"timeoutSeconds,omitempty"`
	Env            map[string]string                                `json:"env,omitempty"`
	Secrets        map[string]api.UploadFunctionVersionSecretConfig `json:"secrets,omitempty"`
	Schedule       *string                                          `json:"schedule,omitempty"`
}

func buildConfig(cmd *cobra.Command, flags *deployFlags) (*versionConfig, error) {
	config := &versionConfig{Runtime: flags.runtime}
	if strings.TrimSpace(flags.runtime) == "" {
		return nil, fmt.Errorf("--runtime is empty")
	}
	if cmd.Flags().Changed("handler") {
		config.Handler = &flags.handler
	}
	if cmd.Flags().Changed("memory") {
		if flags.memory < 1 {
			return nil, fmt.Errorf("--memory must be a positive number of MiB")
		}
		config.MemoryMiB = &flags.memory
	}
	if cmd.Flags().Changed("function-timeout") {
		if flags.functionTimeout < 1 {
			return nil, fmt.Errorf("--function-timeout must be a positive number of seconds")
		}
		config.TimeoutSeconds = &flags.functionTimeout
	}
	if cmd.Flags().Changed("schedule") {
		if strings.TrimSpace(flags.schedule) == "" {
			return nil, fmt.Errorf("--schedule is empty: give five cron fields, in UTC")
		}
		config.Schedule = &flags.schedule
	}
	for _, text := range flags.env {
		key, value, err := parseEnv(text)
		if err != nil {
			return nil, err
		}
		if config.Env == nil {
			config.Env = map[string]string{}
		}
		if _, repeated := config.Env[key]; repeated {
			return nil, fmt.Errorf("--env %s is given twice", key)
		}
		config.Env[key] = value
	}
	for _, text := range flags.secrets {
		envName, secretName, version, err := parseSecretFlag(text)
		if err != nil {
			return nil, err
		}
		if config.Secrets == nil {
			config.Secrets = map[string]api.UploadFunctionVersionSecretConfig{}
		}
		if _, repeated := config.Secrets[envName]; repeated {
			return nil, fmt.Errorf("--secret %s is given twice", envName)
		}
		config.Secrets[envName] = api.UploadFunctionVersionSecretConfig{Secret: &secretName, Version: version}
	}
	return config, nil
}

// parseEnv splits KEY=VALUE at the first "="; the value may be empty or hold more "=".
func parseEnv(text string) (string, string, error) {
	key, value, found := strings.Cut(text, "=")
	if !found || key == "" {
		return "", "", fmt.Errorf("--env %q: use KEY=VALUE", text)
	}
	return key, value, nil
}

// parseSecretFlag splits ENV=secret-name[:version]. Without a version the secret's latest one is used.
func parseSecretFlag(text string) (envName string, secretName string, version any, err error) {
	envName, rest, found := strings.Cut(text, "=")
	if !found || envName == "" || rest == "" {
		return "", "", nil, fmt.Errorf("--secret %q: use ENV=secret-name or ENV=secret-name:version", text)
	}
	secretName, versionText := rest, "latest"
	if colon := strings.LastIndex(rest, ":"); colon >= 0 {
		secretName, versionText = rest[:colon], rest[colon+1:]
	}
	if secretName == "" {
		return "", "", nil, fmt.Errorf("--secret %q: the secret name is empty", text)
	}
	version, err = secretVersion(versionText)
	if err != nil {
		return "", "", nil, fmt.Errorf("--secret %q: %w", text, err)
	}
	return envName, secretName, version, nil
}

var digits = regexp.MustCompile(`^[0-9]+$`)

// secretVersion is the value sent as a secret's version: the word "latest" or a positive whole number. The API's spec
// gives the field no type, so the generated client holds it as an interface{}.
func secretVersion(text string) (any, error) {
	if text == "latest" {
		return "latest", nil
	}
	if digits.MatchString(text) {
		number, err := strconv.ParseInt(text, 10, 32)
		if err == nil && number > 0 {
			return int(number), nil
		}
	}
	return nil, fmt.Errorf("the secret version %q must be `latest` or a positive whole number", text)
}

// chooseCluster is the cluster of a function that is created: the one named by --cluster, or the only function
// cluster there is.
func chooseCluster(ctx context.Context, client *api.ClientWithResponses, nameOrId string) (string, error) {
	response, err := client.TitanInfrastructureEndpointsCatalogListFunctionClustersEndpointWithResponse(ctx)
	if err != nil {
		return "", err
	}
	if response.JSON200 == nil {
		return "", output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	clusters := *response.JSON200
	if nameOrId != "" {
		for _, cluster := range clusters {
			if cluster.Id != nil && (*cluster.Id == nameOrId || (cluster.Name != nil && *cluster.Name == nameOrId)) {
				return *cluster.Id, nil
			}
		}
		return "", fmt.Errorf("no function cluster named %q", nameOrId)
	}
	switch len(clusters) {
	case 0:
		return "", fmt.Errorf("there is no function cluster: functions are not available here")
	case 1:
		if clusters[0].Id == nil {
			return "", fmt.Errorf("the function cluster has no id")
		}
		return *clusters[0].Id, nil
	}
	names := []string{}
	for _, cluster := range clusters {
		names = append(names, output.Text(cluster.Name))
	}
	return "", fmt.Errorf("there is more than one function cluster (%s): pick one with --cluster", strings.Join(names, ", "))
}

func createFunction(ctx context.Context, client *api.ClientWithResponses, name string, cluster string) (string, error) {
	params := &api.TitanInfrastructureEndpointsFunctionCreateFunctionEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
	response, err := client.TitanInfrastructureEndpointsFunctionCreateFunctionEndpointWithResponse(ctx, params,
		api.CreateFunctionCommand{Name: name, ClusterId: cluster})
	if err != nil {
		return "", err
	}
	if response.JSON201 == nil || response.JSON201.FunctionId == nil {
		return "", output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON201.FunctionId, nil
}

// uploadBody is the multipart body of a version upload, in pieces: everything before the zip, the zip (read from its
// file at send time, never held in memory), everything after it. The pieces are fixed once, so every send of the same
// upload carries the same bytes under the same boundary, as an Idempotency-Key retry requires.
type uploadBody struct {
	contentType string
	head, tail  []byte
	zip         string
	length      int64
}

func newUploadBody(zip string, zipSize int64, configJson []byte) (*uploadBody, error) {
	var framing bytes.Buffer
	writer := multipart.NewWriter(&framing)
	configHeader := textproto.MIMEHeader{}
	configHeader.Set("Content-Disposition", `form-data; name="config"`)
	configHeader.Set("Content-Type", "application/json")
	part, err := writer.CreatePart(configHeader)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(configJson); err != nil {
		return nil, err
	}
	codeHeader := textproto.MIMEHeader{}
	codeHeader.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "code", "filename": filepath.Base(zip)}))
	codeHeader.Set("Content-Type", "application/zip")
	if _, err := writer.CreatePart(codeHeader); err != nil {
		return nil, err
	}
	headLength := framing.Len()
	if err := writer.Close(); err != nil {
		return nil, err
	}
	all := framing.Bytes()
	return &uploadBody{
		contentType: writer.FormDataContentType(),
		head:        all[:headLength],
		tail:        all[headLength:],
		zip:         zip,
		length:      int64(len(all)) + zipSize,
	}, nil
}

// open is one send's reader: head, then the file, then tail; closing it closes the file. The length is known, so the
// request is not chunked.
func (b *uploadBody) open() (io.ReadCloser, error) {
	file, err := os.Open(b.zip)
	if err != nil {
		return nil, fmt.Errorf("cannot read the zip %s: %w", b.zip, err)
	}
	return &uploadReader{
		Reader: io.MultiReader(bytes.NewReader(b.head), file, bytes.NewReader(b.tail)),
		file:   file,
	}, nil
}

type uploadReader struct {
	io.Reader
	file *os.File
}

func (r *uploadReader) Close() error { return r.file.Close() }

// uploadVersion sends the zip and its config as a new version of the function, again with the same key while the
// answer is lost. It uses a client with its own, longer timeout: the others keep the default.
func uploadVersion(ctx context.Context, deps *command.Deps, functionId string, body *uploadBody) (string, error) {
	token, err := deps.AccessToken(ctx)
	if err != nil {
		return "", err
	}
	slow := *deps.HTTP
	slow.Timeout = uploadTimeout
	client, err := api.New(deps.Endpoints.Api, token, deps.Version, &slow)
	if err != nil {
		return "", err
	}
	params := &api.TitanInfrastructureEndpointsFunctionUploadFunctionVersionEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
	setLength := func(ctx context.Context, request *http.Request) error {
		request.ContentLength = body.length
		return nil
	}
	var versionId string
	err = retryLost(ctx, deps, func() (bool, error) {
		reader, err := body.open()
		if err != nil {
			return false, err
		}
		defer reader.Close()
		response, err := client.TitanInfrastructureEndpointsFunctionUploadFunctionVersionEndpointWithBodyWithResponse(ctx, functionId, params, body.contentType, reader, setLength)
		if err != nil {
			// Out of time is not a lost answer: the upload has had all the time there is, and sending it again would
			// take as long. Only an answer that never came back is sent again.
			return !errors.Is(err, context.DeadlineExceeded), err
		}
		if response.JSON201 == nil || response.JSON201.VersionId == nil {
			return answerLost(response.StatusCode()), output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
		}
		versionId = *response.JSON201.VersionId
		return false, nil
	})
	return versionId, err
}
