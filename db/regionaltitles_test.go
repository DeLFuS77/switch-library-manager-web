package db

import (
	"reflect"
	"strings"
	"testing"
)

func TestLoadRegionalTitles(t *testing.T) {
	file := `{
		"0100A1B002C4E000": {"languages": ["en", "ja", "zh-Hans", "zh-hant"], "nsuIds": {"US.en": 70010000000001, "GB.en": 70010000000002, "bad": 1}},
		"0100F2A00D31A000": {"languages": ["ja", "en", "zh-hans", "zh-hant"]},
		"0100A1B002C4F001": {"nsuIds": {"JP.ja": 70010000000003}},
		"0100A1B002C4E800": {"languages": "not a list"},
		"XYZ": {"nsuIds": {"US.en": 70010000000004}},
		"0100F2A00D31B000": {}
	}`
	titles, err := LoadRegionalTitles(strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	if len(titles) != 3 {
		t.Fatalf("the titles with something to tell: %v", titles)
	}
	game, ok := titles.Get("0100a1b002c4e000")
	if !ok {
		t.Fatal("found by its title ID in any case")
	}
	if want := []string{"en", "ja", "zh-hans", "zh-hant"}; !reflect.DeepEqual(game.Languages, want) {
		t.Fatalf("languages written as the app writes them: %v", game.Languages)
	}
	if len(game.Stores) != 2 || game.Stores[0].Country() != "GB" || game.Stores[0].Language() != "en" || game.Stores[0].NsuId != 70010000000002 ||
		game.Stores[1].Country() != "US" {
		t.Fatalf("the stores sorted, what is not a store left out: %v", game.Stores)
	}
	other, _ := titles.Get("0100F2A00D31A000")
	if &other.Languages[0] != &game.Languages[0] {
		t.Fatal("the same languages are kept once")
	}
	if dlc, ok := titles.Get("0100A1B002C4F001"); !ok || dlc.Languages != nil || len(dlc.Stores) != 1 {
		t.Fatalf("a DLC with its store only: %+v", dlc)
	}
	if _, ok := titles.Get("not an id"); ok {
		t.Fatal("not a title ID")
	}
	if _, ok := RegionalTitles(nil).Get("0100A1B002C4E000"); ok {
		t.Fatal("no file, nothing")
	}
	if _, err := LoadRegionalTitles(strings.NewReader(`{"0100A1B002C4E000": {"languages": [`)); err == nil {
		t.Fatal("a file cut short is not read")
	}
	if _, err := LoadRegionalTitles(strings.NewReader(`[]`)); err == nil {
		t.Fatal("not an object")
	}
}
