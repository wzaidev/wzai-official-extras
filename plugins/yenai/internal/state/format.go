package state

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// SizePart is the aloneUnit form of GetFileSize: {"size":"1.00","suffix":" KB"}.
type SizePart struct {
	Size   string `json:"size"`
	Suffix string `json:"suffix"`
}

var sizeUnits = []string{"B", "K", "M", "G", "T"}
var sizePowers = []float64{1, 1024, 1024 * 1024, 1024 * 1024 * 1024, 1024 * 1024 * 1024 * 1024}

// FileSizeString mirrors getFileSize(size, {showByte, showSuffix}) returning a
// string. showByte controls the "B" branch for values below 1KB; showSuffix
// controls the trailing "B" of larger units.
func FileSizeString(size float64, showByte, showSuffix bool) string {
	if math.IsNaN(size) || math.IsInf(size, 0) || size < 0 {
		size = 0
	}
	if showByte && size < 1024 {
		return strconv.FormatFloat(size, 'f', 2, 64) + " B"
	}
	unitIndex := 1
	for unitIndex < len(sizePowers)-1 && size >= sizePowers[unitIndex+1] {
		unitIndex++
	}
	suffix := " " + sizeUnits[unitIndex]
	if showSuffix {
		suffix += "B"
	}
	return strconv.FormatFloat(size/sizePowers[unitIndex], 'f', 2, 64) + suffix
}

// FileSizeParts mirrors getFileSize(size, {aloneUnit:true}).
func FileSizeParts(size float64, showByte, showSuffix bool) SizePart {
	if math.IsNaN(size) || math.IsInf(size, 0) || size < 0 {
		size = 0
	}
	if showByte && size < 1024 {
		return SizePart{Size: strconv.FormatFloat(size, 'f', 2, 64), Suffix: " B"}
	}
	unitIndex := 1
	for unitIndex < len(sizePowers)-1 && size >= sizePowers[unitIndex+1] {
		unitIndex++
	}
	suffix := " " + sizeUnits[unitIndex]
	if showSuffix {
		suffix += "B"
	}
	return SizePart{
		Size:   strconv.FormatFloat(size/sizePowers[unitIndex], 'f', 2, 64),
		Suffix: suffix,
	}
}

// FormatFileSize is getFileSize(size) with default options
// (decimalPlaces=2, showByte=true, showSuffix=true).
func FormatFileSize(size float64) string {
	return FileSizeString(size, true, true)
}

// FormatDuration mirrors formatDuration(seconds, "dd天 hh:mm:ss") when space
// is true and "dd天hh:mm:ss" when false. Hours wrap at 24 (days carry the
// rest), minutes and seconds are zero padded.
func FormatDuration(seconds int64, space bool) string {
	if seconds < 0 {
		seconds = 0
	}
	day := seconds / 86400
	hour := (seconds / 3600) % 24
	minute := (seconds / 60) % 60
	sec := seconds % 60
	sep := ""
	if space {
		sep = " "
	}
	return fmt.Sprintf("%d天%s%02d:%02d:%02d", day, sep, hour, minute, sec)
}

// FormatUptimeSeconds formats a float second count like FormatDuration.
func FormatUptimeSeconds(seconds float64, space bool) string {
	if seconds < 0 {
		seconds = 0
	}
	return FormatDuration(int64(seconds), space)
}

// FormatCommas inserts thousands separators like
// value.replace(/\B(?=(\d{3})+(?!\d))/g, ",").
func FormatCommas(s string) string {
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	if strings.ContainsAny(s, ".eE") {
		return map[bool]string{true: "-", false: ""}[neg] + s
	}
	n := len(s)
	if n <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := n % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if n > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < n; i += 3 {
		b.WriteString(s[i : i+3])
		if i+3 < n {
			b.WriteByte(',')
		}
	}
	return b.String()
}

// ResourceCircle ports Circle() from SystemResources/index.js:
// perimeter = 3.14 * 88, per = perimeter - perimeter*res, color thresholds
// >=0.9 high, >=0.8 medium, otherwise the rotating low color (or --low-color).
func ResourceCircle(pct float64, userColor string) (per float64, color string) {
	if math.IsNaN(pct) || pct < 0 {
		pct = 0
	}
	if pct > 1 {
		pct = 1
	}
	const perimeter = 3.14 * 88
	per = perimeter - perimeter*pct
	color = userColor
	if pct >= 0.9 {
		color = "var(--high-color)"
	} else if pct >= 0.8 {
		color = "var(--medium-color)"
	}
	if color == "" {
		color = "var(--low-color)"
	}
	return per, color
}

// DiskCircle ports the disk ring formula from FsSize.js.
func DiskCircle(usePct float64) float64 {
	if math.IsNaN(usePct) || usePct < 0 {
		usePct = 0
	}
	if usePct > 100 {
		usePct = 100
	}
	const perimeter = 3.14 * 54
	return perimeter - perimeter*(usePct/100)
}

// DiskColor ports setColor() from FsSize.js (thresholds >=90 high, >=70
// medium, otherwise rotating low color).
func DiskColor(usePct float64, userColor string) string {
	if usePct >= 90 {
		return "var(--high-color)"
	}
	if usePct >= 70 {
		return "var(--medium-color)"
	}
	if userColor != "" {
		return userColor
	}
	return "var(--low-color)"
}

// lowColorPicker rotates through the configured low progress bar colors
// (style.progressBarColor.low). An empty list yields "" (CSS --low-color).
type lowColorPicker struct {
	colors []string
	n      int
}

func (p *lowColorPicker) next() string {
	if len(p.colors) == 0 {
		return ""
	}
	c := p.colors[p.n%len(p.colors)]
	p.n++
	return c
}

// formatGHz renders MHz as a compact GHz number like systeminformation does.
func formatGHz(mhz float64) string {
	if math.IsNaN(mhz) || mhz <= 0 {
		return ""
	}
	s := strconv.FormatFloat(mhz/1000, 'f', 2, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s + "GHz"
}

// toStringFixed1 formats a float with one decimal.
func toStringFixed1(v float64) string {
	return strconv.FormatFloat(v, 'f', 1, 64)
}
