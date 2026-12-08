package phone

import (
	"testing"
	"time"
)

// Provider times pass through in any ISO 8601 form. A time with no zone is UTC,
// as Unified stored it; none is dropped, since a dropped start hides the call's
// time on every screen and stops click-to-call pairing.
func TestProviderTimeForms(t *testing.T) {
	want := time.Date(2026, time.March, 8, 14, 30, 5, 0, time.UTC)
	for _, raw := range []string{
		"2026-03-08T14:30:05Z",
		"2026-03-08T08:30:05-06:00",
		"2026-03-08T08:30:05-0600",
		"2026-03-08T14:30:05.000+0000",
		"2026-03-08T14:30:05+00",
		"2026-03-08 14:30:05Z",
		"2026-03-08 14:30:05+00",
		"2026-03-08T14:30:05",
		"2026-03-08 14:30:05",
		" 2026-03-08T14:30:05Z ",
	} {
		got, ok := parseProviderTime(raw)
		if !ok || !got.Equal(want) {
			t.Errorf("%q: got %v %v, want %v", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", "yesterday", "2026-13-40T99:00:00Z"} {
		if _, ok := parseProviderTime(raw); ok {
			t.Errorf("%q parsed", raw)
		}
	}
}
