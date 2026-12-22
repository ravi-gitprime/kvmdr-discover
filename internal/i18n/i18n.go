// Package i18n holds every word Discover shows, in English, Japanese and Korean.
// Copy rule: no hyphens or dashes in sentences.
package i18n

import (
	"fmt"
	"strings"
)

// Langs are the supported languages, in menu order.
var Langs = []string{"en", "ja", "ko"}

// LangName is how each language names itself.
var LangName = map[string]string{"en": "English", "ja": "日本語", "ko": "한국어"}

// Norm returns a supported language code, defaulting to English.
func Norm(l string) string {
	l = strings.ToLower(strings.TrimSpace(l))
	if len(l) > 2 {
		l = l[:2]
	}
	if _, ok := tables[l]; ok {
		return l
	}
	return "en"
}

// T returns the text for key in lang, falling back to English, then to the key.
func T(lang, key string) string {
	if s, ok := tables[Norm(lang)][key]; ok {
		return s
	}
	if s, ok := en[key]; ok {
		return s
	}
	return key
}

// F is T with fmt.Sprintf arguments.
func F(lang, key string, a ...any) string { return fmt.Sprintf(T(lang, key), a...) }

// Has reports whether key is in the English table.
func Has(key string) bool { _, ok := en[key]; return ok }

// Keys lists every English key (used by tests to check the other languages).
func Keys() []string {
	out := make([]string, 0, len(en))
	for k := range en {
		out = append(out, k)
	}
	return out
}

// Table exposes a language table (used to build the bold CJK font subset).
func Table(lang string) map[string]string { return tables[Norm(lang)] }

var tables = map[string]map[string]string{"en": en, "ja": ja, "ko": ko}
