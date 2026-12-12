package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const db1Id = "5b0e7f4c-0000-4000-8000-000000000002"

func loadBalancerRead(id string, status string, reason string) string {
	return fmt.Sprintf(`{"id":%q,"name":"web-lb","networkId":%q,"clusterId":"local-mac","vip":"10.0.0.50","status":%q,`+
		`"requestFailureReason":%s,"listeners":[{"protocol":"TCP","port":80,"targetPort":8080}],"backends":[{"vmId":%q}]}`,
		id, appNetId, status, reason, web1Id)
}

func TestLoadBalancerList_PrintsListenersAndBackends(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("load-balancer", "list")

	if err != nil {
		t.Fatalf("load-balancer list: %v", err)
	}
	out := h.stdout.String()
	for _, want := range []string{"NAME", "ID", "NETWORK", "STATUS", "VIP", "LISTENERS", "BACKENDS", "web-lb", webLbId, "Available", "10.0.0.50", "TCP 80->8080", "1"} {
		mustContain(t, "stdout", out, want)
	}
}

func TestLoadBalancerGet_ByName_PrintsEachListenerAndBackend_WithTheFailureReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.loadBalancerReads = map[string][]string{webLbId: {loadBalancerRead(webLbId, "Available", `"The VIP is taken."`)}}

	err := h.run("load-balancer", "get", "web-lb")

	if err != nil {
		t.Fatalf("load-balancer get: %v", err)
	}
	for _, want := range []string{webLbId, "10.0.0.50", "TCP 80->8080", web1Id, "The VIP is taken."} {
		mustContain(t, "stdout", h.stdout.String(), want)
	}
}

func TestLoadBalancerGet_JsonOutput_IsTheApiObject(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("load-balancer", "get", webLbId, "-o", "json")

	if err != nil {
		t.Fatalf("load-balancer get -o json: %v", err)
	}
	var lb map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &lb); err != nil || lb["vip"] != "10.0.0.50" {
		t.Fatalf("lb = %v, err = %v", lb, err)
	}
}

func TestLoadBalancerCreate_SendsListenersAndBackendsByName_WithAnIdempotencyKey(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("load-balancer", "create", "web-lb", "--network", "app-net", "--listener", "tcp:80:8080", "--listener", "UDP:53",
		"--backend", "web-1", "--backend", db1Id)

	if err != nil {
		t.Fatalf("load-balancer create: %v", err)
	}
	write := h.api.writes[0]
	if write.Path != "/v1/tenant/load-balancers" || write.IdempotencyKey == "" || write.Body["networkId"] != appNetId || write.Body["name"] != "web-lb" {
		t.Fatalf("write = %+v", write)
	}
	listeners, _ := json.Marshal(write.Body["listeners"])
	if string(listeners) != `[{"port":80,"protocol":"TCP","targetPort":8080},{"port":53,"protocol":"UDP","targetPort":53}]` {
		t.Fatalf("listeners = %s", listeners)
	}
	backends, _ := json.Marshal(write.Body["backends"])
	if string(backends) != `[{"vmId":"`+web1Id+`"},{"vmId":"`+db1Id+`"}]` {
		t.Fatalf("backends = %s", backends)
	}
	mustContain(t, "stdout", h.stdout.String(), createdLoadBalancerId)
}

func TestLoadBalancerCreate_BadListener_FailsBeforeAnyRequest(t *testing.T) {
	cases := map[string]string{
		"http:80":     "tcp or udp",
		"tcp":         "<protocol>:<port>[:<target port>]",
		"tcp:0":       "1 to 65535",
		"tcp:80:x":    "1 to 65535",
		"tcp:80:8:9":  "<protocol>:<port>[:<target port>]",
		"udp:70000:1": "1 to 65535",
	}
	for listener, want := range cases {
		h := newHarness(t)
		h.login()

		err := h.run("load-balancer", "create", "web-lb", "--network", "app-net", "--listener", listener, "--backend", "web-1")

		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: err = %v, want %q", listener, err, want)
		}
		if len(h.api.writes) != 0 {
			t.Fatalf("%s: writes = %v", listener, h.api.writes)
		}
	}
}

func TestLoadBalancerCreate_UnknownNetworkOrBackend_FailsBeforeAnyWrite(t *testing.T) {
	h := newHarness(t)
	h.login()

	errNetwork := h.run("load-balancer", "create", "web-lb", "--network", "nope", "--listener", "tcp:80", "--backend", "web-1")
	errBackend := h.run("load-balancer", "create", "web-lb", "--network", "app-net", "--listener", "tcp:80", "--backend", "nope")

	if errNetwork == nil || !strings.Contains(errNetwork.Error(), `no network named "nope"`) {
		t.Fatalf("network: err = %v", errNetwork)
	}
	if errBackend == nil || !strings.Contains(errBackend.Error(), `no VM named "nope"`) {
		t.Fatalf("backend: err = %v", errBackend)
	}
	if len(h.api.writes) != 0 {
		t.Fatalf("writes = %v", h.api.writes)
	}
}

func TestLoadBalancerCreate_AnswerLost_SendsAgainWithTheSameKey(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.lostAnswers = map[string][]int{"/v1/tenant/load-balancers": {504}}

	err := h.run("load-balancer", "create", "web-lb", "--network", "app-net", "--listener", "tcp:80", "--backend", "web-1")

	if err != nil {
		t.Fatalf("load-balancer create: %v", err)
	}
	if len(h.api.writes) != 2 || h.api.writes[0].IdempotencyKey != h.api.writes[1].IdempotencyKey {
		t.Fatalf("writes = %+v", h.api.writes)
	}
}

func TestLoadBalancerCreate_Wait_UntilAvailable(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.loadBalancerReads = map[string][]string{createdLoadBalancerId: {
		loadBalancerRead(createdLoadBalancerId, "Creating", "null"), loadBalancerRead(createdLoadBalancerId, "Available", "null")}}

	err := h.run("load-balancer", "create", "web-lb", "--network", "app-net", "--listener", "tcp:80:8080", "--backend", "web-1", "--wait")

	if err != nil {
		t.Fatalf("load-balancer create --wait: %v", err)
	}
	mustContain(t, "stdout", h.stdout.String(), "Available")
	mustContain(t, "stdout", h.stdout.String(), "10.0.0.50")
}

func TestLoadBalancerCreate_Wait_GaveUpOrSettledElsewhere_Fails(t *testing.T) {
	cases := map[string]string{
		loadBalancerRead(createdLoadBalancerId, "Available", `"Incus refused the VIP."`): "Incus refused the VIP.",
		loadBalancerRead(createdLoadBalancerId, "Failed", "null"):                        "Failed, not Available",
		loadBalancerRead(createdLoadBalancerId, "NotFound", "null"):                      "NotFound, not Available",
	}
	for read, want := range cases {
		h := newHarness(t)
		h.login()
		h.api.loadBalancerReads = map[string][]string{createdLoadBalancerId: {read}}

		err := h.run("load-balancer", "create", "web-lb", "--network", "app-net", "--listener", "tcp:80", "--backend", "web-1", "--wait")

		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
	}
}

func TestLoadBalancerUpdate_ReplacesListenersAndBackends_WaitsUntilAvailable(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.loadBalancerReads = map[string][]string{webLbId: {
		loadBalancerRead(webLbId, "Updating", `"An earlier update failed."`), loadBalancerRead(webLbId, "Available", "null")}}

	err := h.run("load-balancer", "update", "web-lb", "--listener", "tcp:443:8443", "--backend", "db-1", "--wait")

	if err != nil {
		t.Fatalf("load-balancer update --wait: %v", err)
	}
	write := h.api.writes[0]
	if write.Method != "PUT" || write.Path != "/v1/tenant/load-balancers/"+webLbId {
		t.Fatalf("write = %+v", write)
	}
	listeners, _ := json.Marshal(write.Body["listeners"])
	backends, _ := json.Marshal(write.Body["backends"])
	if string(listeners) != `[{"port":443,"protocol":"TCP","targetPort":8443}]` || string(backends) != `[{"vmId":"`+db1Id+`"}]` {
		t.Fatalf("listeners = %s, backends = %s", listeners, backends)
	}
	mustContain(t, "stdout", h.stdout.String(), "Available")
}

func TestLoadBalancerUpdate_Wait_GaveUp_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.loadBalancerReads = map[string][]string{webLbId: {loadBalancerRead(webLbId, "Available", `"The backend VM is gone."`)}}

	err := h.run("load-balancer", "update", "web-lb", "--listener", "tcp:443", "--backend", "web-1", "--wait")

	if err == nil || !strings.Contains(err.Error(), "The backend VM is gone.") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadBalancerRename_SendsTheNewName(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("load-balancer", "rename", "web-lb", "front-lb")

	if err != nil {
		t.Fatalf("load-balancer rename: %v", err)
	}
	write := h.api.writes[0]
	if write.Method != "PATCH" || write.Path != "/v1/tenant/load-balancers/"+webLbId || write.Body["name"] != "front-lb" {
		t.Fatalf("write = %+v", write)
	}
	mustContain(t, "stderr", h.stderr.String(), "Load balancer web-lb renamed to front-lb.")
}

func TestLoadBalancerDelete_AsksFirst_NoMeansNothingIsSent(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.deps.Stdin = strings.NewReader("n\n")

	err := h.run("load-balancer", "delete", "web-lb")

	if err == nil || !strings.Contains(err.Error(), "not deleted") || len(h.api.writes) != 0 {
		t.Fatalf("err = %v, writes = %v", err, h.api.writes)
	}
	mustContain(t, "stderr", h.stderr.String(), "Delete load balancer web-lb")
}

func TestLoadBalancerDelete_Yes_Wait_UntilGone(t *testing.T) {
	for _, last := range []string{gone, loadBalancerRead(webLbId, "Deleted", "null")} {
		h := newHarness(t)
		h.login()
		h.api.loadBalancerReads = map[string][]string{webLbId: {loadBalancerRead(webLbId, "Deleting", "null"), last}}

		err := h.run("load-balancer", "delete", "web-lb", "--yes", "--wait")

		if err != nil {
			t.Fatalf("load-balancer delete --wait: %v", err)
		}
		if h.api.writes[0].Method != "DELETE" || h.api.writes[0].Path != "/v1/tenant/load-balancers/"+webLbId {
			t.Fatalf("writes = %+v", h.api.writes)
		}
		mustContain(t, "stderr", h.stderr.String(), "Load balancer web-lb deleted.")
	}
}

func TestLoadBalancerDelete_Wait_GaveUp_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.loadBalancerReads = map[string][]string{webLbId: {loadBalancerRead(webLbId, "NotFound", `"Incus did not answer."`)}}

	err := h.run("load-balancer", "delete", "web-lb", "--yes", "--wait")

	if err == nil || !strings.Contains(err.Error(), "Incus did not answer.") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadBalancer_UnknownName_SaysWhereToLook(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("load-balancer", "get", "nope")

	if err == nil || !strings.Contains(err.Error(), `no load balancer named "nope"`) || !strings.Contains(err.Error(), "openvicloud load-balancer list") {
		t.Fatalf("err = %v", err)
	}
}

// A delete replaces a waiting update and keeps the last failure: the update ends at Deleting with an older reason that
// is not this update's.
func TestLoadBalancerUpdate_Wait_DeleteTookOver_SaysSo_NotAnOldReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.loadBalancerReads = map[string][]string{webLbId: {loadBalancerRead(webLbId, "Deleting", `"An earlier update failed."`)}}

	err := h.run("load-balancer", "update", "web-lb", "--listener", "tcp:443", "--backend", "web-1", "--wait")

	if err == nil || !strings.Contains(err.Error(), "a delete took over") || strings.Contains(err.Error(), "An earlier update failed.") {
		t.Fatalf("err = %v", err)
	}
}
