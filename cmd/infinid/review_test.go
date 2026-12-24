package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The add-on image has no time zone files. Without the embedded copy,
// time.Local is UTC there and fault dates move by a day every evening.
func TestTimeZonesAreEmbedded(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Skip("no go tool here")
	}
	if !strings.Contains(string(out), "time/tzdata") {
		t.Error("time/tzdata is not linked in")
	}
}

func TestBusIsNotIdleWhileWeAreNotReading(t *testing.T) {
	_, tp, _ := writeRig(true)
	later := time.Now().Add(time.Minute)
	if got := tp.lastByte(later); later.Sub(got) < time.Second {
		t.Errorf("waiting in Read for a minute, but last byte = %v", got)
	}
	tp.port.Write([]byte{1}) // a byte arrives; the loop goes off to handle it
	tp.Read(make([]byte, 1))
	if got := tp.lastByte(later); !got.Equal(later) {
		t.Error("bus called idle while nobody was reading it")
	}
}

func TestReadsWaitAfterAWrite(t *testing.T) {
	d, tp, _ := writeRig(true)
	now := time.Now()
	if d.readsPaused(tp, now.Add(time.Minute)) {
		t.Error("paused with nothing sent")
	}
	tp.Write([]byte{1})
	if !d.readsPaused(tp, time.Now().Add(time.Second)) {
		t.Error("a read may follow our transmission within 2 s")
	}
	d.ctl = nil
	if d.readsPaused(tp, time.Now()) {
		t.Error("reads must not change when writes are off")
	}
}
