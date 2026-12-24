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
	maxWait        = time.Minute      // an unsent command older than this is dropped
	restAfter      = 5 * time.Second  // bus left to SAM reads after a command
	restAfterFail  = 30 * time.Second // longer after a failure: time to read the fault table
)

// Phase is where a command got to.
type Phase string

const (
	DryRun       Phase = "dry_run"      // built and logged, not sent
	Sent         Phase = "sent"         // on the wire
	Acknowledged Phase = "acknowledged" // accepted, but the bus can't show whether it was applied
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
	already  bool // the zone showed these values before the send
}

// queued is a command that has not been sent yet.
type queued struct {
	cmd        Command
	at         time.Time
	looked     bool // heat and cool below were read
	heat, cool int  // what the zone showed when the command came in, -1 = nothing
}

// Controller sends one command at a time and follows it to an outcome.
// It is not safe for concurrent use: the daemon holds one lock around it.
type Controller struct {
	w       io.Writer
	armed   bool
	report  func(Result) // must not block
	waiting [9]*queued   // newest command per zone
	lastCmd [9]time.Time
	sent    [9]Command // last command put on the wire
	turn    int        // zone after which the next search starts
	rest    time.Time  // nothing new is sent before this
	cur     *inflight
}

// New builds a controller. Unless armed it never touches w.
func New(w io.Writer, armed bool, report func(Result)) *Controller {
	return &Controller{w: w, armed: armed, report: report}
}

// Busy reports whether a sent command is still being followed.
func (c *Controller) Busy() bool { return c.cur != nil }

// Submit queues cmd. A newer command for the same zone replaces an older one,
// and stops it if it is already being sent. Repeating the command being
// followed changes nothing.
func (c *Controller) Submit(cmd Command, now time.Time) {
	if cmd.Zone < 1 || cmd.Zone > 8 {
		c.tell(cmd, Refused, fmt.Sprintf("zone %d does not exist", cmd.Zone), nil, now)
		return
	}
	if c.cur != nil && c.cur.cmd.Zone == cmd.Zone {
		if c.cur.cmd == cmd {
			return
		}
		c.finish(Failed, "replaced by a newer command", restAfter, now)
	}
	c.waiting[cmd.Zone] = &queued{cmd: cmd, at: now}
}

// Abort ends everything, sent or waiting, and says so.
func (c *Controller) Abort(reason string, now time.Time) {
	if c.cur != nil {
		c.finish(Failed, reason, restAfterFail, now)
	}
	for z, q := range c.waiting {
		if q != nil {
			c.waiting[z] = nil
			c.tell(q.cmd, Failed, reason, nil, now)
		}
	}
}

func (c *Controller) tell(cmd Command, p Phase, detail string, wire []byte, now time.Time) {
	c.report(Result{Zone: cmd.Zone, Phase: p, Heat: cmd.Heat, Cool: cmd.Cool,
		Detail: detail, Frame: fmt.Sprintf("%x", wire), At: now})
}

func (c *Controller) finish(p Phase, detail string, rest time.Duration, now time.Time) {
	if c.cur.cmd.Hold && (p == Confirmed || p == Acknowledged) {
		if detail != "" {
			detail += "; "
		}
		detail += "the hold can't be seen on the bus, check the panel"
	}
	c.tell(c.cur.cmd, p, detail, nil, now)
	c.cur, c.rest = nil, now.Add(rest)
}

// look notes what each newly waiting command's zone shows, and drops commands
// that have waited too long to still be wanted.
func (c *Controller) look(now time.Time, snapshot func() state.Snapshot) {
	for z, q := range c.waiting {
		if q == nil {
			continue
		}
		if !q.looked {
			q.heat, q.cool, _ = setpoints(snapshot().Zones[z])
			q.looked = true
		}
		if now.Sub(q.at) > maxWait {
			c.waiting[z] = nil
			c.tell(q.cmd, Refused, "waited too long for its turn; send it again if it is still wanted", nil, now)
		}
	}
}

// changedByHand reports whether the zone's settings moved while q waited, to
// something other than what we last sent.
func (c *Controller) changedByHand(q *queued, snap state.Snapshot) bool {
	heat, cool, _ := setpoints(snap.Zones[q.cmd.Zone])
	ours := c.sent[q.cmd.Zone]
	return heat != q.heat && q.heat >= 0 && heat != ours.Heat ||
		cool != q.cool && q.cool >= 0 && cool != ours.Cool
}

// Tick moves things along. lastByte is when the bus was last heard.
func (c *Controller) Tick(now, lastByte time.Time, snapshot func() state.Snapshot) {
	c.look(now, snapshot)
	quiet := now.Sub(lastByte) >= quietBefore
	if c.cur != nil {
		age := now.Sub(c.cur.first)
		switch {
		case c.cur.cmd.Zone == 1 && c.cur.acked:
			c.finish(Acknowledged, "accepted; this zone's setting is not visible on the bus", restAfter, now)
		case c.cur.already && c.cur.acked:
			c.finish(Acknowledged, "accepted; the zone already had this setting", restAfter, now)
		case !c.cur.already && matches(c.cur, snapshot()):
			c.finish(Confirmed, "", restAfter, now)
		case age >= confirmTimeout && c.cur.acked:
			c.finish(Failed, "accepted, but the wall control never showed the new value", restAfterFail, now)
		case age >= confirmTimeout:
			c.finish(Failed, "no answer from the wall control", restAfterFail, now)
		case !c.cur.acked && c.cur.attempts < maxAttempts && quiet && now.Sub(c.cur.last) >= ackWait:
			c.send(now)
		}
		return
	}
	if !quiet || now.Before(c.rest) {
		return
	}
	for i := 1; i <= 8; i++ {
		z := (c.turn+i-1)%8 + 1
		q := c.waiting[z]
		if q == nil || !c.lastCmd[z].IsZero() && now.Sub(c.lastCmd[z]) < minInterval {
			continue
		}
		c.waiting[z] = nil
		c.turn = z
		snap, cmd := snapshot(), q.cmd
		if c.changedByHand(q, snap) {
			c.tell(cmd, Refused, "the zone's setting changed while this waited", nil, now)
			return
		}
		f, err := Encode(cmd, snap)
		if err != nil {
			c.tell(cmd, Refused, err.Error(), nil, now)
			return
		}
		c.lastCmd[z] = now
		wire := f.Encode()
		if !c.armed {
			c.tell(cmd, DryRun, "", wire, now)
			return
		}
		heat, cool, _ := setpoints(snap.Zones[z])
		c.cur = &inflight{cmd: cmd, wire: wire, first: now,
			already: (cmd.Heat == 0 || cmd.Heat == heat) && (cmd.Cool == 0 || cmd.Cool == cool)}
		c.sent[z] = cmd
		c.send(now)
		return
	}
}

func (c *Controller) send(now time.Time) {
	c.cur.attempts++
	c.cur.last = now
	if _, err := c.w.Write(c.cur.wire); err != nil {
		c.finish(Failed, "serial write: "+err.Error(), restAfterFail, now)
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
		c.finish(Failed, fmt.Sprintf("the wall control rejected it (%x)", f.Data), restAfterFail, now)
	case f.Op == bus.OpAck06 && len(f.Data) == 1 && f.Data[0] == 0:
		c.cur.acked = true
	}
}
