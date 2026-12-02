package db

import (
	"reflect"
	"testing"
)

func TestGenresAndLanguagesAreNormalized(t *testing.T) {
	same := func(value string) string { return value }
	if got := normalizeGenres([]string{"アクション", "Action", "어드벤처", "動作", "Updates", " rpg "}, same); !reflect.DeepEqual(got, []string{"Action", "Adventure", "RPG"}) {
		t.Fatalf("genres of every store become one English name: %v", got)
	}
	if got := normalizeGenres([]string{"Updates"}, same); got != nil {
		t.Fatalf("unknown genres are left out: %v", got)
	}
	if got := normalizeLanguages([]string{"ja", "EN", "zh", "zh", ""}, same); !reflect.DeepEqual(got, []string{"en", "ja", "zh"}) {
		t.Fatalf("languages once, in lower case: %v", got)
	}
	got := normalizeLanguages([]string{"zh-Hans", "zh-Hant", "zh-CN", "zh-TW", "zh-HK", "en-US", "en-GB", "es-419", "fr-CA", "pt-BR", "zh", "pl", "th", "x", "1a", "toolonglanguage"}, same)
	if want := []string{"en", "es", "fr", "pl", "pt", "th", "zh", "zh-hans", "zh-hant"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the two written forms of Chinese apart, the variants of the others as their main language: %v", got)
	}
	if got := normalizeLanguages([]string{"", "?"}, same); got != nil {
		t.Fatalf("nothing known is no languages: %v", got)
	}
	for tag, want := range map[string]string{"zh-Hant": "zh-hant", "zh_CN": "zh-hans", "zh-Hans-SG": "zh-hans", "en": "en", "EN-us": "en", "": ""} {
		if got := NormalizeLanguage(tag); got != want {
			t.Fatalf("%q: got %q, want %q", tag, got, want)
		}
	}
}
