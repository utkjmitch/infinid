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
			"heat_setpoint": {Value: float64(55+rng.Intn(20)) * float64(min(1, rng.Intn(10))), TS: r.now, Stale: rng.Intn(5) == 0},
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
