package protocol

import (
	"encoding/hex"
	"testing"
	"time"
)

var noon = time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)

// The one real 4202 reply (2026-08-28 14:58 EDT), register bytes removed.
const reply0828 = "20520f1f024e82" + "92520f1f024e03" + "01520f1f024e83" + "20521703024c81" +
	"03520f1f024e84" + "92521107024c01" + "01521107024c81" + "20521107024c81" +
	"a1200f35024182" + "ac200910023081" + "024f"

func TestFaultsFromTheRealReply(t *testing.T) {
	edt := time.FixedZone("EDT", -4*3600)
	p, err := hex.DecodeString(reply0828)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 8, 28, 14, 58, 36, 0, edt)
	faults, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), at, edt)
	if !ok || len(faults) != 10 {
		t.Fatalf("ok=%v, %d faults, want 10", ok, len(faults))
	}
	for i, want := range map[int]struct {
		code, count int
		src         byte
		when        string
	}{
		1: {146, 3, 0x52, "2026-08-27 15:31"}, // incident record: 08-27
		5: {146, 1, 0x52, "2026-08-25 17:07"}, // incident record: 08-25
		9: {172, 1, 0x20, "2026-07-28 09:16"}, // panel page, photographed 08-13
	} {
		f := faults[i]
		if f.Code != want.code || f.Count != want.count || f.Source != want.src ||
			f.Time.Format("2006-01-02 15:04") != want.when {
			t.Errorf("entry %d = %+v, want %+v", i, f, want)
		}
	}
	// Read the next day: the counter has moved on by one, the dates must not.
	p[71]++
	next, _ := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p), at.AddDate(0, 0, 1), edt)
	if !next[9].Time.Equal(faults[9].Time) {
		t.Errorf("date moved overnight: %v then %v", faults[9].Time, next[9].Time)
	}
	// Around midnight the two clocks can be on different days.
	if _, ok := DecodeFaults(samFrame([]byte{0x00, 0x42, 0x02}, p),
		time.Date(2026, 8, 28, 23, 57, 0, 0, edt), edt); ok {
		t.Error("a reply at 23:57 must not be dated")
	}
}
