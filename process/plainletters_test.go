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
		"Pokémon™: Let’s Go":   "Pokémon Let's Go",
		"GOLDORAK – Le Festin": "GOLDORAK - Le Festin",
		// every dash is a hyphen, every apostrophe a plain one, every space a space
		"Sky\u2010Bees\u2011a\u2012b\u2013c\u2014d\u2015e\u2212f":    "Sky-Bees-a-b-c-d-e-f",
		"Bee\u2019s \u2018N \u201bem, \u201aHoney\u2018, Let\u00b4s": "Bee's 'N 'em, 'Honey', Let's",
		"Sky\u00a0Garden\u202fof\u2009the\u3000Bees":                 "Sky Garden of the Bees",
		"Sky Garden –The Hive–":                                      "Sky Garden -The Hive-",
		// a dash next to letters that are lost goes with them
		"큐브 – 아케이드":       "  ",
		"벌집 –NORN9–":      " NORN9",
		"スターラスタ―":         "suta  rasuta ",
		"Йод – Йод":       "  ",
		"Übung 1º – Teil": "Ubung 1 - Teil",
		// the other signs are left out, as always
		"“Honey” 2×3 … • Bees®": "Honey 23   Bees",
		// letters of another alphabet have no plain one
		"Йод":   "",
		"ōkami": "okami",
	} {
		if got := safeName(name); got != want {
			t.Errorf("%q is %q, want %q", name, got, want)
		}
	}
	data := map[string]string{settings.TEMPLATE_TITLE_NAME: "Légendes – L'Épée", settings.TEMPLATE_TITLE_ID: "0100000000010000"}
	if got := applyTemplate(data, nameStyle{safe: true}, "{TITLE_NAME} [{TITLE_ID}]", 0); got != "Légendes - L'Epée [0100000000010000]" {
		t.Errorf("the name of a file: %q", got)
	}
	// without the names for the Switch every letter stays as it is
	if got := applyTemplate(data, nameStyle{}, "{TITLE_NAME}", 0); got != "Légendes – L'Épée" {
		t.Errorf("not for the Switch: %q", got)
	}
}
