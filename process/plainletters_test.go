package process

import (
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The names for the Switch lose no letter: one with an accent they do not keep goes without it.
func TestSafeNameKeepsEveryLetter(t *testing.T) {
	for name, want := range map[string]string{
		"L'Épée":               "L'Epée",
		"ÉPÉE":                 "EPEE",
		"À la carte, ça va":    "A la carte, ca va",
		"Über Größe":           "Uber Grosse",
		"El ñandú":             "El nandú",
		"Œuvre, œuf, Æther":    "OEuvre, oeuf, AEther",
		"Smørrebrød":           "Smorrebrod",
		"Zażółć":               "Zazólc",
		"Pokémon Legends":      "Pokémon Legends",
		"áéíóú":                "áéíóú",
		"Pokémon™: Let’s Go":   "Pokémon Lets Go",
		"GOLDORAK – Le Festin": "GOLDORAK  Le Festin",
		// letters of another alphabet have no plain one
		"Йод":   "",
		"ōkami": "okami",
	} {
		if got := safeName(name); got != want {
			t.Errorf("%q is %q, want %q", name, got, want)
		}
	}
	data := map[string]string{settings.TEMPLATE_TITLE_NAME: "Légendes – L'Épée", settings.TEMPLATE_TITLE_ID: "0100000000010000"}
	if got := applyTemplate(data, nameStyle{safe: true}, "{TITLE_NAME} [{TITLE_ID}]", 0); got != "Légendes L'Epée [0100000000010000]" {
		t.Errorf("the name of a file: %q", got)
	}
	// without the names for the Switch every letter stays as it is
	if got := applyTemplate(data, nameStyle{}, "{TITLE_NAME}", 0); got != "Légendes – L'Épée" {
		t.Errorf("not for the Switch: %q", got)
	}
}
