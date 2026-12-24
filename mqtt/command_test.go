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

func TestCheckZoneNames(t *testing.T) {
	for _, bad := range [][]string{{"den", "den"}, {"zone_2", "den"}} {
		if CheckZoneNames(bad) == nil {
			t.Errorf("%v accepted: a command could reach the wrong zone", bad)
		}
	}
	for _, good := range [][]string{nil, {"bedrooms", "living_room", "basement"}, {"zone_1", "den"}} {
		if err := CheckZoneNames(good); err != nil {
			t.Errorf("%v: %v", good, err)
		}
	}
}
