package mqtt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/utkjmitch/infinid/samctl"
)

// ZoneSlug is the name a zone goes by in topics and entity ids.
func ZoneSlug(names []string, z int) string {
	if z >= 1 && z <= len(names) && names[z-1] != "" {
		return names[z-1]
	}
	return fmt.Sprintf("zone_%d", z)
}

// CheckZoneNames refuses names that would let one topic mean two zones.
func CheckZoneNames(names []string) error {
	seen := map[string]int{}
	for z := 1; z <= 8; z++ {
		slug := ZoneSlug(names, z)
		var n int
		if _, err := fmt.Sscanf(slug, "zone_%d", &n); err == nil && n != z {
			return fmt.Errorf("zone %d is called %q", z, slug)
		}
		if first, ok := seen[slug]; ok {
			return fmt.Errorf("zones %d and %d are both called %q", first, z, slug)
		}
		seen[slug] = z
	}
	return nil
}

// CommandFilter is the subscription that carries every zone command.
func CommandFilter(base string) string { return base + "/cmd/zone/+/set" }

// ResultTopic is where the outcome of a zone's commands is published.
func ResultTopic(base string, names []string, zone int) string {
	return fmt.Sprintf("%s/cmd/zone/%s/result", base, ZoneSlug(names, zone))
}

// ParseCommand turns one message into a command. The payload is
// {"heat": 70} and/or {"cool": 78}, plus {"hold": true} to hold the zone too;
// anything else in it is an error, including an attempt to clear a hold.
//
// A retained message is refused. The broker replays those on every
// reconnect, so an old one would change the thermostat out of nowhere.
func ParseCommand(base string, names []string, topic string, payload []byte, retained bool) (samctl.Command, error) {
	var cmd samctl.Command
	slug, ok := strings.CutPrefix(topic, base+"/cmd/zone/")
	slug, ok2 := strings.CutSuffix(slug, "/set")
	if !ok || !ok2 {
		return cmd, fmt.Errorf("not a command topic: %q", topic)
	}
	for z := 1; z <= 8; z++ {
		if ZoneSlug(names, z) == slug {
			cmd.Zone = z
		}
	}
	if cmd.Zone == 0 {
		return cmd, fmt.Errorf("no zone is called %q", slug)
	}
	if retained {
		return cmd, errors.New("retained commands are refused")
	}
	var in struct {
		Heat *int  `json:"heat"`
		Cool *int  `json:"cool"`
		Hold *bool `json:"hold"`
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return cmd, fmt.Errorf("bad command: %w", err)
	}
	if dec.More() {
		return cmd, errors.New("bad command: more than one value")
	}
	for _, v := range []*int{in.Heat, in.Cool} {
		if v != nil && *v == 0 {
			return cmd, errors.New("bad command: 0 is not a temperature")
		}
	}
	if in.Hold != nil {
		if !*in.Hold {
			return cmd, errors.New("bad command: a hold is cleared at the wall")
		}
		cmd.Hold = true
	}
	if in.Heat != nil {
		cmd.Heat = *in.Heat
	}
	if in.Cool != nil {
		cmd.Cool = *in.Cool
	}
	return cmd, nil
}
