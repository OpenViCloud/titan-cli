package output

import (
	"fmt"
	"net/http"

	"github.com/OpenViCloud/titan-cli/api"
)

// knownCodes are the error codes the CLI explains in its own words. Any other code still reaches the user
// with the server's title, so a code added to the API later is never lost.
var knownCodes = map[string]string{
	"NOT_A_MEMBER":            "your account is not a member of any tenant",
	"TENANT_SUSPENDED":        "your tenant is suspended: you can read your resources but not change them; contact OpenViCloud support",
	"TENANT_PENDING_APPROVAL": "your tenant is waiting for approval: you can change resources once OpenViCloud approves it",

	// Functions (titan-ops features/ovc-function/design.md, the error code table). FUNCTION_SECRET_IN_USE has no
	// sentence here: the API's title names the functions that still use the secret, which is what the customer needs.
	"FUNCTION_NOT_FOUND":               "there is no such function in your tenant: see `openvicloud function list`",
	"FUNCTION_VERSION_NOT_FOUND":       "that version of the function does not exist, or was discarded (only the newest versions are kept): see `openvicloud function versions`",
	"FUNCTION_QUOTA_EXCEEDED":          "your tenant has reached its limit of functions: delete one you no longer need",
	"FUNCTION_RUNTIME_NOT_USABLE":      "that runtime cannot take this version: it is unknown, past its support end date, or not available on the function's cluster",
	"FUNCTION_CODE_INVALID":            "the zip was refused: it must hold the runtime's entry file (a Go function needs an executable `bootstrap`) and no symlinks, absolute paths or `..` paths",
	"FUNCTION_CODE_TOO_LARGE":          "the zip is larger than the 50 MiB limit",
	"FUNCTION_ARTIFACT_UNAVAILABLE":    "the store for function code is not answering: try again in a few minutes",
	"FUNCTION_SECRET_NOT_FOUND":        "a function secret does not exist in your tenant, or the secret version does not: see `openvicloud function secret list`",
	"FUNCTION_SECRET_EXISTS":           "a function secret with that name already exists in your tenant",
	"FUNCTION_SECRET_QUOTA_EXCEEDED":   "your tenant has reached its limit of function secrets: delete one you no longer use",
	"FUNCTION_LOGS_UNAVAILABLE":        "the log store is not answering: try again in a few minutes",
	"FUNCTION_INSTANCE_QUOTA_EXCEEDED": "the minimums of your tenant's functions together are at most 10 instances: lower the minimum of one of them, or deploy with fewer kept instances",
	"FUNCTION_KEY_UNSUPPORTED":         "the runtime of this function's version does not check a URL key (Go does not): use a runtime that does, or leave the function without a key",
	"INVALID_FUNCTION_HOSTNAME":        "the hostname was refused: give a DNS name such as api.example.com, in ASCII (a name with other letters in its xn-- form), not a wildcard, and not ovc-run.com, openvicloud.com or a name under them",
	"FUNCTION_HOSTNAME_QUOTA_EXCEEDED": "your tenant has reached its limit of 5 hostnames over all its functions: delete one you no longer use with `openvicloud function hostname delete`",
	"FUNCTION_HOSTNAME_TAKEN":          "that hostname is held by a function, of your tenant or another, until it is deleted: if it is on one of your functions, delete it there with `openvicloud function hostname delete` and wait for the delete to end, otherwise choose another hostname",
	"FUNCTION_HOSTNAME_NOT_FOUND":      "there is no such hostname on that function: see `openvicloud function hostname list`",
}

// Explain is the error a command returns for an API answer that was not a success.
func Explain(problem *api.Problem) error {
	sentence, known := knownCodes[problem.Code]
	if known {
		return fmt.Errorf("%s (%s)", sentence, problem.Code)
	}
	if problem.Status == http.StatusUnauthorized && problem.SentApiToken {
		return fmt.Errorf("the API refused the token in OPENVICLOUD_TOKEN: it was deleted, has expired, or is mistyped; create a new one on the portal")
	}
	if problem.Status == http.StatusUnauthorized {
		return fmt.Errorf("the API did not accept your session: run `openvicloud auth login`")
	}
	if problem.Code == "" {
		return fmt.Errorf("the API answered HTTP %d: %s", problem.Status, problem.Title)
	}
	return fmt.Errorf("%s (%s)", problem.Title, problem.Code)
}
