package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The fake /v1 function routes of the function tests: functions, their versions, secrets, keys, logs and the
// multipart upload, with every write and every upload recorded.

const (
	helloFnId    = "7f000000-0000-4000-8000-000000000001"
	createdFnId  = "7f000000-0000-4000-8000-0000000000f1"
	newVersionId = "7f000000-0000-4000-8000-0000000000e1"
	oldVersionId = "7f000000-0000-4000-8000-0000000000e0"
	helloUrl     = "https://hello.fn.example"

	addedHostnameId     = "7f000000-0000-4000-8000-0000000000d1"
	apiHostnameId       = "7f000000-0000-4000-8000-0000000000d2"
	hostnameCnameTarget = "domains.ovc-run.com"
)

// recordedUpload is one multipart upload as the fake API parsed it.
type recordedUpload struct {
	Path              string
	IdempotencyKey    string
	Authorization     string
	ContentType       string
	ContentLength     int64
	TransferEncoding  []string
	ConfigContentType string
	Config            map[string]any
	HasCode           bool
	CodeFilename      string
	CodeContentType   string
	CodeBytes         int64
	CodeSha256        string
}

type refusal struct {
	status int
	body   string
}

type fakeFunctions struct {
	server    *httptest.Server
	functions []map[string]any
	clusters  []map[string]any
	secrets   []map[string]any
	versions  []map[string]any
	logs      []map[string]any
	hostnames []map[string]any
	// Adds of a hostname that answer 502 before one is taken.
	lostHostnameAdds int
	// Added hostnames carry no CNAME target, as on an API whose function domain is not set.
	noCnameTarget bool
	// GET /v1/tenant/functions/{id}: the answers in order, the last one repeated (nil answers 404); unset: the row of functions.
	reads     map[string][]map[string]any
	readCount map[string]int
	// Status codes of successive uploads; when used up, 201 {versionId}.
	uploadAnswers []int
	uploadDelay   time.Duration
	// A problem a route answers instead of its success, by its mux pattern.
	refusals map[string]refusal

	requests []string
	writes   []recordedWrite
	uploads  []recordedUpload
	logQuery []map[string]string
}

func fnState(status string, running any, deploying any, reason any) map[string]any {
	state := map[string]any{"id": helloFnId, "name": "hello", "clusterId": "fn-1", "status": status, "url": helloUrl,
		"runningVersionId": running, "deployingVersionId": deploying, "requestFailureReason": reason, "requestFailedAt": nil,
		"createdAt": "2026-11-01T08:00:00Z", "authMode": "public", "keyVersion": nil}
	if reason != nil {
		state["requestFailedAt"] = "2026-11-02T08:00:00Z"
	}
	return state
}

func withKey(state map[string]any, version any) map[string]any {
	state["keyVersion"] = version
	if version != nil {
		state["authMode"] = "key"
	}
	return state
}

func newFakeFunctions(t *testing.T) *fakeFunctions {
	fake := &fakeFunctions{reads: map[string][]map[string]any{}, readCount: map[string]int{}, refusals: map[string]refusal{}}
	fake.functions = []map[string]any{fnState("Active", oldVersionId, nil, nil)}
	fake.clusters = []map[string]any{{"id": "fn-1", "name": "Function One"}}
	mux := http.NewServeMux()
	handle := func(pattern string, success int, body func(r *http.Request) any) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if refused, ok := fake.refusals[pattern]; ok {
				if r.Method != http.MethodGet {
					fake.record(r)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(refused.status)
				w.Write([]byte(refused.body))
				return
			}
			if r.Method != http.MethodGet {
				fake.record(r)
			}
			if body == nil {
				w.WriteHeader(success)
				return
			}
			writeJSON(w, success, body(r))
		})
	}
	mux.HandleFunc("/v1/legal/consent-status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"mustAcceptTerms": false})
	})
	handle("GET /v1/function-clusters", 200, func(r *http.Request) any { return fake.clusters })
	handle("GET /v1/tenant/functions", 200, func(r *http.Request) any { return fake.functions })
	handle("POST /v1/tenant/functions", 201, func(r *http.Request) any {
		fake.functions = append(fake.functions, map[string]any{"id": createdFnId, "name": fake.lastWrite().Body["name"], "clusterId": fake.lastWrite().Body["clusterId"],
			"status": "Inactive", "url": helloUrl, "runningVersionId": nil, "deployingVersionId": nil, "requestFailureReason": nil})
		return map[string]any{"functionId": createdFnId}
	})
	mux.HandleFunc("GET /v1/tenant/functions/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		fake.readCount[id]++
		if answers := fake.reads[id]; len(answers) > 0 {
			if answers[0] == nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"status": 404, "title": "Function not found.", "code": "FUNCTION_NOT_FOUND"})
				return
			}
			writeJSON(w, http.StatusOK, answers[0])
			if len(answers) > 1 {
				fake.reads[id] = answers[1:]
			}
			return
		}
		for _, f := range fake.functions {
			if f["id"] == id {
				writeJSON(w, http.StatusOK, f)
				return
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"status": 404, "title": "Function not found.", "code": "FUNCTION_NOT_FOUND"})
	})
	handle("DELETE /v1/tenant/functions/{id}", 202, nil)
	handle("POST /v1/tenant/functions/{id}/deploy", 202, nil)
	handle("POST /v1/tenant/functions/{id}/key", 201, func(r *http.Request) any { return map[string]any{"version": 1} })
	handle("DELETE /v1/tenant/functions/{id}/key", 202, nil)
	handle("GET /v1/tenant/functions/{id}/versions", 200, func(r *http.Request) any { return fake.versions })
	handle("GET /v1/tenant/functions/{id}/logs", 200, func(r *http.Request) any {
		fake.logQuery = append(fake.logQuery, map[string]string{"since": r.URL.Query().Get("since"), "limit": r.URL.Query().Get("limit")})
		return fake.logs
	})
	handle("GET /v1/tenant/function-secrets", 200, func(r *http.Request) any { return fake.secrets })
	handle("POST /v1/tenant/function-secrets", 201, func(r *http.Request) any { return map[string]any{"version": 1} })
	handle("POST /v1/tenant/function-secrets/{name}/versions", 201, func(r *http.Request) any { return map[string]any{"version": 4} })
	handle("DELETE /v1/tenant/function-secrets/{name}", 204, nil)
	handle("GET /v1/tenant/functions/{id}/hostnames", 200, func(r *http.Request) any { return fake.hostnames })
	mux.HandleFunc("POST /v1/tenant/functions/{id}/hostnames", fake.addHostname)
	handle("DELETE /v1/tenant/functions/{id}/hostnames/{hostnameId}", 202, nil)
	mux.HandleFunc("POST /v1/tenant/functions/{id}/versions", fake.upload)
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.requests = append(fake.requests, r.Method+" "+r.URL.Path)
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeFunctions) lastWrite() recordedWrite {
	return f.writes[len(f.writes)-1]
}

func (f *fakeFunctions) record(r *http.Request) {
	recorded := recordedWrite{Method: r.Method, Path: r.URL.Path, IdempotencyKey: r.Header.Get("Idempotency-Key")}
	json.NewDecoder(r.Body).Decode(&recorded.Body)
	f.writes = append(f.writes, recorded)
}

// addHostname stores the hostname as the API does, lower-case without a trailing dot, in Creating.
func (f *fakeFunctions) addHostname(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	if refused, ok := f.refusals["POST /v1/tenant/functions/{id}/hostnames"]; ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(refused.status)
		w.Write([]byte(refused.body))
		return
	}
	if f.lostHostnameAdds > 0 {
		f.lostHostnameAdds--
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	name, _ := f.lastWrite().Body["hostname"].(string)
	row := hostnameRow(addedHostnameId, strings.TrimSuffix(strings.ToLower(name), "."), "Creating")
	if f.noCnameTarget {
		row["cnameTarget"] = nil
	}
	f.hostnames = append(f.hostnames, row)
	writeJSON(w, http.StatusCreated, map[string]any{"hostnameId": addedHostnameId})
}

func hostnameRow(id string, hostname string, status string) map[string]any {
	return map[string]any{"id": id, "hostname": hostname, "status": status, "cnameTarget": hostnameCnameTarget,
		"requestFailureReason": nil, "requestFailedAt": nil, "createdAt": "2026-12-20T08:00:00Z"}
}

// upload reads the multipart body as a stream, as the control plane does, and keeps only a hash of the zip.
func (f *fakeFunctions) upload(w http.ResponseWriter, r *http.Request) {
	upload := recordedUpload{Path: r.URL.Path, IdempotencyKey: r.Header.Get("Idempotency-Key"), Authorization: r.Header.Get("Authorization"),
		ContentType: r.Header.Get("Content-Type"), ContentLength: r.ContentLength, TransferEncoding: r.TransferEncoding}
	reader, err := r.MultipartReader()
	if err == nil {
		for {
			part, err := reader.NextPart()
			if err != nil {
				break
			}
			switch part.FormName() {
			case "config":
				upload.ConfigContentType = part.Header.Get("Content-Type")
				json.NewDecoder(part).Decode(&upload.Config)
			case "code":
				upload.HasCode = true
				upload.CodeFilename = part.FileName()
				upload.CodeContentType = part.Header.Get("Content-Type")
				hash := sha256.New()
				upload.CodeBytes, _ = io.Copy(hash, part)
				upload.CodeSha256 = hex.EncodeToString(hash.Sum(nil))
			}
		}
	}
	f.uploads = append(f.uploads, upload)
	f.writes = append(f.writes, recordedWrite{Method: r.Method, Path: r.URL.Path, IdempotencyKey: upload.IdempotencyKey})
	if f.uploadDelay > 0 {
		time.Sleep(f.uploadDelay)
	}
	if refused, ok := f.refusals["POST /v1/tenant/functions/{id}/versions"]; ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(refused.status)
		w.Write([]byte(refused.body))
		return
	}
	if len(f.uploadAnswers) > 0 {
		status := f.uploadAnswers[0]
		f.uploadAnswers = f.uploadAnswers[1:]
		w.WriteHeader(status)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"versionId": newVersionId})
}

func sha256Hex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

type fnHarness struct {
	*harness
	fn *fakeFunctions
}

// newFnHarness runs the command tree against the fake function API with an API token, so no login is needed.
func newFnHarness(t *testing.T) *fnHarness {
	h := newHarness(t)
	fn := newFakeFunctions(t)
	h.deps.Endpoints.Api = fn.server.URL
	h.deps.ApiToken = "ovc_functiontest"
	return &fnHarness{harness: h, fn: fn}
}

func writeZip(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "code.zip")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// sparseZip is a file of the given size that takes no disk: its bytes are zeros.
func sparseZip(t *testing.T, size int64) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "big.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return path
}

// activeOnNew is the answer of a function that finished deploying the new version.
func activeOnNew() map[string]any {
	return fnState("Active", newVersionId, nil, nil)
}

var errEof = io.EOF
