package phone

import "strings"

// displayPhone shows an E.164 number for people: a North American number reads
// as (555) 555-0100; any other number keeps its readable +country form.
func displayPhone(e164 string) string {
	local, ok := strings.CutPrefix(e164, "+1")
	if !ok || len(local) != ten || strings.Trim(local, "0123456789") != "" {
		return e164
	}
	area, rest := local[:two+one], local[two+one:]
	return "(" + area + ") " + rest[:two+one] + "-" + rest[two+one:]
}

// contactName is the name a person sees for a core contact.
func contactName(c coreContact) string {
	for _, name := range []string{c.FullName, strings.TrimSpace(c.GivenName + " " + c.FamilyName), c.OrganizationName} {
		if strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
	}
	return ""
}

// coreContact is the part of a core contact the call screens name.
type coreContact struct {
	ID               string `json:"id"`
	FullName         string `json:"full_name"`
	GivenName        string `json:"given_name"`
	FamilyName       string `json:"family_name"`
	OrganizationName string `json:"organization_name"`
}
