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
