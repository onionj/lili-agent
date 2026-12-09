package locale

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestEnglishPanelCountsUseLabels(t *testing.T) {
	for _, entry := range []struct {
		message *Message
		label   string
	}{
		{PanelResultCount, "Results"},
		{PanelMemoryCount, "Memories"},
		{PanelSkillCount, "Skills"},
	} {
		got := fmt.Sprintf(Text("en", entry.message), "1")
		if want := entry.label + " (1)"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestLocaleCoverage(t *testing.T) {
	if len(messages) == 0 || len(resolve("fa").messages) == 0 {
		t.Fatal("expected English and Persian catalogs")
	}
	formats := regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z%]`)
	for _, m := range messages {
		if strings.TrimSpace(m.english) == "" {
			t.Fatal("empty English message")
		}
	}
	for _, catalog := range languages {
		if catalog.Code == "en" {
			continue
		}
		language, entries := catalog.Code, catalog.messages
		t.Run(language, func(t *testing.T) {
			if len(entries) != len(messages) {
				t.Errorf("got %d entries for %d messages", len(entries), len(messages))
			}
			for _, m := range messages {
				value := entries[m]
				if strings.TrimSpace(value) == "" {
					t.Errorf("missing translation for %q", m.english)
					continue
				}
				want := formats.FindAllString(m.english, -1)
				if got := formats.FindAllString(value, -1); !slices.Equal(got, want) {
					t.Errorf("%q: format placeholders %v, want %v", m.english, got, want)
				}
			}
		})
	}
}

func TestNewLanguageAvailableWithoutAdapterChanges(t *testing.T) {
	original := languages
	defer func() { languages = original }()
	languages = append(languages, catalog{Language{"ar", "العربية", "rtl"}, translations{SafetyUnavailable: "الموافقة غير متاحة", LoginSignIn: "دخول"}})
	for _, code := range []string{"ar", "ar-EG"} {
		if Text(code, SafetyUnavailable) != "الموافقة غير متاحة" || Text(code, LoginSignIn) != "دخول" || Direction(code) != "rtl" {
			t.Fatalf("unresolved catalog for %s", code)
		}
	}
	if !Supported("ar") || !slices.Contains(Codes(), "ar") || Languages()[len(languages)-1].Code != "ar" {
		t.Fatal("language missing from selectors")
	}
	if Text("xx", SafetyUnavailable) != SafetyUnavailable.english {
		t.Fatal("unknown language should fall back to English")
	}
}
