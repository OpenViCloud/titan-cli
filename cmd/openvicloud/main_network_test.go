package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// US-CLI-11: networks and their firewall rules — against the fake /v1 API of main_test.go.

const appNetId = "9a1d0000-0000-4000-8000-000000000001"

const networkJson = `{"id":"%s","name":"web-net","clusterId":"local-mac","status":"%s","requestFailureReason":%s}`

// networkRead is one answer of GET /v1/tenant/networks/{id} for the network the create makes.
func networkRead(status string, failure string) string {
	return sprintf(networkJson, createdNetworkId, status, failure)
}

const ruleJson = `{"id":"%s","direction":"Ingress","protocol":"TCP","startPort":22,"endPort":22,"cidr":"::/0","status":"%s","requestFailureReason":%s}`

// ruleList is one answer of GET /v1/tenant/networks/{id}/firewall-rules holding only the rule the add makes.
func ruleList(status string, failure string) string {
	return "[" + sprintf(ruleJson, createdRuleId, status, failure) + "]"
}

func mustBody(t *testing.T, write recordedWrite, want map[string]any) {
	t.Helper()
	for key, value := range want {
		got, _ := json.Marshal(write.Body[key])
		expected, _ := json.Marshal(value)
		if string(got) != string(expected) {
			t.Fatalf("body[%s] = %s, want %s (body %v)", key, got, expected, write.Body)
		}
	}
}

// US-CLI-11 AC-1

func TestNetworkList_PrintsEachNetworkWithStatusRangesAndPolicies(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("network", "list")

	if err != nil {
		t.Fatalf("network list: %v", err)
	}
	out := h.stdout.String()
	for _, want := range []string{"NAME", "INGRESS", "EGRESS", "app-net", appNetId, "local-mac", "Created", "10.0.0.0/24", "2001:db8:1::/64", "Deny", "Allow"} {
		mustContain(t, "stdout", out, want)
	}
}

func TestNetworkList_JsonOutput_IsTheApiObjects(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("network", "list", "-o", "json")

	if err != nil {
		t.Fatalf("network list: %v", err)
	}
	var networks []map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &networks); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, h.stdout.String())
	}
	if len(networks) != 1 || networks[0]["publicIpv6Subnet"] != "2001:db8:1::/64" || networks[0]["defaultIngressPolicy"] != "Deny" {
		t.Fatalf("networks = %v", networks)
	}
}

func TestNetworkGet_ByNameAndById_PrintsTheNetwork_WithTheFailureReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.networks[0]["requestFailureReason"] = "Incus refused the CIDR."

	for _, nameOrId := range []string{"app-net", appNetId} {
		err := h.run("network", "get", nameOrId)

		if err != nil {
			t.Fatalf("network get %s: %v", nameOrId, err)
		}
		for _, want := range []string{appNetId, "app-net", "Created", "10.0.0.0/24", "2001:db8:1::/64", "Deny", "Allow", "Incus refused the CIDR."} {
			mustContain(t, "stdout", h.stdout.String(), want)
		}
	}
}

// US-CLI-11 AC-2

func TestNetworkCreate_WithoutOptions_SendsOnlyNameAndCluster_AndPrintsTheNewId(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("network", "create", "web-net", "--cluster", "local-mac")

	if err != nil {
		t.Fatalf("network create: %v", err)
	}
	write := lastWrite(t, h)
	if write.Method != "POST" || write.Path != "/v1/tenant/networks" || write.IdempotencyKey == "" {
		t.Fatalf("write = %+v", write)
	}
	mustBody(t, write, map[string]any{"name": "web-net", "clusterId": "local-mac", "cidr": nil})
	for _, key := range []string{"defaultIngressPolicy", "defaultEgressPolicy", "enablePublicIpv6"} {
		if _, sent := write.Body[key]; sent {
			t.Fatalf("body has %s, want it left to the server: %v", key, write.Body)
		}
	}
	mustContain(t, "stdout", h.stdout.String(), createdNetworkId)
}

func TestNetworkCreate_WithOptions_SendsThePoliciesAsNumbers_Ipv6AndCidr(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("network", "create", "web-net", "--cluster", "local-mac", "--cidr", "10.0.5.0/24", "--ipv6",
		"--ingress", "allow", "--egress", "DENY")

	if err != nil {
		t.Fatalf("network create: %v", err)
	}
	mustBody(t, lastWrite(t, h), map[string]any{
		"cidr": "10.0.5.0/24", "enablePublicIpv6": true, "defaultIngressPolicy": 0, "defaultEgressPolicy": 1,
	})
}

func TestNetworkCreate_UnknownPolicyWord_SaysSo_AndSendsNothing(t *testing.T) {
	h := newHarness(t)
	h.login()

	for _, flag := range []string{"--ingress", "--egress"} {
		err := h.run("network", "create", "web-net", "--cluster", "local-mac", flag, "block")

		if err == nil || !strings.Contains(err.Error(), `"block"`) || !strings.Contains(err.Error(), "allow or deny") {
			t.Fatalf("%s block: err = %v", flag, err)
		}
	}
	if len(h.api.writes) != 0 || h.api.networkListCalls != 0 {
		t.Fatalf("writes = %+v, network lists = %d", h.api.writes, h.api.networkListCalls)
	}
}

// US-CLI-11 AC-3

func TestNetworkCreate_AnswerLost_SendsAgainWithTheSameKey(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.lostAnswers = map[string][]int{"/v1/tenant/networks": {502, 504}}

	err := h.run("network", "create", "web-net", "--cluster", "local-mac")

	if err != nil {
		t.Fatalf("network create: %v", err)
	}
	if len(h.api.writes) != 3 {
		t.Fatalf("writes = %d, want 3", len(h.api.writes))
	}
	key := h.api.writes[0].IdempotencyKey
	if key == "" || h.api.writes[1].IdempotencyKey != key || h.api.writes[2].IdempotencyKey != key {
		t.Fatalf("writes = %+v: want the same key on every attempt", h.api.writes)
	}
	mustContain(t, "stdout", h.stdout.String(), createdNetworkId)
}

func TestNetworkCreate_AnswerLostEveryTime_GivesUpAfterThreeSends(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.lostAnswers = map[string][]int{"/v1/tenant/networks": {503, 503, 503, 503}}

	err := h.run("network", "create", "web-net", "--cluster", "local-mac")

	if err == nil {
		t.Fatalf("network create succeeded, want it to give up")
	}
	if len(h.api.writes) != 3 {
		t.Fatalf("writes = %d, want 3", len(h.api.writes))
	}
}

func TestNetworkCreate_TwoRuns_UseTwoKeys(t *testing.T) {
	h := newHarness(t)
	h.login()

	h.run("network", "create", "web-net", "--cluster", "local-mac")
	h.run("network", "create", "web-net", "--cluster", "local-mac")

	if len(h.api.writes) != 2 || h.api.writes[0].IdempotencyKey == h.api.writes[1].IdempotencyKey {
		t.Fatalf("writes = %+v: want one key per run", h.api.writes)
	}
}

// US-CLI-11 AC-4

func TestNetworkCreate_Wait_UntilCreated_PrintsTheNetwork(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.networkReads = map[string][]string{createdNetworkId: {networkRead("Creating", "null"), networkRead("Created", "null")}}

	err := h.run("network", "create", "web-net", "--cluster", "local-mac", "--wait")

	if err != nil {
		t.Fatalf("network create --wait: %v", err)
	}
	mustContain(t, "stdout", h.stdout.String(), "Created")
	mustContain(t, "stdout", h.stdout.String(), createdNetworkId)
}

func TestNetworkCreate_Wait_RequestFailed_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.networkReads = map[string][]string{createdNetworkId: {networkRead("Creating", "null"), networkRead("Failed", `"No free IPv6 range."`)}}

	err := h.run("network", "create", "web-net", "--cluster", "local-mac", "--wait")

	if err == nil || !strings.Contains(err.Error(), "No free IPv6 range.") {
		t.Fatalf("err = %v", err)
	}
}

func TestNetworkCreate_Wait_SettledOtherThanCreated_FailsWithTheStatus_AtTheFirstRead(t *testing.T) {
	for _, status := range []string{"Errored", "Unavailable", "NotFound", "Failed", "Deleted"} {
		h := newHarness(t)
		h.login()
		h.api.networkReads = map[string][]string{createdNetworkId: {networkRead(status, "null")}}
		started := h.now

		err := h.run("network", "create", "web-net", "--cluster", "local-mac", "--wait")

		if err == nil || !strings.Contains(err.Error(), "is "+status+", not Created") {
			t.Fatalf("%s: err = %v", status, err)
		}
		if h.now != started {
			t.Fatalf("%s: waited %v, want the first read to end the wait", status, h.now.Sub(started))
		}
	}
}

func TestNetworkCreate_Wait_NeverCreated_StopsAtTheTimeout(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.networkReads = map[string][]string{createdNetworkId: {networkRead("Creating", "null")}}
	started := h.now

	err := h.run("network", "create", "web-net", "--cluster", "local-mac", "--wait", "--timeout", "1m")

	if err == nil || !strings.Contains(err.Error(), "still Creating") {
		t.Fatalf("err = %v", err)
	}
	if h.now.Sub(started) < 60e9 {
		t.Fatalf("waited %v, want at least the timeout", h.now.Sub(started))
	}
}

// US-CLI-11 AC-5

func TestNetworkRename_SendsTheNewName(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("network", "rename", "app-net", "app-2")

	if err != nil {
		t.Fatalf("network rename: %v", err)
	}
	write := lastWrite(t, h)
	if write.Method != "PATCH" || write.Path != "/v1/tenant/networks/"+appNetId {
		t.Fatalf("write = %+v", write)
	}
	mustBody(t, write, map[string]any{"name": "app-2"})
}

func TestNetworkDelete_AnswerIsNotYes_DeletesNothing(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.deps.Stdin = strings.NewReader("n\n")

	err := h.run("network", "delete", "app-net")

	if err == nil || !strings.Contains(err.Error(), "not deleted") {
		t.Fatalf("err = %v", err)
	}
	mustContain(t, "stderr", h.stderr.String(), "Delete network app-net")
	if len(h.api.writes) != 0 {
		t.Fatalf("writes = %+v", h.api.writes)
	}
}

func TestNetworkDelete_AnswerYes_Deletes(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.deps.Stdin = strings.NewReader("y\n")

	err := h.run("network", "delete", "app-net")

	if err != nil {
		t.Fatalf("network delete: %v", err)
	}
	write := lastWrite(t, h)
	if write.Method != "DELETE" || write.Path != "/v1/tenant/networks/"+appNetId {
		t.Fatalf("write = %+v", write)
	}
}

func TestNetworkDelete_Wait_UntilGone(t *testing.T) {
	h := newHarness(t)
	h.login()
	deleting := strings.Replace(strings.Replace(networkRead("Deleting", "null"), createdNetworkId, appNetId, 1), "web-net", "app-net", 1)
	h.api.networkReads = map[string][]string{appNetId: {deleting, networkGone}}

	err := h.run("network", "delete", "app-net", "--yes", "--wait")

	if err != nil {
		t.Fatalf("network delete --wait: %v", err)
	}
	mustContain(t, "stderr", h.stderr.String(), "Network app-net deleted.")
}

// A delete that gives up rests in the Incus status the report carries, else the one the network held, else Unknown:
// the wait ends at the first read that is no longer Deleting, whatever the word.
func TestNetworkDelete_Wait_GaveUpAtUnknown_FailsWithTheReason_AtTheFirstRead(t *testing.T) {
	h := newHarness(t)
	h.login()
	failed := strings.Replace(networkRead("Unknown", `"Incus did not answer."`), createdNetworkId, appNetId, 1)
	h.api.networkReads = map[string][]string{appNetId: {failed}}
	started := h.now

	err := h.run("network", "delete", "app-net", "--yes", "--wait")

	if err == nil || !strings.Contains(err.Error(), "Incus did not answer.") {
		t.Fatalf("err = %v", err)
	}
	if h.now != started {
		t.Fatalf("waited %v, want the first read to end the wait", h.now.Sub(started))
	}
}

func TestNetworkDelete_Wait_DeleteFailed_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	failed := strings.Replace(networkRead("Created", `"Incus still uses the network."`), createdNetworkId, appNetId, 1)
	h.api.networkReads = map[string][]string{appNetId: {failed}}

	err := h.run("network", "delete", "app-net", "--yes", "--wait")

	if err == nil || !strings.Contains(err.Error(), "Incus still uses the network.") {
		t.Fatalf("err = %v", err)
	}
}

// US-CLI-11 AC-6

func TestNetworkRuleList_PrintsPortsAsOneNumberARangeOrDash(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.ruleReads = map[string][]string{appNetId: {`[
		{"id":"r1","direction":"Ingress","protocol":"TCP","startPort":22,"endPort":22,"cidr":"::/0","status":"enabled"},
		{"id":"r2","direction":"Ingress","protocol":"UDP","startPort":1000,"endPort":2000,"cidr":"0.0.0.0/0","status":"Creating"},
		{"id":"r3","direction":"Egress","protocol":"ICMP","startPort":null,"endPort":null,"cidr":"::/0","status":"enabled"}]`}}

	err := h.run("network", "rule", "list", "app-net")

	if err != nil {
		t.Fatalf("network rule list: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(h.stdout.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("stdout has %d lines, want a header and 3 rules:\n%s", len(lines), h.stdout.String())
	}
	for _, want := range []string{"DIRECTION", "PROTOCOL", "PORTS", "CIDR", "STATUS"} {
		mustContain(t, "header", lines[0], want)
	}
	for i, want := range [][]string{{"r1", "Ingress", "TCP", " 22 ", "::/0", "enabled"}, {"r2", "UDP", "1000-2000", "0.0.0.0/0", "Creating"}, {"r3", "Egress", "ICMP", " - ", "::/0"}} {
		for _, cell := range want {
			mustContain(t, "rule line", lines[i+1]+" ", cell)
		}
	}
}

// US-CLI-11 AC-7

func TestNetworkRuleAdd_SendsTheApiWords_OnePortTwice_AndPrintsTheId(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("network", "rule", "add", "app-net", "--direction", "ingress", "--protocol", "tcp", "--port", "22", "--cidr", "::/0")

	if err != nil {
		t.Fatalf("network rule add: %v", err)
	}
	write := lastWrite(t, h)
	if write.Method != "POST" || write.Path != "/v1/tenant/networks/"+appNetId+"/firewall-rules" || write.IdempotencyKey == "" {
		t.Fatalf("write = %+v", write)
	}
	mustBody(t, write, map[string]any{"direction": "Ingress", "protocol": "TCP", "startPort": 22, "endPort": 22, "cidr": "::/0"})
	mustContain(t, "stdout", h.stdout.String(), createdRuleId)
}

func TestNetworkRuleAdd_PortRange_SendsBothEnds(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("network", "rule", "add", appNetId, "--direction", "EGRESS", "--protocol", "Udp", "--port", "1000-2000", "--cidr", "0.0.0.0/0")

	if err != nil {
		t.Fatalf("network rule add: %v", err)
	}
	mustBody(t, lastWrite(t, h), map[string]any{"direction": "Egress", "protocol": "UDP", "startPort": 1000, "endPort": 2000})
}

func TestNetworkRuleAdd_IcmpOrAll_WithoutPort_SendsNoPort(t *testing.T) {
	h := newHarness(t)
	h.login()

	for protocol, word := range map[string]string{"icmp": "ICMP", "all": "All"} {
		err := h.run("network", "rule", "add", "app-net", "--direction", "ingress", "--protocol", protocol, "--cidr", "::/0")

		if err != nil {
			t.Fatalf("network rule add --protocol %s: %v", protocol, err)
		}
		mustBody(t, lastWrite(t, h), map[string]any{"protocol": word, "startPort": nil, "endPort": nil})
	}
}

func TestNetworkRuleAdd_Refusals_HappenBeforeAnyRequest(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"tcp without a port", []string{"--protocol", "tcp"}, "--port"},
		{"udp without a port", []string{"--protocol", "udp"}, "--port"},
		{"icmp with a port", []string{"--protocol", "icmp", "--port", "22"}, "--port"},
		{"all with a port", []string{"--protocol", "all", "--port", "22"}, "--port"},
		{"port 0", []string{"--protocol", "tcp", "--port", "0"}, "1 to 65535"},
		{"port above 65535", []string{"--protocol", "tcp", "--port", "70000"}, "1 to 65535"},
		{"range end above 65535", []string{"--protocol", "tcp", "--port", "80-70000"}, "1 to 65535"},
		{"range backwards", []string{"--protocol", "tcp", "--port", "30-20"}, "30-20"},
		{"port not a number", []string{"--protocol", "tcp", "--port", "ssh"}, `"ssh"`},
		{"unknown direction", []string{"--protocol", "tcp", "--port", "22", "--direction", "in"}, "ingress or egress"},
		{"unknown protocol", []string{"--protocol", "sctp", "--port", "22"}, "tcp, udp, icmp or all"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.login()
			args := append([]string{"network", "rule", "add", "app-net", "--direction", "ingress", "--cidr", "::/0"}, c.args...)

			err := h.run(args...)

			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to mention %s", err, c.want)
			}
			if len(h.api.writes) != 0 || h.api.networkListCalls != 0 {
				t.Fatalf("writes = %+v, network lists = %d", h.api.writes, h.api.networkListCalls)
			}
		})
	}
}

func TestNetworkRuleAdd_AnswerLost_SendsAgainWithTheSameKey(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.lostAnswers = map[string][]int{"/v1/tenant/networks/" + appNetId + "/firewall-rules": {502}}

	err := h.run("network", "rule", "add", "app-net", "--direction", "ingress", "--protocol", "tcp", "--port", "22", "--cidr", "::/0")

	if err != nil {
		t.Fatalf("network rule add: %v", err)
	}
	if len(h.api.writes) != 2 || h.api.writes[0].IdempotencyKey == "" || h.api.writes[0].IdempotencyKey != h.api.writes[1].IdempotencyKey {
		t.Fatalf("writes = %+v: want two sends with the same key", h.api.writes)
	}
}

// US-CLI-11 AC-8

func TestNetworkRuleAdd_Wait_UntilEnabled_PrintsTheRule(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.ruleReads = map[string][]string{appNetId: {ruleList("Creating", "null"), ruleList("enabled", "null")}}

	err := h.run("network", "rule", "add", "app-net", "--direction", "ingress", "--protocol", "tcp", "--port", "22", "--cidr", "::/0", "--wait")

	if err != nil {
		t.Fatalf("network rule add --wait: %v", err)
	}
	mustContain(t, "stdout", h.stdout.String(), "enabled")
	mustContain(t, "stdout", h.stdout.String(), createdRuleId)
}

// A create that gives up once Incus holds the rule rests in the Incus status the report carries, else the one it held,
// else Unknown, with the reason; a new rule carries no reason before that.
func TestNetworkRuleAdd_Wait_GaveUpAtUnknown_FailsWithTheReason_AtTheFirstRead(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.ruleReads = map[string][]string{appNetId: {ruleList("Unknown", `"Incus did not answer."`)}}
	started := h.now

	err := h.run("network", "rule", "add", "app-net", "--direction", "ingress", "--protocol", "tcp", "--port", "22", "--cidr", "::/0", "--wait")

	if err == nil || !strings.Contains(err.Error(), "Incus did not answer.") {
		t.Fatalf("err = %v", err)
	}
	if h.now != started {
		t.Fatalf("waited %v, want the first read to end the wait", h.now.Sub(started))
	}
}

func TestNetworkRuleAdd_Wait_Failed_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.ruleReads = map[string][]string{appNetId: {ruleList("Creating", "null"), ruleList("Failed", `"Incus refused the ACL rule."`)}}

	err := h.run("network", "rule", "add", "app-net", "--direction", "ingress", "--protocol", "tcp", "--port", "22", "--cidr", "::/0", "--wait")

	if err == nil || !strings.Contains(err.Error(), "Incus refused the ACL rule.") {
		t.Fatalf("err = %v", err)
	}
}

func TestNetworkRuleAdd_Wait_RuleGone_Fails(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.ruleReads = map[string][]string{appNetId: {ruleList("Creating", "null"), "[]"}}

	err := h.run("network", "rule", "add", "app-net", "--direction", "ingress", "--protocol", "tcp", "--port", "22", "--cidr", "::/0", "--wait")

	if err == nil || !strings.Contains(err.Error(), "no longer") {
		t.Fatalf("err = %v", err)
	}
}

func TestNetworkRuleAdd_Wait_SettledOtherThanEnabled_FailsWithTheStatus_AtTheFirstRead(t *testing.T) {
	for _, status := range []string{"disabled", "logged", "NotFound", "Failed", "Deleting", "Deleted"} {
		h := newHarness(t)
		h.login()
		h.api.ruleReads = map[string][]string{appNetId: {ruleList(status, "null")}}
		started := h.now

		err := h.run("network", "rule", "add", "app-net", "--direction", "ingress", "--protocol", "tcp", "--port", "22", "--cidr", "::/0", "--wait")

		if err == nil || !strings.Contains(err.Error(), "is "+status+", not enabled") {
			t.Fatalf("%s: err = %v", status, err)
		}
		if h.now != started {
			t.Fatalf("%s: waited %v, want the first read to end the wait", status, h.now.Sub(started))
		}
	}
}

func TestNetworkRuleAdd_Wait_NeverEnabled_StopsAtTheTimeout(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.ruleReads = map[string][]string{appNetId: {ruleList("Creating", "null")}}
	started := h.now

	err := h.run("network", "rule", "add", "app-net", "--direction", "ingress", "--protocol", "tcp", "--port", "22", "--cidr", "::/0",
		"--wait", "--timeout", "1m")

	if err == nil || !strings.Contains(err.Error(), "still Creating") {
		t.Fatalf("err = %v", err)
	}
	if h.now.Sub(started) < 60e9 {
		t.Fatalf("waited %v, want at least the timeout", h.now.Sub(started))
	}
}

// US-CLI-11 AC-9

func TestNetworkRuleDelete_AnswerYes_DeletesTheRule(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.deps.Stdin = strings.NewReader("yes\n")

	err := h.run("network", "rule", "delete", "app-net", createdRuleId)

	if err != nil {
		t.Fatalf("network rule delete: %v", err)
	}
	write := lastWrite(t, h)
	if write.Method != "DELETE" || write.Path != "/v1/tenant/networks/"+appNetId+"/firewall-rules/"+createdRuleId {
		t.Fatalf("write = %+v", write)
	}
}

func TestNetworkRuleDelete_AnswerIsNotYes_DeletesNothing(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("network", "rule", "delete", "app-net", createdRuleId)

	if err == nil || !strings.Contains(err.Error(), "not deleted") {
		t.Fatalf("err = %v", err)
	}
	if len(h.api.writes) != 0 {
		t.Fatalf("writes = %+v", h.api.writes)
	}
}

// US-CLI-11 AC-10

func TestNetworkCommands_UnknownNetwork_SaysSo_PointsToNetworkList_AndSendsNothing(t *testing.T) {
	for _, args := range [][]string{
		{"network", "get", "nope"},
		{"network", "rename", "nope", "other"},
		{"network", "delete", "nope", "--yes"},
		{"network", "rule", "list", "nope"},
		{"network", "rule", "add", "nope", "--direction", "ingress", "--protocol", "tcp", "--port", "22", "--cidr", "::/0"},
		{"network", "rule", "delete", "nope", createdRuleId, "--yes"},
		{"vm", "create", "web-2", "--cluster", "local-mac", "--network", "nope", "--template", "tpl-ubuntu", "--size", "m"},
	} {
		h := newHarness(t)
		h.login()

		err := h.run(args...)

		if err == nil || !strings.Contains(err.Error(), `no network named "nope"`) || !strings.Contains(err.Error(), "openvicloud network list") {
			t.Fatalf("%v: err = %v", args, err)
		}
		if len(h.api.writes) != 0 {
			t.Fatalf("%v: writes = %+v", args, h.api.writes)
		}
	}
}

// US-CLI-11 AC-11

func TestNetworkDelete_ServerRefuses_ShowsTheTitleAndTheCode(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.writeRefusal = 422
	h.api.writeRefusalBody = `{"status":422,"title":"The network still has VMs.","code":"NETWORK_NOT_EMPTY"}`

	err := h.run("network", "delete", "app-net", "--yes")

	if err == nil || !strings.Contains(err.Error(), "The network still has VMs. (NETWORK_NOT_EMPTY)") {
		t.Fatalf("err = %v", err)
	}
}
