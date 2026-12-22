package report

import (
	"encoding/binary"
	"strings"
	"unicode"

	"github.com/go-pdf/fpdf"

	"github.com/ravi-gitprime/kvmdr-discover/internal/assets"
)

// Text styles. Latin text uses the KVMDR brand fonts; Japanese and Korean text
// switches to Noto Sans JP or KR within the same line.
type style int

const (
	body   style = iota // Hanken Grotesk Regular
	strong              // Hanken Grotesk SemiBold
	head                // Bricolage Grotesque Bold
)

type face int

const (
	latin face = iota
	jaFace
	koFace
)

type fontFile struct {
	family, style, file string
}

var fontFiles = []fontFile{
	{"hanken", "", "HankenGrotesk-Regular.ttf"},
	{"hanken", "B", "HankenGrotesk-SemiBold.ttf"},
	{"brico", "B", "Bricolage-Bold.ttf"},
	{"notojp", "", "NotoSansJP-Regular.ttf"},
	{"notojp", "B", "NotoSansJP-Bold.ttf"},
	{"notokr", "", "NotoSansKR-Regular.ttf"},
	{"notokr", "B", "NotoSansKR-Bold.ttf"},
}

// coverage maps family+style to the runes the font has.
type coverage map[string]map[rune]bool

var fontCover = func() coverage {
	c := coverage{}
	for _, f := range fontFiles {
		c[f.family+f.style] = cmapRunes(assets.Must(f.file))
	}
	return c
}()

func registerFonts(pdf *fpdf.Fpdf) {
	for _, f := range fontFiles {
		pdf.AddUTF8FontFromBytes(f.family, f.style, assets.Must(f.file))
	}
}

// fontFor picks the fpdf family and style for one rune in a style.
func fontFor(st style, f face) (string, string) {
	switch f {
	case jaFace:
		if st == body {
			return "notojp", ""
		}
		return "notojp", "B"
	case koFace:
		if st == body {
			return "notokr", ""
		}
		return "notokr", "B"
	}
	switch st {
	case strong:
		return "hanken", "B"
	case head:
		return "brico", "B"
	}
	return "hanken", ""
}

func covers(st style, f face, r rune) bool {
	fam, sty := fontFor(st, f)
	return fontCover[fam+sty][r]
}

func isHangul(r rune) bool {
	return (r >= 0x1100 && r <= 0x11FF) || (r >= 0x3130 && r <= 0x318F) || (r >= 0xAC00 && r <= 0xD7AF)
}

// isCJK is true for Han, kana and CJK punctuation: text that may break between
// any two characters.
func isCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		(r >= 0x3000 && r <= 0x303F) || (r >= 0xFF00 && r <= 0xFFEF)
}

type run struct {
	f   face
	sty style // the style actually used (bold falls back to body for rare CJK)
	s   string
}

// runs splits s into pieces that share one font.
func runs(s string, st style) []run {
	var out []run
	add := func(f face, rs style, r rune) {
		if n := len(out); n > 0 && out[n-1].f == f && out[n-1].sty == rs {
			out[n-1].s += string(r)
			return
		}
		out = append(out, run{f: f, sty: rs, s: string(r)})
	}
	for _, r := range s {
		if r == '\t' || r == '\r' {
			r = ' '
		}
		var f face
		switch {
		case r == ' ' || (r < 0x2E80 && !isHangul(r) && covers(st, latin, r)):
			f = latin
		case isHangul(r):
			f = koFace
		case covers(body, jaFace, r):
			f = jaFace
		case covers(body, koFace, r):
			f = koFace
		case covers(st, latin, r):
			f = latin
		default:
			add(latin, st, '?')
			continue
		}
		rs := st
		if f != latin && st != body && !covers(st, f, r) {
			rs = body // the bold CJK subsets hold only Discover's own words
		}
		if f == latin && st == head && !covers(head, latin, r) {
			rs = strong
		}
		add(f, rs, r)
	}
	return out
}

// w is the drawing context for one PDF.
type w struct {
	pdf    *fpdf.Fpdf
	title  string // footer title key; p.title when empty
	tool   string // product name in the footer; KVMDR Discover when empty
	lang   string
	y      float64
	left   float64
	right  float64 // x of the right margin
	top    float64
	bottom float64
}

const ptMM = 0.3528

func (d *w) setFont(r run, size float64) {
	fam, sty := fontFor(r.sty, r.f)
	d.pdf.SetFont(fam, sty, size)
}

// width of s in mm at size pt.
func (d *w) width(s string, size float64, st style) float64 {
	var total float64
	for _, r := range runs(s, st) {
		d.setFont(r, size)
		total += d.pdf.GetStringWidth(r.s)
	}
	return total
}

// draw s with its baseline at y.
func (d *w) draw(x, y float64, s string, size float64, st style) float64 {
	for _, r := range runs(s, st) {
		d.setFont(r, size)
		d.pdf.Text(x, y, r.s)
		x += d.pdf.GetStringWidth(r.s)
	}
	return x
}

// drawSpaced draws short labels with extra space between letters.
func (d *w) drawSpaced(x, y float64, s string, size float64, st style, gap float64) {
	for _, ch := range s {
		x = d.draw(x, y, string(ch), size, st) + gap
	}
}

func lineH(size float64) float64 { return size * ptMM * 1.42 }

// baseline of the first line inside a box whose top is y.
func baseline(y, size float64) float64 { return y + size*ptMM*1.08 }

// Characters a line should not start with, and ones it should not end with.
const noStart = "、。，．・：；？！）」』】〕｝〉》ーぁぃぅぇぉっゃゅょゎァィゥェォッャュョヮヵヶ々ゝゞ%),.:;!?"
const noEnd = "（「『【〔｛〈《("

type token struct {
	s   string
	cjk bool
}

// tokens splits text into pieces that may not be broken further.
func tokens(s string) []token {
	var out []token
	var cur strings.Builder
	flush := func(cjk bool) {
		if cur.Len() > 0 {
			out = append(out, token{s: cur.String(), cjk: cjk})
			cur.Reset()
		}
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == ' ':
			cur.WriteRune(r)
			flush(false)
		case isCJK(r):
			// Latin text right before (such as 30 in 30日) stays with this character.
			cur.WriteRune(r)
			// keep closing marks with this character
			for i+1 < len(rs) && strings.ContainsRune(noStart, rs[i+1]) {
				i++
				cur.WriteRune(rs[i])
			}
			if !strings.ContainsRune(noEnd, r) {
				flush(true)
			}
		default:
			cur.WriteRune(r)
		}
	}
	flush(false)
	return out
}

// wrap breaks s into lines no wider than max.
func (d *w) wrap(s string, max, size float64, st style) []string {
	var lines []string
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, tk := range tokens(para) {
			try := line + tk.s
			if d.width(strings.TrimRight(try, " "), size, st) <= max {
				line = try
				continue
			}
			if strings.TrimSpace(line) != "" {
				lines = append(lines, strings.TrimRight(line, " "))
			}
			line = strings.TrimLeft(tk.s, " ")
			// a single piece wider than the line: cut it by characters
			for d.width(strings.TrimRight(line, " "), size, st) > max {
				cut := ""
				for _, r := range line {
					if d.width(cut+string(r), size, st) > max && cut != "" {
						break
					}
					cut += string(r)
				}
				lines = append(lines, cut)
				line = strings.TrimPrefix(line, cut)
			}
		}
		lines = append(lines, strings.TrimRight(line, " "))
	}
	return lines
}

// cmapRunes lists the characters a TrueType font maps (cmap formats 4 and 12).
func cmapRunes(ttf []byte) map[rune]bool {
	out := map[rune]bool{}
	if len(ttf) < 12 {
		return out
	}
	u16 := func(o int) int {
		if o < 0 || o+2 > len(ttf) {
			return 0
		}
		return int(binary.BigEndian.Uint16(ttf[o:]))
	}
	u32 := func(o int) int {
		if o < 0 || o+4 > len(ttf) {
			return 0
		}
		return int(binary.BigEndian.Uint32(ttf[o:]))
	}
	var cmap int
	for i := 0; i < u16(4); i++ {
		rec := 12 + 16*i
		if rec+16 > len(ttf) {
			break
		}
		if string(ttf[rec:rec+4]) == "cmap" {
			cmap = u32(rec + 8)
		}
	}
	if cmap == 0 {
		return out
	}
	best, bestFmt := 0, 0
	for i := 0; i < u16(cmap+2); i++ {
		rec := cmap + 4 + 8*i
		pid, eid, off := u16(rec), u16(rec+2), u32(rec+4)
		sub := cmap + off
		f := u16(sub)
		if (pid == 3 && eid == 10 && f == 12) || (pid == 0 && f == 12) {
			best, bestFmt = sub, 12
		} else if bestFmt == 0 && ((pid == 3 && eid == 1) || pid == 0) && f == 4 {
			best, bestFmt = sub, 4
		}
	}
	switch bestFmt {
	case 12:
		n := u32(best + 12)
		for g := 0; g < n && g < 1<<20; g++ {
			rec := best + 16 + 12*g
			start, end := u32(rec), u32(rec+4)
			for c := start; c <= end && c <= 0x10FFFF && c-start < 1<<17; c++ {
				out[rune(c)] = true
			}
		}
	case 4:
		segs := u16(best+6) / 2
		ends, starts := best+14, best+16+2*segs
		deltas, offs := starts+2*segs, starts+4*segs
		for s := 0; s < segs; s++ {
			end, start := u16(ends+2*s), u16(starts+2*s)
			delta, ro := u16(deltas+2*s), u16(offs+2*s)
			for c := start; c <= end && c != 0xFFFF; c++ {
				gid := 0
				if ro == 0 {
					gid = (c + delta) & 0xFFFF
				} else {
					gi := u16(offs + 2*s + ro + 2*(c-start))
					if gi != 0 {
						gid = (gi + delta) & 0xFFFF
					}
				}
				if gid != 0 {
					out[rune(c)] = true
				}
			}
		}
	}
	return out
}
