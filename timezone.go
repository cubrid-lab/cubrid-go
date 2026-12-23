package cubrid

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// locations caches time.LoadLocation by region name, so a result set does not
// read the zone database once per cell.
var locations sync.Map

// undecodableValue stands for a row value whose bytes are well formed but
// cannot be turned into a Go value. rows.Next reports the reason as an error.
type undecodableValue string

// parseZoned reads a time-zone-aware value: the date and time fields (with
// milliseconds for the DATETIME types) followed by the zone text. The fields
// are the wall-clock time in that zone.
func (r *PacketReader) parseZoned(milliseconds bool) interface{} {
	var wall time.Time
	if milliseconds {
		wall = r.parseDatetime()
	} else {
		wall = r.parseTimestamp()
	}
	zone := r.parseNullTermString(r.bytesRemaining())
	if r.err != nil {
		return nil
	}
	t, err := inZone(wall, zone)
	if err != nil {
		return undecodableValue(err.Error())
	}
	return t
}

// inZone places wall (whose own location is ignored) in zone, which the
// server writes as an offset ("+09:00") or as a region name with an optional
// abbreviation ("Asia/Seoul KST").
func inZone(wall time.Time, zone string) (time.Time, error) {
	name, abbreviation, _ := strings.Cut(strings.TrimSpace(zone), " ")
	at := func(loc *time.Location) time.Time {
		return time.Date(wall.Year(), wall.Month(), wall.Day(),
			wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), loc)
	}
	if strings.HasPrefix(name, "+") || strings.HasPrefix(name, "-") {
		parsed, err := time.Parse("-07:00", name)
		if err != nil {
			// The server adds seconds for offsets that have them.
			parsed, err = time.Parse("-07:00:00", name)
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("unrecognized time zone %q", zone)
		}
		_, offset := parsed.Zone()
		return at(time.FixedZone(name, offset)), nil
	}
	loc, ok := locations.Load(name)
	if !ok {
		loaded, err := time.LoadLocation(name)
		if err != nil || name == "" {
			return time.Time{}, fmt.Errorf("unknown time zone %q (import time/tzdata if the system has no zone database)", zone)
		}
		loc, _ = locations.LoadOrStore(name, loaded)
	}
	t := at(loc.(*time.Location))
	// When clocks are set back, a wall-clock time happens twice; the
	// abbreviation says which of the two the server meant.
	if got, _ := t.Zone(); abbreviation != "" && got != abbreviation {
		for _, shift := range []time.Duration{-time.Hour, time.Hour, -30 * time.Minute, 30 * time.Minute} {
			other := t.Add(shift)
			if got, _ := other.Zone(); got == abbreviation && other.Hour() == wall.Hour() && other.Minute() == wall.Minute() {
				return other, nil
			}
		}
	}
	return t, nil
}
