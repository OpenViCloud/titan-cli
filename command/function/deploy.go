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
	zip, fromVersion, runtime, handler, schedule, cluster string
	memory, functionTimeout, cronTimeout                  int32
	minInstances, maxInstances                            int32
	env, secrets                                          []string
	timeout                                               time.Duration
}

func newDeploy(deps *command.Deps) *cobra.Command {
	var flags deployFlags
	deploy := &cobra.Command{
		Use:   "deploy <name> (--zip <file> --runtime <runtime> | --from-version <number>)",
		Short: "Make a new version of a function and make it the running one",
		Long: "Deploy a function: create it if it does not exist yet, upload the zip (or take the code of an earlier version, below)\n" +
			"as a new version, make that version the running one, and wait until the function is Active. The function's URL is\n" +
			"printed on stdout.\n" +
			"The zip is at most 50 MiB. Config is the version's own: a deploy that leaves --memory, --function-timeout,\n" +
			"--cron-timeout or an instance count out gets the API's defaults, not the previous version's values.\n" +
			"--function-timeout (15 to 60 seconds) is how long a call to the function's URL may last; --cron-timeout (15 to 300\n" +
			"seconds, only with --schedule) is how long one run of the schedule may last, and left out it is --function-timeout's\n" +
			"value. --min-instances (0 to 9, default 0) is how many instances the function keeps running while idle, and\n" +
			"--max-instances (1 to 10, default 10) the most it scales to; the minimum must be below the maximum, and the\n" +
			"minimums of your tenant's functions together are at most 10. --timeout is how long the command waits, not a\n" +
			"setting of the function.\n" +
			"--from-version takes the code of a version the function keeps (its number in `function versions`, or its id)\n" +
			"instead of a zip, for a new configuration or a rotated secret without sending the code again. The function must\n" +
			"exist; the runtime and handler are those of that version unless --runtime or --handler say others; the rest of\n" +
			"the config is again the new version's own: with --min-instances or --max-instances left out, the new version gets the\n" +
			"API's defaults (0 and 10), not those of the version it takes the code from.\n" +
			"A secret is named by the environment variable it fills: --secret DB_PASSWORD=db-password:3 (a version number, or\n" +
			"`latest`, the default). Create secrets with `openvicloud function secret set`; their values are never on the\n" +
			"command line.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDeploy(cmd, deps, args[0], &flags)
		},
	}
	deploy.Flags().StringVar(&flags.zip, "zip", "", "the function's code as a zip file, at most 50 MiB")
	deploy.Flags().StringVar(&flags.fromVersion, "from-version", "", "take the code of a version the function keeps, by number or id, instead of --zip")
	deploy.Flags().StringVar(&flags.runtime, "runtime", "", "the runtime of the code, as the portal lists it (required with --zip)")
	deploy.Flags().StringVar(&flags.handler, "handler", "", "the entry point, for example main.handler (Go has none)")
	deploy.Flags().Int32Var(&flags.memory, "memory", 0, "memory in MiB (default: the API's)")
	deploy.Flags().Int32Var(&flags.functionTimeout, "function-timeout", 0, "seconds a call to the function's URL may last, 15 to 60 (default: the API's)")
	deploy.Flags().Int32Var(&flags.cronTimeout, "cron-timeout", 0, "seconds one run of the schedule may last, 15 to 300; needs --schedule (default: --function-timeout's)")
	deploy.Flags().Int32Var(&flags.minInstances, "min-instances", 0, "instances kept running while idle (default: the API's, 0)")
	deploy.Flags().Int32Var(&flags.maxInstances, "max-instances", 0, "the most instances the function scales to (default: the API's, 10)")
	deploy.Flags().StringVar(&flags.schedule, "schedule", "", "run on a schedule instead of on a URL call: five cron fields, in UTC")
	deploy.Flags().StringArrayVar(&flags.env, "env", nil, "an environment variable, KEY=VALUE; repeat for several")
	deploy.Flags().StringArrayVar(&flags.secrets, "secret", nil, "a secret as an environment variable, ENV=secret-name[:version]; repeat for several")
	deploy.Flags().StringVar(&flags.cluster, "cluster", "", "function cluster name or id, when the function is created and there is more than one")
	deploy.Flags().DurationVar(&flags.timeout, "timeout", defaultTimeout, "how long to wait for the function to be Active")
	return deploy
}

func runDeploy(cmd *cobra.Command, deps *command.Deps, name string, flags *deployFlags) error {
	ctx := cmd.Context()
	if flags.timeout <= 0 {
		return fmt.Errorf("--timeout must be a positive duration, such as 5m")
	}
	fromVersion := cmd.Flags().Changed("from-version")
	var zipSize int64
	var source versionRef
	switch {
	case fromVersion && flags.zip != "":
		return fmt.Errorf("--zip and --from-version are two sources of code: give one")
	case fromVersion:
		parsed, err := parseVersionRef(flags.fromVersion)
		if err != nil {
			return err
		}
		source = parsed
	case flags.zip == "":
		return fmt.Errorf("give the code: --zip <file>, or --from-version <number> to take it from a version the function keeps")
	case strings.TrimSpace(flags.runtime) == "":
		return fmt.Errorf("--runtime is required with --zip")
	default:
		size, err := checkZip(flags.zip)
		if err != nil {
			return err
		}
		zipSize = size
	}
	config, err := buildConfig(cmd, flags)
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
	if fromVersion && !exists {
		return fmt.Errorf("function %q does not exist: --from-version makes a version of a function that is there; create it with --zip", name)
	}
	if fromVersion {
		versionId, err := versionIdOf(ctx, client, &existing, source)
		if err != nil {
			return err
		}
		config.FromVersionId = &versionId
	}
	configJson, err := json.Marshal(config)
	if err != nil {
		return err
	}
	var body *uploadBody
	if fromVersion {
		body, err = newConfigOnlyBody(configJson)
	} else {
		body, err = newUploadBody(flags.zip, zipSize, configJson)
	}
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

	if fromVersion {
		deps.Printer.Message("Making a new version of %s from the code of version %s...", name, flags.fromVersion)
	} else {
		deps.Printer.Message("Uploading %s (%d bytes) as a new version of %s...", filepath.Base(flags.zip), zipSize, name)
	}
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
// applies; with FromVersionId, the runtime and the handler left out are those of that version.
type versionConfig struct {
	Runtime            string                                           `json:"runtime,omitempty"`
	FromVersionId      *string                                          `json:"fromVersionId,omitempty"`
	Handler            *string                                          `json:"handler,omitempty"`
	MemoryMiB          *int32                                           `json:"memoryMiB,omitempty"`
	TimeoutSeconds     *int32                                           `json:"timeoutSeconds,omitempty"`
	CronTimeoutSeconds *int32                                           `json:"cronTimeoutSeconds,omitempty"`
	MinInstances       *int32                                           `json:"minInstances,omitempty"`
	MaxInstances       *int32                                           `json:"maxInstances,omitempty"`
	Env                map[string]string                                `json:"env,omitempty"`
	Secrets            map[string]api.UploadFunctionVersionSecretConfig `json:"secrets,omitempty"`
	Schedule           *string                                          `json:"schedule,omitempty"`
}

func buildConfig(cmd *cobra.Command, flags *deployFlags) (*versionConfig, error) {
	config := &versionConfig{}
	if cmd.Flags().Changed("runtime") {
		if strings.TrimSpace(flags.runtime) == "" {
			return nil, fmt.Errorf("--runtime is empty")
		}
		config.Runtime = flags.runtime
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
	if cmd.Flags().Changed("cron-timeout") {
		if flags.cronTimeout < 1 {
			return nil, fmt.Errorf("--cron-timeout must be a positive number of seconds")
		}
		if !cmd.Flags().Changed("schedule") {
			return nil, fmt.Errorf("--cron-timeout is the timeout of a run of the schedule: give --schedule too")
		}
		config.CronTimeoutSeconds = &flags.cronTimeout
	}
	minGiven, maxGiven := cmd.Flags().Changed("min-instances"), cmd.Flags().Changed("max-instances")
	if minGiven {
		if flags.minInstances < 0 {
			return nil, fmt.Errorf("--min-instances must be 0 or more")
		}
		config.MinInstances = &flags.minInstances
	}
	if maxGiven {
		if flags.maxInstances < 1 {
			return nil, fmt.Errorf("--max-instances must be 1 or more")
		}
		config.MaxInstances = &flags.maxInstances
	}
	if minGiven && maxGiven && flags.minInstances >= flags.maxInstances {
		return nil, fmt.Errorf("--min-instances (%d) must be below --max-instances (%d)", flags.minInstances, flags.maxInstances)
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

// versionRef is what --from-version said: a number of the function's own, or the id of a version.
type versionRef struct {
	number int32
	id     string
}

var versionNumberText = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
var versionIdText = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func parseVersionRef(text string) (versionRef, error) {
	if versionIdText.MatchString(text) {
		return versionRef{id: strings.ToLower(text)}, nil
	}
	if versionNumberText.MatchString(text) {
		number, err := strconv.ParseInt(text, 10, 32)
		if err == nil {
			return versionRef{number: int32(number)}, nil
		}
	}
	return versionRef{}, fmt.Errorf("--from-version %q must be the number of a version (see `openvicloud function versions`) or its id", text)
}

// versionIdOf is the id of the version the flag names. An id is taken as it is: the server says whether the function
// keeps it. A number is looked up in the versions the function keeps.
func versionIdOf(ctx context.Context, client *api.ClientWithResponses, function *api.FunctionQueryResult, ref versionRef) (string, error) {
	if ref.id != "" {
		return ref.id, nil
	}
	response, err := client.TitanInfrastructureEndpointsFunctionListFunctionVersionsEndpointWithResponse(ctx, *function.Id)
	if err != nil {
		return "", err
	}
	if response.JSON200 == nil {
		return "", output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	kept := []string{}
	for _, v := range *response.JSON200 {
		if v.Number == nil {
			continue
		}
		if int32(*v.Number) == ref.number && v.Id != nil {
			return *v.Id, nil
		}
		kept = append(kept, strconv.Itoa(int(*v.Number)))
	}
	return "", fmt.Errorf("function %s keeps no version %d (kept: %s): see `openvicloud function versions %s`",
		output.Text(function.Name), ref.number, strings.Join(kept, ", "), output.Text(function.Name))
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
// file at send time, never held in memory), everything after it. A body with no zip (zip is empty) is the head alone.
// The pieces are fixed once, so every send of the same upload carries the same bytes under the same boundary, as an
// Idempotency-Key retry requires.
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

// newConfigOnlyBody is the body of a version made from the code of another: the config part and nothing else.
func newConfigOnlyBody(configJson []byte) (*uploadBody, error) {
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
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return &uploadBody{contentType: writer.FormDataContentType(), head: framing.Bytes(), length: int64(framing.Len())}, nil
}

// open is one send's reader: head, then the file, then tail; closing it closes the file. The length is known, so the
// request is not chunked. A body with no zip is the head alone.
func (b *uploadBody) open() (io.ReadCloser, error) {
	if b.zip == "" {
		return io.NopCloser(bytes.NewReader(b.head)), nil
	}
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

// uploadVersion sends the zip and its config, or the config alone, as a new version of the function, again with the same
// key while the answer is lost. It uses a client with its own, longer timeout: the others keep the default.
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
