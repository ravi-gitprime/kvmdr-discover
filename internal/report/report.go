// Package report makes the KVMDR Discover PDF in English, Japanese or Korean,
// in the KVMDR house style, with the raw data attached inside it.
package report

import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"

	"github.com/ravi-gitprime/kvmdr-discover/internal/assets"
	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/sizing"
)

// Options for one PDF.
type Options struct {
	Lang    string
	Version string
	Now     time.Time
}

type rgb [3]int

var (
	cNight   = rgb{0x0a, 0x0c, 0x0f}
	cInk     = rgb{0x14, 0x17, 0x1c}
	cMuted   = rgb{0x5a, 0x60, 0x68}
	cMutedD  = rgb{0xa1, 0x9c, 0x95}
	cInkD    = rgb{0xec, 0xeb, 0xe8}
	cLine    = rgb{0xe4, 0xe2, 0xdf}
	cSoft    = rgb{0xf5, 0xf4, 0xf2}
	cAcc     = rgb{0xEB, 0x62, 0x2C}
	cAcc2    = rgb{0xC2, 0x41, 0x0C}
	cAccSoft = rgb{0xfd, 0xee, 0xe6}
	cGood    = rgb{0x1f, 0x7a, 0x4d}
	cWarn    = rgb{0xa8, 0x6a, 0x0c}
	cGlow    = rgb{0x68, 0x30, 0x1b} // the accent at 42% over night, as on the sales kit covers
)

func (d *w) fill(c rgb)  { d.pdf.SetFillColor(c[0], c[1], c[2]) }
func (d *w) color(c rgb) { d.pdf.SetTextColor(c[0], c[1], c[2]) }
func (d *w) stroke(c rgb) {
	d.pdf.SetDrawColor(c[0], c[1], c[2])
}

func (d *w) T(k string) string { return i18n.T(d.lang, k) }

// comma joins two phrases the way each language does.
func (d *w) comma() string {
	if d.lang == "ja" {
		return "、"
	}
	return ", "
}
func (d *w) F(k string, a ...any) string { return i18n.F(d.lang, k, a...) }

// Build makes the PDF for a report. src is not changed.
func Build(src *model.Report, opt Options) ([]byte, error) {
	r, err := clone(src)
	if err != nil {
		return nil, err
	}
	lang := i18n.Norm(opt.Lang)
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	r.Tool, r.Version, r.Language, r.GeneratedAt = "KVMDR Discover", opt.Version, lang, now.UTC()
	if r.SizingBasis != "provisioned" {
		r.SizingBasis = "used"
	}
	if r.Anonymised {
		anonymise(r, lang)
	}

	plan := sizing.MakePlan(r)

	js, err := dataJSON(r, plan)
	if err != nil {
		return nil, err
	}
	csvData, err := guestsCSV(r)
	if err != nil {
		return nil, err
	}

	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(16, 18, 16)
	pdf.SetAutoPageBreak(false, 0)
	pdf.SetCompression(true)
	registerFonts(pdf)
	d := &w{pdf: pdf, lang: lang, left: 16, right: 194, top: 18, bottom: 278}

	title := d.T("p.title")
	pdf.SetTitle(title, true)
	pdf.SetAuthor("KVMDR Discover", true)
	pdf.SetCreator("KVMDR Discover "+opt.Version, true)
	pdf.SetProducer("KVMDR Discover", true)
	if r.Answers.Company != "" {
		pdf.SetSubject(r.Answers.Company, true)
	}
	pdf.SetCreationDate(now.UTC())
	pdf.SetModificationDate(now.UTC())
	pdf.SetLang(map[string]string{"en": "en", "ja": "ja", "ko": "ko"}[lang])
	pdf.SetAttachments([]fpdf.Attachment{
		{Content: js, Filename: DataFile, Description: "KVMDR Discover data"},
		{Content: csvData, Filename: GuestsFile, Description: "KVMDR Discover guest list"},
	})
	for _, name := range []string{"logo-white.png", "logo-black.png"} {
		pdf.RegisterImageOptionsReader(name, fpdf.ImageOptions{ImageType: "PNG"}, bytes.NewReader(assets.Must(name)))
	}

	d.cover(r, plan)
	d.newPage()
	d.environment(r, plan)
	d.protection(r)
	d.workloads(r, plan.Work)
	d.sizingSection(r, plan)
	d.fitSection(r, plan)
	d.answers(r, plan)
	d.method(r)
	d.next()
	d.footers(opt.Version)

	if err := pdf.Error(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ---------- layout helpers ----------

func (d *w) newPage() {
	d.pdf.AddPage()
	d.y = d.top
}

func (d *w) ensure(h float64) {
	if d.y+h > d.bottom {
		d.newPage()
	}
}

func (d *w) width100() float64 { return d.right - d.left }

// para writes wrapped text across the page.
func (d *w) para(s string, size float64, st style, c rgb) {
	d.paraAt(d.left, d.width100(), s, size, st, c)
}

func (d *w) paraAt(x, width float64, s string, size float64, st style, c rgb) {
	lh := lineH(size)
	for _, line := range d.wrap(s, width, size, st) {
		d.ensure(lh)
		d.color(c)
		d.draw(x, baseline(d.y, size), line, size, st)
		d.y += lh
	}
}

func (d *w) gap(h float64) { d.y += h }

// eyebrow is the small accent label above a heading, as in the KVMDR sales kit.
func (d *w) eyebrow(x, y float64, s string, c rgb) {
	d.color(c)
	if d.lang == "en" {
		d.drawSpaced(x, y, strings.ToUpper(s), 7, strong, 0.45)
	} else {
		d.drawSpaced(x, y, s, 7.4, strong, 0.25)
	}
}

func (d *w) section(n int, title string) {
	d.ensure(34)
	if d.y > d.top+1 {
		d.gap(7)
	}
	d.color(cAcc)
	d.draw(d.left, baseline(d.y, 7.4), fmt.Sprintf("%02d", n), 7.4, strong)
	d.gap(4.6)
	d.color(cInk)
	for _, line := range d.wrap(title, d.width100(), 17, head) {
		d.draw(d.left, baseline(d.y, 17), line, 17, head)
		d.y += lineH(17)
	}
	d.gap(2.5)
}

func (d *w) sub(title string) {
	d.ensure(20)
	d.gap(3)
	d.color(cInk)
	d.draw(d.left, baseline(d.y, 10.5), title, 10.5, head)
	d.y += lineH(10.5) + 1.2
}

// ---------- tables ----------

type col struct {
	title string
	w     float64 // share of the table width
	align byte    // 'L' or 'R'
}

type cellStyle struct {
	st    style
	color rgb
	fill  *rgb
}

type tableOpts struct {
	size   float64
	style  func(row, col int) (cellStyle, bool)
	noHead bool
}

// tableH is the height a table of plain rows takes, with its header.
func (d *w) tableH(cols []col, rows [][]string, size float64) float64 {
	var share float64
	for _, c := range cols {
		share += c.w
	}
	total := d.width100()
	padX, padY := 1.8, 1.25
	lines := func(row []string, sz float64, st style) int {
		n := 1
		for i, c := range cols {
			if i < len(row) {
				if k := len(d.wrap(row[i], total*c.w/share-2*padX, sz, st)); k > n {
					n = k
				}
			}
		}
		return n
	}
	titles := make([]string, len(cols))
	for i, c := range cols {
		titles[i] = c.title
	}
	h := float64(lines(titles, size-0.6, strong))*lineH(size-0.6) + 2*padY
	for _, r := range rows {
		h += float64(lines(r, size, strong))*lineH(size) + 2*padY
	}
	return h
}

func (d *w) table(cols []col, rows [][]string, o tableOpts) {
	if o.size == 0 {
		o.size = 8
	}
	var share float64
	for _, c := range cols {
		share += c.w
	}
	total := d.width100()
	widths := make([]float64, len(cols))
	for i, c := range cols {
		widths[i] = total * c.w / share
	}
	padX, padY := 1.8, 1.25
	lh := lineH(o.size)

	header := func() {
		if o.noHead {
			return
		}
		hs := o.size - 0.6
		hlh := lineH(hs)
		lines := make([][]string, len(cols))
		n := 1
		for i, c := range cols {
			lines[i] = d.wrap(c.title, widths[i]-2*padX, hs, strong)
			if len(lines[i]) > n {
				n = len(lines[i])
			}
		}
		h := float64(n)*hlh + 2*padY
		d.fill(cSoft)
		d.pdf.Rect(d.left, d.y, total, h, "F")
		x := d.left
		for i := range cols {
			for li, line := range lines[i] {
				d.color(cMuted)
				tx := x + padX
				if cols[i].align == 'R' {
					tx = x + widths[i] - padX - d.width(line, hs, strong)
				}
				d.draw(tx, baseline(d.y+padY+float64(li)*hlh, hs), line, hs, strong)
			}
			x += widths[i]
		}
		d.y += h
	}

	if d.y+lh*3+6 > d.bottom {
		d.newPage()
	}
	header()
	for ri, row := range rows {
		lines := make([][]string, len(cols))
		styles := make([]cellStyle, len(cols))
		n := 1
		for ci := range cols {
			cs := cellStyle{st: body, color: cInk}
			if o.style != nil {
				if s, ok := o.style(ri, ci); ok {
					cs = s
				}
			}
			styles[ci] = cs
			txt := ""
			if ci < len(row) {
				txt = row[ci]
			}
			lines[ci] = d.wrap(txt, widths[ci]-2*padX, o.size, cs.st)
			if len(lines[ci]) > n {
				n = len(lines[ci])
			}
		}
		h := float64(n)*lh + 2*padY
		if d.y+h > d.bottom {
			d.newPage()
			header()
		}
		x := d.left
		for ci := range cols {
			if f := styles[ci].fill; f != nil {
				d.fill(*f)
				d.pdf.Rect(x, d.y, widths[ci], h, "F")
			}
			for li, line := range lines[ci] {
				d.color(styles[ci].color)
				tx := x + padX
				if cols[ci].align == 'R' {
					tx = x + widths[ci] - padX - d.width(line, o.size, styles[ci].st)
				}
				d.draw(tx, baseline(d.y+padY+float64(li)*lh, o.size), line, o.size, styles[ci].st)
			}
			x += widths[ci]
		}
		d.y += h
		d.stroke(cLine)
		d.pdf.SetLineWidth(0.2)
		d.pdf.Line(d.left, d.y, d.left+total, d.y)
	}
	d.gap(2)
}

// kv is a two column table of labels and values.
func (d *w) kv(rows [][2]string) {
	var t [][]string
	for _, r := range rows {
		t = append(t, []string{r[0], r[1]})
	}
	d.table([]col{{"", 38, 'L'}, {"", 62, 'L'}}, t, tableOpts{noHead: true, size: 8.6,
		style: func(_, c int) (cellStyle, bool) {
			if c == 0 {
				return cellStyle{st: strong, color: cMuted}, true
			}
			return cellStyle{}, false
		}})
}

// ---------- cover ----------

func (d *w) cover(r *model.Report, plan sizing.Plan) {
	wl, st := plan.Work, plan.Store
	d.pdf.AddPage()
	pdf := d.pdf
	band := 96.0
	d.fill(cNight)
	pdf.Rect(0, 0, 210, band, "F")
	pdf.RadialGradient(0, 0, 210, band, cGlow[0], cGlow[1], cGlow[2], cNight[0], cNight[1], cNight[2], 0.9, 0.98, 0.9, 0.98, 0.62)
	// a faint grid, as on the KVMDR covers
	pdf.SetLineWidth(0.1)
	pdf.SetDrawColor(0x15, 0x19, 0x1f)
	for x := 0.0; x <= 210; x += 8 {
		pdf.Line(x, 0, x, band*0.7)
	}
	for y := 0.0; y <= band*0.7; y += 8 {
		pdf.Line(0, y, 210, y)
	}
	pdf.ImageOptions("logo-white.png", 16, 15, 40, 0, false, fpdf.ImageOptions{ImageType: "PNG"}, 0, "")

	// pill
	pill := "KVMDR DISCOVER"
	pw := d.width(pill, 6.8, strong) + 6.8*0.45*float64(len(pill)) + 7
	pdf.SetDrawColor(0x9a, 0x4a, 0x2a)
	pdf.SetLineWidth(0.3)
	pdf.RoundedRect(194-pw, 15.5, pw, 7.4, 3.7, "1234", "D")
	d.color(rgb{0xf6, 0xb3, 0x94})
	d.drawSpaced(194-pw+3.5, 20.6, pill, 6.8, strong, 0.45)

	d.y = 44
	d.color(rgb{0xff, 0xff, 0xff})
	for _, line := range d.wrap(d.T("p.title"), 160, 27, head) {
		d.draw(16, baseline(d.y, 27), line, 27, head)
		d.y += lineH(27) * 0.98
	}
	d.gap(3)
	who := r.Answers.Company
	if who == "" {
		who = d.T("p.not_given")
	}
	sub := d.F("p.for_x", who) + "   ·   " + fmtDate(d.lang, r.GeneratedAt)
	d.paraAt(16, 170, sub, 10.5, body, cMutedD)

	// summary tiles
	d.y = band + 10
	d.eyebrow(16, baseline(d.y, 7), d.T("p.summary"), cAcc)
	d.y += 6
	status := plan.Overall()
	statusText, statusColor := d.T("fit."+status), statusRGB(status)
	if !plan.Both() && plan.Dirs[0].Fit.Mode == "none" {
		statusText, statusColor = d.T("fit.none"), cMuted
	}
	avgSub := d.T("p.avg")
	if plan.Both() {
		avgSub = d.T("p.busier")
	}
	tiles := []struct {
		label, value, sub string
		c                 rgb
	}{
		{d.T("tile.guests"), fmtInt(wl.Guests), fmt.Sprintf("%d VM · %d CT", wl.VMs, wl.Containers), cInk},
		{d.T("tile.data"), fmtBytes(st.Data), d.T("basis." + r.SizingBasis), cInk},
		{d.T("tile.change"), fmtBytes(st.Daily), d.F("p.pct_of_data", fmtPct(st.ChangePct)), cInk},
		{d.T("tile.avg"), fmtMbps(plan.AvgMbps), avgSub, cInk},
		{d.T("tile.peak"), fmtMbps(plan.PeakMbps), d.T("p.peak"), cInk},
		{d.T("tile.dr"), fmtBytes(st.Target), d.T("p.storage_types"), cInk},
		{d.T("tile.repo"), fmtBytes(st.Share), d.repoSub(sizing.Repo(r)), cInk},
		{d.T("tile.total"), fmtBytes(st.Total), d.F("p.ratio_total", st.Ratio), cInk},
		{d.T("tile.site"), statusText, siteSub(d, r, plan.Dirs[0].Fit), statusColor},
	}
	tw, th, g := (178.0-8)/3, 27.0, 4.0
	for i, t := range tiles {
		x := 16 + float64(i%3)*(tw+g)
		y := d.y + float64(i/3)*(th+g)
		d.fill(cSoft)
		pdf.RoundedRect(x, y, tw, th, 2.2, "1234", "F")
		d.color(cMuted)
		d.draw(x+4.5, y+7, fitText(d, t.label, tw-9, 7.6, strong), 7.6, strong)
		d.color(t.c)
		d.draw(x+4.5, y+17.2, fitText(d, t.value, tw-9, 17, head), 17, head)
		d.color(cMuted)
		d.draw(x+4.5, y+23.2, fitText(d, t.sub, tw-9, 7.2, body), 7.2, body)
	}
	d.y += 3*th + 2*g + 9

	// contact and scope
	d.eyebrow(16, baseline(d.y, 7), d.T("p.contact"), cAcc)
	d.y += 5.5
	a := r.Answers
	rows := [][2]string{{d.T("q.company"), nz(d, a.Company)}, {d.T("q.name"), nz(d, a.Contact)}, {d.T("q.email"), nz(d, a.Email)}}
	if a.Phone != "" {
		rows = append(rows, [2]string{d.T("q.phone"), a.Phone})
	}
	if a.Country != "" {
		rows = append(rows, [2]string{d.T("q.country"), a.Country})
	}
	d.kv(rows)
	if r.Anonymised {
		d.gap(1)
		d.para(d.T("p.anon_note"), 8, body, cMuted)
	}

	// bottom notes: read only, then where to send the report
	d.color(cMuted)
	d.y = maxf(d.y+4, 254)
	d.paraAt(16, 178, d.T("legal.readonly"), 8.4, body, cMuted)
	d.y = maxf(d.y+1.5, 262)
	d.paraAt(16, 178, d.T("p.next1"), 8.4, body, cMuted)
}

func siteSub(d *w, r *model.Report, fit sizing.Fit) string {
	switch fit.Mode {
	case "cluster":
		var names []string
		for _, c := range r.Clusters {
			if c.Role == model.RoleDR {
				names = append(names, c.Label)
			}
		}
		return strings.Join(names, ", ")
	case "nodes":
		return d.F("p.dr_nodes") + ": " + strconv.Itoa(len(fit.Nodes))
	}
	return d.T("p.mode_none")
}

func statusRGB(s string) rgb {
	switch s {
	case sizing.OK:
		return cGood
	case sizing.Warn:
		return cWarn
	case sizing.Fail:
		return cAcc2
	}
	return cMuted
}

// fitText shortens s with an ellipsis so it fits in width.
func fitText(d *w, s string, width, size float64, st style) string {
	if d.width(s, size, st) <= width {
		return s
	}
	rs := []rune(s)
	for len(rs) > 1 {
		rs = rs[:len(rs)-1]
		if d.width(string(rs)+"…", size, st) <= width {
			return string(rs) + "…"
		}
	}
	return s
}

func nz(d *w, s string) string {
	if strings.TrimSpace(s) == "" {
		return d.T("p.not_given")
	}
	return s
}

// ---------- sections ----------

func (d *w) environment(r *model.Report, plan sizing.Plan) {
	d.section(1, d.T("p.sec.env"))
	d.diagram(r, plan)

	d.sub(d.T("p.clusters"))
	var rows [][]string
	for _, c := range r.Clusters {
		q := d.T("unknown")
		switch {
		case c.Quorate != nil:
			q = map[bool]string{true: d.T("yes"), false: d.T("no")}[*c.Quorate]
		case c.Standalone:
			q = d.T("p.single_node")
		}
		rows = append(rows, []string{c.Label, d.T("role." + c.Role), c.Version, strconv.Itoa(len(c.Nodes)), strconv.Itoa(len(c.Guests)), q})
	}
	d.table([]col{{d.T("col.name"), 30, 'L'}, {d.T("col.role"), 16, 'L'}, {d.T("col.pve"), 14, 'L'}, {d.T("col.nodes"), 10, 'R'}, {d.T("col.guests"), 10, 'R'}, {d.T("col.quorum"), 12, 'L'}}, rows, tableOpts{})

	d.sub(d.T("p.nodes"))
	rows = nil
	for _, c := range r.Clusters {
		for _, n := range c.Nodes {
			state := ""
			if !n.Online {
				state = " (offline)"
			}
			rows = append(rows, []string{c.Label, n.Name + state, CPUName(n.CPUModel), intOr(n.Sockets), intOr(n.Threads), fmtGiB(float64(n.MemTotal)), fmtGiB(float64(n.MemUsed))})
		}
	}
	d.table([]col{{d.T("col.cluster"), 16, 'L'}, {d.T("col.node"), 14, 'L'}, {d.T("col.cpu"), 30, 'L'}, {d.T("col.sockets"), 8, 'R'}, {d.T("col.threads"), 8, 'R'}, {d.T("col.ram"), 10, 'R'}, {d.T("col.ram_used"), 10, 'R'}}, rows, tableOpts{})

	d.sub(d.T("p.storages"))
	rows = nil
	for _, c := range r.Clusters {
		for _, s := range MergeStorages(c.Storages) {
			shared := d.T("no")
			if s.Shared {
				shared = d.T("yes")
			}
			rows = append(rows, []string{c.Label, s.Name, s.Type, shared, strconv.Itoa(len(s.Nodes)), fmtBytes(float64(s.Total)), fmtBytes(float64(s.Used)), fmtBytes(float64(s.Provisioned))})
		}
	}
	d.table([]col{{d.T("col.cluster"), 15, 'L'}, {d.T("col.storage"), 17, 'L'}, {d.T("col.stype"), 10, 'L'}, {d.T("col.shared"), 9, 'L'}, {d.T("col.nodes"), 8, 'R'}, {d.T("col.capacity"), 11, 'R'}, {d.T("col.space_used"), 11, 'R'}, {d.T("col.provisioned"), 14, 'R'}}, rows, tableOpts{})

	for _, c := range r.Clusters {
		if c.Ceph == nil {
			continue
		}
		d.sub(d.T("p.ceph") + " · " + c.Label)
		d.para(d.F("p.ceph_line", c.Ceph.Health, c.Ceph.OSDsUp, c.Ceph.OSDs, fmtBytes(float64(c.Ceph.BytesUsed)), fmtBytes(float64(c.Ceph.BytesTotal))), 8.6, body, cInk)
		d.gap(1.5)
		if len(c.Ceph.Pools) > 0 {
			rows = nil
			for _, p := range c.Ceph.Pools {
				rows = append(rows, []string{p.Name, strconv.Itoa(p.Size), strconv.Itoa(p.MinSize), fmtBytes(float64(p.BytesUsed)), fmtPct(p.PctUsed)})
			}
			d.table([]col{{d.T("col.pool"), 36, 'L'}, {d.T("col.copies"), 12, 'R'}, {d.T("col.min_copies"), 14, 'R'}, {d.T("col.space_used"), 14, 'R'}, {d.T("col.pct"), 10, 'R'}}, rows, tableOpts{})
		}
	}
}

// MergeStorages shows a local storage once with the sizes of all its nodes added up.
func MergeStorages(in []model.Storage) []model.Storage {
	var out []model.Storage
	idx := map[string]int{}
	for _, s := range in {
		if s.Shared {
			out = append(out, s)
			continue
		}
		key := s.Name + "/" + s.Type
		if i, ok := idx[key]; ok {
			m := &out[i]
			m.Nodes = append(m.Nodes, s.Nodes...)
			m.Total += s.Total
			m.Used += s.Used
			m.Provisioned += s.Provisioned
			continue
		}
		idx[key] = len(out)
		s.Nodes = append([]string(nil), s.Nodes...)
		out = append(out, s)
	}
	return out
}

// CPUName shortens a CPU model name for tables.
func CPUName(s string) string {
	r := strings.NewReplacer("(R)", "", "(TM)", "", "(tm)", "", " CPU ", " ", "  ", " ")
	s = r.Replace(s)
	if i := strings.Index(s, " @ "); i > 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func intOr(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func (d *w) protection(r *model.Report) {
	d.section(2, d.T("p.sec.prot"))
	const maxRows = 40

	d.sub(d.T("p.backup"))
	var rows [][]string
	for _, c := range r.Clusters {
		for _, b := range c.BackupJobs {
			sel := b.Selection
			if sel == "all" {
				sel = d.T("sel.all")
			} else if p, ok := strings.CutPrefix(sel, "pool "); ok {
				sel = d.F("sel.pool", p)
			}
			rows = append(rows, []string{c.Label, b.Schedule, b.Storage, sel, b.Mode, yesNo(d, b.Enabled)})
		}
	}
	if len(rows) == 0 {
		d.para(d.T("p.none_found"), 8.6, body, cMuted)
	} else {
		d.table([]col{{d.T("col.cluster"), 16, 'L'}, {d.T("col.schedule"), 18, 'L'}, {d.T("col.target"), 16, 'L'}, {d.T("col.selection"), 26, 'L'}, {d.T("col.mode"), 10, 'L'}, {d.T("col.on"), 7, 'L'}}, capRows(d, rows, maxRows, 6), tableOpts{})
	}

	d.sub(d.T("p.repl"))
	rows = nil
	for _, c := range r.Clusters {
		for _, j := range c.Replication {
			rows = append(rows, []string{c.Label, strconv.Itoa(j.Guest), j.Target, j.Schedule, yesNo(d, !j.Disabled)})
		}
	}
	if len(rows) == 0 {
		d.para(d.T("p.none_found"), 8.6, body, cMuted)
	} else {
		d.table([]col{{d.T("col.cluster"), 18, 'L'}, {d.T("col.guest"), 10, 'R'}, {d.T("col.target"), 20, 'L'}, {d.T("col.schedule"), 18, 'L'}, {d.T("col.on"), 8, 'L'}}, capRows(d, rows, maxRows, 5), tableOpts{})
	}

	d.sub(d.T("p.ha"))
	rows = nil
	for _, c := range r.Clusters {
		count := map[string]int{}
		for _, h := range c.HA {
			count[h.State]++
		}
		if len(c.HA) == 0 {
			continue
		}
		var parts []string
		for _, k := range sortedKeys(count) {
			parts = append(parts, fmt.Sprintf("%s %d", k, count[k]))
		}
		rows = append(rows, []string{c.Label, strconv.Itoa(len(c.HA)), strings.Join(parts, ", ")})
	}
	if len(rows) == 0 {
		d.para(d.T("p.none_found"), 8.6, body, cMuted)
	} else {
		d.table([]col{{d.T("col.cluster"), 20, 'L'}, {d.T("col.guests"), 10, 'R'}, {d.T("col.state"), 40, 'L'}}, rows, tableOpts{})
		d.haGuests(r)
	}
	d.kvmdrLines(d.protectionLines(r))
}

func yesNo(d *w, b bool) string {
	if b {
		return d.T("yes")
	}
	return d.T("no")
}

func sortedKeys(m map[string]int) []string {
	var k []string
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

// capRows keeps the table short and says how many more are in the attached data.
func capRows(d *w, rows [][]string, max, ncol int) [][]string {
	if len(rows) <= max {
		return rows
	}
	more := make([]string, ncol)
	more[0] = fmt.Sprintf("+ %d", len(rows)-max)
	more[1] = GuestsFile + " / " + DataFile
	return append(rows[:max], more)
}

func guestName(g *model.Guest) string {
	id := strconv.Itoa(g.VMID)
	switch {
	case g.Name == "":
		return id
	case strings.HasSuffix(g.Name, " "+id): // hidden names already carry the ID
		return g.Name
	}
	return g.Name + " (" + id + ")"
}

func (d *w) workloads(r *model.Report, wl sizing.Workload) {
	d.section(3, d.T("p.sec.work"))
	var vms, cts, tmpl int
	for _, c := range r.Clusters {
		for _, g := range c.Guests {
			switch {
			case g.Template:
				tmpl++
			case g.Type == "lxc":
				cts++
			default:
				vms++
			}
		}
	}
	d.para(d.F("p.counts", vms, cts, wl.Guests, tmpl), 9, body, cInk)
	d.para(d.F("p.by_tier", wl.ByTier[1], wl.ByTier[2], wl.ByTier[3]), 9, body, cMuted)

	cols := []col{{d.T("col.guest"), 30, 'L'}, {d.T("col.type"), 10, 'L'}, {d.T("col.cluster"), 16, 'L'}, {d.T("col.size"), 12, 'R'}, {d.T("col.used"), 12, 'R'}, {d.T("col.change"), 12, 'R'}}
	row := func(p sizing.GuestRef) []string {
		g := p.Guest
		return []string{guestName(g), d.T("type." + g.Type), p.Cluster.Label, fmtBytes(float64(g.ProvisionedBytes)), usedText(g), fmtBytes(g.DailyWriteBytes())}
	}
	d.sub(d.T("p.top_used"))
	var rows [][]string
	for _, p := range sizing.TopGuests(r, 10, func(g *model.Guest) float64 { return float64(g.UsedBytesEst) }) {
		rows = append(rows, row(p))
	}
	d.table(cols, rows, tableOpts{})
	d.sub(d.T("p.top_change"))
	rows = nil
	for _, p := range sizing.TopGuests(r, 10, func(g *model.Guest) float64 { return g.DailyWriteBytes() }) {
		rows = append(rows, row(p))
	}
	d.table(cols, rows, tableOpts{})

	d.sub(d.T("p.review"))
	rows = nil
	for _, p := range sizing.Protected(r) {
		var labels []string
		for _, f := range p.Guest.Flags {
			if f == "template" {
				continue
			}
			labels = append(labels, d.T("flag."+f))
		}
		if len(labels) > 0 {
			rows = append(rows, []string{guestName(p.Guest), p.Cluster.Label, strings.Join(labels, ", ")})
		}
	}
	if len(rows) == 0 {
		d.para(d.T("p.review_none"), 8.6, body, cMuted)
	} else {
		d.table([]col{{d.T("col.guest"), 32, 'L'}, {d.T("col.cluster"), 18, 'L'}, {d.T("col.notes"), 40, 'L'}}, capRows(d, rows, 40, 3), tableOpts{})
	}
	d.para(d.T("p.used_note"), 7.8, body, cMuted)
	d.readiness(r)
}

// usedText marks a used figure worked out from how full the storage is.
func usedText(g *model.Guest) string {
	if g.UsedIsEstimate() {
		return "≈ " + fmtBytes(float64(g.UsedBytesEst))
	}
	return fmtBytes(float64(g.UsedBytesEst))
}

func (d *w) sizingSection(r *model.Report, plan sizing.Plan) {
	d.ensure(80) // the heading, the first lines and the storage table belong together
	d.section(4, d.T("p.sec.size"))
	for _, dir := range plan.Dirs {
		if plan.Both() {
			d.dirHead(dir)
		}
		d.sizingDir(r, dir)
	}
	d.para(d.T("p.peak_note"), 7.8, body, cMuted)
	d.para(d.F("p.sync_note", 80), 7.8, body, cMuted)
	for _, c := range r.Clusters {
		if strings.HasPrefix(c.Version, "8.") || strings.HasPrefix(c.Version, "7.") {
			d.para(d.T("p.peak_note8"), 7.8, body, cMuted)
			break
		}
	}
	if l := r.Answers.LinkMbps; l > 0 && plan.AvgMbps < l {
		d.kvmdrLines([]string{d.T("mkt.link")})
	}
}

func (d *w) sizingDir(r *model.Report, dir sizing.Direction) {
	wl, st := dir.Work, dir.Store
	if r.SizingBasis == "provisioned" {
		d.para(d.F("p.basis_prov", fmtBytes(wl.Provisioned), fmtBytes(wl.Used)), 9, body, cInk)
	} else {
		d.para(d.F("p.basis_used", fmtBytes(wl.Used), fmtBytes(wl.Provisioned)), 9, body, cInk)
	}
	d.para(d.F("p.change_line", fmtBytes(st.Daily), fmtPct(st.ChangePct)), 9, body, cInk)

	d.sub(d.T("p.storage"))
	type line struct {
		label string
		v     float64
		kind  int // 0 item, 1 subtotal, 2 total
	}
	lines := []line{
		{d.T("p.dr_storage"), st.Target, 1},
		{d.T("p.replica"), st.Replica, 0},
		{d.T("p.drsnap"), st.DRSnap, 0},
		{d.T("p.sim"), st.Sim, 0},
		{d.T("p.simsnap"), st.SimSnap, 0},
		{d.T("p.repository"), st.Share, 1},
		{d.T("p.base"), st.Base, 0},
		{d.T("p.journal"), st.Journal, 0},
		{d.F("p.archive", r.Answers.ArchiveMonthly, r.Answers.ArchiveYearly), st.Archive, 0},
		{d.T("p.overhead"), st.Overhead, 1},
		{d.T("p.total"), st.Total, 2},
	}
	var rows [][]string
	for _, l := range lines {
		label := l.label
		if l.kind == 0 {
			label = "    " + label
		}
		rows = append(rows, []string{label, fmtBytes(l.v)})
	}
	d.table([]col{{d.T("p.storage"), 70, 'L'}, {"", 30, 'R'}}, rows, tableOpts{noHead: true, size: 8.8,
		style: func(ri, _ int) (cellStyle, bool) {
			switch lines[ri].kind {
			case 1:
				return cellStyle{st: strong, color: cInk}, true
			case 2:
				f := cAccSoft
				return cellStyle{st: head, color: cAcc2, fill: &f}, true
			}
			return cellStyle{st: body, color: cInk}, true
		}})

	d.sub(d.T("p.bandwidth"))
	brows := [][2]string{
		{d.T("p.avg"), fmtMbps(st.AvgMbps)},
		{d.T("p.peak"), fmtMbps(sizing.Mbps(wl.PeakBps))},
	}
	if r.Answers.LinkMbps > 0 {
		brows = append(brows, [2]string{d.T("p.link"), fmtMbps(r.Answers.LinkMbps)})
		brows = append(brows, [2]string{d.T("p.sync"), d.duration(sizing.SyncHours(st.Data, r.Answers.LinkMbps))})
	} else {
		var parts []string
		for _, m := range []float64{100, 1000, 10000} {
			parts = append(parts, d.F("p.sync_at", d.duration(sizing.SyncHours(st.Data, m)), fmtMbps(m)))
		}
		brows = append(brows, [2]string{d.T("p.sync"), strings.Join(parts, "\n")})
	}
	d.kv(brows)
}

func (d *w) duration(h float64) string {
	if h >= 48 {
		return d.F("p.days", round1(h/24))
	}
	return d.F("p.hours", round1(math.Max(h, 0.1)))
}

func (d *w) fitSection(r *model.Report, plan sizing.Plan) {
	d.ensure(80)
	d.section(5, d.T("p.sec.fit"))
	for _, dir := range plan.Dirs {
		if plan.Both() {
			d.dirHead(dir)
		}
		d.fitDir(r, dir)
	}
	d.kvmdrLines(d.bothLine(r, plan))
}

func (d *w) fitDir(r *model.Report, dir sizing.Direction) {
	fit := dir.Fit
	switch fit.Mode {
	case "cluster":
		d.para(d.F("p.mode_cluster", siteSub(d, r, fit)), 9, body, cInk)
	case "nodes":
		var names []string
		for _, n := range fit.Nodes {
			names = append(names, n.Cluster+" / "+n.Name)
		}
		d.para(d.F("p.mode_nodes", strings.Join(names, ", ")), 9, body, cInk)
	case "back":
		d.para(d.F("p.mode_back", strings.Join(dir.FromSites, ", "), strings.Join(dir.ToSites, ", ")), 9, body, cInk)
	default:
		d.para(d.T("p.mode_none"), 9, body, cInk)
		if fit.Req != nil {
			rq := fit.Req
			nets := strings.Join(rq.Networks, ", ")
			if nets == "" {
				nets = d.T("none")
			}
			d.gap(1)
			d.kv([][2]string{
				{d.T("req.mem"), fmtGiB(rq.MemBytes)},
				{d.T("req.cpu"), d.F("req.cpu_val", rq.Cores4to1, rq.Cores2to1)},
				{d.T("req.dr"), fmtBytes(rq.TargetBytes)},
				{d.T("req.repo"), fmtBytes(rq.RepoBytes)},
				{d.T("req.nets"), nets},
			})
			d.para(d.T("req.dr_tier"), 8.4, body, cMuted)
		}
		return
	}
	d.gap(1)
	var rows [][]string
	var status []string
	for _, c := range fit.Checks {
		need, have := "", ""
		switch c.Key {
		case "ram":
			need, have = fmtGiB(c.Need), fmtGiB(c.Have)
		case "placement":
			need, have = strconv.Itoa(int(c.Need)), strconv.Itoa(int(c.Have))
		case "cpu":
			need = fmt.Sprintf("%d vCPU", int(c.Need))
			have = d.F("p.threads_n", int(c.Have))
			if c.Status == sizing.Unknown {
				have = d.T("fit.unknown")
			}
		case "storage_type":
			need = d.T("p.storage_types")
			have = d.T("p.found")
			if c.Status == sizing.Fail {
				have = d.T("p.not_found")
			}
		case "storage", "repository":
			need = fmtBytes(c.Need)
			have = d.T("fit.unknown")
			if c.Status != sizing.Unknown {
				have = fmtBytes(c.Have)
			}
		case "networks":
			need, have = strconv.Itoa(int(c.Need)), strconv.Itoa(int(c.Have))
			if c.Status == sizing.Unknown {
				have = d.T("fit.unknown")
			}
		}
		rows = append(rows, []string{d.T("chk." + c.Key), need, have, d.T("fit." + c.Status)})
		status = append(status, c.Status)
	}
	type note struct {
		text string
		c    rgb
	}
	var notes []note
	for _, c := range fit.Checks {
		switch {
		case c.Key == "cpu" && c.Have > 0:
			notes = append(notes, note{d.F("p.cpu_note", c.Need/c.Have), cInk})
		case c.Key == "placement" && len(c.Missing) > 0:
			notes = append(notes, note{d.F("p.unplaced", strings.Join(c.Missing, ", ")), cInk})
		case c.Key == "networks" && len(c.Missing) > 0 && c.Status != sizing.Unknown:
			notes = append(notes, note{d.F("p.missing_nets", strings.Join(c.Missing, ", ")), cInk})
		case c.Key == "repository" && c.Status == sizing.Unknown && fit.Mode == "back":
			notes = append(notes, note{d.F("p.repo_unknown_back", strings.Join(dir.ToSites, ", ")), cMuted})
		case c.Key == "repository" && c.Status == sizing.Unknown:
			notes = append(notes, note{d.T("p.repo_unknown"), cMuted})
		}
	}
	// The notes explain the table, so they start on the same page as it.
	cols := []col{{d.T("col.check"), 38, 'L'}, {d.T("col.need"), 20, 'R'}, {d.T("col.have"), 24, 'R'}, {d.T("col.result"), 12, 'L'}}
	h := d.tableH(cols, rows, 8)
	for _, n := range notes {
		h += float64(len(d.wrap(n.text, d.width100(), 8.4, body))) * lineH(8.4)
	}
	d.ensure(h + 2)
	d.table(cols, rows, tableOpts{
		style: func(ri, ci int) (cellStyle, bool) {
			if ci == 3 {
				return cellStyle{st: strong, color: statusRGB(status[ri])}, true
			}
			return cellStyle{}, false
		}})
	for _, n := range notes {
		d.para(n.text, 8.4, body, n.c)
	}
	d.sub(d.T("p.dr_nodes"))
	rows = nil
	for _, n := range fit.Nodes {
		rows = append(rows, []string{n.Cluster, n.Name, fmtGiB(n.MemFree), intOr(n.Threads), strconv.Itoa(n.Placed)})
	}
	d.table([]col{{d.T("col.cluster"), 20, 'L'}, {d.T("col.node"), 20, 'L'}, {d.T("col.free_ram"), 14, 'R'}, {d.T("col.threads"), 10, 'R'}, {d.T("col.placed"), 12, 'R'}}, rows, tableOpts{})
}

func (d *w) answers(r *model.Report, plan sizing.Plan) {
	d.section(6, d.T("p.sec.answers"))
	a := r.Answers
	opt := func(prefix, v string) string {
		if v == "" {
			return d.T("p.not_given")
		}
		return d.T(prefix + v)
	}
	num := func(v float64, unit string) string {
		if v <= 0 {
			return d.T("p.not_given")
		}
		return strconv.FormatFloat(v, 'f', -1, 64) + " " + unit
	}
	tools := append([]string(nil), a.CurrentTools...)
	for i, t := range tools {
		if t == "none" || t == "array" {
			tools[i] = d.T("tool." + t)
		}
	}
	if a.OtherTools != "" {
		tools = append(tools, a.OtherTools)
	}
	list := func(xs []string) string {
		if len(xs) == 0 {
			return d.T("p.not_given")
		}
		return strings.Join(xs, ", ")
	}
	repoWhere, repoFree := d.repoAnswer(r)
	reip := map[string]string{"yes": d.T("yes"), "no": d.T("no"), "unsure": d.T("unsure")}[a.ReIP]
	if reip == "" {
		reip = d.T("p.not_given")
	}
	d.kv([][2]string{
		{d.T("q.dr_site"), opt("dr.", a.DRSite)},
		{d.T("q.link"), num(a.LinkMbps, "Mbps")},
		{d.T("q.distance"), num(a.DistanceKm, "km")},
		{d.T("q.rto") + d.comma() + d.T("q.tier1"), opt("rto.", a.RTOTier1)},
		{d.T("q.rto") + d.comma() + d.T("q.tier2"), opt("rto.", a.RTOTier2)},
		{d.T("q.rto") + d.comma() + d.T("q.tier3"), opt("rto.", a.RTOTier3)},
		{d.T("q.monthly"), strconv.Itoa(a.ArchiveMonthly)},
		{d.T("q.yearly"), strconv.Itoa(a.ArchiveYearly)},
		{d.T("q.compliance"), list(a.Compliance)},
		{d.T("q.reip"), reip},
		{d.T("q.sim"), opt("sim.", a.SimFrequency)},
		{d.T("q.tools"), list(tools)},
		{d.T("q.repo"), repoWhere},
		{d.T("q.repo_free"), repoFree},
		{d.T("q.notes"), nz(d, a.Notes)},
	})
	d.kvmdrLines(d.answerLines(r))
}

func (d *w) method(r *model.Report) {
	d.section(7, d.T("p.sec.method"))
	for _, k := range []string{"p.m_read", "p.m_history", "p.m_used", "p.m_agent", "p.m_units", "p.m_formula"} {
		d.para(d.T(k), 8.8, body, cInk)
		d.gap(1.2)
	}
	seen := map[string]bool{}
	for _, c := range r.Clusters {
		for _, g := range c.Guests {
			for _, f := range g.Flags {
				seen[f] = true
			}
		}
	}
	var rows [][]string
	for _, f := range []string{"self", "passthrough", "bind_mount", "ceph", "ct_storage", "virtio_missing", "ha_no_repl", "ha_local", "short_history", "no_history", "template"} {
		if seen[f] {
			rows = append(rows, []string{d.T("flag." + f), d.T("flagd." + f)})
		}
	}
	if len(rows) > 0 {
		d.sub(d.T("p.m_flags"))
		d.table([]col{{"", 20, 'L'}, {"", 80, 'L'}}, rows, tableOpts{noHead: true, size: 8.4,
			style: func(_, c int) (cellStyle, bool) {
				if c == 0 {
					return cellStyle{st: strong, color: cInk}, true
				}
				return cellStyle{}, false
			}})
	}
	var notes []string
	for _, c := range r.Clusters {
		if bad := ExtraPrivileges(c.TokenPrivileges); len(bad) > 0 {
			notes = append(notes, d.F("p.m_privs", c.Label, strings.Join(bad, ", ")))
		}
		for _, wn := range c.Warnings {
			notes = append(notes, c.Label+": "+wn)
		}
	}
	if len(notes) > 0 {
		d.sub(d.T("p.m_notes"))
		if len(notes) > 40 {
			notes = append(notes[:40], fmt.Sprintf("+ %d", len(notes)-40))
		}
		for _, n := range notes {
			d.para(n, 8, body, cMuted)
		}
	}
}

// extraPrivs lists privileges beyond what reading needs.
func extraPrivs(privs []string) []string {
	var out []string
	for _, p := range privs {
		if !strings.HasSuffix(p, ".Audit") {
			out = append(out, p)
		}
	}
	return out
}

// ExtraPrivileges lists privileges beyond reading, at most 8 and then a count,
// for the pages and the report (a full root token has dozens).
func ExtraPrivileges(privs []string) []string {
	x := extraPrivs(privs)
	if len(x) > 8 {
		x = append(x[:8:8], fmt.Sprintf("+%d", len(x)-8))
	}
	return x
}

func (d *w) next() {
	d.section(8, d.T("p.sec.next"))
	d.para(d.T("p.next1"), 9.4, body, cInk)
	d.gap(1.5)
	d.para(d.F("p.next2", DataFile, GuestsFile), 9, body, cMuted)
	d.gap(6)
	d.ensure(14)
	d.pdf.ImageOptions("logo-black.png", d.left, d.y, 30, 0, false, fpdf.ImageOptions{ImageType: "PNG"}, 0, "")
	d.color(cMuted)
	d.draw(d.left+34, d.y+5.2, "kvmdr.ai  ·  sales@kvmdr.ai", 8.6, strong)
}

func (d *w) footers(version string) {
	n := d.pdf.PageCount()
	for i := 1; i <= n; i++ {
		d.pdf.SetPage(i)
		y := 289.0
		d.color(cMuted)
		tk := d.title
		if tk == "" {
			tk = "p.title"
		}
		tool := d.tool
		if tool == "" {
			tool = "KVMDR Discover"
		}
		x := d.draw(16, y, tool+" "+version, 7, strong)
		d.draw(x+2, y, "·  "+d.T(tk), 7, body)
		p := d.F("p.page", i, n)
		d.draw(194-d.width(p, 7, body), y, p, 7, body)
	}
}
