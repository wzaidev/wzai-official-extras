package ycommon

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// NumPattern is the Chinese/Arabic number character class used by commands.
const NumPattern = `[零一壹二两三四五六七八九十百千万亿0-9]+`

// TimeUnitPattern lists supported time units longest-first.
const TimeUnitPattern = `毫秒|分钟|小时|秒|分|时|天|日|周|月|年|YEAR|MONTH|MINUTE|SECOND|HOUR|WEEK|DAY|S|M|H|D|W|Y`

var (
	durationRe = regexp.MustCompile(`(?i)^\s*(` + NumPattern + `)?\s*(` + TimeUnitPattern + `)?\s*$`)
	digitsRe   = regexp.MustCompile(`^[0-9]+$`)
)

// TranslateChinaNum converts Chinese numerals (零一二两三四五六七八九十百千万亿,
// plus 壹/贰) to int. Pure Arabic digit strings are parsed directly.
func TranslateChinaNum(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if digitsRe.MatchString(s) {
		n, _ := strconv.Atoi(s)
		return n
	}
	digits := map[rune]int{
		'零': 0, '〇': 0,
		'一': 1, '壹': 1,
		'二': 2, '两': 2, '贰': 2,
		'三': 3, '叁': 3,
		'四': 4, '肆': 4,
		'五': 5, '伍': 5,
		'六': 6, '陆': 6,
		'七': 7, '柒': 7,
		'八': 8, '捌': 8,
		'九': 9, '玖': 9,
	}
	units := map[rune]int{
		'十': 10, '拾': 10,
		'百': 100, '佰': 100,
		'千': 1000, '仟': 1000,
	}
	total, section, number := 0, 0, 0
	any := false
	runes := []rune(s)
	for i := 0; i < len(runes); {
		r := runes[i]
		if r >= '0' && r <= '9' {
			// Consume a contiguous ASCII digit run as one number (e.g. "12万").
			n := 0
			j := i
			for j < len(runes) && runes[j] >= '0' && runes[j] <= '9' {
				n = n*10 + int(runes[j]-'0')
				j++
			}
			number = n
			any = true
			i = j
			continue
		}
		if d, ok := digits[r]; ok {
			number = d
			any = true
			i++
			continue
		}
		if u, ok := units[r]; ok {
			if number == 0 {
				number = 1
			}
			section += number * u
			number = 0
			any = true
			i++
			continue
		}
		switch r {
		case '万', '萬':
			section += number
			number = 0
			if section == 0 {
				section = 1
			}
			total += section * 10000
			section = 0
			any = true
		case '亿', '億':
			section += number
			number = 0
			if section == 0 && total == 0 {
				section = 1
			}
			total = (total + section) * 100000000
			section = 0
			any = true
		}
		i++
	}
	if !any {
		return 0
	}
	return total + section + number
}

// TimeUnitSeconds maps a unit token (case-insensitive for letters) to seconds.
func TimeUnitSeconds(unit string) (int, bool) {
	u := strings.TrimSpace(unit)
	if u == "" {
		return 0, false
	}
	switch u {
	case "毫秒":
		return 0, true
	case "秒", "S", "s", "SECOND", "second", "Second":
		return 1, true
	case "分", "分钟", "M", "m", "MIN", "min", "MINUTE", "minute", "Minute":
		return 60, true
	case "时", "小时", "H", "h", "HOUR", "hour", "Hour":
		return 3600, true
	case "天", "日", "D", "d", "DAY", "day", "Day":
		return 86400, true
	case "周", "W", "w", "WEEK", "week", "Week":
		return 604800, true
	case "月", "MONTH", "month", "Month":
		return 2592000, true
	case "年", "Y", "y", "YEAR", "year", "Year":
		return 31536000, true
	}
	return 0, false
}

// ParseDurationText parses strings such as "10分", "十分钟", "1天", "30".
// An empty unit defaults to seconds. count/unit are returned for reply text.
func ParseDurationText(s string) (count int, unit string, seconds int, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, "", 0, false
	}
	s = strings.TrimPrefix(s, "个")
	s = strings.TrimSuffix(s, "个")
	s = strings.ReplaceAll(s, " ", "")
	m := durationRe.FindStringSubmatch(s)
	if m == nil {
		return 0, "", 0, false
	}
	if m[1] == "" && m[2] == "" {
		return 0, "", 0, false
	}
	if m[1] != "" {
		count = TranslateChinaNum(m[1])
	} else {
		count = 1
	}
	unit = m[2]
	if unit == "" {
		unit = "秒"
	}
	mult, okUnit := TimeUnitSeconds(unit)
	if !okUnit {
		return 0, "", 0, false
	}
	if count < 0 {
		return 0, "", 0, false
	}
	if unit == "毫秒" {
		// Sub-second durations are not meaningful for OneBot's second-based ban.
		seconds = count / 1000
	} else {
		seconds = count * mult
	}
	return count, unit, seconds, true
}

// ParseDurationSeconds parses a duration string, applying defaults when no
// numeric part or unit was provided. Returns seconds plus display count/unit.
func ParseDurationSeconds(s string, defaultCount int, defaultUnit string) (count int, unit string, seconds int, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		if defaultUnit == "" {
			defaultUnit = "秒"
		}
		mult, _ := TimeUnitSeconds(defaultUnit)
		return defaultCount, defaultUnit, defaultCount * mult, true
	}
	c, u, sec, valid := ParseDurationText(s)
	if !valid {
		return 0, "", 0, false
	}
	return c, u, sec, true
}

// FormatDuration renders seconds like "1天2小时3分4秒".
func FormatDuration(seconds int64) string {
	if seconds <= 0 {
		return "0秒"
	}
	units := []struct {
		name string
		sec  int64
	}{
		{"年", 31536000}, {"月", 2592000}, {"天", 86400},
		{"小时", 3600}, {"分", 60}, {"秒", 1},
	}
	var b strings.Builder
	rem := seconds
	for _, u := range units {
		if rem >= u.sec {
			n := rem / u.sec
			rem %= u.sec
			fmt.Fprintf(&b, "%d%s", n, u.name)
		}
	}
	return b.String()
}

// FormatUnix renders a unix timestamp as YYYY-MM-DD HH:mm:ss (local/UTC-safe
// fallback for zero values).
func FormatUnix(ts int64) string {
	if ts <= 0 {
		return "未知"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04:05")
}

// ParseNum parses a Chinese/Arabic number string; empty returns def.
func ParseNum(s string, def int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	return TranslateChinaNum(s)
}
