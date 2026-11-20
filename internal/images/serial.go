package images

import (
	"strconv"
	"strings"
	"time"
)

// Serial identifies one build of an artifact. Canonical object names spell it
// as YYYYMMDD or YYYYMMDD-X, where X is the build number within the day. The
// source tree spells the build counter with a dot (YYYYMMDD.X); ParseSerial
// accepts both spellings and String always emits the canonical hyphen form.
type Serial struct {
	Date  time.Time // build date, midnight UTC
	Build int       // 0 means no suffix
}

// ParseSerial parses a serial in canonical (YYYYMMDD, YYYYMMDD-X) or legacy
// (YYYYMMDD, YYYYMMDD.X) spelling. A build counter of zero is normalised to no
// suffix.
func ParseSerial(s string) (Serial, bool) {
	if s == "" {
		return Serial{}, false
	}
	datePart, buildPart := s, ""
	hasBuild := false
	if i := strings.IndexAny(s, "-."); i >= 0 {
		datePart, buildPart = s[:i], s[i+1:]
		hasBuild = true
	}
	if len(datePart) != 8 || !allDigits(datePart) {
		return Serial{}, false
	}
	date, err := time.Parse("20060102", datePart)
	if err != nil {
		return Serial{}, false
	}
	build := 0
	if hasBuild {
		if buildPart == "" || !allDigits(buildPart) {
			return Serial{}, false
		}
		n, err := strconv.Atoi(buildPart)
		if err != nil {
			return Serial{}, false
		}
		build = n
	}
	return Serial{Date: date, Build: build}, true
}

// DateSerial returns the serial date of t: the calendar day in UTC with no
// build suffix.
func DateSerial(t time.Time) Serial {
	year, month, day := t.UTC().Date()
	return Serial{Date: time.Date(year, month, day, 0, 0, 0, 0, time.UTC)}
}

// String renders the serial in canonical spelling.
func (s Serial) String() string {
	if s.Date.IsZero() {
		return ""
	}
	out := s.Date.Format("20060102")
	if s.Build > 0 {
		out += "-" + strconv.Itoa(s.Build)
	}
	return out
}

// IsZero reports whether the serial carries no build date.
func (s Serial) IsZero() bool { return s.Date.IsZero() && s.Build == 0 }

// Compare orders serials by date and then build number.
func (s Serial) Compare(o Serial) int {
	if c := s.Date.Compare(o.Date); c != 0 {
		return c
	}
	switch {
	case s.Build < o.Build:
		return -1
	case s.Build > o.Build:
		return 1
	}
	return 0
}
