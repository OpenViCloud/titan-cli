package main

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// FN-15: `openvicloud function key set|remove`: the CLI mints the key, prints it once, and waits for the redeploy.

var wellFormedKey = regexp.MustCompile(`^ovcf_[A-Za-z0-9_-]{43}$`)

const suppliedKey = "ovcf_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLM0123"

func TestFunctionKeySet_MintsAWellFormedKey_SendsIt_AndPrintsItOnceOnStdout(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{withKey(fnState("Active", oldVersionId, nil, nil), 1)}

	err := h.run("function", "key", "set", "hello")

	if err != nil {
		t.Fatalf("function key set: %v", err)
	}
	write := h.fn.lastWrite()
	if write.Method != "POST" || write.Path != "/v1/tenant/functions/"+helloFnId+"/key" || write.IdempotencyKey == "" {
		t.Fatalf("write = %+v", write)
	}
	sent, _ := write.Body["key"].(string)
	if !wellFormedKey.MatchString(sent) {
		t.Fatalf("key sent = %q, want ovcf_ and 43 base64url characters", sent)
	}
	if h.stdout.String() != sent+"\n" {
		t.Fatalf("stdout = %q, want the key sent and nothing else", h.stdout.String())
	}
	if strings.Count(h.stdout.String()+h.stderr.String(), sent) != 1 {
		t.Fatalf("the key is shown %d times, want once:\nstdout %q\nstderr %q", strings.Count(h.stdout.String()+h.stderr.String(), sent), h.stdout.String(), h.stderr.String())
	}
	mustContain(t, "stderr", h.stderr.String(), "cannot be shown again")
}

func TestFunctionKeySet_TwoRuns_MintTwoKeys_UnderTwoIdempotencyKeys(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{withKey(fnState("Active", oldVersionId, nil, nil), 1)}

	for i := 0; i < 2; i++ {
		if err := h.run("function", "key", "set", "hello", "--no-wait"); err != nil {
			t.Fatalf("function key set: %v", err)
		}
	}

	first, second := h.fn.writes[0], h.fn.writes[1]
	if first.Body["key"] == second.Body["key"] || first.IdempotencyKey == second.IdempotencyKey {
		t.Fatalf("two runs sent the same key or idempotency key: %+v %+v", first, second)
	}
}

func TestFunctionKeySet_ByIdOrName_RunningFunction_WaitsUntilActiveAgain(t *testing.T) {
	for _, nameOrId := range []string{"hello", helloFnId} {
		h := newFnHarness(t)
		h.fn.reads[helloFnId] = []map[string]any{
			fnState("Deploying", oldVersionId, oldVersionId, nil),
			fnState("Deploying", oldVersionId, oldVersionId, nil),
			withKey(fnState("Active", oldVersionId, nil, nil), 1),
		}

		err := h.run("function", "key", "set", nameOrId)

		if err != nil {
			t.Fatalf("function key set %s: %v", nameOrId, err)
		}
		if h.fn.readCount[helloFnId] != 3 {
			t.Fatalf("%s: polls = %d, want 3: it must wait for Active", nameOrId, h.fn.readCount[helloFnId])
		}
	}
}

func TestFunctionKeySet_ActiveWithTheOldKey_IsNotDone(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{
		withKey(fnState("Active", oldVersionId, nil, nil), 0),
		fnState("Deploying", oldVersionId, oldVersionId, nil),
		withKey(fnState("Active", oldVersionId, nil, nil), 1),
	}

	err := h.run("function", "key", "set", "hello")

	if err != nil {
		t.Fatalf("function key set: %v", err)
	}
	if h.fn.readCount[helloFnId] != 3 {
		t.Fatalf("polls = %d, want 3", h.fn.readCount[helloFnId])
	}
}

func TestFunctionKeySet_NoWait_PollsNothing_StillPrintsTheKey(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "key", "set", "hello", "--no-wait")

	if err != nil {
		t.Fatalf("function key set: %v", err)
	}
	if h.fn.readCount[helloFnId] != 0 {
		t.Fatalf("polls = %d, want none", h.fn.readCount[helloFnId])
	}
	if !wellFormedKey.MatchString(strings.TrimSpace(h.stdout.String())) {
		t.Fatalf("stdout = %q", h.stdout.String())
	}
}

func TestFunctionKeySet_FunctionThatNeverRanAVersion_StoresTheKeyAtOnce_WaitsForNothing(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{fnState("Inactive", nil, nil, nil)}

	err := h.run("function", "key", "set", "hello")

	if err != nil {
		t.Fatalf("function key set: %v", err)
	}
	if h.fn.readCount[helloFnId] != 0 {
		t.Fatalf("polls = %d, want none: there is no deploy to wait for", h.fn.readCount[helloFnId])
	}
	if len(h.fn.writes) != 1 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}
}

func TestFunctionKeySet_RedeployFails_FailsWithTheReason_ButTheKeyWasPrinted(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Deploying", oldVersionId, oldVersionId, nil),
		fnState("Active", oldVersionId, nil, "the revision with the key never became ready"),
	}

	err := h.run("function", "key", "set", "hello")

	if err == nil || !strings.Contains(err.Error(), "the revision with the key never became ready") {
		t.Fatalf("err = %v", err)
	}
	mustContain(t, "error", err.Error(), "the key change was not applied")
	mustContain(t, "error", err.Error(), "keeps its previous key setting")
	sent, _ := h.fn.lastWrite().Body["key"].(string)
	if h.stdout.String() != sent+"\n" {
		t.Fatalf("stdout = %q: the key was accepted, so it must have been printed before the wait", h.stdout.String())
	}
}

func TestFunctionKeySet_EndsNotActive_Fails(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Deploying", oldVersionId, oldVersionId, nil),
		fnState("Inactive", nil, nil, nil),
	}

	err := h.run("function", "key", "set", "hello")

	if err == nil || !strings.Contains(err.Error(), "Inactive") {
		t.Fatalf("err = %v", err)
	}
	mustContain(t, "error", err.Error(), "check the function with 'function get'")
	mustNotClaimKeyNotApplied(t, err)
	sent, _ := h.fn.lastWrite().Body["key"].(string)
	if h.stdout.String() != sent+"\n" {
		t.Fatalf("stdout = %q: the key printed before the wait stays", h.stdout.String())
	}
}

func TestFunctionKeySet_NeverActive_StopsAtTheTimeout(t *testing.T) {
	h := newFnHarness(t)
	h.fn.reads[helloFnId] = []map[string]any{fnState("Deploying", oldVersionId, oldVersionId, nil)}

	err := h.run("function", "key", "set", "hello", "--timeout", "1m")

	if err == nil || !strings.Contains(err.Error(), "still Deploying after 1m0s") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "not applied") {
		t.Fatalf("err = %v: a timeout leaves the request running, it must not claim the key was not applied", err)
	}
}

func TestFunctionKeySet_RuntimeDoesNotCheckKeys_ExplainsTheCode_AndPrintsNoKey(t *testing.T) {
	h := newFnHarness(t)
	h.fn.refusals["POST /v1/tenant/functions/{id}/key"] = refusal{422, `{"status":422,"title":"Go does not check a key.","code":"FUNCTION_KEY_UNSUPPORTED"}`}

	err := h.run("function", "key", "set", "hello")

	if err == nil || !strings.Contains(err.Error(), "does not check a URL key (Go does not)") || !strings.Contains(err.Error(), "(FUNCTION_KEY_UNSUPPORTED)") {
		t.Fatalf("err = %v", err)
	}
	if h.stdout.String() != "" {
		t.Fatalf("stdout = %q: a refused key must not be printed", h.stdout.String())
	}
	if len(h.fn.writes) != 1 {
		t.Fatalf("a refusal was sent again: writes = %+v", h.fn.writes)
	}
}

func TestFunctionKeySet_UnknownCodeOfTheKeyRoute_ShowsTheTitleAndTheCode(t *testing.T) {
	h := newFnHarness(t)
	h.fn.refusals["POST /v1/tenant/functions/{id}/key"] = refusal{422, `{"status":422,"title":"Too many key changes.","code":"FUNCTION_KEY_LIMIT"}`}

	err := h.run("function", "key", "set", "hello")

	if err == nil || err.Error() != "Too many key changes. (FUNCTION_KEY_LIMIT)" {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionKeySet_UnknownFunction_SaysSo_AndSendsNoWrite(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "key", "set", "nope")

	if err == nil || !strings.Contains(err.Error(), `no function named "nope"`) {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.writes) != 0 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}
}

func TestFunctionKeySet_AnswerLost_SendsAgainWithTheSameKeyAndTheSameIdempotencyKey(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{fnState("Inactive", nil, nil, nil)}
	attempts := 0
	slow := h.fn.server.Config.Handler
	h.fn.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/key") {
			attempts++
			if attempts == 1 {
				h.fn.record(r)
				w.WriteHeader(503)
				return
			}
		}
		slow.ServeHTTP(w, r)
	})

	err := h.run("function", "key", "set", "hello")

	if err != nil {
		t.Fatalf("function key set: %v", err)
	}
	if len(h.fn.writes) != 2 {
		t.Fatalf("writes = %d, want 2", len(h.fn.writes))
	}
	first, second := h.fn.writes[0], h.fn.writes[1]
	if first.IdempotencyKey == "" || first.IdempotencyKey != second.IdempotencyKey || first.Body["key"] != second.Body["key"] {
		t.Fatalf("the two sends differ: %+v %+v", first, second)
	}
	if h.stdout.String() != second.Body["key"].(string)+"\n" {
		t.Fatalf("stdout = %q", h.stdout.String())
	}
}

func TestFunctionKeySet_JsonOutput_HasTheKeyAndTheVersion(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{fnState("Inactive", nil, nil, nil)}

	err := h.run("function", "key", "set", "hello", "-o", "json")

	if err != nil {
		t.Fatalf("function key set: %v", err)
	}
	sent, _ := h.fn.lastWrite().Body["key"].(string)
	mustContain(t, "json", h.stdout.String(), `"key": "`+sent+`"`)
	mustContain(t, "json", h.stdout.String(), `"version": 1`)
}

// --key-stdin

func TestFunctionKeySet_KeyStdin_SendsTheKeyOnStdin_WithoutItsLineEnd_AndDoesNotPrintIt(t *testing.T) {
	for _, stdin := range []string{suppliedKey + "\n", suppliedKey + "\r\n", suppliedKey} {
		h := newFnHarness(t)
		h.fn.functions = []map[string]any{fnState("Inactive", nil, nil, nil)}
		h.deps.Stdin = strings.NewReader(stdin)

		err := h.run("function", "key", "set", "hello", "--key-stdin")

		if err != nil {
			t.Fatalf("function key set --key-stdin: %v", err)
		}
		write := h.fn.lastWrite()
		if write.Body["key"] != suppliedKey || write.IdempotencyKey == "" {
			t.Fatalf("write = %+v", write)
		}
		if strings.Contains(h.stdout.String()+h.stderr.String(), suppliedKey) {
			t.Fatalf("the key the customer supplied is echoed:\n%s\n%s", h.stdout.String(), h.stderr.String())
		}
		mustContain(t, "stdout", h.stdout.String(), "Version:")
	}
}

func TestFunctionKeySet_KeyStdin_WrongShape_SaysSo_AndSendsNothing(t *testing.T) {
	for name, stdin := range map[string]string{
		"empty":            "",
		"only a line end":  "\n",
		"too short":        "ovcf_abc\n",
		"one char short":   suppliedKey[:len(suppliedKey)-1] + "\n",
		"one char long":    suppliedKey + "A\n",
		"no prefix":        suppliedKey[5:] + "ABCDE\n",
		"wrong prefix":     "ovcx_" + suppliedKey[5:] + "\n",
		"padding":          suppliedKey[:len(suppliedKey)-1] + "=\n",
		"a space inside":   suppliedKey[:20] + " " + suppliedKey[21:] + "\n",
		"plus not base64u": suppliedKey[:20] + "+" + suppliedKey[21:] + "\n",
		"a second line":    suppliedKey + "\n" + suppliedKey + "\n",
	} {
		h := newFnHarness(t)
		h.deps.Stdin = strings.NewReader(stdin)

		err := h.run("function", "key", "set", "hello", "--key-stdin")

		if err == nil {
			t.Fatalf("%s: key set succeeded", name)
		}
		if len(h.fn.requests) != 0 {
			t.Fatalf("%s: requests = %v, want none", name, h.fn.requests)
		}
	}
}

func TestFunctionKeySet_KeyShapeError_NamesTheShape(t *testing.T) {
	h := newFnHarness(t)
	h.deps.Stdin = strings.NewReader("ovcf_short\n")

	err := h.run("function", "key", "set", "hello", "--key-stdin")

	if err == nil || !strings.Contains(err.Error(), "`ovcf_` followed by 43 characters") {
		t.Fatalf("err = %v", err)
	}
}

func TestFunctionKeySet_WithoutKeyStdin_ReadsNoStdin(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{fnState("Inactive", nil, nil, nil)}
	stdin := &readCounter{text: suppliedKey + "\n"}
	h.deps.Stdin = stdin

	err := h.run("function", "key", "set", "hello")

	if err != nil {
		t.Fatalf("function key set: %v", err)
	}
	if stdin.reads != 0 {
		t.Fatalf("stdin was read %d times", stdin.reads)
	}
}

// remove

func TestFunctionKeyRemove_SendsDelete_WaitsUntilActiveWithoutAKey(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{withKey(fnState("Active", oldVersionId, nil, nil), 2)}
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Deploying", oldVersionId, oldVersionId, nil),
		fnState("Deploying", oldVersionId, oldVersionId, nil),
		fnState("Active", oldVersionId, nil, nil),
	}

	err := h.run("function", "key", "remove", "hello")

	if err != nil {
		t.Fatalf("function key remove: %v", err)
	}
	write := h.fn.lastWrite()
	if write.Method != "DELETE" || write.Path != "/v1/tenant/functions/"+helloFnId+"/key" {
		t.Fatalf("write = %+v", write)
	}
	if h.fn.readCount[helloFnId] != 3 {
		t.Fatalf("polls = %d, want 3", h.fn.readCount[helloFnId])
	}
	mustContain(t, "stderr", h.stderr.String(), "public again")
}

func TestFunctionKeyRemove_StillKeyedAndActive_IsNotDone(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{withKey(fnState("Active", oldVersionId, nil, nil), 2)}
	h.fn.reads[helloFnId] = []map[string]any{
		withKey(fnState("Active", oldVersionId, nil, nil), 2),
		fnState("Deploying", oldVersionId, oldVersionId, nil),
		fnState("Active", oldVersionId, nil, nil),
	}

	err := h.run("function", "key", "remove", "hello")

	if err != nil {
		t.Fatalf("function key remove: %v", err)
	}
	if h.fn.readCount[helloFnId] != 3 {
		t.Fatalf("polls = %d, want 3", h.fn.readCount[helloFnId])
	}
}

func TestFunctionKeyRemove_RedeployFails_FailsWithTheReason(t *testing.T) {
	h := newFnHarness(t)
	h.fn.functions = []map[string]any{withKey(fnState("Active", oldVersionId, nil, nil), 2)}
	h.fn.reads[helloFnId] = []map[string]any{
		fnState("Deploying", oldVersionId, oldVersionId, nil),
		withKey(fnState("Active", oldVersionId, nil, "the revision never became ready"), 2),
	}

	err := h.run("function", "key", "remove", "hello")

	if err == nil || !strings.Contains(err.Error(), "the revision never became ready") {
		t.Fatalf("err = %v", err)
	}
	mustContain(t, "error", err.Error(), "the key change was not applied")
	mustContain(t, "error", err.Error(), "keeps its previous key setting")
}

func TestFunctionKeyRemove_NoWait_PollsNothing(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "key", "remove", "hello", "--no-wait")

	if err != nil {
		t.Fatalf("function key remove: %v", err)
	}
	if h.fn.readCount[helloFnId] != 0 {
		t.Fatalf("polls = %d, want none", h.fn.readCount[helloFnId])
	}
}

func TestFunctionKeyRemove_UnknownFunction_SaysSo_AndSendsNoWrite(t *testing.T) {
	h := newFnHarness(t)

	err := h.run("function", "key", "remove", "nope")

	if err == nil || !strings.Contains(err.Error(), `no function named "nope"`) {
		t.Fatalf("err = %v", err)
	}
	if len(h.fn.writes) != 0 {
		t.Fatalf("writes = %+v", h.fn.writes)
	}
}

func mustNotClaimKeyNotApplied(t *testing.T, err error) {
	t.Helper()
	for _, claim := range []string{"not applied", "previous key setting"} {
		if strings.Contains(err.Error(), claim) {
			t.Fatalf("err = %v: this outcome does not tell the key was not applied, it must not claim %q", err, claim)
		}
	}
}

func TestFunctionKeySet_EndsOtherThanByFailure_MakesNoClaimAboutTheKey(t *testing.T) {
	cases := []struct {
		name   string
		reads  []map[string]any
		expect string
	}{
		{"being deleted", []map[string]any{fnState("Deploying", oldVersionId, oldVersionId, nil), fnState("Deleting", oldVersionId, nil, nil)}, "being deleted"},
		{"deleted", []map[string]any{fnState("Deploying", oldVersionId, oldVersionId, nil), fnState("Deleted", nil, nil, nil)}, "Deleted"},
		{"not found", []map[string]any{fnState("NotFound", nil, nil, nil)}, "NotFound"},
	}
	for _, c := range cases {
		h := newFnHarness(t)
		h.fn.reads[helloFnId] = c.reads

		err := h.run("function", "key", "set", "hello")

		if err == nil || !strings.Contains(err.Error(), c.expect) {
			t.Fatalf("%s: err = %v", c.name, err)
		}
		mustContain(t, c.name, err.Error(), "check the function with 'function get'")
		mustNotClaimKeyNotApplied(t, err)
	}
}

func TestFunctionKeyRemove_EndsOtherThanByFailure_MakesNoClaimAboutTheKey(t *testing.T) {
	cases := []struct {
		name  string
		reads []map[string]any
	}{
		{"being deleted", []map[string]any{fnState("Deleting", oldVersionId, nil, nil)}},
		{"deleted", []map[string]any{fnState("Deleted", nil, nil, nil)}},
		{"ended in another state after Deploying", []map[string]any{fnState("Deploying", oldVersionId, oldVersionId, nil), fnState("Inactive", nil, nil, nil)}},
	}
	for _, c := range cases {
		h := newFnHarness(t)
		h.fn.functions = []map[string]any{withKey(fnState("Active", oldVersionId, nil, nil), 2)}
		h.fn.reads[helloFnId] = c.reads

		err := h.run("function", "key", "remove", "hello")

		if err == nil {
			t.Fatalf("%s: no error", c.name)
		}
		mustContain(t, c.name, err.Error(), "check the function with 'function get'")
		mustNotClaimKeyNotApplied(t, err)
	}
}
