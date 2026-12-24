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

// setpoints returns a zone's settings as last broadcast by the wall control,
// -1 for one never seen. fresh is false if either is missing or stale.
func setpoints(zone map[string]state.Field) (heat, cool int, fresh bool) {
	heat, cool = -1, -1
	h, hok := zone["heat_setpoint"]
	c, cok := zone["cool_setpoint"]
	if hok {
		heat = int(h.Value)
	}
	if cok {
		cool = int(c.Value)
	}
	return heat, cool, hok && cok && !h.Stale && !c.Stale
}

// plausible reports whether both values could be real thermostat settings.
func plausible(heat, cool int) bool {
	return heat >= 40 && heat <= 99 && cool >= 40 && cool <= 99
}

// Encode builds the write frame for cmd, or says why it will not.
//
// The wall control applies only the flagged fields of the named zone. The
// other temperature slots are still filled: with what the bus last showed for
// that zone, however old, or with this command's own values if it never showed
// anything believable.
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
	heat, cool, seen := setpoints(zone)
	if cmd.Zone == 1 {
		// The wall control's own zone never broadcasts setpoints. Its damper
		// is the only live sign of it.
		if d, ok := zone["damper_position"]; !ok || d.Stale {
			return refuse("zone 1 damper has not been seen recently")
		}
	} else if !seen {
		return refuse("zone %d settings have not been seen recently", cmd.Zone)
	}
	if seen && !plausible(heat, cool) {
		return refuse("zone %d shows heat %d and cool %d, which can't be right", cmd.Zone, heat, cool)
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
		h, c, _ := setpoints(snap.Zones[z])
		if z == cmd.Zone || !plausible(h, c) {
			h, c = heat, cool
		}
		p[offHeat+z-1], p[offCool+z-1] = byte(h), byte(c)
	}
	return bus.Frame{Dst: bus.DevWallControl, Src: bus.DevSAM, Op: bus.OpWrite,
		Data: append([]byte{0x00, 0x3b, 0x03}, p...)}, nil
}
