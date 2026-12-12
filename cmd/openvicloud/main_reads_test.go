package main

import (
	"strings"
	"testing"
)

// readFixtures are the answers of the read-only routes, by path.
var readFixtures = map[string]string{
	"/v1/tenant/members": `[{"id":"m1","keycloakUserId":"kc-user-1","joinedAt":"2026-10-01T08:00:00Z"}]`,
	"/v1/tenant/activity": `[{"id":"a1","action":"vm.create","resourceType":"Vm","resourceName":"web-1",` +
		`"createdAt":"2026-12-01T09:30:00Z"}]`,
	"/v1/tenant/billing/summary": `{"month":"2026-12","totalCost":1500,"currency":"VND","computeCost":1200,` +
		`"storageCost":200,"functionCost":100,"perVm":[{"vmId":"` + web1Id + `","vmName":"web-1","totalCost":1200}],` +
		`"perFunction":[{"resourceId":"f1","name":"hello","totalCost":100}]}`,
	"/v1/tenant/billing/invoices": `[{"id":"inv-1","periodYear":2026,"periodMonth":9,"status":"Overdue",` +
		`"issuedAt":"2026-12-01T00:00:00Z","dueAt":"2026-12-08T00:00:00Z","paidAt":null,"total":42000,"currency":"VND"}]`,
	"/v1/tenant/billing/invoices/inv-1": `{"id":"inv-1","periodYear":2026,"periodMonth":9,"status":"Overdue",` +
		`"total":42000,"currency":"VND","paidAt":null,"items":[{"resourceType":"Vm","resourceId":"` + web1Id +
		`","resourceName":"web-1","amount":40000,"currency":"VND"}]}`,
	"/v1/tenant/wallet": `{"balance":98000,"currency":"VND"}`,
	"/v1/tenant/wallet/statement": `{"openingBalance":100000,"closingBalance":98000,"currency":"VND",` +
		`"lines":[{"at":"2026-12-01T00:00:00Z","type":"Debit","amount":-2000,"runningBalance":98000}]}`,
	"/v1/tenant/topups": `[{"id":"top-1","amount":100000,"currency":"VND","status":"Confirmed","paymentRef":"OVC123",` +
		`"createdAt":"2026-11-30T10:00:00Z"}]`,
	"/v1/tenant/vms/" + web1Id + "/cost": `{"vmId":"` + web1Id + `","month":"2026-12","totalCost":1200,"currency":"VND",` +
		`"breakdown":[{"bucket":"2026-12-01T00:00:00Z","usageType":"Compute","cost":1200}]}`,
	"/v1/tenant/vms/" + web1Id + "/metrics": `{"range":"24h","stepSeconds":300,"points":[{"at":"2026-12-01T09:00:00Z",` +
		`"cpuPercent":12.5,"memoryUsedBytes":536870912,"memoryTotalBytes":2147483648,"rootFsUsedBytes":3221225472,` +
		`"rootFsSizeBytes":10737418240,"diskReadBytesPerSecond":1024,"diskWriteBytesPerSecond":2048}]}`,
	"/v1/tenant/vms/" + web1Id + "/key-additions": `[{"id":"ka-1","status":"Failed","sshKeyIds":["k1","k2"],` +
		`"restartNeeded":true,"createdAt":"2026-12-01T10:00:00Z","requestFailureReason":"The VM agent did not answer."}]`,
	"/v1/os-images":         `[{"id":"ubuntu/24.04","name":"Ubuntu 24.04","sizeGb":3}]`,
	"/v1/function-runtimes": `[{"name":"go1.24","supportEndsOn":"2027-02-01"}]`,
	"/v1/function-sizes":    `[{"memoryMiB":128,"cpuMillicores":100,"pricePerHour":5}]`,
}

func TestReads_PrintWhatTheApiAnswers(t *testing.T) {
	cases := map[string]struct {
		args []string
		want []string
	}{
		"tenant members":       {[]string{"tenant", "members"}, []string{"USER ID", "JOINED", "kc-user-1", "2026-10-01T08:00:00Z"}},
		"tenant activity":      {[]string{"tenant", "activity"}, []string{"ACTION", "RESOURCE", "vm.create", "Vm", "web-1"}},
		"billing summary":      {[]string{"billing", "summary"}, []string{"2026-12", "1500", "1200", "200", "100", "VND", "VM web-1", "Function hello"}},
		"billing invoice list": {[]string{"billing", "invoice", "list"}, []string{"PERIOD", "inv-1", "2026-09", "Overdue", "42000", "2026-12-08T00:00:00Z"}},
		"billing invoice get":  {[]string{"billing", "invoice", "get", "inv-1"}, []string{"inv-1", "2026-09", "Overdue", "42000", "Vm web-1", "40000"}},
		"wallet get":           {[]string{"wallet", "get"}, []string{"98000", "VND"}},
		"wallet statement":     {[]string{"wallet", "statement"}, []string{"BALANCE", "Debit", "-2000", "98000"}},
		"wallet topup list":    {[]string{"wallet", "topup", "list"}, []string{"top-1", "100000", "Confirmed", "OVC123"}},
		"vm cost":              {[]string{"vm", "cost", "web-1"}, []string{"2026-12", "1200", "VND", "2026-12-01T00:00:00Z Compute"}},
		"vm metrics":           {[]string{"vm", "metrics", "web-1", "--range", "24h"}, []string{"CPU %", "12.5", "512", "2048", "3072", "10240"}},
		"vm key-additions":     {[]string{"vm", "key-additions", "web-1"}, []string{"ka-1", "Failed", "2", "yes", "The VM agent did not answer."}},
		"os-image list":        {[]string{"os-image", "list"}, []string{"ubuntu/24.04", "Ubuntu 24.04", "3"}},
		"function runtime":     {[]string{"function", "runtime", "list"}, []string{"go1.24", "2027-02-01"}},
		"function size":        {[]string{"function", "size", "list"}, []string{"MEMORY MIB", "128", "100", "5"}},
	}
	for name, c := range cases {
		h := newHarness(t)
		h.login()

		err := h.run(c.args...)

		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, want := range c.want {
			mustContain(t, name+" stdout", h.stdout.String()+h.stderr.String(), want)
		}
	}
}

func TestReads_JsonOutput_IsTheApiObject(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("billing", "summary", "-o", "json")

	if err != nil {
		t.Fatalf("billing summary -o json: %v", err)
	}
	mustContain(t, "stdout", h.stdout.String(), `"perFunction"`)
}

func TestVmMetrics_SendsTheRange_LastHourByDefault(t *testing.T) {
	h := newHarness(t)
	h.login()

	errDefault := h.run("vm", "metrics", "web-1")
	queryDefault := h.api.queries["/v1/tenant/vms/"+web1Id+"/metrics"]
	errWeek := h.run("vm", "metrics", "web-1", "--range", "7d")

	if errDefault != nil || errWeek != nil {
		t.Fatalf("errs = %v, %v", errDefault, errWeek)
	}
	if queryDefault != "range=1h" || h.api.queries["/v1/tenant/vms/"+web1Id+"/metrics"] != "range=7d" {
		t.Fatalf("queries = %q then %v", queryDefault, h.api.queries)
	}
}

// Money moves only on the portal (titan-ops features/cli/design.md#money-is-read-only).
func TestMoney_NoCommandPaysOrTopsUp(t *testing.T) {
	for _, args := range [][]string{{"billing", "invoice", "pay", "inv-1"}, {"wallet", "topup", "create", "100000"}} {
		h := newHarness(t)
		h.login()

		err := h.run(args...)

		if err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Fatalf("%v: err = %v", args, err)
		}
		if len(h.api.writes) != 0 {
			t.Fatalf("%v: writes = %v", args, h.api.writes)
		}
	}
}
