package main

import (
	"strings"
	"testing"
)

// `openvicloud function hostname add|list|delete`: a customer's own hostname on a function.

func TestFunctionHostnameAdd_ByNameOrId_SendsTheHostnameUnderAnIdempotencyKey_AndPrintsItsIdStatusAndCnameTarget(t *testing.T) {
	for _, nameOrId := range []string{"hello", helloFnId} {
		h := newFnHarness(t)

		err := h.run("function", "hostname", "add", nameOrId, "Api.Example.com")

		if err != nil {
			t.Fatalf("hostname add %s: %v", nameOrId, err)
		}
		write := h.fn.lastWrite()
		if write.Method != "POST" || write.Path != "/v1/tenant/functions/"+helloFnId+"/hostnames" || write.IdempotencyKey == "" ||
			write.Body["hostname"] != "Api.Example.com" {
			t.Fatalf("%s: write = %+v", nameOrId, write)
		}
		out := h.stdout.String()
		for _, want := range []string{addedHostnameId, "api.example.com", "Creating", hostnameCnameTarget} {
			mustContain(t, "stdout", out, want)
		}
		mustContain(t, "stderr", h.stderr.String(), "point a CNAME record for api.example.com at "+hostnameCnameTarget)
	}
}

func TestFunctionHostnameAdd_NoCnameTargetYet_SaysNothingAboutWhereToPoint(t *testing.T) {
	h := newFnHarness(t)
	h.fn.noCnameTarget = true

	err := h.run("function", "hostname", "add", "hello", "api.example.com")

	if err != nil {
		t.Fatalf("hostname add: %v", err)
	}
	if strings.Contains(h.stderr.String(), "CNAME") {
		t.Fatalf("stderr = %q, want no CNAME advice without a target", h.stderr.String())
	}
	mustContain(t, "stdout", h.stdout.String(), addedHostnameId)
}

func TestFunctionHostnameAdd_AnswerLost_SendsAgainUnderTheSameKey(t *testing.T) {
	h := newFnHarness(t)
	h.fn.lostHostnameAdds = 2

	err := h.run("function", "hostname", "add", "hello", "api.example.com")

	if err != nil {
		t.Fatalf("hostname add: %v", err)
	}
	if len(h.fn.writes) != 3 {
		t.Fatalf("writes = %d, want 3", len(h.fn.writes))
	}
	for _, write := range h.fn.writes {
		if write.IdempotencyKey != h.fn.writes[0].IdempotencyKey {
			t.Fatalf("keys differ: %+v", h.fn.writes)
		}
	}
	if len(h.fn.hostnames) != 1 {
		t.Fatalf("hostnames = %+v, want one", h.fn.hostnames)
	}
}

func TestFunctionHostnameAdd_Json_PrintsTheHostnameAsTheApiListsIt(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "hostname", "add", "hello", "api.example.com", "-o", "json")

	if err != nil {
		t.Fatalf("hostname add -o json: %v", err)
	}
	out := h.stdout.String()
	for _, want := range []string{`"id": "` + addedHostnameId + `"`, `"hostname": "api.example.com"`, `"status": "Creating"`,
		`"cnameTarget": "` + hostnameCnameTarget + `"`} {
		mustContain(t, "json", out, want)
	}
}

func TestFunctionHostnameList_PrintsEachHostnameWithItsStatusAndCnameTarget(t *testing.T) {
	h := newFnHarness(t)
	h.fn.hostnames = []map[string]any{hostnameRow(apiHostnameId, "api.example.com", "WaitingForDns"),
		hostnameRow(addedHostnameId, "www.example.com", "Active")}

	err := h.run("function", "hostname", "list", "hello")

	if err != nil {
		t.Fatalf("hostname list: %v", err)
	}
	out := h.stdout.String()
	for _, want := range []string{"HOSTNAME", "CNAME TARGET", "api.example.com", apiHostnameId, "WaitingForDns", "www.example.com", "Active", hostnameCnameTarget} {
		mustContain(t, "stdout", out, want)
	}
	err = h.run("function", "hostname", "list", helloFnId, "-o", "json")
	if err != nil {
		t.Fatalf("hostname list -o json: %v", err)
	}
	mustContain(t, "json", h.stdout.String(), `"status": "WaitingForDns"`)
}

func TestFunctionHostnameDelete_ByIdOrHostnameAsTyped_DeletesThatHostname(t *testing.T) {
	for _, hostnameOrId := range []string{apiHostnameId, "api.example.com", "Api.Example.com."} {
		h := newFnHarness(t)
		h.fn.hostnames = []map[string]any{hostnameRow(addedHostnameId, "www.example.com", "Active"),
			hostnameRow(apiHostnameId, "api.example.com", "Active")}

		err := h.run("function", "hostname", "delete", "hello", hostnameOrId, "--yes")

		if err != nil {
			t.Fatalf("hostname delete %s: %v", hostnameOrId, err)
		}
		write := h.fn.lastWrite()
		if write.Method != "DELETE" || write.Path != "/v1/tenant/functions/"+helloFnId+"/hostnames/"+apiHostnameId {
			t.Fatalf("%s: write = %+v", hostnameOrId, write)
		}
		mustContain(t, "stderr", h.stderr.String(), "Request to delete hostname api.example.com of function hello sent.")
	}
}

func TestFunctionHostnameDelete_AsksFirst_AndDeletesNothingUnlessTheAnswerIsYes(t *testing.T) {
	h := newFnHarness(t)
	h.fn.hostnames = []map[string]any{hostnameRow(apiHostnameId, "api.example.com", "Active")}
	h.deps.Stdin = strings.NewReader("yes\n")
	if err := h.run("function", "hostname", "delete", "hello", "api.example.com"); err != nil {
		t.Fatalf("hostname delete, answer yes: %v", err)
	}
	mustContain(t, "stderr", h.stderr.String(), "Delete hostname api.example.com of function hello? [y/N]")
	if len(h.fn.writes) != 1 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}

	for _, answer := range []string{"n\n", "", "\n"} {
		h = newFnHarness(t)
		h.fn.hostnames = []map[string]any{hostnameRow(apiHostnameId, "api.example.com", "Active")}
		h.deps.Stdin = strings.NewReader(answer)
		err := h.run("function", "hostname", "delete", "hello", "api.example.com")
		if err == nil || !strings.Contains(err.Error(), "was not deleted") {
			t.Fatalf("answer %q: err = %v", answer, err)
		}
		if len(h.fn.writes) != 0 {
			t.Fatalf("answer %q: writes = %+v", answer, h.fn.writes)
		}
	}
}

func TestFunctionHostnameDelete_HostnameNotOnTheFunction_SaysSo_PointsToTheList_AndSendsNothing(t *testing.T) {
	h := newFnHarness(t)
	h.fn.hostnames = []map[string]any{hostnameRow(apiHostnameId, "api.example.com", "Active")}

	err := h.run("function", "hostname", "delete", "hello", "www.example.com", "--yes")

	if err == nil || !strings.Contains(err.Error(), `"www.example.com"`) || !strings.Contains(err.Error(), "openvicloud function hostname list hello") {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.writes) != 0 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}
}

func TestFunctionHostnameCommands_UnknownFunction_SaysSo_AndSendsNothing(t *testing.T) {
	for _, args := range [][]string{
		{"function", "hostname", "add", "nope", "api.example.com"},
		{"function", "hostname", "list", "nope"},
		{"function", "hostname", "delete", "nope", "api.example.com", "--yes"},
	} {
		h := newFnHarness(t)

		err := h.run(args...)

		if err == nil || !strings.Contains(err.Error(), `no function named "nope"`) {
			t.Fatalf("%v: err = %v", args, err)
		}
		if len(h.fn.writes) != 0 {
			t.Fatalf("%v: writes = %+v", args, h.fn.writes)
		}
	}
}

func TestFunctionHostname_EachHostnameErrorCode_ReachesTheCustomerAsItsOwnSentence(t *testing.T) {
	for _, tc := range []struct {
		route  string
		status int
		code   string
		want   string
		args   []string
	}{
		{"POST /v1/tenant/functions/{id}/hostnames", 422, "INVALID_FUNCTION_HOSTNAME", "not a wildcard", []string{"add", "hello", "*.example.com"}},
		{"POST /v1/tenant/functions/{id}/hostnames", 422, "FUNCTION_HOSTNAME_QUOTA_EXCEEDED", "5 hostnames", []string{"add", "hello", "api.example.com"}},
		{"POST /v1/tenant/functions/{id}/hostnames", 409, "FUNCTION_HOSTNAME_TAKEN", "until its delete is done", []string{"add", "hello", "api.example.com"}},
		{"DELETE /v1/tenant/functions/{id}/hostnames/{hostnameId}", 404, "FUNCTION_HOSTNAME_NOT_FOUND", "no such hostname", []string{"delete", "hello", "api.example.com", "--yes"}},
	} {
		h := newFnHarness(t)
		h.fn.hostnames = []map[string]any{hostnameRow(apiHostnameId, "api.example.com", "Active")}
		h.fn.refusals[tc.route] = refusal{tc.status, `{"status":0,"title":"The server's title.","code":"` + tc.code + `"}`}

		err := h.run(append([]string{"function", "hostname"}, tc.args...)...)

		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.HasSuffix(err.Error(), "("+tc.code+")") {
			t.Fatalf("%s: err = %v", tc.code, err)
		}
	}
}

func TestFunctionHostnameDelete_HostnameStillBeingAdded_ShowsTheApiTitle(t *testing.T) {
	h := newFnHarness(t)
	h.fn.hostnames = []map[string]any{hostnameRow(apiHostnameId, "api.example.com", "Creating")}
	h.fn.refusals["DELETE /v1/tenant/functions/{id}/hostnames/{hostnameId}"] = refusal{422,
		`{"status":422,"title":"The hostname is still being added.","code":"INVALID_STATUS"}`}

	err := h.run("function", "hostname", "delete", "hello", "api.example.com", "--yes")

	if err == nil || err.Error() != "The hostname is still being added. (INVALID_STATUS)" {
		t.Fatalf("err = %v", err)
	}
}
