package main

import (
	"strings"
	"testing"
	"time"
)

// FN-07: list, get, delete, logs and versions of `openvicloud function`, and its secrets.

func TestFunctionList_PrintsEachFunctionWithItsStatusAndUrl(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = append(h.fn.functions, asNewFunction(fnState("Inactive", nil, nil, nil)))

	err := h.run("function", "list")

	if err != nil {
		t.Fatalf("function list: %v", err)
	}
	out := h.stdout.String()
	for _, want := range []string{"NAME", "hello", helloFnId, "fn-1", "Active", helloUrl, "web", "Inactive"} {
		mustContain(t, "stdout", out, want)
	}
	err = h.run("function", "list", "-o", "json")
	if err != nil {
		t.Fatalf("function list -o json: %v", err)
	}
	mustContain(t, "json", h.stdout.String(), `"name": "hello"`)
}

func TestFunctionGet_ByNameAndById_PrintsTheFunction(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{withKey(fnState("Active", oldVersionId, nil, nil), 2)}

	for _, nameOrId := range []string{"hello", helloFnId} {
		err := h.run("function", "get", nameOrId)
		if err != nil {
			t.Fatalf("function get %s: %v", nameOrId, err)
		}
		out := h.stdout.String()
		for _, want := range []string{helloFnId, "Active", helloUrl, oldVersionId, "key"} {
			mustContain(t, nameOrId, out, want)
		}
	}
	err := h.run("function", "get", "hello", "-o", "json")
	if err != nil {
		t.Fatalf("function get -o json: %v", err)
	}
	mustContain(t, "json", h.stdout.String(), `"keyVersion": 2`)
}

func TestFunctionGet_ShowsTheReasonTheLastRequestFailed(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{fnState("Active", oldVersionId, nil, "the revision never became ready")}

	err := h.run("function", "get", "hello")

	if err != nil {
		t.Fatalf("function get: %v", err)
	}
	mustContain(t, "stdout", h.stdout.String(), "the revision never became ready")
}

func TestFunctionGet_UnknownFunction_SaysSo(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "get", "nope")

	if err == nil || !strings.Contains(err.Error(), `no function named "nope"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionGet_ApiSaysNotFound_UsesTheSentenceOfTheCode(t *testing.T) {
	h := newFnHarness(t)
	h.fn.refusals["GET /v1/tenant/functions"] = refusal{404, `{"status":404,"title":"Function not found.","code":"FUNCTION_NOT_FOUND"}`}

	err := h.run("function", "get", "hello")

	if err == nil || !strings.Contains(err.Error(), "there is no such function") || !strings.Contains(err.Error(), "(FUNCTION_NOT_FOUND)") {
		t.Fatalf("err = %v", err)
	}
}

// delete

func TestFunctionDelete_WithYes_DeletesWithoutAsking(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "delete", "hello", "--yes")

	if err != nil {
		t.Fatalf("function delete: %v", err)
	}
	write := h.fn.lastWrite()
	if write.Method != "DELETE" || write.Path != "/v1/tenant/functions/"+helloFnId {
		t.Fatalf("write = %+v", write)
	}
	if strings.Contains(h.stderr.String(), "[y/N]") {
		t.Fatalf("asked although --yes was given: %s", h.stderr.String())
	}
}

func TestFunctionDelete_AnswerIsYes_ByIdOrName_Deletes(t *testing.T) {
	for _, nameOrId := range []string{"hello", helloFnId} {
		h := newFnHarness(t)
		h.deps.Stdin = strings.NewReader("y\n")

		err := h.run("function", "delete", nameOrId)

		if err != nil {
			t.Fatalf("function delete %s: %v", nameOrId, err)
		}
		mustContain(t, "stderr", h.stderr.String(), "Delete function hello")
		mustContain(t, "stderr", h.stderr.String(), "[y/N]")
		if len(h.fn.writes) != 1 || h.fn.writes[0].Path != "/v1/tenant/functions/"+helloFnId {
			t.Fatalf("%s: writes = %+v", nameOrId, h.fn.writes)
		}
	}
}

func TestFunctionDelete_AnswerIsNotYes_DeletesNothing(t *testing.T) {
	for _, answer := range []string{"n\n", "\n", "", "maybe\n"} {
		h := newFnHarness(t)
		h.deps.Stdin = strings.NewReader(answer)

		err := h.run("function", "delete", "hello")

		if err == nil || !strings.Contains(err.Error(), "was not deleted") {
			t.Fatalf("answer %q: err = %v", answer, err)
		}
		if len(h.fn.writes) != 0 {
			t.Fatalf("answer %q: writes = %+v", answer, h.fn.writes)
		}
	}
}

func TestFunctionDelete_UnknownFunction_SaysSo_AndSendsNoWrite(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "delete", "nope", "--yes")

	if err == nil || !strings.Contains(err.Error(), `no function named "nope"`) {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.writes) != 0 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}
}

func TestFunctionDelete_Wait_UntilDeleted(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Deleting", oldVersionId, nil, nil),
		fnState("Deleting", oldVersionId, nil, nil),
		fnState("Deleted", nil, nil, nil),
	}

	err := h.run("function", "delete", "hello", "--yes", "--wait")

	if err != nil {
		t.Fatalf("function delete --wait: %v", err)
	}
	if h.fn.readCount[helloFnId] != 3 {
		t.Fatalf("polls = %d, want 3", h.fn.readCount[helloFnId])
	}
	mustContain(t, "stderr", h.stderr.String(), "Function hello deleted.")
}

func TestFunctionDelete_Wait_NotFoundIsDeleted(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{fnState("Deleting", oldVersionId, nil, nil), nil}

	err := h.run("function", "delete", "hello", "--yes", "--wait")

	if err != nil {
		t.Fatalf("function delete --wait: %v", err)
	}
	if h.fn.readCount[helloFnId] != 2 {
		t.Fatalf("polls = %d, want 2", h.fn.readCount[helloFnId])
	}
}

func TestFunctionDelete_Wait_StaysDeleting_StopsAtTheTimeout(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{fnState("Deleting", oldVersionId, nil, nil)}

	err := h.run("function", "delete", "hello", "--yes", "--wait", "--timeout", "30s")

	if err == nil || !strings.Contains(err.Error(), "still Deleting after 30s") {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionDelete_Wait_RequestFailed_FailsWithTheReason(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Deleting", oldVersionId, nil, nil),
		fnState("Active", oldVersionId, nil, "the cluster did not answer"),
	}

	err := h.run("function", "delete", "hello", "--yes", "--wait")

	if err == nil || !strings.Contains(err.Error(), "the cluster did not answer") {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionDelete_NoWait_PollsNothing(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "delete", "hello", "--yes")

	if err != nil {
		t.Fatalf("function delete: %v", err)
	}
	if h.fn.readCount[helloFnId] != 0 {
		t.Fatalf("polls = %d, want none without --wait", h.fn.readCount[helloFnId])
	}
}

// logs

func TestFunctionLogs_PrintsTheLinesAsTheApiSendsThem(t *testing.T) {
	h := newFnHarness(t)
	h.fn.logs = []map[string]any{
		{"time": "2026-11-29T10:00:02Z", "versionId": newVersionId, "stream": "stdout", "message": "second line"},
		{"time": "2026-11-29T10:00:01Z", "versionId": nil, "stream": "stderr", "message": "first line"},
	}

	err := h.run("function", "logs", "hello")

	if err != nil {
		t.Fatalf("function logs: %v", err)
	}
	want := "2026-11-29T10:00:02Z stdout second line\n2026-11-29T10:00:01Z stderr first line\n"
	if h.stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", h.stdout.String(), want)
	}
	if got := h.fn.logQuery[0]; got["since"] != "" || got["limit"] != "" {
		t.Fatalf("query = %v, want none without flags", got)
	}
	err = h.run("function", "logs", "hello", "-o", "json")
	if err != nil {
		t.Fatalf("function logs -o json: %v", err)
	}
	mustContain(t, "json", h.stdout.String(), `"message": "first line"`)
}

func TestFunctionLogs_ControlCharactersInALine_AreEscaped_OneRecordStaysOneLine(t *testing.T) {
	h := newFnHarness(t)
	h.fn.logs = []map[string]any{
		{"time": "2026-11-29T10:00:02Z", "stream": "std\x1bout", "message": "a\x1b[31mred\x1b[0m\nforged 2026-11-29T10:00:03Z stdout line\r\x00\x7f\u0085\ttab"},
	}

	err := h.run("function", "logs", "hello")

	if err != nil {
		t.Fatalf("function logs: %v", err)
	}
	want := "2026-11-29T10:00:02Z std\\x1bout a\\x1b[31mred\\x1b[0m\\nforged 2026-11-29T10:00:03Z stdout line\\r\\x00\\x7f\\u0085\ttab\n"
	if h.stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", h.stdout.String(), want)
	}
	err = h.run("function", "logs", "hello", "-o", "json")
	if err != nil {
		t.Fatalf("function logs -o json: %v", err)
	}
	mustContain(t, "json", h.stdout.String(), `\u001b[31mred`)
}

func TestFunctionLogs_Since_LengthOfTimeOrRfc3339_LimitIsSent(t *testing.T) {
	now := time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC)
	for since, want := range map[string]string{
		"15m":                  now.Add(-15 * time.Minute).Format(time.RFC3339),
		"1h":                   now.Add(-time.Hour).Format(time.RFC3339),
		"24h":                  now.Add(-24 * time.Hour).Format(time.RFC3339),
		"7d":                   now.Add(-7 * 24 * time.Hour).Format(time.RFC3339),
		"2026-11-01T08:30:00Z": "2026-11-01T08:30:00Z",
	} {
		h := newFnHarness(t)

		err := h.run("function", "logs", "hello", "--since", since, "--limit", "50")

		if err != nil {
			t.Fatalf("function logs --since %s: %v", since, err)
		}
		got := h.fn.logQuery[0]
		if got["since"] != want || got["limit"] != "50" {
			t.Fatalf("--since %s: query = %v, want since %s limit 50", since, got, want)
		}
	}
}

func TestFunctionLogs_BadSinceOrLimit_SaysSo_AndSendsNoRequest(t *testing.T) {
	for _, args := range [][]string{
		{"--since", "yesterday"}, {"--since", "0m"}, {"--since", "5"}, {"--since", "-5m"}, {"--since", "5w"}, {"--since", ""}, {"--since", "2000000000d"}, {"--since", "8d"},
		{"--limit", "0"}, {"--limit", "-3"},
	} {
		h := newFnHarness(t)

		err := h.run(append([]string{"function", "logs", "hello"}, args...)...)

		if err == nil || !strings.Contains(err.Error(), args[0]) {
			t.Fatalf("%v: err = %v", args, err)
		}
		if len(h.fn.requests) != 0 {
			t.Fatalf("%v: requests = %v", args, h.fn.requests)
		}
	}
}

func TestFunctionLogs_StoreDown_ExplainsTheCode(t *testing.T) {
	h := newFnHarness(t)
	h.fn.refusals["GET /v1/tenant/functions/{id}/logs"] = refusal{503, `{"status":503,"title":"Log store down.","code":"FUNCTION_LOGS_UNAVAILABLE"}`}

	err := h.run("function", "logs", "hello")

	if err == nil || !strings.Contains(err.Error(), "log store is not answering") || !strings.Contains(err.Error(), "(FUNCTION_LOGS_UNAVAILABLE)") {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionLogs_UnknownFunction_SaysSo(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "logs", "nope")

	if err == nil || !strings.Contains(err.Error(), `no function named "nope"`) {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.logQuery) != 0 {
		t.Fatalf("asked for the logs of an unknown function")
	}
}

// versions

func TestFunctionVersions_ListsEachVersion_MarkingTheRunningAndTheDeployingOne(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{fnState("Deploying", oldVersionId, newVersionId, nil)}
	h.fn.versions = []map[string]any{
		{"id": newVersionId, "number": 2, "runtime": "python3.15", "memoryMiB": 256, "timeoutSeconds": 30, "cronTimeoutSeconds": 240, "minInstances": 2, "maxInstances": 7, "schedule": "*/5 * * * *", "createdAt": "2026-11-29T10:00:00Z"},
		{"id": oldVersionId, "number": 1, "runtime": "python3.15", "memoryMiB": 128, "timeoutSeconds": 10, "cronTimeoutSeconds": 10, "minInstances": 0, "maxInstances": 10, "schedule": nil, "createdAt": "2026-11-28T10:00:00Z"},
	}

	err := h.run("function", "versions", "hello")

	if err != nil {
		t.Fatalf("function versions: %v", err)
	}
	var newLine, oldLine string
	for _, line := range strings.Split(h.stdout.String(), "\n") {
		if strings.Contains(line, newVersionId) {
			newLine = line
		}
		if strings.Contains(line, oldVersionId) {
			oldLine = line
		}
	}
	if !strings.Contains(newLine, "deploying") || !strings.Contains(newLine, "*/5 * * * *") || !strings.Contains(newLine, "256") {
		t.Fatalf("new version line = %q", newLine)
	}
	if !strings.Contains(oldLine, "running") || !strings.Contains(oldLine, "128") {
		t.Fatalf("old version line = %q", oldLine)
	}
	// MIN and MAX follow RUN TIMEOUT S, which follows TIMEOUT S; the old version is one from before the feature, which the API answers with 0 and 10.
	header := strings.Fields(strings.Split(h.stdout.String(), "\n")[0])
	if strings.Join(header, " ") != "NUMBER ID STATE RUNTIME MEMORY MIB TIMEOUT S RUN TIMEOUT S MIN MAX SCHEDULE CREATED" {
		t.Fatalf("header = %q", header)
	}
	if got := strings.Join(strings.Fields(newLine)[4:9], " "); got != "256 30 240 2 7" {
		t.Fatalf("new version memory, timeout, run timeout, min, max = %q", got)
	}
	if got := strings.Join(strings.Fields(oldLine)[4:9], " "); got != "128 10 10 0 10" {
		t.Fatalf("old version memory, timeout, run timeout, min, max = %q", got)
	}
}

func TestFunctionVersions_UnknownFunction_SaysSo(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "versions", "nope")

	if err == nil || !strings.Contains(err.Error(), `no function named "nope"`) {
		t.Fatalf("err = %v", err)
	}
}

// secrets

type readCounter struct {
	reads int
	text  string
	done  bool
}

func (r *readCounter) Read(p []byte) (int, error) {
	r.reads++
	if r.done {
		return 0, errEof
	}
	r.done = true
	return copy(p, r.text), nil
}

func TestFunctionSecretSet_NewSecret_SendsWhatStdinHolds_WithoutItsLineEnd_AndPrintsTheVersion(t *testing.T) {
	for _, tc := range []struct{ stdin, want string }{
		{"s3cret value\n", "s3cret value"},
		{"  spaces stay \r\n", "  spaces stay "},
		{"no line end", "no line end"},
		{"two\nlines\n", "two\nlines"},
		{"ends with two\n\n", "ends with two\n"},
	} {
		h := newFnHarness(t)
		h.deps.Stdin = strings.NewReader(tc.stdin)

		err := h.run("function", "secret", "set", "db-password", "--value-stdin")

		if err != nil {
			t.Fatalf("secret set with %q: %v", tc.stdin, err)
		}
		write := h.fn.lastWrite()
		if write.Method != "POST" || write.Path != "/v1/tenant/function-secrets" || write.IdempotencyKey == "" {
			t.Fatalf("write = %+v", write)
		}
		if write.Body["name"] != "db-password" || write.Body["value"] != tc.want {
			t.Fatalf("body = %v, want value %q", write.Body, tc.want)
		}
		if h.stdout.String() != "Version:  1\n" {
			t.Fatalf("stdout = %q, want the version", h.stdout.String())
		}
		for label, text := range map[string]string{"stdout": h.stdout.String(), "stderr": h.stderr.String()} {
			if strings.Contains(text, strings.TrimSpace(tc.want)) {
				t.Fatalf("%s shows the value: %s", label, text)
			}
		}
	}
}

func TestFunctionSecretSet_ExistingSecret_AddsAVersion_AndPrintsIt(t *testing.T) {
	h := newFnHarness(t)
	h.fn.secrets = []map[string]any{{"name": "db-password", "latestVersion": 3, "createdAt": "2026-11-01T08:00:00Z"}}
	h.deps.Stdin = strings.NewReader("new value\n")

	err := h.run("function", "secret", "set", "db-password", "--value-stdin")

	if err != nil {
		t.Fatalf("secret set: %v", err)
	}
	write := h.fn.lastWrite()
	if write.Path != "/v1/tenant/function-secrets/db-password/versions" || write.IdempotencyKey == "" || write.Body["value"] != "new value" {
		t.Fatalf("write = %+v", write)
	}
	if len(h.fn.writes) != 1 {
		t.Fatalf("writes = %+v, want only the new version", h.fn.writes)
	}
	if h.stdout.String() != "Version:  4\n" {
		t.Fatalf("stdout = %q", h.stdout.String())
	}
}

func TestFunctionSecretSet_ValueOnTheCommandLine_IsRefused_AndSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--value", "hunter2"}, "unknown flag: --value"},
		{[]string{"--value=hunter2"}, "unknown flag: --value"},
		{[]string{"--value-stdin", "--value", "hunter2"}, "unknown flag: --value"},
		{[]string{"--value-stdin", "hunter2"}, "accepts 1 arg(s), received 2"},
	} {
		h := newFnHarness(t)
		h.deps.Stdin = strings.NewReader("from stdin\n")

		err := h.run(append([]string{"function", "secret", "set", "db-password"}, tc.args...)...)

		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
		if len(h.fn.requests) != 0 {
			t.Fatalf("%v: requests = %v", tc.args, h.fn.requests)
		}
	}
}

func TestFunctionSecretSet_WithoutTheFlag_SaysSo_ReadsNoStdin_AndSendsNothing(t *testing.T) {
	h := newFnHarness(t)
	stdin := &readCounter{text: "value\n"}
	h.deps.Stdin = stdin

	err := h.run("function", "secret", "set", "db-password")

	if err == nil || !strings.Contains(err.Error(), "--value-stdin") {
		t.Fatalf("err = %v", err)
	}
	if stdin.reads != 0 || len(h.fn.requests) != 0 {
		t.Fatalf("stdin reads = %d, requests = %v", stdin.reads, h.fn.requests)
	}
}

func TestFunctionSecretSet_EmptyStdin_SaysSo_AndSendsNothing(t *testing.T) {
	for _, stdin := range []string{"", "\n", "\r\n"} {
		h := newFnHarness(t)
		h.deps.Stdin = strings.NewReader(stdin)

		err := h.run("function", "secret", "set", "db-password", "--value-stdin")

		if err == nil || !strings.Contains(err.Error(), "no secret value on stdin") {
			t.Fatalf("stdin %q: err = %v", stdin, err)
		}
		if len(h.fn.requests) != 0 {
			t.Fatalf("stdin %q: requests = %v", stdin, h.fn.requests)
		}
	}
}

func TestFunctionSecretSet_JsonOutput_IsTheApiObject(t *testing.T) {
	h := newFnHarness(t)
	h.deps.Stdin = strings.NewReader("value\n")

	err := h.run("function", "secret", "set", "db-password", "--value-stdin", "-o", "json")

	if err != nil {
		t.Fatalf("secret set: %v", err)
	}
	mustContain(t, "json", h.stdout.String(), `"version": 1`)
}

func TestFunctionSecretSet_QuotaRefused_ExplainsTheCode(t *testing.T) {
	h := newFnHarness(t)
	h.deps.Stdin = strings.NewReader("value\n")
	h.fn.refusals["POST /v1/tenant/function-secrets"] = refusal{422, `{"status":422,"title":"Too many secrets.","code":"FUNCTION_SECRET_QUOTA_EXCEEDED"}`}

	err := h.run("function", "secret", "set", "db-password", "--value-stdin")

	if err == nil || !strings.Contains(err.Error(), "limit of function secrets") || !strings.Contains(err.Error(), "(FUNCTION_SECRET_QUOTA_EXCEEDED)") {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionSecretList_ShowsNamesVersionsAndUsers_NeverAValue(t *testing.T) {
	h := newFnHarness(t)
	h.fn.secrets = []map[string]any{
		{"name": "db-password", "createdAt": "2026-11-01T08:00:00Z", "latestVersion": 3,
			"versions": []map[string]any{{"version": 3, "createdAt": "2026-11-02T08:00:00Z"}},
			"usedBy":   []map[string]any{{"functionName": "hello", "functionId": helloFnId, "secretVersion": 2, "running": true}}},
		{"name": "unused", "createdAt": "2026-11-01T08:00:00Z", "latestVersion": 1},
	}

	err := h.run("function", "secret", "list")

	if err != nil {
		t.Fatalf("secret list: %v", err)
	}
	var usedLine, unusedLine string
	for _, line := range strings.Split(h.stdout.String(), "\n") {
		if strings.HasPrefix(line, "db-password") {
			usedLine = line
		}
		if strings.HasPrefix(line, "unused") {
			unusedLine = line
		}
	}
	if !strings.Contains(usedLine, "3") || !strings.Contains(usedLine, "hello") || !strings.HasSuffix(strings.TrimSpace(unusedLine), "-") {
		t.Fatalf("lines = %q, %q", usedLine, unusedLine)
	}
	err = h.run("function", "secret", "list", "-o", "json")
	if err != nil {
		t.Fatalf("secret list -o json: %v", err)
	}
	mustContain(t, "json", h.stdout.String(), `"latestVersion": 3`)
}

func TestFunctionSecretDelete_WithYes_AfterConfirming_AndNotWhenTheAnswerIsNotYes(t *testing.T) {
	h := newFnHarness(t)
	err := h.run("function", "secret", "delete", "db-password", "--yes")
	if err != nil {
		t.Fatalf("secret delete --yes: %v", err)
	}
	if write := h.fn.lastWrite(); write.Method != "DELETE" || write.Path != "/v1/tenant/function-secrets/db-password" {
		t.Fatalf("write = %+v", write)
	}

	h = newFnHarness(t)
	h.deps.Stdin = strings.NewReader("yes\n")
	err = h.run("function", "secret", "delete", "db-password")
	if err != nil {
		t.Fatalf("secret delete, answer yes: %v", err)
	}
	mustContain(t, "stderr", h.stderr.String(), "[y/N]")
	if len(h.fn.writes) != 1 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}

	for _, answer := range []string{"n\n", "", "\n"} {
		h = newFnHarness(t)
		h.deps.Stdin = strings.NewReader(answer)
		err = h.run("function", "secret", "delete", "db-password")
		if err == nil || !strings.Contains(err.Error(), "was not deleted") {
			t.Fatalf("answer %q: err = %v", answer, err)
		}
		if len(h.fn.writes) != 0 {
			t.Fatalf("answer %q: writes = %+v", answer, h.fn.writes)
		}
	}
}

func TestFunctionSecretDelete_InUse_ShowsTheTitleOfTheApiAndTheCode(t *testing.T) {
	h := newFnHarness(t)
	h.fn.refusals["DELETE /v1/tenant/function-secrets/{name}"] = refusal{409,
		`{"status":409,"title":"The secret is used by function hello.","code":"FUNCTION_SECRET_IN_USE"}`}

	err := h.run("function", "secret", "delete", "db-password", "--yes")

	if err == nil || err.Error() != "The secret is used by function hello. (FUNCTION_SECRET_IN_USE)" {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionLogs_SinceHelp_SaysTheSevenDayCap(t *testing.T) {
	h := newFnHarness(t)

	if err := h.run("function", "logs", "--help"); err != nil {
		t.Fatalf("function logs --help: %v", err)
	}

	mustContain(t, "help", h.stdout.String()+h.stderr.String(), "at most 7 days")
}
