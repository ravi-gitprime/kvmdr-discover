package i18n

import (
	"regexp"
	"strings"
	"testing"
)

var verb = regexp.MustCompile(`%(\[\d+\])?[-+# 0]*\d*(\.\d+)?[a-zA-Z%]`)

// verbs counts the formatting verbs, ignoring explicit argument order.
func verbs(s string) map[string]int {
	out := map[string]int{}
	for _, v := range verb.FindAllString(s, -1) {
		v = regexp.MustCompile(`\[\d+\]`).ReplaceAllString(v, "")
		out[v]++
	}
	return out
}

func TestTablesMatch(t *testing.T) {
	for _, lang := range []string{"ja", "ko"} {
		tab := tables[lang]
		for k, ev := range en {
			if strings.HasPrefix(k, "console.") {
				continue // the console is English only
			}
			v, ok := tab[k]
			if !ok {
				t.Errorf("%s: missing %q", lang, k)
				continue
			}
			if strings.TrimSpace(v) == "" {
				t.Errorf("%s: empty %q", lang, k)
			}
			ve, vl := verbs(ev), verbs(v)
			if len(ve) != len(vl) {
				t.Errorf("%s %q: verbs %v, English has %v", lang, k, vl, ve)
				continue
			}
			for x, n := range ve {
				if vl[x] != n {
					t.Errorf("%s %q: verbs %v, English has %v", lang, k, vl, ve)
				}
			}
		}
		for k := range tab {
			if _, ok := en[k]; !ok {
				t.Errorf("%s: %q is not in English", lang, k)
			}
		}
	}
}

// Copy rule: no hyphens or dashes in sentences. Identifiers are listed here.
var allowed = []string{"SHA-256"}

func TestNoDashes(t *testing.T) {
	for lang, tab := range tables {
		for k, v := range tab {
			s := v
			for _, a := range allowed {
				s = strings.ReplaceAll(s, a, "")
			}
			if i := strings.IndexAny(s, "-‐‑‒–—―〜～~"); i >= 0 {
				t.Errorf("%s %q has a dash: %q", lang, k, v)
			}
		}
	}
}

func TestFallback(t *testing.T) {
	if T("ja", "console.code") != en["console.code"] {
		t.Fatal("missing keys must fall back to English")
	}
	if T("xx", "nav.guests") != "Guests" || Norm("ko-KR") != "ko" || Norm("") != "en" {
		t.Fatal("language normalisation")
	}
	if T("en", "no.such.key") != "no.such.key" {
		t.Fatal("unknown keys come back as the key")
	}
}
