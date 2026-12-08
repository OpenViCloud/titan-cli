package main

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// FN-07: `openvicloud function deploy` against the fake function API of main_function_fake_test.go.

func asNewFunction(state map[string]any) map[string]any {
	state["id"] = createdFnId
	state["name"] = "web"
	return state
}

// jsonOf is value as compact JSON, with the keys of every object in order.
func jsonOf(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestFunctionDeploy_NewFunction_CreatesItUploadsDeploysWaitsAndPrintsTheUrl(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = nil
	h.fn.reads[createdFnId] = []map[string]any{
		asNewFunction(fnState("Deploying", nil, newVersionId, nil)),
		asNewFunction(fnState("Deploying", nil, newVersionId, nil)),
		asNewFunction(activeOnNew()),
	}
	zip := writeZip(t, []byte("PK-the-zip-bytes"))

	err := h.run("function", "deploy", "web", "--zip", zip, "--runtime", "python3.15", "--handler", "main.handler",
		"--memory", "256", "--function-timeout", "30", "--min-instances", "1", "--max-instances", "5", "--schedule", "*/5 * * * *", "--env", "MODE=prod", "--env", "FORMULA=a=b",
		"--secret", "DB_PASSWORD=db-password:3", "--secret", "API_TOKEN=api-token")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	writes := h.fn.writes
	if len(writes) != 3 {
		t.Fatalf("writes = %+v, want create, upload, deploy", writes)
	}
	create := writes[0]
	if create.Method != "POST" || create.Path != "/v1/tenant/functions" || create.IdempotencyKey == "" {
		t.Fatalf("create = %+v", create)
	}
	if create.Body["name"] != "web" || create.Body["clusterId"] != "fn-1" {
		t.Fatalf("create body = %v", create.Body)
	}
	if len(h.fn.uploads) != 1 {
		t.Fatalf("uploads = %d", len(h.fn.uploads))
	}
	upload := h.fn.uploads[0]
	if upload.Path != "/v1/tenant/functions/"+createdFnId+"/versions" || upload.IdempotencyKey == "" {
		t.Fatalf("upload = %+v", upload)
	}
	if upload.Authorization != "Bearer ovc_functiontest" {
		t.Fatalf("authorization = %q", upload.Authorization)
	}
	if !strings.HasPrefix(upload.ContentType, "multipart/form-data; boundary=") {
		t.Fatalf("content type = %q", upload.ContentType)
	}
	if upload.ConfigContentType != "application/json" {
		t.Fatalf("config part content type = %q", upload.ConfigContentType)
	}
	wantConfig := `{"env":{"FORMULA":"a=b","MODE":"prod"},"handler":"main.handler","maxInstances":5,"memoryMiB":256,` +
		`"minInstances":1,"runtime":"python3.15","schedule":"*/5 * * * *",` +
		`"secrets":{"API_TOKEN":{"secret":"api-token","version":"latest"},"DB_PASSWORD":{"secret":"db-password","version":3}},"timeoutSeconds":30}`
	if got := jsonOf(upload.Config); got != wantConfig {
		t.Fatalf("config = %s\nwant     %s", got, wantConfig)
	}
	if upload.CodeBytes != int64(len("PK-the-zip-bytes")) || upload.CodeSha256 != sha256Hex([]byte("PK-the-zip-bytes")) {
		t.Fatalf("code = %d bytes sha %s", upload.CodeBytes, upload.CodeSha256)
	}
	if upload.CodeFilename != "code.zip" || upload.CodeContentType != "application/zip" {
		t.Fatalf("code part = %q %q", upload.CodeFilename, upload.CodeContentType)
	}
	deploy := writes[2]
	if deploy.Path != "/v1/tenant/functions/"+createdFnId+"/deploy" || deploy.Body["versionId"] != newVersionId {
		t.Fatalf("deploy = %+v", deploy)
	}
	if h.fn.readCount[createdFnId] != 3 {
		t.Fatalf("polls = %d, want 3: it must wait for Active", h.fn.readCount[createdFnId])
	}
	if h.stdout.String() != helloUrl+"\n" {
		t.Fatalf("stdout = %q, want only the URL", h.stdout.String())
	}
}

func TestFunctionDeploy_FlagsLeftOut_AreNotSent(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "go1.x")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if got := jsonOf(h.fn.uploads[0].Config); got != `{"runtime":"go1.x"}` {
		t.Fatalf("config = %s, want only the runtime", got)
	}
}

func TestFunctionDeploy_MinInstancesZero_IsSent_AsZero(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "go1.x", "--min-instances", "0")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if got := jsonOf(h.fn.uploads[0].Config); got != `{"minInstances":0,"runtime":"go1.x"}` {
		t.Fatalf("config = %s, want minInstances 0 sent", got)
	}
}

func TestFunctionDeploy_OneOfTheInstanceFlags_SendsOnlyThatOne(t *testing.T) {
	cases := []struct {
		flag, value, want string
	}{
		{"--min-instances", "3", `{"minInstances":3,"runtime":"go1.x"}`},
		{"--max-instances", "4", `{"maxInstances":4,"runtime":"go1.x"}`},
	}
	for _, c := range cases {
		h := newFnHarness(t)
		h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

		err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "go1.x", c.flag, c.value)

		if err != nil {
			t.Fatalf("function deploy %s: %v", c.flag, err)
		}
		if got := jsonOf(h.fn.uploads[0].Config); got != c.want {
			t.Fatalf("%s: config = %s\nwant     %s", c.flag, got, c.want)
		}
	}
}

func TestFunctionDeploy_FromVersion_InstanceFlagsLeftOut_AreNotSent(t *testing.T) {
	h := newFnHarness(t)
	h.fn.versions = keptVersions()
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	err := h.run("function", "deploy", "hello", "--from-version", "3")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if got := jsonOf(h.fn.uploads[0].Config); got != `{"fromVersionId":"`+keptVersionId+`"}` {
		t.Fatalf("config = %s, want only the source version", got)
	}
}

func TestFunctionDeploy_ExistingFunction_CreatesNothing_UploadsANewVersionOfIt(t *testing.T) {
	for _, nameOrId := range []string{"hello", helloFnId} {
		h := newFnHarness(t)
		h.fn.reads[helloFnId] = []map[string]any{fnState("Deploying", oldVersionId, newVersionId, nil), activeOnNew()}

		err := h.run("function", "deploy", nameOrId, "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

		if err != nil {
			t.Fatalf("function deploy %s: %v", nameOrId, err)
		}
		if len(h.fn.writes) != 2 || h.fn.writes[0].Path != "/v1/tenant/functions/"+helloFnId+"/versions" ||
			h.fn.writes[1].Path != "/v1/tenant/functions/"+helloFnId+"/deploy" {
			t.Fatalf("%s: writes = %+v, want upload then deploy, no create", nameOrId, h.fn.writes)
		}
		for _, request := range h.fn.requests {
			if request == "GET /v1/function-clusters" {
				t.Fatalf("%s: asked for the clusters of a function that exists", nameOrId)
			}
		}
		mustContain(t, "stdout", h.stdout.String(), helloUrl)
	}
}

func TestFunctionDeploy_ActiveOnTheOldVersion_IsNotDone(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Active", oldVersionId, nil, nil),
		fnState("Deploying", oldVersionId, newVersionId, nil),
		activeOnNew(),
	}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if h.fn.readCount[helloFnId] != 3 {
		t.Fatalf("polls = %d, want 3", h.fn.readCount[helloFnId])
	}
}

func TestFunctionDeploy_Failed_FailsWithTheReason_AndPrintsNoUrl(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Deploying", oldVersionId, newVersionId, nil),
		fnState("Active", oldVersionId, nil, "the revision never became ready"),
	}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil || !strings.Contains(err.Error(), "the revision never became ready") {
		t.Fatalf("err = %v", err)
	}
	if h.stdout.String() != "" {
		t.Fatalf("stdout = %q, want nothing", h.stdout.String())
	}
}

func TestFunctionDeploy_FirstDeployFails_BackToInactive_FailsWithTheReason(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = nil
	h.fn.reads[createdFnId] = []map[string]any{
		asNewFunction(fnState("Deploying", nil, newVersionId, nil)),
		asNewFunction(fnState("Inactive", nil, nil, "no image for the runtime")),
	}

	err := h.run("function", "deploy", "web", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil || !strings.Contains(err.Error(), "no image for the runtime") {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionDeploy_LeavesDeployingWithoutTheNewVersion_Fails(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Deploying", oldVersionId, newVersionId, nil),
		fnState("Active", oldVersionId, nil, nil),
	}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil || !strings.Contains(err.Error(), "did not complete") {
		t.Fatalf("err = %v", err)
	}
	if h.stdout.String() != "" {
		t.Fatalf("stdout = %q, want nothing", h.stdout.String())
	}
}

func TestFunctionDeploy_ReasonOfAnEarlierFailure_IsNotThisDeploysFailure(t *testing.T) {
	h := newFnHarness(t)
	stale := fnState("Active", oldVersionId, nil, "an earlier deploy failed")
	h.fn.functions = []map[string]any{stale}
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Deploying", oldVersionId, newVersionId, "an earlier deploy failed"),
		func() map[string]any {
			done := activeOnNew()
			done["requestFailureReason"] = "an earlier deploy failed"
			done["requestFailedAt"] = "2026-11-02T08:00:00Z"
			return done
		}(),
	}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	mustContain(t, "stdout", h.stdout.String(), helloUrl)
}

func TestFunctionDeploy_NeverActive_StopsAtTheWaitTimeout(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{fnState("Deploying", oldVersionId, newVersionId, nil)}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15", "--timeout", "1m")

	if err == nil || !strings.Contains(err.Error(), "still Deploying after 1m0s") {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionDeploy_JsonOutput_IsTheDeployedFunction(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15", "-o", "json")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	mustContain(t, "stdout", h.stdout.String(), `"url": "`+helloUrl+`"`)
	mustContain(t, "stdout", h.stdout.String(), `"runningVersionId": "`+newVersionId+`"`)
}

// The cluster of a function that has to be created.

func TestFunctionDeploy_NewFunction_OneCluster_UsesIt(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = nil
	h.fn.reads[createdFnId] = []map[string]any{asNewFunction(activeOnNew())}

	err := h.run("function", "deploy", "web", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if h.fn.writes[0].Body["clusterId"] != "fn-1" {
		t.Fatalf("create body = %v", h.fn.writes[0].Body)
	}
}

func TestFunctionDeploy_NewFunction_SeveralClusters_NeedsOne_AndCreatesNothing(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = nil
	h.fn.clusters = append(h.fn.clusters, map[string]any{"id": "fn-2", "name": "Function Two"})

	err := h.run("function", "deploy", "web", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil || !strings.Contains(err.Error(), "--cluster") {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.writes) != 0 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}
}

func TestFunctionDeploy_NewFunction_ClusterByNameOrId_SendsTheId(t *testing.T) {
	for _, pick := range []string{"Function Two", "fn-2"} {
		h := newFnHarness(t)
		h.fn.functions = nil
		h.fn.clusters = append(h.fn.clusters, map[string]any{"id": "fn-2", "name": "Function Two"})
		h.fn.reads[createdFnId] = []map[string]any{asNewFunction(activeOnNew())}

		err := h.run("function", "deploy", "web", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15", "--cluster", pick)

		if err != nil {
			t.Fatalf("function deploy --cluster %s: %v", pick, err)
		}
		if h.fn.writes[0].Body["clusterId"] != "fn-2" {
			t.Fatalf("--cluster %s: create body = %v", pick, h.fn.writes[0].Body)
		}
	}
}

func TestFunctionDeploy_NewFunction_UnknownCluster_SaysSo_AndCreatesNothing(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = nil

	err := h.run("function", "deploy", "web", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15", "--cluster", "nope")

	if err == nil || !strings.Contains(err.Error(), `no function cluster named "nope"`) {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.writes) != 0 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}
}

func TestFunctionDeploy_NewFunction_NoFunctionCluster_SaysSo_AndCreatesNothing(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = nil
	h.fn.clusters = nil

	err := h.run("function", "deploy", "web", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil || !strings.Contains(err.Error(), "no function cluster") {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.writes) != 0 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}
}

// What is refused before any request.

func TestFunctionDeploy_Refusals_HappenBeforeAnyRequest(t *testing.T) {
	zip := writeZip(t, []byte("zip"))
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"zip missing", []string{"--zip", zip + ".nope", "--runtime", "r"}, "cannot read the zip"},
		{"zip is a directory", []string{"--zip", os.TempDir(), "--runtime", "r"}, "not a file"},
		{"zip empty", []string{"--zip", writeZip(t, nil), "--runtime", "r"}, "is empty"},
		{"zip one byte over 50 MiB", []string{"--zip", sparseZip(t, 52428800+1), "--runtime", "r"}, "more than the 52428800 byte"},
		{"env without =", []string{"--zip", zip, "--runtime", "r", "--env", "NOEQUALS"}, "use KEY=VALUE"},
		{"env without a name", []string{"--zip", zip, "--runtime", "r", "--env", "=value"}, "use KEY=VALUE"},
		{"env twice", []string{"--zip", zip, "--runtime", "r", "--env", "A=1", "--env", "A=2"}, "given twice"},
		{"secret without =", []string{"--zip", zip, "--runtime", "r", "--secret", "NOEQUALS"}, "use ENV=secret-name"},
		{"secret without a name", []string{"--zip", zip, "--runtime", "r", "--secret", "A="}, "use ENV=secret-name"},
		{"secret with an empty name", []string{"--zip", zip, "--runtime", "r", "--secret", "A=:2"}, "secret name is empty"},
		{"secret version zero", []string{"--zip", zip, "--runtime", "r", "--secret", "A=db:0"}, "`latest` or a positive whole number"},
		{"secret version negative", []string{"--zip", zip, "--runtime", "r", "--secret", "A=db:-1"}, "`latest` or a positive whole number"},
		{"secret version a word", []string{"--zip", zip, "--runtime", "r", "--secret", "A=db:newest"}, "`latest` or a positive whole number"},
		{"secret version a fraction", []string{"--zip", zip, "--runtime", "r", "--secret", "A=db:1.5"}, "`latest` or a positive whole number"},
		{"secret version empty", []string{"--zip", zip, "--runtime", "r", "--secret", "A=db:"}, "`latest` or a positive whole number"},
		{"secret twice", []string{"--zip", zip, "--runtime", "r", "--secret", "A=db", "--secret", "A=other"}, "given twice"},
		{"memory zero", []string{"--zip", zip, "--runtime", "r", "--memory", "0"}, "--memory"},
		{"function timeout zero", []string{"--zip", zip, "--runtime", "r", "--function-timeout", "0"}, "--function-timeout"},
		{"cron timeout zero", []string{"--zip", zip, "--runtime", "r", "--schedule", "* * * * *", "--cron-timeout", "0"}, "--cron-timeout"},
		{"cron timeout without a schedule", []string{"--zip", zip, "--runtime", "r", "--cron-timeout", "120"}, "give --schedule too"},
		{"min instances negative", []string{"--zip", zip, "--runtime", "r", "--min-instances", "-1"}, "--min-instances"},
		{"max instances zero", []string{"--zip", zip, "--runtime", "r", "--max-instances", "0"}, "--max-instances"},
		{"max instances negative", []string{"--zip", zip, "--runtime", "r", "--max-instances", "-1"}, "--max-instances"},
		{"min above max", []string{"--zip", zip, "--runtime", "r", "--min-instances", "5", "--max-instances", "3"}, "below --max-instances"},
		{"min equal to max", []string{"--zip", zip, "--runtime", "r", "--min-instances", "2", "--max-instances", "2"}, "below --max-instances"},
		{"wait timeout zero", []string{"--zip", zip, "--runtime", "r", "--timeout", "0s"}, "--timeout"},
		{"wait timeout negative", []string{"--zip", zip, "--runtime", "r", "--timeout", "-1m"}, "--timeout"},
		{"no runtime", []string{"--zip", zip}, "runtime"},
		{"no zip", []string{"--runtime", "r"}, "zip"},
	}
	for _, c := range cases {
		h := newFnHarness(t)

		err := h.run(append([]string{"function", "deploy", "hello"}, c.args...)...)

		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
		if len(h.fn.requests) != 0 {
			t.Errorf("%s: requests = %v, want none", c.name, h.fn.requests)
		}
	}
}

func TestFunctionDeploy_ZipOfExactly50MiB_IsSent(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	err := h.run("function", "deploy", "hello", "--zip", sparseZip(t, 52428800), "--runtime", "python3.15")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if h.fn.uploads[0].CodeBytes != 52428800 {
		t.Fatalf("code bytes = %d", h.fn.uploads[0].CodeBytes)
	}
}

// The upload: streamed, its own timeout, the same key and bytes on a resend.

func TestFunctionDeploy_BigZip_ArrivesWholeWithAKnownLength_NotChunked(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}
	content := make([]byte, 5<<20)
	rand.Read(content)

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, content), "--runtime", "python3.15")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	upload := h.fn.uploads[0]
	if upload.CodeBytes != int64(len(content)) || upload.CodeSha256 != sha256Hex(content) {
		t.Fatalf("code = %d bytes sha %s", upload.CodeBytes, upload.CodeSha256)
	}
	if upload.ContentLength <= int64(len(content)) || len(upload.TransferEncoding) != 0 {
		t.Fatalf("content length %d, transfer encoding %v: want a length that covers the zip, not chunked", upload.ContentLength, upload.TransferEncoding)
	}
}

func TestFunctionDeploy_TheUpload_IsNotCutByTheShortTimeoutOfOtherCalls(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}
	h.fn.uploadDelay = 400 * time.Millisecond
	h.deps.HTTP = &http.Client{Timeout: 150 * time.Millisecond}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if len(h.fn.uploads) != 1 {
		t.Fatalf("uploads = %d, want 1", len(h.fn.uploads))
	}
}

func TestFunctionDeploy_OtherCalls_KeepTheShortTimeout(t *testing.T) {
	h := newFnHarness(t)
	h.deps.HTTP = &http.Client{Timeout: 100 * time.Millisecond}
	slow := h.fn.server.Config.Handler
	h.fn.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/tenant/functions" {
			time.Sleep(400 * time.Millisecond)
		}
		slow.ServeHTTP(w, r)
	})

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil {
		t.Fatalf("function deploy succeeded although the list answered after the HTTP timeout")
	}
	if len(h.fn.uploads) != 0 {
		t.Fatalf("uploads = %d, want none", len(h.fn.uploads))
	}
}

func TestFunctionDeploy_AnswerLost_SendsTheUploadAgainWithTheSameKeyAndBytes(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}
	h.fn.uploadAnswers = []int{502}
	content := []byte("some zip bytes")

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, content), "--runtime", "python3.15", "--env", "A=1")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if len(h.fn.uploads) != 2 {
		t.Fatalf("uploads = %d, want 2", len(h.fn.uploads))
	}
	first, second := h.fn.uploads[0], h.fn.uploads[1]
	if first.IdempotencyKey == "" || first.IdempotencyKey != second.IdempotencyKey {
		t.Fatalf("keys = %q, %q: want the same key on both sends", first.IdempotencyKey, second.IdempotencyKey)
	}
	if first.ContentType != second.ContentType || first.CodeSha256 != second.CodeSha256 || jsonOf(first.Config) != jsonOf(second.Config) {
		t.Fatalf("the two sends differ:\n%+v\n%+v", first, second)
	}
	if second.CodeSha256 != sha256Hex(content) {
		t.Fatalf("second send code sha = %s", second.CodeSha256)
	}
}

func TestFunctionDeploy_AnswerLostEveryTime_GivesUpAfterThreeSends_AndDeploysNothing(t *testing.T) {
	h := newFnHarness(t)
	h.fn.uploadAnswers = []int{502, 503, 504, 502}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil {
		t.Fatalf("function deploy succeeded")
	}
	if len(h.fn.uploads) != 3 {
		t.Fatalf("uploads = %d, want 3", len(h.fn.uploads))
	}
	for _, write := range h.fn.writes {
		if strings.HasSuffix(write.Path, "/deploy") {
			t.Fatalf("a deploy was sent after the upload failed")
		}
	}
}

func TestFunctionDeploy_UploadRefused_IsNotSentAgain_ExplainsTheCode_AndDeploysNothing(t *testing.T) {
	h := newFnHarness(t)
	h.fn.refusals["POST /v1/tenant/functions/{id}/versions"] = refusal{422, `{"status":422,"title":"The zip has a symlink.","code":"FUNCTION_CODE_INVALID"}`}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil || !strings.Contains(err.Error(), "(FUNCTION_CODE_INVALID)") || !strings.Contains(err.Error(), "the zip was refused") {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.uploads) != 1 || len(h.fn.writes) != 1 {
		t.Fatalf("uploads = %d, writes = %d: a refusal must not be sent again nor followed by a deploy", len(h.fn.uploads), len(h.fn.writes))
	}
}

func TestFunctionDeploy_TwoRuns_UseTwoKeys(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	for i := 0; i < 2; i++ {
		err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")
		if err != nil {
			t.Fatalf("function deploy: %v", err)
		}
	}

	if h.fn.uploads[0].IdempotencyKey == h.fn.uploads[1].IdempotencyKey {
		t.Fatalf("two runs sent the same key %q", h.fn.uploads[0].IdempotencyKey)
	}
}

func TestFunctionDeploy_CreateRefused_ExplainsTheCode_AndUploadsNothing(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = nil
	h.fn.refusals["POST /v1/tenant/functions"] = refusal{422, `{"status":422,"title":"Too many functions.","code":"FUNCTION_QUOTA_EXCEEDED"}`}

	err := h.run("function", "deploy", "web", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil || !strings.Contains(err.Error(), "limit of functions") || !strings.Contains(err.Error(), "(FUNCTION_QUOTA_EXCEEDED)") {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.uploads) != 0 {
		t.Fatalf("uploads = %d", len(h.fn.uploads))
	}
}

func TestFunctionDeploy_DeployRefused_ExplainsTheCode(t *testing.T) {
	h := newFnHarness(t)
	h.fn.refusals["POST /v1/tenant/functions/{id}/deploy"] = refusal{422, `{"status":422,"title":"Runtime not available.","code":"FUNCTION_RUNTIME_NOT_USABLE"}`}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15")

	if err == nil || !strings.Contains(err.Error(), "(FUNCTION_RUNTIME_NOT_USABLE)") {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionDeploy_CronTimeoutIsSentWithTheScheduleAndApartFromTheFunctionTimeout(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15",
		"--function-timeout", "45", "--schedule", "*/5 * * * *", "--cron-timeout", "240")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if got := jsonOf(h.fn.uploads[0].Config); got != `{"cronTimeoutSeconds":240,"runtime":"python3.15","schedule":"*/5 * * * *","timeoutSeconds":45}` {
		t.Fatalf("config = %s", got)
	}
	h = newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}
	err = h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15", "--schedule", "*/5 * * * *")
	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if got := jsonOf(h.fn.uploads[0].Config); got != `{"runtime":"python3.15","schedule":"*/5 * * * *"}` {
		t.Fatalf("config = %s: a cron timeout left out is not sent", got)
	}
}

func TestFunctionDeploy_TimeoutIsTheWait_FunctionTimeoutIsTheFunctionsOwnSeconds(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	err := h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15", "--timeout", "2m")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if got := jsonOf(h.fn.uploads[0].Config); got != `{"runtime":"python3.15"}` {
		t.Fatalf("config = %s: --timeout is the wait, it must not set the function's seconds", got)
	}
	h = newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}
	err = h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15", "--function-timeout", "45")
	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if got := jsonOf(h.fn.uploads[0].Config); got != `{"runtime":"python3.15","timeoutSeconds":45}` {
		t.Fatalf("config = %s", got)
	}
	h = newFnHarness(t)
	err = h.run("function", "deploy", "hello", "--zip", writeZip(t, []byte("zip")), "--runtime", "python3.15", "--timeout-wait", "1m")
	if err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("err = %v: --timeout-wait is gone", err)
	}
}

// FN-07 AC-5: a new version from the code of a version the function keeps, with no zip.

const (
	keptVersionId  = "7f000000-0000-4000-8000-0000000000d3"
	olderVersionId = "7f000000-0000-4000-8000-0000000000d2"
)

// keptVersions are the versions the fake function keeps, newest first: numbers 3 and 2.
func keptVersions() []map[string]any {
	return []map[string]any{
		{"id": keptVersionId, "number": 3, "runtime": "python3.15", "memoryMiB": 256, "timeoutSeconds": 30, "schedule": nil, "createdAt": "2026-11-29T10:00:00Z"},
		{"id": olderVersionId, "number": 2, "runtime": "python3.15", "memoryMiB": 128, "timeoutSeconds": 10, "schedule": nil, "createdAt": "2026-11-28T10:00:00Z"},
	}
}

func TestFunctionDeploy_FromVersion_MakesAVersionOfTheCodeOfThatNumber_WithNoZip_ThenDeploysIt(t *testing.T) {
	h := newFnHarness(t)
	h.fn.versions = keptVersions()
	h.fn.reads[helloFnId] = []map[string]any{fnState("Deploying", oldVersionId, newVersionId, nil), activeOnNew()}

	err := h.run("function", "deploy", "hello", "--from-version", "3", "--memory", "512", "--env", "MODE=prod",
		"--secret", "DB_PASSWORD=db-password")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if len(h.fn.writes) != 2 || h.fn.writes[0].Path != "/v1/tenant/functions/"+helloFnId+"/versions" ||
		h.fn.writes[1].Path != "/v1/tenant/functions/"+helloFnId+"/deploy" || h.fn.writes[1].Body["versionId"] != newVersionId {
		t.Fatalf("writes = %+v, want the version, then its deploy, and no create", h.fn.writes)
	}
	upload := h.fn.uploads[0]
	if upload.HasCode {
		t.Fatalf("the upload carries a code part: %+v", upload)
	}
	want := `{"env":{"MODE":"prod"},"fromVersionId":"` + keptVersionId + `","memoryMiB":512,` +
		`"secrets":{"DB_PASSWORD":{"secret":"db-password","version":"latest"}}}`
	if got := jsonOf(upload.Config); got != want {
		t.Fatalf("config = %s\nwant     %s", got, want)
	}
	if !strings.HasPrefix(upload.ContentType, "multipart/form-data; boundary=") || upload.ConfigContentType != "application/json" ||
		upload.IdempotencyKey == "" || upload.ContentLength <= 0 || len(upload.TransferEncoding) != 0 {
		t.Fatalf("upload = %+v", upload)
	}
	if h.stdout.String() != helloUrl+"\n" {
		t.Fatalf("stdout = %q, want only the URL", h.stdout.String())
	}
}

func TestFunctionDeploy_FromVersion_ByItsId_NeedsNoListOfVersions(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	err := h.run("function", "deploy", "hello", "--from-version", keptVersionId)

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	if got := jsonOf(h.fn.uploads[0].Config); got != `{"fromVersionId":"`+keptVersionId+`"}` {
		t.Fatalf("config = %s", got)
	}
	for _, request := range h.fn.requests {
		if strings.HasSuffix(request, "/versions") && strings.HasPrefix(request, "GET") {
			t.Fatalf("requests = %v: an id needs no list", h.fn.requests)
		}
	}
}

func TestFunctionDeploy_FromVersion_WithARuntimeAndAHandler_SendsThem(t *testing.T) {
	h := newFnHarness(t)
	h.fn.versions = keptVersions()
	h.fn.reads[helloFnId] = []map[string]any{activeOnNew()}

	err := h.run("function", "deploy", "hello", "--from-version", "2", "--runtime", "python3.16", "--handler", "app.run")

	if err != nil {
		t.Fatalf("function deploy: %v", err)
	}
	want := `{"fromVersionId":"` + olderVersionId + `","handler":"app.run","runtime":"python3.16"}`
	if got := jsonOf(h.fn.uploads[0].Config); got != want {
		t.Fatalf("config = %s\nwant     %s", got, want)
	}
}

func TestFunctionDeploy_FromVersion_Refusals_HappenBeforeAnyRequest(t *testing.T) {
	zip := writeZip(t, []byte("zip"))
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"the zip and a version", []string{"--zip", zip, "--runtime", "r", "--from-version", "3"}, "--zip"},
		{"neither", []string{"--runtime", "r"}, "--from-version"},
		{"version zero", []string{"--from-version", "0"}, "--from-version"},
		{"version negative", []string{"--from-version", "-1"}, "--from-version"},
		{"version a word", []string{"--from-version", "latest"}, "--from-version"},
		{"version empty", []string{"--from-version", ""}, "--from-version"},
		{"the zip alone still needs its runtime", []string{"--zip", zip}, "--runtime"},
	}
	for _, c := range cases {
		h := newFnHarness(t)

		err := h.run(append([]string{"function", "deploy", "hello"}, c.args...)...)

		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
		if len(h.fn.requests) != 0 {
			t.Errorf("%s: requests = %v, want none", c.name, h.fn.requests)
		}
	}
}

func TestFunctionDeploy_FromVersion_OfAFunctionThatIsNotThere_OrANumberItDoesNotKeep_WritesNothing(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no such function", []string{"function", "deploy", "ghost", "--from-version", "3"}, "ghost"},
		{"a number not kept", []string{"function", "deploy", "hello", "--from-version", "9"}, "kept: 3, 2"},
	}
	for _, c := range cases {
		h := newFnHarness(t)
		h.fn.versions = keptVersions()

		err := h.run(c.args...)

		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
		if len(h.fn.writes) != 0 || len(h.fn.uploads) != 0 {
			t.Errorf("%s: writes = %+v, want none: nothing is created and nothing is uploaded", c.name, h.fn.writes)
		}
	}
}

func TestFunctionDeploy_FromVersion_TheServerRefusesTheVersion_IsExplained_AndNothingIsDeployed(t *testing.T) {
	h := newFnHarness(t)
	h.fn.refusals["POST /v1/tenant/functions/{id}/versions"] = refusal{status: 404,
		body: `{"status":404,"title":"Function version not found.","code":"FUNCTION_VERSION_NOT_FOUND"}`}

	err := h.run("function", "deploy", "hello", "--from-version", keptVersionId)

	if err == nil || !strings.Contains(err.Error(), "does not exist, or was discarded") {
		t.Fatalf("err = %v", err)
	}
	for _, write := range h.fn.writes {
		if strings.HasSuffix(write.Path, "/deploy") {
			t.Fatalf("writes = %+v: a version that was not made is not deployed", h.fn.writes)
		}
	}
}
