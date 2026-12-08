package phone

import "testing"

// Call screens show numbers the way people read them, not raw E.164.
func TestDisplayPhone(t *testing.T) {
	for in, want := range map[string]string{
		"+15555550100":  "(555) 555-0100",
		"+442079460958": "+442079460958",
		"+1555555010":   "+1555555010",
		"+1555555010x":  "+1555555010x",
		"":              "",
	} {
		if got := displayPhone(in); got != want {
			t.Errorf("displayPhone(%q) = %q, want %q", in, got, want)
		}
	}
	if got := contactName(coreContact{GivenName: "Avery", FamilyName: "Sample"}); got != "Avery Sample" {
		t.Errorf("contactName = %q", got)
	}
	if got := contactName(coreContact{FullName: "Avery Sample", GivenName: "X"}); got != "Avery Sample" {
		t.Errorf("contactName prefers full_name: %q", got)
	}
	if got := contactName(coreContact{OrganizationName: "Example Law LLC"}); got != "Example Law LLC" {
		t.Errorf("contactName organization: %q", got)
	}
}
