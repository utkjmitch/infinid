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
	lastRx atomic.Pointer[time.Time] // when the bus was last known busy
	lastTx atomic.Pointer[time.Time]
	// reading is true while someone is waiting for the next byte. While nobody
	// is, bytes can pile up unseen, so the bus must not be called idle.
	reading atomic.Bool
}

func newTap(port io.ReadWriter, rec *capture.Recorder) *tap {
	t := &tap{port: port, rec: rec}
	now := time.Now()
	t.lastRx.Store(&now)
	t.lastTx.Store(&now)
	return t
}

func (t *tap) Read(p []byte) (int, error) {
	if !t.reading.Load() {
		now := time.Now()
		t.lastRx.Store(&now)
		t.reading.Store(true)
	}
	n, err := t.port.Read(p)
	if n > 0 {
		t.reading.Store(false)
	}
	return n, err
}

// lastByte is when the bus was last known busy: now, if nobody is listening.
func (t *tap) lastByte(now time.Time) time.Time {
	if !t.reading.Load() {
		return now
	}
	return *t.lastRx.Load()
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
		d.ctl.Tick(now, t.lastByte(now), d.snapshotNow)
	}
}

// readsPaused: while a write is being followed, SAM reads wait, so an answer
// can only be the answer to the write. They also wait 2 s after anything we
// transmit. Callers hold schedMu.
func (d *daemon) readsPaused(t *tap, now time.Time) bool {
	return d.ctl != nil && (d.ctl.Busy() || now.Sub(*t.lastTx.Load()) < 2*time.Second)
}
