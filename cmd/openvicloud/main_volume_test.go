package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const web1Id = "5b0e7f4c-0000-4000-8000-000000000001"

// volumeRead is one volume as GET /v1/tenant/volumes answers it; reason and attached are JSON (null or a string).
func volumeRead(id string, name string, status string, reason string, attached string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"status":%q,"clusterId":"local-mac","volumeOfferingId":"standard","sizeGb":20,`+
		`"currentAttachedVmId":%s,"requestFailureReason":%s}`, id, name, status, attached, reason)
}

func volumeList(volumes ...string) string { return "[" + strings.Join(volumes, ",") + "]" }

func snapshotRead(id string, name string, status string, reason string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"status":%q,"requestFailureReason":%s}`, id, name, status, reason)
}

func TestVolumeList_PrintsEachVolumeWithStatusSizeAndAttachment(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {volumeList(
		volumeRead(dataVolumeId, "data", "Available", "null", `"`+web1Id+`"`),
		volumeRead(createdVolumeId, "logs", "Creating", "null", "null"))}}

	err := h.run("volume", "list")

	if err != nil {
		t.Fatalf("volume list: %v", err)
	}
	out := h.stdout.String()
	for _, want := range []string{"NAME", "STATUS", "SIZE GB", "OFFERING", "ATTACHED TO", "data", dataVolumeId, "Available", "20", "standard", web1Id, "logs", "Creating"} {
		mustContain(t, "stdout", out, want)
	}
}

func TestVolumeList_JsonOutput_IsTheApiObjects(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("volume", "list", "-o", "json")

	if err != nil {
		t.Fatalf("volume list -o json: %v", err)
	}
	var volumes []map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &volumes); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, h.stdout.String())
	}
	if len(volumes) != 1 || volumes[0]["id"] != dataVolumeId || volumes[0]["volumeOfferingId"] != "standard" {
		t.Fatalf("volumes = %v", volumes)
	}
}

func TestVolumeOfferingList_PrintsIdNameAndPricePerGbPerHour(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("volume", "offering", "list")

	if err != nil {
		t.Fatalf("volume offering list: %v", err)
	}
	out := h.stdout.String()
	for _, want := range []string{"ID", "NAME", "PRICE PER GB PER HOUR", "standard", "Standard", "2"} {
		mustContain(t, "stdout", out, want)
	}
}

func TestVolumeCreate_SendsTheBody_WithAnIdempotencyKey_AndPrintsTheId(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("volume", "create", "logs", "--cluster", "local-mac", "--offering", "Standard", "--size", "50")

	if err != nil {
		t.Fatalf("volume create: %v", err)
	}
	if len(h.api.writes) != 1 {
		t.Fatalf("writes = %v", h.api.writes)
	}
	write := h.api.writes[0]
	if write.Path != "/v1/tenant/volumes" || write.IdempotencyKey == "" {
		t.Fatalf("write = %+v", write)
	}
	if write.Body["name"] != "logs" || write.Body["clusterId"] != "local-mac" || write.Body["volumeOfferingId"] != "standard" || write.Body["sizeGb"] != float64(50) {
		t.Fatalf("body = %v", write.Body)
	}
	mustContain(t, "stdout", h.stdout.String(), createdVolumeId)
}

func TestVolumeCreate_NoSize_FailsBeforeAnyRequest(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("volume", "create", "logs", "--cluster", "local-mac", "--offering", "standard")

	if err == nil || !strings.Contains(err.Error(), `"size" not set`) {
		t.Fatalf("err = %v", err)
	}
	if len(h.api.writes) != 0 {
		t.Fatalf("writes = %v", h.api.writes)
	}
}

func TestVolumeCreate_UnknownOffering_FailsBeforeAnyWrite(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("volume", "create", "logs", "--cluster", "local-mac", "--offering", "gold", "--size", "20")

	if err == nil || !strings.Contains(err.Error(), `no volume offering named "gold"`) || !strings.Contains(err.Error(), "openvicloud volume offering list") {
		t.Fatalf("err = %v", err)
	}
	if len(h.api.writes) != 0 {
		t.Fatalf("writes = %v, want none", h.api.writes)
	}
}

func TestVolumeCreate_AnswerLost_SendsAgainWithTheSameKey(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.lostAnswers = map[string][]int{"/v1/tenant/volumes": {502}}

	err := h.run("volume", "create", "logs", "--cluster", "local-mac", "--offering", "standard", "--size", "20")

	if err != nil {
		t.Fatalf("volume create: %v", err)
	}
	if len(h.api.writes) != 2 || h.api.writes[0].IdempotencyKey != h.api.writes[1].IdempotencyKey {
		t.Fatalf("writes = %+v, want two sends with one key", h.api.writes)
	}
}

func TestVolumeCreate_Wait_UntilAvailable(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(createdVolumeId, "logs", "Creating", "null", "null")),
		volumeList(volumeRead(createdVolumeId, "logs", "Available", "null", "null"))}}

	err := h.run("volume", "create", "logs", "--cluster", "local-mac", "--offering", "standard", "--size", "20", "--wait")

	if err != nil {
		t.Fatalf("volume create --wait: %v", err)
	}
	mustContain(t, "stdout", h.stdout.String(), "Available")
}

// A create that gives up after Incus made the volume rests Available with the reason: the reason is the failure.
func TestVolumeCreate_Wait_GaveUp_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(createdVolumeId, "logs", "Available", `"The storage pool is full."`, "null"))}}

	err := h.run("volume", "create", "logs", "--cluster", "local-mac", "--offering", "standard", "--size", "20", "--wait")

	if err == nil || !strings.Contains(err.Error(), "The storage pool is full.") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeCreate_Wait_SettledOtherThanAvailable_FailsWithTheStatus(t *testing.T) {
	for _, status := range []string{"Failed", "NotFound"} {
		h := newHarness(t)
		h.login()
		h.api.listReads = map[string][]string{"/v1/tenant/volumes": {volumeList(volumeRead(createdVolumeId, "logs", status, "null", "null"))}}

		err := h.run("volume", "create", "logs", "--cluster", "local-mac", "--offering", "standard", "--size", "20", "--wait")

		if err == nil || !strings.Contains(err.Error(), status) {
			t.Fatalf("%s: err = %v", status, err)
		}
	}
}

func TestVolumeCreate_Wait_NoLongerListed_Fails(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {"[]"}}

	err := h.run("volume", "create", "logs", "--cluster", "local-mac", "--offering", "standard", "--size", "20", "--wait")

	if err == nil || !strings.Contains(err.Error(), "no longer listed") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeCreate_Wait_Timeout_SaysWhereItStands(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {volumeList(volumeRead(createdVolumeId, "logs", "Creating", "null", "null"))}}

	err := h.run("volume", "create", "logs", "--cluster", "local-mac", "--offering", "standard", "--size", "20", "--wait", "--timeout", "1m")

	if err == nil || !strings.Contains(err.Error(), "still Creating after 1m0s") || !strings.Contains(err.Error(), "openvicloud volume list") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeAttach_ByNames_SendsTheVmId(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("volume", "attach", "data", "web-1")

	if err != nil {
		t.Fatalf("volume attach: %v", err)
	}
	write := h.api.writes[0]
	if write.Path != "/v1/tenant/volumes/"+dataVolumeId+"/attach" || write.Body["vmId"] != web1Id {
		t.Fatalf("write = %+v", write)
	}
}

func TestVolumeAttach_UnknownVmOrVolume_FailsBeforeAnyWrite(t *testing.T) {
	h := newHarness(t)
	h.login()

	errVm := h.run("volume", "attach", "data", "nope")
	errVolume := h.run("volume", "attach", "nope", "web-1")

	if errVm == nil || !strings.Contains(errVm.Error(), `no VM named "nope"`) || !strings.Contains(errVm.Error(), "openvicloud vm list") {
		t.Fatalf("unknown VM: err = %v", errVm)
	}
	if errVolume == nil || !strings.Contains(errVolume.Error(), `no volume named "nope"`) || !strings.Contains(errVolume.Error(), "openvicloud volume list") {
		t.Fatalf("unknown volume: err = %v", errVolume)
	}
	if len(h.api.writes) != 0 {
		t.Fatalf("writes = %v, want none", h.api.writes)
	}
}

// While Attaching, the reason of an earlier failure may still show: it does not end the wait.
func TestVolumeAttach_Wait_UntilAttachedToTheVm_AnOldReasonWhileAttachingIsWaitedOut(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null")),
		volumeList(volumeRead(dataVolumeId, "data", "Attaching", `"An earlier detach failed."`, "null")),
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", `"`+web1Id+`"`))}}

	err := h.run("volume", "attach", "data", "web-1", "--wait")

	if err != nil {
		t.Fatalf("volume attach --wait: %v", err)
	}
	mustContain(t, "stderr", h.stderr.String(), "Volume data attached to web-1.")
}

func TestVolumeAttach_Wait_GaveUp_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null")),
		volumeList(volumeRead(dataVolumeId, "data", "Available", `"The VM refused the disk."`, "null"))}}

	err := h.run("volume", "attach", "data", "web-1", "--wait")

	if err == nil || !strings.Contains(err.Error(), "The VM refused the disk.") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeAttach_Wait_SettledNotAttachedToTheVm_Fails(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null")),
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null"))}}

	err := h.run("volume", "attach", "data", "web-1", "--wait")

	if err == nil || !strings.Contains(err.Error(), "not attached to web-1") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeDetach_Wait_UntilNotAttached(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", `"`+web1Id+`"`)),
		volumeList(volumeRead(dataVolumeId, "data", "Detaching", "null", `"`+web1Id+`"`)),
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null"))}}

	err := h.run("volume", "detach", "data", "--wait")

	if err != nil {
		t.Fatalf("volume detach --wait: %v", err)
	}
	if h.api.writes[0].Path != "/v1/tenant/volumes/"+dataVolumeId+"/detach" {
		t.Fatalf("writes = %+v", h.api.writes)
	}
	mustContain(t, "stderr", h.stderr.String(), "Volume data detached.")
}

// A detach that gives up leaves the volume attached, with the reason.
func TestVolumeDetach_Wait_GaveUp_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", `"`+web1Id+`"`)),
		volumeList(volumeRead(dataVolumeId, "data", "Available", `"The disk is busy."`, `"`+web1Id+`"`))}}

	err := h.run("volume", "detach", "data", "--wait")

	if err == nil || !strings.Contains(err.Error(), "The disk is busy.") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeDelete_AsksFirst_NoMeansNothingIsSent(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.deps.Stdin = strings.NewReader("n\n")

	err := h.run("volume", "delete", "data")

	if err == nil || !strings.Contains(err.Error(), "not deleted") {
		t.Fatalf("err = %v", err)
	}
	mustContain(t, "stderr", h.stderr.String(), "Delete volume data")
	if len(h.api.writes) != 0 {
		t.Fatalf("writes = %v, want none", h.api.writes)
	}
}

func TestVolumeDelete_Yes_Wait_UntilNoLongerListed(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null")),
		volumeList(volumeRead(dataVolumeId, "data", "Deleting", "null", "null")),
		"[]"}}

	err := h.run("volume", "delete", "data", "--yes", "--wait")

	if err != nil {
		t.Fatalf("volume delete --wait: %v", err)
	}
	if h.api.writes[0].Method != "DELETE" || h.api.writes[0].Path != "/v1/tenant/volumes/"+dataVolumeId {
		t.Fatalf("writes = %+v", h.api.writes)
	}
	mustContain(t, "stderr", h.stderr.String(), "Volume data deleted.")
}

func TestVolumeDelete_Wait_GaveUp_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null")),
		volumeList(volumeRead(dataVolumeId, "data", "NotFound", `"Incus did not answer."`, "null"))}}

	err := h.run("volume", "delete", "data", "--yes", "--wait")

	if err == nil || !strings.Contains(err.Error(), "Incus did not answer.") {
		t.Fatalf("err = %v", err)
	}
}

const dataSnapshotsPath = "/v1/tenant/volumes/" + dataVolumeId + "/snapshots"

func TestVolumeSnapshotList_PrintsEachSnapshot(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{dataSnapshotsPath: {"[" + snapshotRead("s1", "before-upgrade", "Available", "null") + "]"}}

	err := h.run("volume", "snapshot", "list", "data")

	if err != nil {
		t.Fatalf("volume snapshot list: %v", err)
	}
	for _, want := range []string{"NAME", "ID", "STATUS", "before-upgrade", "s1", "Available"} {
		mustContain(t, "stdout", h.stdout.String(), want)
	}
}

func TestVolumeSnapshotCreate_Wait_UntilAvailable(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{dataSnapshotsPath: {
		"[" + snapshotRead(createdSnapshotId, "nightly", "Creating", "null") + "]",
		"[" + snapshotRead(createdSnapshotId, "nightly", "Available", "null") + "]"}}

	err := h.run("volume", "snapshot", "create", "data", "nightly", "--wait")

	if err != nil {
		t.Fatalf("volume snapshot create --wait: %v", err)
	}
	write := h.api.writes[0]
	if write.Path != dataSnapshotsPath || write.Body["name"] != "nightly" || write.IdempotencyKey == "" {
		t.Fatalf("write = %+v", write)
	}
	mustContain(t, "stdout", h.stdout.String(), "Available")
}

func TestVolumeSnapshotCreate_Wait_GaveUp_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{dataSnapshotsPath: {"[" + snapshotRead(createdSnapshotId, "nightly", "Failed", `"Incus refused the snapshot."`) + "]"}}

	err := h.run("volume", "snapshot", "create", "data", "nightly", "--wait")

	if err == nil || !strings.Contains(err.Error(), "Incus refused the snapshot.") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeSnapshotDelete_ByName_Yes_Wait_UntilNoLongerListed(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{dataSnapshotsPath: {
		"[" + snapshotRead("s1", "nightly", "Available", "null") + "]",
		"[" + snapshotRead("s1", "nightly", "Deleting", "null") + "]",
		"[]"}}

	err := h.run("volume", "snapshot", "delete", "data", "nightly", "--yes", "--wait")

	if err != nil {
		t.Fatalf("volume snapshot delete --wait: %v", err)
	}
	if h.api.writes[0].Method != "DELETE" || h.api.writes[0].Path != dataSnapshotsPath+"/s1" {
		t.Fatalf("writes = %+v", h.api.writes)
	}
	mustContain(t, "stderr", h.stderr.String(), "Snapshot nightly deleted.")
}

func TestVolumeSnapshotDelete_AsksFirst_NoMeansNothingIsSent(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.deps.Stdin = strings.NewReader("n\n")
	h.api.listReads = map[string][]string{dataSnapshotsPath: {"[" + snapshotRead("s1", "nightly", "Available", "null") + "]"}}

	err := h.run("volume", "snapshot", "delete", "data", "nightly")

	if err == nil || !strings.Contains(err.Error(), "not deleted") || len(h.api.writes) != 0 {
		t.Fatalf("err = %v, writes = %v", err, h.api.writes)
	}
}

func TestVolumeSnapshot_UnknownSnapshot_FailsBeforeAnyWrite(t *testing.T) {
	h := newHarness(t)
	h.login()

	err := h.run("volume", "snapshot", "delete", "data", "nope", "--yes")

	if err == nil || !strings.Contains(err.Error(), `no snapshot named "nope" on volume data`) || !strings.Contains(err.Error(), "openvicloud volume snapshot list data") {
		t.Fatalf("err = %v", err)
	}
	if len(h.api.writes) != 0 {
		t.Fatalf("writes = %v, want none", h.api.writes)
	}
}

func TestVolumeSnapshotRestore_MakesANewVolume_WaitsUntilItIsAvailable(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{
		dataSnapshotsPath: {"[" + snapshotRead("s1", "nightly", "Available", "null") + "]"},
		"/v1/tenant/volumes": {
			volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null")),
			volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null"), volumeRead(restoredVolumeId, "data-copy", "Creating", "null", "null")),
			volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null"), volumeRead(restoredVolumeId, "data-copy", "Available", "null", "null"))}}

	err := h.run("volume", "snapshot", "restore", "data", "nightly", "data-copy", "--wait")

	if err != nil {
		t.Fatalf("volume snapshot restore --wait: %v", err)
	}
	write := h.api.writes[0]
	if write.Path != dataSnapshotsPath+"/s1/restore" || write.Body["name"] != "data-copy" || write.IdempotencyKey == "" {
		t.Fatalf("write = %+v", write)
	}
	mustContain(t, "stdout", h.stdout.String(), restoredVolumeId)
	mustContain(t, "stdout", h.stdout.String(), "Available")
}

const web1SnapshotsPath = "/v1/tenant/vms/" + web1Id + "/snapshots"

func TestVmSnapshotList_PrintsEachSnapshot(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{web1SnapshotsPath: {"[" + snapshotRead("v1", "clean-install", "Available", "null") + "]"}}

	err := h.run("vm", "snapshot", "list", "web-1")

	if err != nil {
		t.Fatalf("vm snapshot list: %v", err)
	}
	for _, want := range []string{"NAME", "ID", "STATUS", "clean-install", "v1", "Available"} {
		mustContain(t, "stdout", h.stdout.String(), want)
	}
}

func TestVmSnapshotCreate_Wait_UntilAvailable(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{web1SnapshotsPath: {
		"[" + snapshotRead(createdSnapshotId, "pre-deploy", "Creating", "null") + "]",
		"[" + snapshotRead(createdSnapshotId, "pre-deploy", "Available", "null") + "]"}}

	err := h.run("vm", "snapshot", "create", "web-1", "pre-deploy", "--wait")

	if err != nil {
		t.Fatalf("vm snapshot create --wait: %v", err)
	}
	write := h.api.writes[0]
	if write.Path != web1SnapshotsPath || write.Body["name"] != "pre-deploy" || write.IdempotencyKey == "" {
		t.Fatalf("write = %+v", write)
	}
}

func TestVmSnapshotRevert_AsksFirst_ThenWaitsUntilAvailable(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.deps.Stdin = strings.NewReader("y\n")
	h.api.listReads = map[string][]string{web1SnapshotsPath: {
		"[" + snapshotRead("v1", "clean-install", "Available", "null") + "]",
		"[" + snapshotRead("v1", "clean-install", "Reverting", `"An earlier revert failed."`) + "]",
		"[" + snapshotRead("v1", "clean-install", "Available", "null") + "]"}}

	err := h.run("vm", "snapshot", "revert", "web-1", "clean-install", "--wait")

	if err != nil {
		t.Fatalf("vm snapshot revert --wait: %v", err)
	}
	mustContain(t, "stderr", h.stderr.String(), "Revert VM web-1 to snapshot clean-install")
	if h.api.writes[0].Path != web1SnapshotsPath+"/v1/revert" {
		t.Fatalf("writes = %+v", h.api.writes)
	}
	mustContain(t, "stderr", h.stderr.String(), "VM web-1 reverted to snapshot clean-install.")
}

func TestVmSnapshotRevert_No_NothingIsSent(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.deps.Stdin = strings.NewReader("n\n")
	h.api.listReads = map[string][]string{web1SnapshotsPath: {"[" + snapshotRead("v1", "clean-install", "Available", "null") + "]"}}

	err := h.run("vm", "snapshot", "revert", "web-1", "clean-install")

	if err == nil || !strings.Contains(err.Error(), "not reverted") || len(h.api.writes) != 0 {
		t.Fatalf("err = %v, writes = %v", err, h.api.writes)
	}
}

func TestVmSnapshotRevert_Wait_GaveUp_FailsWithTheReason(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{web1SnapshotsPath: {
		"[" + snapshotRead("v1", "clean-install", "Available", "null") + "]",
		"[" + snapshotRead("v1", "clean-install", "Available", `"The VM must be stopped."`) + "]"}}

	err := h.run("vm", "snapshot", "revert", "web-1", "clean-install", "--yes", "--wait")

	if err == nil || !strings.Contains(err.Error(), "The VM must be stopped.") {
		t.Fatalf("err = %v", err)
	}
}

func TestVmSnapshotDelete_Yes_Wait_UntilNoLongerListed(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{web1SnapshotsPath: {
		"[" + snapshotRead("v1", "clean-install", "Available", "null") + "]",
		"[]"}}

	err := h.run("vm", "snapshot", "delete", "web-1", "clean-install", "--yes", "--wait")

	if err != nil {
		t.Fatalf("vm snapshot delete --wait: %v", err)
	}
	if h.api.writes[0].Method != "DELETE" || h.api.writes[0].Path != web1SnapshotsPath+"/v1" {
		t.Fatalf("writes = %+v", h.api.writes)
	}
}

func TestVolumeAttach_Wait_SettledAttachedToAnotherVm_Fails(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", "null")),
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", `"5b0e7f4c-0000-4000-8000-000000000002"`))}}

	err := h.run("volume", "attach", "data", "web-1", "--wait")

	if err == nil || !strings.Contains(err.Error(), "not attached to web-1") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeDetach_Wait_SettledStillAttached_Fails(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{"/v1/tenant/volumes": {
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", `"`+web1Id+`"`)),
		volumeList(volumeRead(dataVolumeId, "data", "Available", "null", `"`+web1Id+`"`))}}

	err := h.run("volume", "detach", "data", "--wait")

	if err == nil || !strings.Contains(err.Error(), "still attached") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeSnapshotCreate_Wait_SettledOtherThanAvailable_FailsWithTheStatus(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.api.listReads = map[string][]string{dataSnapshotsPath: {"[" + snapshotRead(createdSnapshotId, "nightly", "NotFound", "null") + "]"}}

	err := h.run("volume", "snapshot", "create", "data", "nightly", "--wait")

	if err == nil || !strings.Contains(err.Error(), "NotFound, not Available") {
		t.Fatalf("err = %v", err)
	}
}
