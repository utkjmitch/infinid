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
