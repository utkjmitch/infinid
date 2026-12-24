package samctl

import (
	"strings"
	"testing"
	"time"

	"github.com/utkjmitch/infinid/state"
)

func (r *rig) last() Result { return r.got[len(r.got)-1] }

func (r *rig) run(d time.Duration) {
	for end := r.now.Add(d); r.now.Before(end); {
		r.tick(time.Second)
	}
}

func TestQueuedCommandExpires(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 2, Heat: 66}, r.now)
	r.tick(time.Second)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.run(5 * time.Minute) // zone 2 never gets an answer
	if r.sends() != 3 {
		t.Errorf("%d sends, want zone 2's three and nothing late for zone 3", r.sends())
	}
	for _, x := range r.got {
		if x.Zone == 3 && x.Phase == Refused && strings.Contains(x.Detail, "too long") {
			return
		}
	}
	t.Errorf("zone 3 never reported: %+v", r.got)
}

func TestPersonAtTheWallBeatsAQueuedCommand(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 2, Heat: 66}, r.now)
	r.tick(time.Second)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.tick(time.Second)
	r.show(3, 74) // someone turns it up while zone 3 waits
	r.show(2, 66) // zone 2 is done
	r.run(20 * time.Second)
	if r.sends() != 1 || r.last().Zone != 3 || r.last().Phase != Refused {
		t.Errorf("%d sends, last %+v", r.sends(), r.last())
	}
}

func TestCorrectionStopsTheOldCommand(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 3, Heat: 75}, r.now)
	r.tick(time.Second)
	r.c.Submit(Command{Zone: 3, Heat: 68}, r.now)
	r.run(40 * time.Second)
	b, heats := r.wire.Bytes(), []byte{}
	for ; len(b) > 0; b = b[163:] {
		heats = append(heats, b[8+3+offHeat+2])
	}
	if len(heats) < 2 || heats[0] != 75 || heats[1] != 68 {
		t.Errorf("heats sent = %v, want one 75 and then 68", heats)
	}
	if r.got[1].Phase != Failed || !strings.Contains(r.got[1].Detail, "newer") {
		t.Errorf("old command ended as %+v", r.got[1])
	}
}

// Our own earlier change to the zone isn't a person at the wall.
func TestOwnChangeDoesNotBlockTheNextCommand(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.tick(time.Second)
	r.c.Submit(Command{Zone: 3, Heat: 68}, r.now)
	r.tick(time.Second)
	r.show(3, 69) // the first one lands late
	r.run(35 * time.Second)
	if r.last().Phase != Sent || r.last().Heat != 68 {
		t.Errorf("last = %+v, want 68 sent", r.last())
	}
}

func TestAlreadyAtTheValueIsNotConfirmed(t *testing.T) {
	r := newRig(true) // zone 3 shows 70
	r.c.Submit(Command{Zone: 3, Heat: 70, Hold: true}, r.now)
	r.tick(time.Second)
	r.now = r.now.Add(5 * time.Second)
	r.show(3, 70) // the routine rebroadcast
	r.tick(time.Second)
	if strings.Contains(r.phases(), "confirmed") {
		t.Fatal("confirmed without any answer")
	}
	r.c.NoteFrame(ack(), r.now)
	r.tick(time.Second)
	if r.last().Phase != Acknowledged || !strings.Contains(r.last().Detail, "hold") {
		t.Errorf("last = %+v", r.last())
	}
}

func TestConfirmedHoldSaysTheHoldIsUnseen(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 3, Heat: 69, Hold: true}, r.now)
	r.tick(time.Second)
	r.now = r.now.Add(time.Second)
	r.show(3, 69)
	r.tick(time.Second)
	if r.last().Phase != Confirmed || !strings.Contains(r.last().Detail, "hold") {
		t.Errorf("last = %+v", r.last())
	}
}

func TestEveryZoneGetsATurnAndReadsGetARest(t *testing.T) {
	r := newRig(true)
	sent, busy := map[int]bool{}, 0
	for i := 0; i < 3600; i++ {
		if i%60 == 0 {
			r.c.Submit(Command{Zone: 1, Heat: 66, Cool: 78}, r.now)
			r.c.Submit(Command{Zone: 2, Heat: 66}, r.now)
			r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
		}
		r.tick(time.Second)
		if r.c.Busy() {
			busy++
		}
	}
	for _, x := range r.got {
		if x.Phase == Sent {
			sent[x.Zone] = true
		}
	}
	if len(sent) != 3 {
		t.Errorf("zones sent = %v, want all three", sent)
	}
	if busy > 3000 {
		t.Errorf("busy %d of 3600 s: SAM reads starve", busy)
	}
}

func TestAbortReportsEverything(t *testing.T) {
	r := newRig(true)
	r.c.Submit(Command{Zone: 2, Heat: 66}, r.now)
	r.tick(time.Second)
	r.c.Submit(Command{Zone: 3, Heat: 69}, r.now)
	r.c.Abort("the bus closed", r.now)
	if r.phases() != "sent failed failed" || r.c.Busy() {
		t.Errorf("phases = %s", r.phases())
	}
	r.run(time.Minute)
	if r.sends() != 1 {
		t.Error("sent after the abort")
	}
}

func TestOddValuesFromOtherZones(t *testing.T) {
	zero := house()
	zero.Zones[2]["heat_setpoint"] = fld(0)
	f, err := Encode(Command{Zone: 3, Heat: 69}, zero)
	if err != nil || f.Data[3+offHeat+1] == 0 {
		t.Errorf("zone 2 slot = 0 (err %v)", err)
	}
	stale := house()
	stale.Zones[2]["heat_setpoint"] = state.Field{Value: 67, TS: t0, Stale: true}
	if f, _ := Encode(Command{Zone: 3, Heat: 69}, stale); f.Data[3+offHeat+1] != 67 {
		t.Errorf("zone 2 slot = %d, want its last broadcast 67", f.Data[3+offHeat+1])
	}
	own := house()
	own.Zones[3]["heat_setpoint"] = fld(0)
	if _, err := Encode(Command{Zone: 3, Cool: 78}, own); err == nil {
		t.Error("wrote to a zone whose own heat reads 0")
	}
}
