package report

import (
	"fmt"
	"math"
	"time"
)

// Storage is shown in decimal units (1 TB = 1000 GB), as in the KVMDR calculator.
func fmtBytes(b float64) string {
	switch {
	case b <= 0:
		return "0 GB"
	case b >= 100e12:
		return fmt.Sprintf("%.0f TB", b/1e12)
	case b >= 1e12:
		return fmt.Sprintf("%.1f TB", b/1e12)
	case b >= 10e9:
		return fmt.Sprintf("%.0f GB", b/1e9)
	case b >= 1e9:
		return fmt.Sprintf("%.1f GB", b/1e9)
	case b >= 1e6:
		return fmt.Sprintf("%.0f MB", b/1e6)
	}
	return "< 1 MB"
}

// Memory is shown in GiB, as Proxmox shows it.
func fmtGiB(b float64) string {
	g := b / (1 << 30)
	switch {
	case g <= 0:
		return "0 GiB"
	case g >= 10:
		return fmt.Sprintf("%.0f GiB", g)
	}
	return fmt.Sprintf("%.1f GiB", g)
}

func fmtMbps(v float64) string {
	switch {
	case v <= 0:
		return "0 Mbps"
	case v >= 1000:
		return fmt.Sprintf("%.1f Gbps", v/1000)
	case v >= 10:
		return fmt.Sprintf("%.0f Mbps", v)
	case v >= 0.1:
		return fmt.Sprintf("%.1f Mbps", v)
	}
	return "< 0.1 Mbps"
}

func fmtPct(v float64) string {
	if v >= 10 || v == 0 {
		return fmt.Sprintf("%.0f%%", v)
	}
	return fmt.Sprintf("%.1f%%", v)
}

func fmtInt(n int) string {
	s := fmt.Sprintf("%d", n)
	if n < 10000 && n > -10000 {
		return s
	}
	out := []byte{}
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 && s[i-1] != '-' {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}

var monthsEN = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}

func fmtDate(lang string, t time.Time) string {
	t = t.UTC()
	switch lang {
	case "ja":
		return fmt.Sprintf("%d年%d月%d日", t.Year(), t.Month(), t.Day())
	case "ko":
		return fmt.Sprintf("%d년 %d월 %d일", t.Year(), t.Month(), t.Day())
	}
	return fmt.Sprintf("%d %s %d", t.Day(), monthsEN[t.Month()-1], t.Year())
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
