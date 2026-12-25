package output

import (
	"strings"
	"testing"

	"github.com/OpenViCloud/titan-cli/api"
)

func TestExplain_EveryFunctionCodeWithASentence_IsExplainedWithItsCode(t *testing.T) {
	codes := []string{"FUNCTION_NOT_FOUND", "FUNCTION_VERSION_NOT_FOUND", "FUNCTION_QUOTA_EXCEEDED", "FUNCTION_RUNTIME_NOT_USABLE",
		"FUNCTION_CODE_INVALID", "FUNCTION_CODE_TOO_LARGE", "FUNCTION_ARTIFACT_UNAVAILABLE", "FUNCTION_SECRET_NOT_FOUND",
		"FUNCTION_SECRET_EXISTS", "FUNCTION_SECRET_QUOTA_EXCEEDED", "FUNCTION_LOGS_UNAVAILABLE", "FUNCTION_KEY_UNSUPPORTED",
		"FUNCTION_INSTANCE_QUOTA_EXCEEDED", "INVALID_FUNCTION_HOSTNAME", "FUNCTION_HOSTNAME_QUOTA_EXCEEDED", "FUNCTION_HOSTNAME_TAKEN",
		"FUNCTION_HOSTNAME_NOT_FOUND"}
	for _, code := range codes {
		err := Explain(&api.Problem{Status: 422, Title: "the server's title", Code: code})
		if !strings.HasSuffix(err.Error(), "("+code+")") {
			t.Errorf("%s: err = %v, want it to end with the code", code, err)
		}
		if strings.Contains(err.Error(), "the server's title") {
			t.Errorf("%s: err = %v, want the CLI's own sentence, not the title", code, err)
		}
	}
}

// The title of FUNCTION_SECRET_IN_USE names the functions that still use the secret.
func TestExplain_FunctionSecretInUse_ShowsTheServerTitleAndTheCode(t *testing.T) {
	err := Explain(&api.Problem{Status: 409, Title: "Used by function hello.", Code: "FUNCTION_SECRET_IN_USE"})

	if err.Error() != "Used by function hello. (FUNCTION_SECRET_IN_USE)" {
		t.Fatalf("err = %v", err)
	}
}

func TestExplain_FunctionInstanceQuota_NamesTheCeilingOfTenInstances(t *testing.T) {
	err := Explain(&api.Problem{Status: 422, Title: "The tenant's functions would keep 11 instances running; the most is 10.", Code: "FUNCTION_INSTANCE_QUOTA_EXCEEDED"})

	if !strings.Contains(err.Error(), "at most 10 instances") || !strings.Contains(err.Error(), "lower the minimum") {
		t.Fatalf("err = %v", err)
	}
}

func TestExplain_FunctionHostnameQuota_NamesTheCeilingOfFiveOverAllFunctions(t *testing.T) {
	err := Explain(&api.Problem{Status: 422, Title: "The tenant already has 5 hostnames.", Code: "FUNCTION_HOSTNAME_QUOTA_EXCEEDED"})

	if !strings.Contains(err.Error(), "5 hostnames") || !strings.Contains(err.Error(), "all its functions") {
		t.Fatalf("err = %v", err)
	}
}
