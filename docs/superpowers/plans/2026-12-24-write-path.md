# Write Path Implementation Plan (stages 1 to 3)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** infinid can change one zone's heat or cool setpoint over the bus, prove it landed, and refuse everything else.

**Architecture:** A new package, `samctl`, is the only code that can build a write frame. Commands arrive over MQTT, are checked, wait for a quiet moment on the bus, and are followed until the wall control broadcasts the new value or two minutes pass. Writes ship turned off, then run dry, then go live with the operator at the wall.

**Tech Stack:** Go 1.25, eclipse/paho MQTT, Home Assistant add-on packaging. No new dependencies.

**Spec:** `docs/superpowers/specs/2026-08-28-v2-write-path-design.md`, including its 2026-12-24 amendments (this branch).

## Status

Written and approved for building 2026-12-24. Tasks 1 to 4 are built. Tasks 5 and 6 each need the operator's go-ahead.

A fresh review then found problems, and the fixes changed `samctl/`, `mqtt/`, `cmd/infinid/` and `run.sh`. **Where the code below differs from the source files, the source files are right.** The tests for those fixes are in `samctl/review_test.go` and `cmd/infinid/review_test.go`.

## Evidence and open questions

| | |
|---|---|
| **Known** | The write format. infinitive's multi-zone fork (used on systems of up to 6 zones) and infinitESP both name the zone by zero-based index and mark the changed fields. |
| **Known** | There is room on the bus: about 50 quiet gaps of 100 ms or more each minute. A write takes 42 ms. |
| **Known** | How to read the fault table. The saved 2026-08-28 reply decodes from the front, and three of its dates match independent records. |
| **Not known** | **Whether the wall control will act on our writes at all.** infinitESP's README says a control ignores a new accessory until the installer setup is run again. In our captures the control only ever answered address 0x92 and never started a conversation with it, and every clean reply about zones was zeros. Both fit "not registered". Neither proves it. |
| **Not known** | Whether a changed setpoint stays. No schedule is running (operator, 2026-12-24), so nothing should override it. |

Task 6 answers both unknowns with up to three small changes. If the control ignores all three, work stops there and the operator decides (see "If the wall control ignores the write").

## Global Constraints

- Write register 3B03 only: heat setpoint, cool setpoint, and turning a hold on. No mode, no fan, and no clearing a hold.
- The hold is for the first live test. The room controller doesn't send it: the operator sets the hold at the wall when a zone goes live.
- Heat 55-76 °F, cool 66-90 °F, cool at least 2 above heat. Outside that: refused with a reason, never adjusted.
- Off by default. Writing needs both `-sam` and `-write armed`.
- Nothing is sent unless the bus has been quiet for 50 ms, and at least 2 s after our last transmission.
- One command in flight. At most 3 sends per command, 30 s between commands to one zone.
- A command the bus doesn't confirm within 2 minutes has failed, and says so.
- REST stays read-only forever. The `sam` package is not touched.
- **No live write, and no add-on change on the running system, without the operator's go-ahead for that step.**
- This repo is public: no addresses, credentials or serial numbers in docs or tests.

## Review Focus

- **An old command replayed by the broker after a restart.** It must be refused. Pinned in Task 3 (`retained`).
- **A write that is accepted and ignored.** It must end as failed, not as success. Pinned in Task 2 (`TestAcceptedButIgnoredFails`).
- **A setpoint already at the commanded value before the send.** An old broadcast must not count as confirmation. Pinned in Task 2 (`TestOldBroadcastDoesNotConfirm`).
- **A control that reads the zone byte differently.** The write must not disturb another zone. Every other slot carries that zone's last broadcast value. Bedrooms never broadcasts one, so its slot carries the commanded zone's values; pinned in Task 2 (`TestEncodeZone3Heat`).
- **The serial adapter unplugged mid-command.** The daemon must reopen the bus and not resend on its own. The controller is rebuilt empty on reopen (Task 4); a failed write is pinned in Task 2 (`TestSerialErrorFails`).

## Files

| File | Job |
|---|---|
| `protocol/sam.go` | Fault table decoding (fixed) |
| `samctl/encode.go` | Every rule about what may be written; builds the frame |
| `samctl/controller.go` | Waits, sends, retries, confirms |
| `mqtt/command.go` | Turns a message into a command, or refuses it |
| `mqtt/client.go` | Subscribing, and resubscribing after a reconnect |
| `cmd/infinid/writes.go` | Connects those to the bus loop, records what we send |
| `deploy/haos-addon/*` | The `writes` option |

Run every command from the repo root. Go is at `~/.go-toolchain/go/bin` on the build PC.

---

### Task 1: Read the fault table correctly

The fault table is how we notice the control objecting to a write, so it comes first.

**Files:** Modify `protocol/sam.go`, `protocol/sam_test.go`, `cmd/infinid/main.go` (one call). Test: `protocol/faults_test.go`.

**Interfaces:** Produces `DecodeFaults(f bus.Frame, now time.Time, loc *time.Location) ([]Fault, bool)`.

- [ ] **Step 1: Write the failing test.** Create `protocol/faults_test.go`:

```go
package protocol

import (
	"encoding/hex"
	"testing"
	"time"
)

var noon = time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)

// The one real 4202 reply (2026-08-28 14:58 EDT), register bytes removed.
const reply0828 = "20520f1f024e82" + "92520f1f024e03" + "01520f1f024e83" + "20521703024c81" +
	"03520f1f024e84" + "92521107024c01" + "01521107024c81" + "20521107024c81" +
	"a1200f35024182" + "ac200910023081" + "024f"

func TestFaultsFromTheRealReply(t *testing.T) {
	edt := time.FixedZone("EDT", -4*3600)
	p, err := hex.DecodeString(reply0828)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 8, 28, 14, 58, 36, 0, edt)
	faults, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), at, edt)
	if !ok || len(faults) != 10 {
		t.Fatalf("ok=%v, %d faults, want 10", ok, len(faults))
	}
	for i, want := range map[int]struct {
		code, count int
		src         byte
		when        string
	}{
		1: {146, 3, 0x52, "2026-08-27 15:31"}, // incident record: 08-27
		5: {146, 1, 0x52, "2026-08-25 17:07"}, // incident record: 08-25
		9: {172, 1, 0x20, "2026-07-28 09:16"}, // panel page, photographed 08-13
	} {
		f := faults[i]
		if f.Code != want.code || f.Count != want.count || f.Source != want.src ||
			f.Time.Format("2006-01-02 15:04") != want.when {
			t.Errorf("entry %d = %+v, want %+v", i, f, want)
		}
	}
	// Read the next day: the counter has moved on by one, the dates must not.
	p[71]++
	next, _ := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), at.AddDate(0, 0, 1), edt)
	if !next[9].Time.Equal(faults[9].Time) {
		t.Errorf("date moved overnight: %v then %v", faults[9].Time, next[9].Time)
	}
	// Around midnight the two clocks can be on different days.
	if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p),
		time.Date(2026, 8, 28, 23, 57, 0, 0, edt), edt); ok {
		t.Error("a reply at 23:57 must not be dated")
	}
}
```

Then make the existing tests pass the arrival time, and drop the case that invented a two-byte header:

```diff
diff --git a/protocol/sam_test.go b/protocol/sam_test.go
--- a/protocol/sam_test.go
+++ b/protocol/sam_test.go
@@ -139,7 +139,7 @@ func TestFaultHistory4202(t *testing.T) {
 	copy(p[0:7], []byte{171, 0x20, 9, 16, 0x13, 0x5c, 0x81})
 	// Entry 1: code 12, source 0x40, 14:30, same day, ACTIVE (bit7=0), count 3.
 	copy(p[7:14], []byte{12, 0x40, 14, 30, 0x13, 0x5c, 0x03})
-	faults, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), loc)
+	faults, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), noon, loc)
 	if !ok || len(faults) != 2 {
 		t.Fatalf("faults = %+v ok=%v, want 2 entries", faults, ok)
 	}
@@ -157,7 +157,7 @@ func TestFaultHistory4202(t *testing.T) {
 		t.Errorf("entry 1 = %+v", faults[1])
 	}
 	// nil loc defaults to time.Local.
-	local, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), nil)
+	local, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), noon, nil)
 	if !ok || len(local) == 0 || local[0].Time.Location() != time.Local {
 		t.Errorf("nil loc did not default to time.Local: %+v", local)
 	}
@@ -175,7 +175,7 @@ func TestFaultHistory4202(t *testing.T) {
 func TestFaultHistory4202EmptyTable(t *testing.T) {
 	loc := time.UTC
 	p := make([]byte, 70) // same 70-byte entry-table shape, every slot zero
-	faults, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), loc)
+	faults, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), noon, loc)
 	if !ok {
 		t.Fatal("valid-shape all-empty fault table must return ok=true")
 	}
@@ -186,10 +186,10 @@ func TestFaultHistory4202EmptyTable(t *testing.T) {
 	// Companion: guard failures must still return false even though the
 	// empty-but-valid case above now returns true — the fix only changes
 	// what happens after the guards pass.
-	if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x03}, p), loc); ok {
+	if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x03}, p), noon, loc); ok {
 		t.Error("wrong-register frame must return ok=false")
 	}
-	if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, make([]byte, 69)), loc); ok {
+	if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, make([]byte, 69)), noon, loc); ok {
 		t.Error("below-minimum-length frame must return ok=false")
 	}
 }
@@ -223,26 +223,15 @@ func TestSAMMalformedInput(t *testing.T) {
 			t.Errorf("readings = %d, want 0", len(rs))
 		}
 	})
-	t.Run("4202 with 72-byte payload (2-byte header + 70 tail-anchored entries)", func(t *testing.T) {
-		p := make([]byte, 72)
-		copy(p[2:9], []byte{171, 0x20, 9, 16, 0x13, 0x5c, 0x81})
-		faults, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), time.UTC)
-		if !ok || len(faults) != 1 {
-			t.Fatalf("faults = %+v ok=%v, want 1 entry", faults, ok)
-		}
-		if faults[0].Code != 171 {
-			t.Errorf("entry 0 code = %v, want 171", faults[0].Code)
-		}
-	})
 	t.Run("4202 with 69-byte payload (below the 70-byte minimum)", func(t *testing.T) {
-		if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, make([]byte, 69)), time.UTC); ok {
+		if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, make([]byte, 69)), noon, time.UTC); ok {
 			t.Error("69-byte payload must return ok=false")
 		}
 	})
 	t.Run("4202 wrong-register frame", func(t *testing.T) {
 		p := make([]byte, 70)
 		copy(p[0:7], []byte{171, 0x20, 9, 16, 0x13, 0x5c, 0x81})
-		if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x03}, p), time.UTC); ok {
+		if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x03}, p), noon, time.UTC); ok {
 			t.Error("wrong-register frame must return ok=false")
 		}
 	})
@@ -255,7 +244,7 @@ func TestSAMMalformedInput(t *testing.T) {
 		copy(p[0:7], []byte{171, 0x20, 9, 16, 0x13, 0x5c, 0x81})
 		f := bus.Frame{Src: bus.DevHeatPump, Dst: bus.DevSAM, Op: bus.OpAck06,
 			Data: append([]byte{0x00, 0x42, 0x02}, p...)}
-		if _, ok := DecodeFaults(f, time.UTC); ok {
+		if _, ok := DecodeFaults(f, noon, time.UTC); ok {
 			t.Error("non-wall-control src must return ok=false")
 		}
 	})
```

- [ ] **Step 2: Run it.** `go test ./protocol` · Expected: FAIL to build, "too many arguments in call to DecodeFaults".
- [ ] **Step 3: Implement.**

```diff
diff --git a/protocol/sam.go b/protocol/sam.go
--- a/protocol/sam.go
+++ b/protocol/sam.go
@@ -134,24 +134,22 @@ type Fault struct {
 	Count  int
 }
 
-// faultEpochUTC — 4202 day counts are days since 2013-01-01 (nonstandard,
-// verified against cloud equipment_events by prior art: two sources,
-// infinitesp + infinitude). Day math is done in UTC and only converted to
-// the caller's zone for the final wall-clock assembly, so a day boundary
-// never shifts under a zone with a midnight DST transition (e.g.
-// America/Santiago) the way it would if AddDate ran in local time.
-var faultEpochUTC = time.Date(2013, 1, 1, 0, 0, 0, 0, time.UTC)
+// legacyFaultEpoch anchors 70-byte replies, which carry no day counter of
+// their own (prior art: infinitesp + infinitude). Not verified here.
+var legacyFaultEpoch = time.Date(2013, 1, 1, 0, 0, 0, 0, time.UTC)
 
-// DecodeFaults parses a 4202 fault-history reply: 10 entries × 7 bytes,
-// newest first; 70 or 72 byte payloads observed (entries at the tail — see
-// below). ok=false when f fails the op/register/length shape guards — a
-// frame that passes them is a valid fault-table reply even when every slot
-// is empty (e.g. right after a panel fault reset), so ok=true there too;
-// callers distinguish "no faults" from "not decodable" via ok, not len(out).
+// DecodeFaults parses a 4202 fault-history reply: 10 entries of 7 bytes,
+// newest first, then (72-byte replies) the control's own day counter for
+// today. An entry's date is today minus the difference, so the counter's
+// starting point doesn't matter. Verified against the 2026-08-28 reply: it
+// dates code 172 to 2026-07-28 09:16, as the panel page showed, and code 146
+// to 08-25 and 08-27, as the incident record has it.
 //
-// loc controls the zone the entry timestamps are assembled in; a nil loc
-// defaults to time.Local.
-func DecodeFaults(f bus.Frame, loc *time.Location) ([]Fault, bool) {
+// now is when the reply arrived; loc is the zone the control's clock is in
+// (nil = time.Local). ok=false means "not decodable": wrong shape, or a
+// 72-byte reply within 5 minutes of midnight, when the control's day and ours
+// may differ. ok=true with no faults is a real, empty table.
+func DecodeFaults(f bus.Frame, now time.Time, loc *time.Location) ([]Fault, bool) {
 	if loc == nil {
 		loc = time.Local
 	}
@@ -162,13 +160,17 @@ func DecodeFaults(f bus.Frame, loc *time.Location) ([]Fault, bool) {
 		return nil, false
 	}
 	p := f.Data[3:]
-	// Tail-anchor assumption: on the one payload length seen (72 bytes) the
-	// two leading bytes precede the entry table; prior art, no local
-	// capture behind it. Confirm at the Task 16 live gate before trusting
-	// this on a real 72-byte reply.
-	p = p[len(p)-70:]
+	epoch := legacyFaultEpoch
+	if len(p) >= 72 {
+		local := now.In(loc)
+		if m := local.Hour()*60 + local.Minute(); m < 5 || m >= 24*60-5 {
+			return nil, false
+		}
+		epoch = time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC).
+			AddDate(0, 0, -int(u16(p, 70)))
+	}
 	var out []Fault
-	for i := 0; i+7 <= len(p); i += 7 {
+	for i := 0; i < 70; i += 7 {
 		e := p[i : i+7]
 		days := int(u16(e, 4))
 		if e[0] == 0 && e[1] == 0 && days == 0 {
@@ -178,7 +180,7 @@ func DecodeFaults(f bus.Frame, loc *time.Location) ([]Fault, bool) {
 		if hour > 23 || min > 59 {
 			continue // half-corrupt slot: time.Date would silently normalize this
 		}
-		day := faultEpochUTC.AddDate(0, 0, days)
+		day := epoch.AddDate(0, 0, days)
 		out = append(out, Fault{
 			Code:   int(e[0]),
 			Source: e[1],
```

In `cmd/infinid/main.go`, change `protocol.DecodeFaults(f, time.Local)` to `protocol.DecodeFaults(f, now, time.Local)`.

- [ ] **Step 4: Run it.** `go test ./...` · Expected: every package `ok`.
- [ ] **Step 5: Commit.** `git commit -am "fix(protocol): read the fault table from the front and date it by the control's own counter"` (after `git add protocol/faults_test.go`).

---

### Task 2: The write package

**Files:** Create `samctl/encode.go`, `samctl/controller.go`. Tests: `samctl/encode_test.go`, `samctl/controller_test.go`.

**Interfaces:**
- Produces `Command{Zone, Heat, Cool int; Hold bool}` (0 = leave alone), `Encode(Command, state.Snapshot) (bus.Frame, error)`.
- Produces `New(w io.Writer, armed bool, report func(Result)) *Controller` with `Submit(Command, now)`, `Tick(now, lastByte, snapshot func() state.Snapshot)`, `NoteFrame(bus.Frame, now)`, `Busy() bool`.
- Produces `Result` and phases `DryRun, Sent, Acknowledged, Confirmed, Failed, Refused`.

- [ ] **Step 1: Write the failing encoder tests.** Create `samctl/encode_test.go`:

```go
package samctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/utkjmitch/infinid/bus"
	"github.com/utkjmitch/infinid/state"
)

var t0 = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func fld(v float64) state.Field { return state.Field{Value: v, TS: t0} }

// house: zone 1 shows only its damper, zones 2 and 3 show their setpoints.
func house() state.Snapshot {
	return state.Snapshot{Zones: map[int]map[string]state.Field{
		1: {"damper_position": fld(15)},
		2: {"heat_setpoint": fld(67), "cool_setpoint": fld(78)},
		3: {"heat_setpoint": fld(70), "cool_setpoint": fld(77)},
	}}
}

func TestEncodeZone3Heat(t *testing.T) {
	f, err := Encode(Command{Zone: 3, Heat: 69}, house())
	if err != nil {
		t.Fatal(err)
	}
	if f.Dst != bus.DevWallControl || f.Src != bus.DevSAM || f.Op != bus.OpWrite {
		t.Fatalf("address/op = %04x %04x %02x", f.Dst, f.Src, f.Op)
	}
	if len(f.Data) != 153 || string(f.Data[:3]) != "\x00\x3b\x03" {
		t.Fatalf("register/length = %x %d", f.Data[:3], len(f.Data))
	}
	p := f.Data[3:]
	if p[0] != 2 || p[1] != 0 || p[2] != 0x04 {
		t.Errorf("header = %x, want zone index 2, units 0, heat flag only", p[:3])
	}
	if want := []byte{69, 67, 69, 69, 69, 69, 69, 69}; string(p[12:20]) != string(want) {
		t.Errorf("heat slots = %v, want %v", p[12:20], want)
	}
	if want := []byte{77, 78, 77, 77, 77, 77, 77, 77}; string(p[20:28]) != string(want) {
		t.Errorf("cool slots = %v, want %v", p[20:28], want)
	}
	for i, b := range p {
		if (i > 2 && i < 12 || i >= 28) && b != 0 {
			t.Errorf("byte %d = %d, want 0 (field not ours to set)", i, b)
		}
	}
	var back bus.Frame
	if !back.Decode(f.Encode()) {
		t.Error("frame does not survive its own checksum")
	}
}

func TestEncodeRefusals(t *testing.T) {
	stale := house()
	stale.Zones[3]["heat_setpoint"] = state.Field{Value: 70, TS: t0, Stale: true}
	quiet := house()
	quiet.Zones[1] = map[string]state.Field{}
	cases := []struct {
		name string
		cmd  Command
		snap state.Snapshot
		want string
	}{
		{"zone 0", Command{Zone: 0, Heat: 70}, house(), "does not exist"},
		{"zone 9", Command{Zone: 9, Heat: 70}, house(), "does not exist"},
		{"empty", Command{Zone: 3}, house(), "nothing to change"},
		{"hold alone", Command{Zone: 3, Hold: true}, house(), "nothing to change"},
		{"heat low", Command{Zone: 3, Heat: 54}, house(), "outside"},
		{"heat high", Command{Zone: 3, Heat: 77}, house(), "outside"},
		{"heat negative", Command{Zone: 3, Heat: -1}, house(), "outside"},
		{"heat wraps a byte", Command{Zone: 3, Heat: 326}, house(), "outside"},
		{"cool low", Command{Zone: 3, Cool: 65}, house(), "outside"},
		{"cool high", Command{Zone: 3, Cool: 91}, house(), "outside"},
		{"heat meets cool", Command{Zone: 3, Heat: 76}, house(), "closer than"},
		{"unseen zone", Command{Zone: 4, Heat: 70}, house(), "not been seen"},
		{"stale zone", Command{Zone: 3, Heat: 70}, stale, "recently"},
		{"zone 1 one side only", Command{Zone: 1, Heat: 70}, house(), "together"},
		{"zone 1 silent", Command{Zone: 1, Heat: 70, Cool: 78}, quiet, "damper"},
	}
	for _, c := range cases {
		_, err := Encode(c.cmd, c.snap)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestEncodeZone1(t *testing.T) {
	f, err := Encode(Command{Zone: 1, Heat: 68, Cool: 78}, house())
	if err != nil {
		t.Fatal(err)
	}
	if p := f.Data[3:]; p[0] != 0 || p[2] != 0x0c || p[12] != 68 || p[20] != 78 {
		t.Errorf("zone 1 payload = %x", p[:28])
	}
}

func TestEncodeHold(t *testing.T) {
	f, err := Encode(Command{Zone: 3, Heat: 69, Hold: true}, house())
	if err != nil {
		t.Fatal(err)
	}
	if p := f.Data[3:]; p[2] != 0x06 || p[11] != 0x04 || p[14] != 69 {
		t.Errorf("flags %02x, hold bits %02x, heat %d", p[2], p[11], p[14])
	}
}

// Only sam (reads) and samctl (writes) may turn a frame into wire bytes.
func TestNothingElseEncodesFrames(t *testing.T) {
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		dir := filepath.Base(filepath.Dir(path))
		if strings.Contains(string(src), ".Encode()") && dir != "sam" && dir != "samctl" {
			t.Errorf("%s encodes frames", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
```

- [ ] **Step 2: Run them.** `go test ./samctl` · Expected: FAIL to build, "undefined: Command".
- [ ] **Step 3: Implement.** Create `samctl/encode.go`:

```go
// Package samctl is the only code in infinid that can build a write frame.
// It writes one register (3B03, zone settings) and three fields in it (the
// heat and cool setpoints, and turning a hold on). Everything else is refused
// here, not by the caller.
package samctl

import (
	"fmt"

	"github.com/utkjmitch/infinid/bus"
	"github.com/utkjmitch/infinid/state"
)

// Command asks for one zone's setpoints in whole °F. 0 means "leave alone".
type Command struct {
	Zone int
	Heat int
	Cool int
	Hold bool // also mark the zone held; it can't be cleared from here
}

// Limits. A value outside them is refused, never adjusted.
const (
	HeatMin, HeatMax = 55, 76
	CoolMin, CoolMax = 66, 90
	MinGap           = 2 // cool must be at least this far above heat
)

// 3B03 layout, offsets from the start of the register contents. A write names
// its zone by zero-based index in byte 0 (infinitive's multi-zone fork,
// infinitESP and infinitude's captures of a real SAM agree).
const (
	offZone  = 0
	offFlags = 2
	offHold  = 11
	offHeat  = 12
	offCool  = 20
	size3B03 = 150

	flagHold = 0x02
	flagHeat = 0x04
	flagCool = 0x08
)

// observed returns a zone's setpoints as last broadcast by the wall control.
func observed(zone map[string]state.Field) (heat, cool int, ok bool) {
	h, hok := zone["heat_setpoint"]
	c, cok := zone["cool_setpoint"]
	if !hok || !cok || h.Stale || c.Stale {
		return 0, 0, false
	}
	return int(h.Value), int(c.Value), true
}

// Encode builds the write frame for cmd, or says why it will not.
//
// The wall control applies only the flagged fields of the named zone. The
// other temperature slots are still filled: with what the bus last showed for
// that zone, or with this command's own values for a zone the bus never shows.
// If a control ever ignored the flags, no zone would receive a zero.
func Encode(cmd Command, snap state.Snapshot) (bus.Frame, error) {
	refuse := func(format string, a ...any) (bus.Frame, error) {
		return bus.Frame{}, fmt.Errorf(format, a...)
	}
	if cmd.Zone < 1 || cmd.Zone > 8 {
		return refuse("zone %d does not exist", cmd.Zone)
	}
	if cmd.Heat == 0 && cmd.Cool == 0 {
		return refuse("nothing to change")
	}
	if cmd.Heat != 0 && (cmd.Heat < HeatMin || cmd.Heat > HeatMax) {
		return refuse("heat %d is outside %d-%d", cmd.Heat, HeatMin, HeatMax)
	}
	if cmd.Cool != 0 && (cmd.Cool < CoolMin || cmd.Cool > CoolMax) {
		return refuse("cool %d is outside %d-%d", cmd.Cool, CoolMin, CoolMax)
	}
	zone, ok := snap.Zones[cmd.Zone]
	if !ok {
		return refuse("zone %d has not been seen on the bus", cmd.Zone)
	}
	heat, cool, seen := observed(zone)
	if cmd.Zone == 1 {
		// The wall control's own zone never broadcasts setpoints. Its damper
		// is the only live sign of it.
		if d, ok := zone["damper_position"]; !ok || d.Stale {
			return refuse("zone 1 damper has not been seen recently")
		}
	} else if !seen {
		return refuse("zone %d settings have not been seen recently", cmd.Zone)
	}
	if !seen && (cmd.Heat == 0 || cmd.Cool == 0) {
		return refuse("zone %d settings are not visible on the bus: send heat and cool together", cmd.Zone)
	}
	var flags byte
	if cmd.Heat != 0 {
		heat, flags = cmd.Heat, flags|flagHeat
	}
	if cmd.Cool != 0 {
		cool, flags = cmd.Cool, flags|flagCool
	}
	if cool-heat < MinGap {
		return refuse("heat %d and cool %d are closer than %d", heat, cool, MinGap)
	}

	p := make([]byte, size3B03)
	p[offZone] = byte(cmd.Zone - 1)
	if cmd.Hold {
		flags |= flagHold
		p[offHold] = 1 << (cmd.Zone - 1)
	}
	p[offFlags] = flags
	for z := 1; z <= 8; z++ {
		h, c, ok := observed(snap.Zones[z])
		if z == cmd.Zone || !ok {
			h, c = heat, cool
		}
		p[offHeat+z-1], p[offCool+z-1] = byte(h), byte(c)
	}
	return bus.Frame{Dst: bus.DevWallControl, Src: bus.DevSAM, Op: bus.OpWrite,
		Data: append([]byte{0x00, 0x3b, 0x03}, p...)}, nil
}
```

- [ ] **Step 4: Run them.** `go test ./samctl` · Expected: `ok`.
- [ ] **Step 5: Write the failing controller tests.** Create `samctl/controller_test.go`:

```go
package samctl

import (
	"bytes"
	"errors"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/utkjmitch/infinid/bus"
	"github.com/utkjmitch/infinid/state"
)

type rig struct {
	c    *Controller
	wire bytes.Buffer
	got  []Result
	snap state.Snapshot
	now  time.Time
}

func newRig(armed bool) *rig {
	r := &rig{snap: house(), now: t0}
	r.c = New(&r.wire, armed, func(x Result) { r.got = append(r.got, x) })
	return r
}

// tick advances the clock on a bus that has been quiet for a second.
func (r *rig) tick(d time.Duration) {
	r.now = r.now.Add(d)
	r.c.Tick(r.now, r.now.Add(-time.Second), func() state.Snapshot { return r.snap })
}

func (r *rig) phases() string {
	var s []string
	for _, x := range r.got {
		s = append(s, string(x.Phase))
	}
	return strings.Join(s, " ")
}

func (r *rig) sends() int { return r.wire.Len() / 163 }

func (r *rig) show(zone int, heat float64) {
	r.snap.Zones[zone]["heat_setpoint"] = state.Field{Value: heat, TS: r.now}
}

func ack() bus.Frame {
	return bus.Frame{Src: bus.DevWallControl, Dst: bus.DevSAM, Op: bus.OpAck06, Data: []byte{0}}
}

func TestDryRunNeverTouchesThePort(t *testing.T) {
	r := newRig(false)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.tick(time.Second)
	if r.wire.Len() != 0 {
		t.Fatal("dry run wrote to the port")
	}
	if r.phases() != "dry_run" || len(r.got[0].Frame) != 163*2 {
		t.Errorf("results = %+v", r.got)
	}
}

func TestConfirmedFromTheBus(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.tick(time.Second)
	r.c.NoteFrame(ack(), r.now)
	r.tick(5 * time.Second)
	if r.phases() != "sent" || r.sends() != 1 {
		t.Fatalf("after ack: %s, %d sends", r.phases(), r.sends())
	}
	r.show(3, 69)
	r.tick(time.Second)
	if r.phases() != "sent confirmed" || r.c.Busy() {
		t.Errorf("phases = %s", r.phases())
	}
}

func TestOldBroadcastDoesNotConfirm(t *testing.T) {
	r := newRig(true)
	r.show(3, 69) // already 69 before the command
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.tick(time.Second)
	r.tick(time.Second)
	if strings.Contains(r.phases(), "confirmed") {
		t.Error("confirmed from a broadcast older than the send")
	}
}

func TestNoAnswerSendsThreeTimesThenFails(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	for i := 0; i < 130; i++ {
		r.tick(time.Second)
	}
	if r.sends() != 3 || r.phases() != "sent sent sent failed" {
		t.Errorf("%d sends, %s", r.sends(), r.phases())
	}
	if d := r.got[3].Detail; !strings.Contains(d, "no answer") {
		t.Errorf("detail = %q", d)
	}
}

func TestAcceptedButIgnoredFails(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.tick(time.Second)
	r.c.NoteFrame(ack(), r.now)
	for i := 0; i < 130; i++ {
		r.tick(time.Second)
	}
	if r.sends() != 1 || r.phases() != "sent failed" || !strings.Contains(r.got[1].Detail, "never showed") {
		t.Errorf("%d sends, %+v", r.sends(), r.got)
	}
}

func TestRejectedFailsAtOnce(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.tick(time.Second)
	r.c.NoteFrame(bus.Frame{Src: bus.DevWallControl, Dst: bus.DevSAM, Op: bus.OpNack, Data: []byte{4}}, r.now)
	if r.phases() != "sent failed" || r.c.Busy() {
		t.Errorf("phases = %s", r.phases())
	}
}

func TestZone1StopsAtAcknowledged(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 1, Heat: 68, Cool: 78}, r.now)
	r.tick(time.Second)
	r.c.NoteFrame(ack(), r.now)
	r.tick(time.Second)
	if r.phases() != "sent acknowledged" {
		t.Errorf("phases = %s", r.phases())
	}
}

func TestWaitsForAQuietBus(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.c.Tick(r.now, r.now.Add(-49*time.Millisecond), func() state.Snapshot { return r.snap })
	if r.wire.Len() != 0 {
		t.Fatal("sent on a busy bus")
	}
	r.c.Tick(r.now, r.now.Add(-50*time.Millisecond), func() state.Snapshot { return r.snap })
	if r.sends() != 1 {
		t.Error("did not send on a quiet bus")
	}
}

func TestBurstSendsOnlyTheNewest(t *testing.T) {
	r := newRig(false)
	for h := 60; h <= 70; h++ {
		r.c.Submit(Command{Zone: 3, Heat: h}, r.now)
	}
	r.tick(time.Second)
	r.c.Submit(Command{Zone: 3, Heat: 66}, r.now)
	r.tick(time.Second)
	if len(r.got) != 1 || r.got[0].Heat != 70 {
		t.Fatalf("results = %+v, want only heat 70", r.got)
	}
	r.tick(30 * time.Second)
	if len(r.got) != 2 || r.got[1].Heat != 66 {
		t.Errorf("results = %+v, want 66 after the interval", r.got)
	}
}

func TestSerialErrorFails(t *testing.T) {
	var got []Result
	c := New(badPort{}, true, func(x Result) { got = append(got, x) })
	c.Submit(Command{Zone: 3, Heat: 69}, t0)
	c.Tick(t0, t0.Add(-time.Second), house)
	if len(got) != 1 || got[0].Phase != Failed || c.Busy() {
		t.Errorf("results = %+v", got)
	}
}

type badPort struct{}

func (badPort) Write([]byte) (int, error) { return 0, errors.New("unplugged") }

// TestSafetySweep throws random commands, bus states and answers at an armed
// controller. Everything that reaches the wire must be a setpoint write for
// one zone, inside the limits, with no zero temperature anywhere.
func TestSafetySweep(t *testing.T) {
	rng := rand.New(rand.NewSource(20261224))
	r := newRig(true)
	for i := 0; i < 50000; i++ {
		if rng.Intn(4) == 0 {
			r.c.Submit(Command{Zone: rng.Intn(11) - 1, Heat: rng.Intn(400) - 50, Cool: rng.Intn(400) - 50}, r.now)
		}
		if rng.Intn(2) == 0 {
			r.c.Submit(Command{Zone: 1 + rng.Intn(3), Heat: 50 + rng.Intn(30), Cool: 60 + rng.Intn(35), Hold: rng.Intn(3) == 0}, r.now)
		}
		z := 2 + rng.Intn(2)
		r.snap.Zones[z] = map[string]state.Field{
			"heat_setpoint": {Value: float64(55 + rng.Intn(20)), TS: r.now, Stale: rng.Intn(5) == 0},
			"cool_setpoint": {Value: float64(70 + rng.Intn(20)), TS: r.now},
		}
		if rng.Intn(3) == 0 {
			r.c.NoteFrame(ack(), r.now)
		}
		r.tick(time.Duration(rng.Intn(20)) * time.Second)
	}
	b := r.wire.Bytes()
	if len(b)%163 != 0 || len(b)/163 < 500 {
		t.Fatalf("%d bytes on the wire: too few writes to prove anything", len(b))
	}
	for ; len(b) > 0; b = b[163:] {
		var f bus.Frame
		if !f.Decode(b[:163]) {
			t.Fatal("undecodable frame")
		}
		p := f.Data[3:]
		if f.Op != bus.OpWrite || f.Src != bus.DevSAM || f.Dst != bus.DevWallControl ||
			f.Data[0] != 0 || f.Data[1] != 0x3b || f.Data[2] != 0x03 {
			t.Fatalf("not a zone settings write: %s", f)
		}
		if p[2] == 0 || p[2]&^0x0e != 0 || p[2]&0x0c == 0 || p[0] > 7 {
			t.Fatalf("flags %02x zone %d", p[2], p[0])
		}
		wantHold := byte(0)
		if p[2]&0x02 != 0 {
			wantHold = 1 << p[0]
		}
		if p[11] != wantHold {
			t.Fatalf("hold bits %02x for zone index %d", p[11], p[0])
		}
		heat, cool := int(p[12+p[0]]), int(p[20+p[0]])
		if p[2]&0x04 != 0 && (heat < HeatMin || heat > HeatMax) ||
			p[2]&0x08 != 0 && (cool < CoolMin || cool > CoolMax) || cool-heat < MinGap {
			t.Fatalf("heat %d cool %d flags %02x", heat, cool, p[2])
		}
		for i := 12; i < 28; i++ {
			if p[i] < 50 || p[i] > 95 {
				t.Fatalf("temperature slot %d = %d", i, p[i])
			}
		}
	}
}
```

- [ ] **Step 6: Run them.** `go test ./samctl` · Expected: FAIL to build, "undefined: Controller".
- [ ] **Step 7: Implement.** Create `samctl/controller.go`:

```go
package samctl

import (
	"fmt"
	"io"
	"time"

	"github.com/utkjmitch/infinid/bus"
	"github.com/utkjmitch/infinid/state"
)

const (
	quietBefore    = 50 * time.Millisecond // the bus must be idle this long before a send
	ackWait        = 3 * time.Second       // then send again
	maxAttempts    = 3
	confirmTimeout = 2 * time.Minute
	minInterval    = 30 * time.Second // between commands to one zone
)

// Phase is where a command got to.
type Phase string

const (
	DryRun       Phase = "dry_run"      // built and logged, not sent
	Sent         Phase = "sent"         // on the wire
	Acknowledged Phase = "acknowledged" // zone 1 only: accepted, can't be seen on the bus
	Confirmed    Phase = "confirmed"    // the wall control now broadcasts the new value
	Failed       Phase = "failed"
	Refused      Phase = "refused" // broke a rule here, never sent
)

// Result reports one step of one command.
type Result struct {
	Zone   int       `json:"zone"`
	Phase  Phase     `json:"phase"`
	Heat   int       `json:"heat,omitempty"`
	Cool   int       `json:"cool,omitempty"`
	Detail string    `json:"detail,omitempty"`
	Frame  string    `json:"frame,omitempty"` // wire bytes, hex
	At     time.Time `json:"at"`
}

type inflight struct {
	cmd      Command
	wire     []byte
	first    time.Time
	last     time.Time
	attempts int
	acked    bool
}

// Controller sends one command at a time and follows it to an outcome.
// It is not safe for concurrent use: the daemon holds one lock around it.
type Controller struct {
	w       io.Writer
	armed   bool
	report  func(Result) // must not block
	waiting [9]*Command  // newest command per zone
	lastCmd [9]time.Time
	cur     *inflight
}

// New builds a controller. Unless armed it never touches w.
func New(w io.Writer, armed bool, report func(Result)) *Controller {
	return &Controller{w: w, armed: armed, report: report}
}

// Busy reports whether a sent command is still being followed.
func (c *Controller) Busy() bool { return c.cur != nil }

// Submit queues cmd. A newer command for the same zone replaces an older one.
func (c *Controller) Submit(cmd Command, now time.Time) {
	if cmd.Zone < 1 || cmd.Zone > 8 {
		c.tell(cmd, Refused, fmt.Sprintf("zone %d does not exist", cmd.Zone), nil, now)
		return
	}
	c.waiting[cmd.Zone] = &cmd
}

func (c *Controller) tell(cmd Command, p Phase, detail string, wire []byte, now time.Time) {
	c.report(Result{Zone: cmd.Zone, Phase: p, Heat: cmd.Heat, Cool: cmd.Cool,
		Detail: detail, Frame: fmt.Sprintf("%x", wire), At: now})
}

func (c *Controller) finish(p Phase, detail string, now time.Time) {
	c.tell(c.cur.cmd, p, detail, nil, now)
	c.cur = nil
}

// Tick moves things along. lastByte is when the bus was last heard.
func (c *Controller) Tick(now, lastByte time.Time, snapshot func() state.Snapshot) {
	quiet := now.Sub(lastByte) >= quietBefore
	if c.cur != nil {
		age := now.Sub(c.cur.first)
		switch {
		case c.cur.cmd.Zone == 1 && c.cur.acked:
			c.finish(Acknowledged, "accepted; this zone's setting is not visible on the bus", now)
		case matches(c.cur, snapshot()):
			c.finish(Confirmed, "", now)
		case age >= confirmTimeout && c.cur.acked:
			c.finish(Failed, "accepted, but the wall control never showed the new value", now)
		case age >= confirmTimeout:
			c.finish(Failed, "no answer from the wall control", now)
		case !c.cur.acked && c.cur.attempts < maxAttempts && quiet && now.Sub(c.cur.last) >= ackWait:
			c.send(now)
		}
		return
	}
	if !quiet {
		return
	}
	for z, cmd := range c.waiting {
		if cmd == nil || !c.lastCmd[z].IsZero() && now.Sub(c.lastCmd[z]) < minInterval {
			continue
		}
		c.waiting[z] = nil
		f, err := Encode(*cmd, snapshot())
		if err != nil {
			c.tell(*cmd, Refused, err.Error(), nil, now)
			return
		}
		c.lastCmd[z] = now
		wire := f.Encode()
		if !c.armed {
			c.tell(*cmd, DryRun, "", wire, now)
			return
		}
		c.cur = &inflight{cmd: *cmd, wire: wire, first: now}
		c.send(now)
		return
	}
}

func (c *Controller) send(now time.Time) {
	c.cur.attempts++
	c.cur.last = now
	if _, err := c.w.Write(c.cur.wire); err != nil {
		c.finish(Failed, "serial write: "+err.Error(), now)
		return
	}
	c.tell(c.cur.cmd, Sent, fmt.Sprintf("attempt %d", c.cur.attempts), c.cur.wire, now)
}

// matches reports whether the zone broadcast the commanded values after the send.
func matches(in *inflight, snap state.Snapshot) bool {
	want := map[string]int{"heat_setpoint": in.cmd.Heat, "cool_setpoint": in.cmd.Cool}
	for name, v := range want {
		f, ok := snap.Zones[in.cmd.Zone][name]
		if v != 0 && (!ok || !f.TS.After(in.first) || int(f.Value) != v) {
			return false
		}
	}
	return true
}

// NoteFrame watches for the wall control's answer: a one-byte ACK or a NACK.
func (c *Controller) NoteFrame(f bus.Frame, now time.Time) {
	if c.cur == nil || f.Src != bus.DevWallControl || f.Dst != bus.DevSAM {
		return
	}
	switch {
	case f.Op == bus.OpNack:
		c.finish(Failed, fmt.Sprintf("the wall control rejected it (%x)", f.Data), now)
	case f.Op == bus.OpAck06 && len(f.Data) == 1 && f.Data[0] == 0:
		c.cur.acked = true
	}
}
```

- [ ] **Step 8: Run them.** `go test ./samctl` · Expected: `ok`.
- [ ] **Step 9: Prove the sweep can fail.** In `encode.go`, temporarily change `cmd.Heat > HeatMax` to `cmd.Heat > 99`. Run `go test ./samctl -run Sweep`. Expected: FAIL naming a heat above 76. Undo it. Then change `h, c, ok := observed(` to `h, c, _ := observed(` and `if z == cmd.Zone || !ok` to `if z == cmd.Zone`, and run again. Expected: FAIL naming a zero temperature slot. Undo that and rerun. Expected: `ok`.
- [ ] **Step 10: Commit.** `git add samctl && git commit -m "feat(samctl): build and follow setpoint writes behind hard limits"`

---

### Task 3: Commands over MQTT

**Files:** Create `mqtt/command.go`. Modify `mqtt/client.go`, `mqtt/exporter.go`. Test: `mqtt/command_test.go`.

**Interfaces:**
- Consumes `samctl.Command`.
- Produces `ParseCommand(base string, names []string, topic string, payload []byte, retained bool) (samctl.Command, error)`, `CommandFilter(base) string`, `ResultTopic(base, names, zone) string`, `(*PahoPublisher).Subscribe(filter, fn)`.

- [ ] **Step 1: Write the failing test.** Create `mqtt/command_test.go`:

```go
package mqtt

import (
	"strings"
	"testing"

	"github.com/utkjmitch/infinid/samctl"
)

func TestParseCommand(t *testing.T) {
	names := []string{"bedrooms", "living_room", "basement"}
	good := []struct {
		topic, payload string
		want           samctl.Command
	}{
		{"infinid/cmd/zone/basement/set", `{"heat":69}`, samctl.Command{Zone: 3, Heat: 69}},
		{"infinid/cmd/zone/bedrooms/set", `{"heat":68,"cool":78}`, samctl.Command{Zone: 1, Heat: 68, Cool: 78}},
		{"infinid/cmd/zone/basement/set", `{"heat":69,"hold":true}`, samctl.Command{Zone: 3, Heat: 69, Hold: true}},
		{"infinid/cmd/zone/zone_5/set", `{"cool":78}`, samctl.Command{Zone: 5, Cool: 78}},
	}
	for _, c := range good {
		got, err := ParseCommand("infinid", names, c.topic, []byte(c.payload), false)
		if err != nil || got != c.want {
			t.Errorf("%s %s = %+v, %v", c.topic, c.payload, got, err)
		}
	}
	bad := []struct {
		topic, payload string
		retained       bool
		want           string
	}{
		{"infinid/cmd/zone/basement/set", `{"heat":69}`, true, "retained"},
		{"infinid/cmd/zone/attic/set", `{"heat":69}`, false, "no zone"},
		{"other/cmd/zone/basement/set", `{"heat":69}`, false, "not a command"},
		{"infinid/cmd/zone/basement/set", ``, false, "bad command"},
		{"infinid/cmd/zone/basement/set", `{"heat":69,"hold":false}`, false, "cleared at the wall"},
		{"infinid/cmd/zone/basement/set", `69`, false, "bad command"},
		{"infinid/cmd/zone/basement/set", `{"heat":69.5}`, false, "bad command"},
		{"infinid/cmd/zone/basement/set", `{"heat":0}`, false, "not a temperature"},
		{"infinid/cmd/zone/basement/set", `{"heat":69,"mode":"cool"}`, false, "unknown field"},
		{"infinid/cmd/zone/basement/set", `{"heat":69}{"heat":75}`, false, "more than one"},
	}
	for _, c := range bad {
		if _, err := ParseCommand("infinid", names, c.topic, []byte(c.payload), c.retained); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: err = %v, want %q", c.topic, c.payload, err, c.want)
		}
	}
}
```

- [ ] **Step 2: Run it.** `go test ./mqtt` · Expected: FAIL to build, "undefined: ParseCommand".
- [ ] **Step 3: Implement.** Create `mqtt/command.go`:

```go
package mqtt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/utkjmitch/infinid/samctl"
)

// ZoneSlug is the name a zone goes by in topics and entity ids.
func ZoneSlug(names []string, z int) string {
	if z >= 1 && z <= len(names) && names[z-1] != "" {
		return names[z-1]
	}
	return fmt.Sprintf("zone_%d", z)
}

// CommandFilter is the subscription that carries every zone command.
func CommandFilter(base string) string { return base + "/cmd/zone/+/set" }

// ResultTopic is where the outcome of a zone's commands is published.
func ResultTopic(base string, names []string, zone int) string {
	return fmt.Sprintf("%s/cmd/zone/%s/result", base, ZoneSlug(names, zone))
}

// ParseCommand turns one message into a command. The payload is
// {"heat": 70} and/or {"cool": 78}, plus {"hold": true} to hold the zone too;
// anything else in it is an error, including an attempt to clear a hold.
//
// A retained message is refused. The broker replays those on every
// reconnect, so an old one would change the thermostat out of nowhere.
func ParseCommand(base string, names []string, topic string, payload []byte, retained bool) (samctl.Command, error) {
	var cmd samctl.Command
	slug, ok := strings.CutPrefix(topic, base+"/cmd/zone/")
	slug, ok2 := strings.CutSuffix(slug, "/set")
	if !ok || !ok2 {
		return cmd, fmt.Errorf("not a command topic: %q", topic)
	}
	for z := 1; z <= 8; z++ {
		if ZoneSlug(names, z) == slug {
			cmd.Zone = z
		}
	}
	if cmd.Zone == 0 {
		return cmd, fmt.Errorf("no zone is called %q", slug)
	}
	if retained {
		return cmd, errors.New("retained commands are refused")
	}
	var in struct {
		Heat *int  `json:"heat"`
		Cool *int  `json:"cool"`
		Hold *bool `json:"hold"`
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return cmd, fmt.Errorf("bad command: %w", err)
	}
	if dec.More() {
		return cmd, errors.New("bad command: more than one value")
	}
	for _, v := range []*int{in.Heat, in.Cool} {
		if v != nil && *v == 0 {
			return cmd, errors.New("bad command: 0 is not a temperature")
		}
	}
	if in.Hold != nil {
		if !*in.Hold {
			return cmd, errors.New("bad command: a hold is cleared at the wall")
		}
		cmd.Hold = true
	}
	if in.Heat != nil {
		cmd.Heat = *in.Heat
	}
	if in.Cool != nil {
		cmd.Cool = *in.Cool
	}
	return cmd, nil
}
```

```diff
diff --git a/mqtt/exporter.go b/mqtt/exporter.go
--- a/mqtt/exporter.go
+++ b/mqtt/exporter.go
@@ -71,10 +71,7 @@ func (e *Exporter) Reassert() {
 }
 
 func (e *Exporter) zoneName(z int) string {
-	if z-1 < len(e.cfg.ZoneNames) && z >= 1 && e.cfg.ZoneNames[z-1] != "" {
-		return e.cfg.ZoneNames[z-1]
-	}
-	return fmt.Sprintf("zone_%d", z)
+	return ZoneSlug(e.cfg.ZoneNames, z)
 }
 
 func (e *Exporter) availabilityTopic() string { return e.cfg.BaseTopic + "/availability" }
```

```diff
diff --git a/mqtt/client.go b/mqtt/client.go
--- a/mqtt/client.go
+++ b/mqtt/client.go
@@ -33,6 +33,10 @@ type PahoPublisher struct {
 	c          paho.Client
 	reconnects uint64 // atomic; incremented by the OnConnect handler
 	seen       uint64 // atomic; last value of reconnects consumed by Reconnected
+
+	subMu     sync.Mutex
+	subFilter string
+	subFn     func(topic string, payload []byte, retained bool)
 }
 
 // Connect dials the broker. broker is a URL like tcp://host:1883. The LWT
@@ -71,6 +75,7 @@ func Connect(broker, user, pass, clientID, availabilityTopic string) (*PahoPubli
 			// Runs on a paho-internal goroutine, not the caller's single
 			// publish-loop goroutine — touch only the atomic counter here.
 			atomic.AddUint64(&pp.reconnects, 1)
+			pp.resubscribe()
 		})
 	pp.c = paho.NewClient(opts)
 	tok := pp.c.Connect()
@@ -82,6 +87,35 @@ func Connect(broker, user, pass, clientID, availabilityTopic string) (*PahoPubli
 	return pp, nil
 }
 
+// Subscribe delivers messages matching filter to fn, now and after every
+// reconnect (the broker forgets subscriptions when a session drops). fn runs
+// on a paho goroutine and must not block or publish.
+func (p *PahoPublisher) Subscribe(filter string, fn func(topic string, payload []byte, retained bool)) {
+	p.subMu.Lock()
+	p.subFilter, p.subFn = filter, fn
+	p.subMu.Unlock()
+	if p.c.IsConnectionOpen() {
+		p.resubscribe()
+	}
+}
+
+func (p *PahoPublisher) resubscribe() {
+	p.subMu.Lock()
+	filter, fn := p.subFilter, p.subFn
+	p.subMu.Unlock()
+	if fn == nil {
+		return
+	}
+	tok := p.c.Subscribe(filter, 1, func(_ paho.Client, m paho.Message) {
+		fn(m.Topic(), m.Payload(), m.Retained())
+	})
+	go func() {
+		if !tok.WaitTimeout(10*time.Second) || tok.Error() != nil {
+			log.Printf("mqtt: subscribe %s failed: %v", filter, tok.Error())
+		}
+	}()
+}
+
 // Publish implements Publisher. It reports an honest error rather than a
 // false success in two cases paho's own API makes easy to get wrong:
 //
```

- [ ] **Step 4: Run it.** `go test ./mqtt` · Expected: `ok`.
- [ ] **Step 5: Commit.** `git add mqtt && git commit -m "feat(mqtt): accept zone setpoint commands, refuse retained ones"`

---

### Task 4: Wire writes into infinid, off by default

**Files:** Create `cmd/infinid/writes.go`. Modify `cmd/infinid/main.go`, `deploy/haos-addon/config.yaml`, `deploy/haos-addon/run.sh`, `docs/MQTT-CONTRACT.md`. Test: `cmd/infinid/writes_test.go`.

**Interfaces:** Consumes everything above. Produces the `-write off|dry-run|armed` flag and the add-on's `writes` option.

- [ ] **Step 1: Write the failing test.** Create `cmd/infinid/writes_test.go`:

```go
package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/utkjmitch/infinid/bus"
	"github.com/utkjmitch/infinid/capture"
	"github.com/utkjmitch/infinid/protocol"
	"github.com/utkjmitch/infinid/samctl"
	"github.com/utkjmitch/infinid/state"
)

func TestCheckWriteMode(t *testing.T) {
	cases := []struct {
		mode   string
		sam    bool
		broker string
		ok     bool
	}{
		{"off", false, "", true},
		{"dry-run", true, "tcp://b:1883", true},
		{"armed", true, "tcp://b:1883", true},
		{"armed", false, "tcp://b:1883", false},
		{"armed", true, "", false},
		{"yes", true, "tcp://b:1883", false},
		{"", true, "tcp://b:1883", false},
	}
	for _, c := range cases {
		if err := checkWriteMode(c.mode, c.sam, c.broker); (err == nil) != c.ok {
			t.Errorf("%+v: err = %v", c, err)
		}
	}
}

// writeRig is a daemon with a fake port, fed the settings of zones 2 and 3.
func writeRig(armed bool) (*daemon, *tap, *bytes.Buffer) {
	var port bytes.Buffer
	d := &daemon{st: state.New(), rec: capture.New(16, nil), baseTopic: "infinid",
		zoneNames: []string{"bedrooms", "living_room", "basement"},
		results:   make(chan samctl.Result, 8)}
	for _, z := range []int{2, 3} {
		d.st.Apply(protocol.Reading{Zone: z, Field: "heat_setpoint", Value: 70, TS: time.Now()})
		d.st.Apply(protocol.Reading{Zone: z, Field: "cool_setpoint", Value: 78, TS: time.Now()})
	}
	tp := newTap(&port, d.rec)
	d.ctl = samctl.New(tp, armed, d.noteResult)
	return d, tp, &port
}

func TestCommandToDryRunFrame(t *testing.T) {
	d, tp, port := writeRig(false)
	d.handleCommand("infinid/cmd/zone/basement/set", []byte(`{"heat":69}`), false)
	d.tickWrites(tp, time.Now().Add(time.Minute))
	r := <-d.results
	if r.Phase != samctl.DryRun || r.Zone != 3 || r.Heat != 69 || r.Frame == "" {
		t.Errorf("result = %+v", r)
	}
	if port.Len() != 0 {
		t.Error("dry run reached the port")
	}
}

func TestArmedWriteIsRecordedAndPausesReads(t *testing.T) {
	d, tp, port := writeRig(true)
	d.handleCommand("infinid/cmd/zone/basement/set", []byte(`{"heat":69}`), false)
	d.tickWrites(tp, time.Now().Add(time.Second)) // too soon after our last send
	if port.Len() != 0 {
		t.Fatal("sent within 2 s of our last transmission")
	}
	d.tickWrites(tp, time.Now().Add(time.Minute))
	if port.Len() != 163 || !d.readsPaused() {
		t.Fatalf("%d bytes sent, paused=%v", port.Len(), d.readsPaused())
	}
	snap := d.rec.Snapshot()
	if len(snap) != 1 || snap[0].Src != bus.DevSAM || snap[0].Op != bus.OpWrite {
		t.Errorf("recording = %+v", snap)
	}
}

func TestBadCommandIsRefused(t *testing.T) {
	d, _, _ := writeRig(true)
	d.handleCommand("infinid/cmd/zone/basement/set", []byte(`{"heat":69}`), true)
	if r := <-d.results; r.Phase != samctl.Refused || r.Zone != 3 {
		t.Errorf("retained: %+v", r)
	}
	d.ctl = nil
	d.handleCommand("infinid/cmd/zone/basement/set", []byte(`{"heat":69}`), false)
	if r := <-d.results; r.Phase != samctl.Refused {
		t.Errorf("closed bus: %+v", r)
	}
}
```

- [ ] **Step 2: Run it.** `go test ./cmd/infinid` · Expected: FAIL to build, "undefined: checkWriteMode".
- [ ] **Step 3: Implement.** Create `cmd/infinid/writes.go`:

```go
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sync/atomic"
	"time"

	"github.com/utkjmitch/infinid/bus"
	"github.com/utkjmitch/infinid/capture"
	"github.com/utkjmitch/infinid/mqtt"
	"github.com/utkjmitch/infinid/samctl"
)

// Write modes. dry-run builds and reports frames without sending them.
const (
	writeOff    = "off"
	writeDryRun = "dry-run"
	writeArmed  = "armed"
)

// checkWriteMode enforces the two keys: writes need SAM reads on as well,
// and a broker, since MQTT is the only way in.
func checkWriteMode(mode string, sam bool, broker string) error {
	switch mode {
	case writeOff:
		return nil
	case writeDryRun, writeArmed:
	default:
		return fmt.Errorf("-write must be off, dry-run or armed, not %q", mode)
	}
	if !sam {
		return fmt.Errorf("-write %s needs -sam", mode)
	}
	if broker == "" {
		return fmt.Errorf("-write %s needs -mqtt-broker", mode)
	}
	return nil
}

// tap wraps the serial port to remember when bytes last went each way, and
// records what we transmit (the adapter does not echo it back).
type tap struct {
	port   io.ReadWriter
	rec    *capture.Recorder
	lastRx atomic.Pointer[time.Time]
	lastTx atomic.Pointer[time.Time]
}

func newTap(port io.ReadWriter, rec *capture.Recorder) *tap {
	t := &tap{port: port, rec: rec}
	now := time.Now()
	t.lastRx.Store(&now)
	t.lastTx.Store(&now)
	return t
}

func (t *tap) Read(p []byte) (int, error) {
	n, err := t.port.Read(p)
	if n > 0 {
		now := time.Now()
		t.lastRx.Store(&now)
	}
	return n, err
}

func (t *tap) Write(p []byte) (int, error) {
	n, err := t.port.Write(p)
	now := time.Now()
	t.lastTx.Store(&now)
	var f bus.Frame
	if f.Decode(p) {
		t.rec.Add(capture.Record{TS: now, Src: f.Src, Dst: f.Dst, Op: f.Op, Data: f.Data, Raw: f.Raw})
	}
	return n, err
}

// handleCommand takes one MQTT message. It runs on a paho goroutine.
func (d *daemon) handleCommand(topic string, payload []byte, retained bool) {
	now := time.Now()
	cmd, err := mqtt.ParseCommand(d.baseTopic, d.zoneNames, topic, payload, retained)
	if err != nil {
		d.noteResult(samctl.Result{Zone: cmd.Zone, Phase: samctl.Refused, Detail: err.Error(), At: now})
		return
	}
	d.schedMu.Lock()
	ctl := d.ctl
	if ctl != nil {
		ctl.Submit(cmd, now)
	}
	d.schedMu.Unlock()
	if ctl == nil {
		d.noteResult(samctl.Result{Zone: cmd.Zone, Phase: samctl.Refused, Detail: "the bus is not open", At: now})
	}
}

// noteResult hands a result to resultLoop without ever blocking the bus.
func (d *daemon) noteResult(r samctl.Result) {
	select {
	case d.results <- r:
	default:
		log.Printf("write: result dropped, queue full: %+v", r)
	}
}

// resultLoop logs every result and publishes it (never retained).
func (d *daemon) resultLoop(pub mqtt.Publisher) {
	for r := range d.results {
		b, _ := json.Marshal(r)
		log.Printf("write: %s", b)
		if r.Zone == 0 {
			continue // no zone, so no topic
		}
		if err := pub.Publish(mqtt.ResultTopic(d.baseTopic, d.zoneNames, r.Zone), b, false); err != nil {
			log.Printf("write: result not published: %v", err)
		}
	}
}

// tickWrites drives the write controller. A SAM read gets 2 s to be answered,
// so nothing is sent sooner than that after our last transmission.
func (d *daemon) tickWrites(t *tap, now time.Time) {
	d.schedMu.Lock()
	defer d.schedMu.Unlock()
	if d.ctl != nil && now.Sub(*t.lastTx.Load()) >= 2*time.Second {
		d.ctl.Tick(now, *t.lastRx.Load(), d.snapshotNow)
	}
}

// readsPaused: while a write is being followed, SAM reads wait, so an answer
// can only be the answer to the write. Callers hold schedMu.
func (d *daemon) readsPaused() bool { return d.ctl != nil && d.ctl.Busy() }
```

```diff
diff --git a/cmd/infinid/main.go b/cmd/infinid/main.go
--- a/cmd/infinid/main.go
+++ b/cmd/infinid/main.go
@@ -17,6 +17,7 @@ import (
 	"github.com/utkjmitch/infinid/protocol"
 	"github.com/utkjmitch/infinid/rest"
 	"github.com/utkjmitch/infinid/sam"
+	"github.com/utkjmitch/infinid/samctl"
 	"github.com/utkjmitch/infinid/state"
 )
 
@@ -62,6 +63,7 @@ func main() {
 	baseTopic := flag.String("mqtt-base-topic", "infinid", "state topic base")
 	zoneNamesFlag := flag.String("zone-names", "", "comma-separated zone names by index, e.g. bedrooms,living_room,basement")
 	samEnabled := flag.Bool("sam", false, "enable active SAM reads (default: passive-only)")
+	writeMode := flag.String("write", writeOff, "zone setpoint writes: off, dry-run or armed (needs -sam)")
 	journalPath := flag.String("journal", "", "event journal JSONL path (empty = journal off)")
 	restAddr := flag.String("rest", "127.0.0.1:8099", "REST debug listen address (empty = REST off)")
 	flag.Parse()
@@ -69,6 +71,10 @@ func main() {
 		log.Fatal("-serial is required")
 	}
 
+	if err := checkWriteMode(*writeMode, *samEnabled, *mqttBroker); err != nil {
+		log.Fatal(err)
+	}
+
 	zoneNames := parseZoneNames(*zoneNamesFlag)
 
 	var w *cappedWriter
@@ -127,6 +133,13 @@ func main() {
 	d := &daemon{
 		rec: rec, st: st, journal: journal, exporter: exporter, pub: pub,
 		samEnabled: *samEnabled, verbose: *verbose,
+		writeMode: *writeMode, baseTopic: *baseTopic, zoneNames: zoneNames,
+		results: make(chan samctl.Result, 64),
+	}
+	if *writeMode != writeOff {
+		go d.resultLoop(pub)
+		pub.Subscribe(mqtt.CommandFilter(*baseTopic), d.handleCommand)
+		log.Printf("write: %s, listening on %s", *writeMode, mqtt.CommandFilter(*baseTopic))
 	}
 
 	if *restAddr != "" {
@@ -153,7 +166,7 @@ func main() {
 	}
 }
 
-const version = "0.2.0"
+const version = "0.3.0"
 
 // parseZoneNames validates entity-id-safe slugs: lowercase a-z, 0-9, _.
 func parseZoneNames(s string) []string {
@@ -184,6 +197,11 @@ type daemon struct {
 	pub        *mqtt.PahoPublisher // amendment A2: kept so publishLoop can poll Reconnected()
 	samEnabled bool
 	verbose    bool
+	writeMode  string
+	baseTopic  string
+	zoneNames  []string
+	results    chan samctl.Result
+	ctl        *samctl.Controller // nil while the bus is closed; guarded by schedMu
 
 	mu            sync.Mutex
 	frames        uint64
@@ -222,13 +240,20 @@ func (d *daemon) statusMap() map[string]any {
 	}
 }
 
+func (d *daemon) snapshotNow() state.Snapshot { return d.st.Snapshot(time.Now()) }
+
 func (d *daemon) run(device string) error {
 	port, err := bus.OpenSerial(device)
 	if err != nil {
 		return err
 	}
 	defer port.Close()
-	log.Printf("listening on %s (sam=%v)", device, d.samEnabled)
+	log.Printf("listening on %s (sam=%v, write=%s)", device, d.samEnabled, d.writeMode)
+	line := newTap(port, d.rec)
+	faultEvery := time.Hour
+	if d.writeMode != writeOff {
+		faultEvery = 5 * time.Minute // a write that upsets the control shows up here
+	}
 
 	var sched *sam.Scheduler
 	// lastSchedFailures is the scheduler's own cumulative Failures() count as
@@ -241,11 +266,11 @@ func (d *daemon) run(device string) error {
 	// atomic/lock of its own beyond that.
 	var lastSchedFailures int
 	if d.samEnabled {
-		sched = sam.New(port, []sam.Target{
+		sched = sam.New(line, []sam.Target{
 			{Reg: [3]byte{0x00, 0x3b, 0x02}, Interval: 10 * time.Second},
 			{Reg: [3]byte{0x00, 0x3b, 0x03}, Interval: 10 * time.Second},
 			{Reg: [3]byte{0x00, 0x3b, 0x05}, Interval: time.Hour},
-			{Reg: [3]byte{0x00, 0x42, 0x02}, Interval: time.Hour},
+			{Reg: [3]byte{0x00, 0x42, 0x02}, Interval: faultEvery},
 		})
 
 		// Amendment A1: the plan only calls sched.Tick after a frame
@@ -286,7 +311,9 @@ func (d *daemon) run(device string) error {
 					// below), so the read-modify-write can't interleave
 					// with the other goroutine's and lose an update.
 					d.schedMu.Lock()
-					sched.Tick(now)
+					if !d.readsPaused() {
+						sched.Tick(now)
+					}
 					fails := sched.Failures()
 					delta := fails - lastSchedFailures
 					lastSchedFailures = fails
@@ -299,7 +326,35 @@ func (d *daemon) run(device string) error {
 		}()
 	}
 
-	dec := bus.NewDecoder(port)
+	if d.writeMode != writeOff {
+		d.schedMu.Lock()
+		d.ctl = samctl.New(line, d.writeMode == writeArmed, d.noteResult)
+		d.schedMu.Unlock()
+		stop, done := make(chan struct{}), make(chan struct{})
+		// Joined before port.Close, for the same reason as the ticker above.
+		defer func() {
+			close(stop)
+			<-done
+			d.schedMu.Lock()
+			d.ctl = nil
+			d.schedMu.Unlock()
+		}()
+		go func() {
+			defer close(done)
+			ticker := time.NewTicker(20 * time.Millisecond)
+			defer ticker.Stop()
+			for {
+				select {
+				case <-stop:
+					return
+				case <-ticker.C:
+					d.tickWrites(line, time.Now())
+				}
+			}
+		}()
+	}
+
+	dec := bus.NewDecoder(line)
 	// lastResyncs mirrors lastSchedFailures for dec.Resyncs(): dec is also
 	// rebuilt fresh on every reconnect, so d.crcResyncs accumulates deltas
 	// across reconnects the same way (review item 3). Only the frame loop
@@ -347,7 +402,7 @@ func (d *daemon) run(device string) error {
 		// protocol.DecodeFaults takes a *time.Location to assemble fault
 		// timestamps in (the plan text predates this parameter); time.Local
 		// matches DecodeFaults' own documented default for a nil loc.
-		if faults, fok := protocol.DecodeFaults(f, time.Local); fok && d.journal != nil {
+		if faults, fok := protocol.DecodeFaults(f, now, time.Local); fok && d.journal != nil {
 			d.journal.NoteFaults(faults, now)
 		}
 		if d.journal != nil {
@@ -359,8 +414,13 @@ func (d *daemon) run(device string) error {
 			// call sites can't race each other into a lost or regressed
 			// sam_failures update.
 			d.schedMu.Lock()
+			if d.ctl != nil {
+				d.ctl.NoteFrame(f, now)
+			}
 			sched.NoteFrame(f, now)
-			sched.Tick(now) // between frames = the natural inter-frame gap
+			if !d.readsPaused() {
+				sched.Tick(now) // between frames = the natural inter-frame gap
+			}
 			fails := sched.Failures()
 			delta := fails - lastSchedFailures
 			lastSchedFailures = fails
```

```diff
diff --git a/deploy/haos-addon/config.yaml b/deploy/haos-addon/config.yaml
--- a/deploy/haos-addon/config.yaml
+++ b/deploy/haos-addon/config.yaml
@@ -1,7 +1,7 @@
 name: infinid
-version: "0.2.0"
+version: "0.3.0"
 slug: infinid
-description: "Carrier Infinity ABCD bus daemon — local decode + MQTT discovery (read-only)"
+description: "Carrier Infinity ABCD bus daemon — local decode + MQTT discovery (read-only unless writes are turned on)"
 arch:
   - aarch64
 startup: services
@@ -20,6 +20,7 @@ options:
   mqtt_password: ""
   zone_names: ""
   sam_reads: false
+  writes: "off"
   capture: true
   capture_max_mb: 1024
 schema:
@@ -29,5 +30,6 @@ schema:
   mqtt_password: password
   zone_names: str
   sam_reads: bool
+  writes: list(off|dry-run|armed)
   capture: bool
   capture_max_mb: int
```

```diff
diff --git a/deploy/haos-addon/run.sh b/deploy/haos-addon/run.sh
--- a/deploy/haos-addon/run.sh
+++ b/deploy/haos-addon/run.sh
@@ -6,6 +6,7 @@ MQTT_BROKER=$(jq -r '.mqtt_broker' "$CONFIG")
 MQTT_USER=$(jq -r '.mqtt_user' "$CONFIG")
 ZONE_NAMES=$(jq -r '.zone_names' "$CONFIG")
 SAM=$(jq -r '.sam_reads' "$CONFIG")
+WRITES=$(jq -r '.writes // "off"' "$CONFIG")
 CAPTURE=$(jq -r '.capture' "$CONFIG")
 CAPTURE_MAX_MB=$(jq -r '.capture_max_mb' "$CONFIG")
 
@@ -20,6 +21,7 @@ set -- -serial "$SERIAL" \
 [ -n "$MQTT_BROKER" ] && set -- "$@" -mqtt-broker "$MQTT_BROKER" -mqtt-user "$MQTT_USER"
 [ -n "$ZONE_NAMES" ] && set -- "$@" -zone-names "$ZONE_NAMES"
 [ "$SAM" = "true" ] && set -- "$@" -sam
+set -- "$@" -write "$WRITES"
 
 # Password travels via env, never argv (visible in process lists).
 INFINID_MQTT_PASS=$(jq -r '.mqtt_password' "$CONFIG")
```

- [ ] **Step 4: Add to `docs/MQTT-CONTRACT.md`,** before "## Devices":

```markdown
## Commands (v2, off by default)

With `-write dry-run` or `-write armed`:

- `infinid/cmd/zone/<zone>/set`: `{"heat": 70}` and/or `{"cool": 78}`, whole °F.
  Add `"hold": true` to hold the zone as well. A hold can't be cleared this way.
  Retained messages, unknown fields and values outside the limits are refused.
- `infinid/cmd/zone/<zone>/result` (not retained): one message per step, with
  `phase` = `dry_run`, `sent`, `acknowledged`, `confirmed`, `failed` or `refused`,
  and `detail` saying why. `confirmed` means the wall control broadcast the new
  value. The wall control's own zone can only reach `acknowledged`.
```

- [ ] **Step 5: Run everything.** `gofmt -l . && go vet ./... && go test ./...` · Expected: no gofmt output, every package `ok`. CI repeats it with `-race`.
- [ ] **Step 6: Check the two-key rule.** `go run ./cmd/infinid -serial x -write armed` · Expected: exits with "-write armed needs -sam".
- [ ] **Step 7: Commit, then open a draft PR.** One fresh reviewer reads the whole branch before it is marked ready. Merging needs the operator's go-ahead.

---

### Task 5: Load the new version on the Pi in dry-run mode

**Needs the operator's go-ahead: it restarts the infinid add-on.** Bus readings pause while it restarts, and the recording changes files. Heating carries on; the wall control runs it.

- [ ] **Step 1: Start a fresh recording.** The current file hit its 8 GB cap on 2026-10-19, so nothing has been recorded since. On the Pi, with the add-on stopped, rename `/share/infinid/capture.jsonl` to `capture-2026-09-28-to-10-19.jsonl`. Delete nothing. Check that at least 20 GB is free first (76 GB on 12-24).
- [ ] **Step 2: Load the new version.** Copy the Pi's three add-on files to a dated backup folder. Compare them with the repo's: `config.yaml` and `run.sh` matched on 12-24, `Dockerfile` didn't, so read that difference before replacing it. Pin `INFINID_REF` to the merge commit, in the repo as well as on the Pi, because the old pin doesn't have this feature. Copy the files over, reload and update the add-on.
- [ ] **Step 3: Set `sam_reads: true` and `writes: dry-run`. Restart the add-on.** Expected in its log: `write: dry-run`, `mqtt: subscribed to infinid/cmd/zone/+/set`, and `fault dates use this clock:` with the correct Eastern time.
- [ ] **Step 4: Check the faults.** Within a minute the event log shows the fault history. Expected: code 172 dated 2026-07-28 09:16, and code 146 dated 08-25 and 08-27. Compare any newer entries with the panel's fault page.
- [ ] **Step 5: Send one dry-run command per zone** (Basement heat 69, Living Room heat 66, Bedrooms heat 67 with cool 78). Expected: three `dry_run` results. Decode each frame and check it byte by byte: zone index 2, 1, 0; flags 04, 04, 0c; every other zone's slot holding its own current setting.
- [ ] **Step 6: Confirm nothing was sent.** The recording has no `op` `0c` frame from `9201`. Leave it a day in dry run. Expected: no new fault, and `sam_failures` rising by no more than a few an hour.

**Gate:** the operator sees the three decoded frames and says go before Task 6.

---

### Task 6: First live write, operator at the wall

**Needs the operator's go-ahead and presence.** Not between 7:00 and 7:30 AM. Every try lowers a heat setting by one degree, so none can start the furnace.

- [ ] **Step 1: Write down** each zone's heat and cool settings from the panel, and whether it shows a hold. Bedrooms' settings are only visible there.
- [ ] **Step 2: Set `writes: armed`, restart, and wait** until each zone's settings are current again.
- [ ] **Step 3: Make up to three tries. Stop at the first that works.**

| Try | Command | Proof |
|---|---|---|
| A | Basement `{"heat": 69}` (one below Step 1's setting) | `confirmed`, and the panel |
| B | The same with `"hold": true` | `confirmed` for the temperature. The hold shows only on the panel: check all three zones, because the hold field covers every zone and ours sets only Basement's bit |
| C | Bedrooms, one degree lower, sent with its current cool setting | The panel only; the result stops at `acknowledged` |

Read each result before the next try:

| What happens | What it means | Next |
|---|---|---|
| The new value shows, other zones unchanged | Writes work | Step 4 |
| `failed`, "accepted, but ... never showed" | It heard us and ignored us | Next try |
| `failed`, "no answer" after 3 sends | It doesn't answer us | Next try |
| `failed`, "rejected" | It refused, with a code | Record the code. Next try |
| Another zone changed | It reads the zone byte differently | Stop. Restore at the panel |
| New fault, alarm, or the panel objects | We upset it | Stop. `writes: off`, restart, watch the panel |

If all three fail, stop. See "If the wall control ignores the write".

- [ ] **Step 4: Put the zone back** the same way. This one may start the furnace, as any setting change at the wall would. If try B set a hold that wasn't there in Step 1, clear it at the panel.
- [ ] **Step 5: Repeat for the zones not yet tested,** using the form that worked.
- [ ] **Step 6: See whether Bedrooms has become readable.** Look at the `3B03` replies in the recording. If they now hold real settings, the control has accepted us.
- [ ] **Step 7: Check that it sticks.** Leave Basement one degree lower overnight. No schedule is running, so it should still be there in the morning.
- [ ] **Step 8: Unplug test.** Pull the USB adapter for ten minutes. Expected: panel normal, no new fault, furnace answers a one-degree change at the wall. Plug it back in.
- [ ] **Step 9: Set `writes: dry-run`, restart,** and write the session up in `docs/experiments/`. Nothing stays armed until the room controller is ready for Basement.

---

## If the wall control ignores the write

The likely reason is that the wall control hasn't registered us as an accessory. infinitESP's fix is to run the control's installer setup. Before anyone does that, the operator should know:

- It is a dealer menu. On a zoned system the setup includes a duct check, and infinitESP warns that heating and cooling stop while one runs.
- infinid would first have to answer the control's identity questions as an accessory, which it can't do today. That is new code and its own review.
- It changes the control's own configuration, so the earlier "nothing but a zone setting" boundary moves.
- Reports are mixed: one owner's control registered after one missing answer was added, another's completed setup and still didn't list the device.

**Nobody runs the installer setup until the operator has seen the test results and decided.** Asked in advance on 2026-12-24, the operator first said never, then "Not final, we need to test".

## Not in this plan

- **Home Assistant climate entities, clearing a hold, mode, fan.** Later stages of the spec.
- **Room control itself:** wall overrides, alerts, and what happens after an outage. Those rules are in the room controller's own design. With no command, infinid leaves every setting alone.
