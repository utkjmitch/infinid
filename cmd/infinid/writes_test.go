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
	tp.Read(make([]byte, 1)) // nothing there: now listening
	d.ctl = samctl.New(tp, armed, d.noteResult)
	return d, tp, &port
}

func TestCommandToDryRunFrame(t *testing.T) {
	d, tp, port := writeRig(false)
	d.handleCommand("infinid/cmd/zone/basement/set", []byte(`{"heat":69}`), false)
	d.tickWrites(tp, time.Now().Add(30*time.Second))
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
	d.tickWrites(tp, time.Now().Add(30*time.Second))
	if port.Len() != 163 || !d.readsPaused(tp, time.Now()) {
		t.Fatalf("%d bytes sent, paused=%v", port.Len(), d.readsPaused(tp, time.Now()))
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
