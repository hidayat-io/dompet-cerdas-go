package transaction

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mthidayat/dompet-cerdas-go/internal/shared/datetime"
)

const monthWords = `januari|jan|februari|feb|maret|mar|april|apr|mei|juni|jun|juli|jul|agustus|agu|agt|september|sep|oktober|okt|november|nov|desember|des`

var (
	// vagueDateRegex: menyebut waktu lain tapi tanggal persisnya tidak diketahui.
	vagueDateRegex = regexp.MustCompile(`(?i)\b(?:minggu|pekan|bulan|tahun|senin|selasa|rabu|kamis|jumat|jum'at|sabtu|ahad)\s+(?:lalu|kemarin|kemaren|depan)\b|\bbesok\b`)

	dayBeforeYesterdayRegex = regexp.MustCompile(`(?i)\b(?:kemarin|kemaren|kmrn)\s+(?:lusa|dulu)\b`)
	daysAgoRegex            = regexp.MustCompile(`(?i)\b(\d{1,2})\s+hari\s+(?:(?:yang|yg)\s+)?(?:lalu|kemarin|kemaren)\b`)
	yesterdayRegex          = regexp.MustCompile(`(?i)\b(?:kemarin|kemaren|kmrn|semalam|tadi\s+malam)\b`)
	numericDateRegex        = regexp.MustCompile(`(?i)\b(?:tgl|tanggal)\.?\s*(\d{1,2})\s*[/-]\s*(\d{1,2})(?:\s*[/-]\s*(\d{4}|\d{2}))?\b`)
	fullNumericDateRegex    = regexp.MustCompile(`\b(\d{1,2})[/-](\d{1,2})[/-](\d{4})\b`)
	namedDateRegex          = regexp.MustCompile(`(?i)\b(?:(?:tgl|tanggal)\.?\s*)?(\d{1,2})\s+(` + monthWords + `)(?:\s+(\d{4}))?\b`)
	dayOnlyDateRegex        = regexp.MustCompile(`(?i)\b(?:tgl|tanggal)\.?\s*(\d{1,2})\b`)

	monthPrefixes = []string{"jan", "feb", "mar", "apr", "mei", "jun", "jul", "ag", "sep", "okt", "nov", "des"}
)

// entryDate is what a message says about when the transaction happened.
type entryDate struct {
	// date is "YYYY-MM-DD", or empty when the message does not name another day.
	date string
	// start and end delimit the phrase inside the message.
	start, end int
	// unclear means another time is mentioned but cannot be resolved to a day.
	unclear bool
}

// findEntryDate looks for a past date in a transaction message. Without it
// "makan kemarin 25rb" would be booked on today.
func findEntryDate(message string, now time.Time) entryDate {
	if vagueDateRegex.MatchString(message) {
		return entryDate{unclear: true}
	}

	relative := func(index []int, days int) entryDate {
		return entryDate{date: now.AddDate(0, 0, -days).Format(time.DateOnly), start: index[0], end: index[1]}
	}
	if index := dayBeforeYesterdayRegex.FindStringIndex(message); index != nil {
		return relative(index, 2)
	}
	if index := daysAgoRegex.FindStringSubmatchIndex(message); index != nil {
		days, _ := strconv.Atoi(message[index[2]:index[3]])
		return relative(index, days)
	}
	if index := yesterdayRegex.FindStringIndex(message); index != nil {
		return relative(index, 1)
	}

	return findCalendarDate(message, now)
}

// CalendarDate returns the date a message names ("31 desember", "tgl 5"), as
// "YYYY-MM-DD", or "" when it names none. Without a year the most recent one
// that is not in the future is meant.
func CalendarDate(message string, now time.Time) string {
	return findCalendarDate(message, now).date
}

func findCalendarDate(message string, now time.Time) entryDate {
	for _, pattern := range []*regexp.Regexp{numericDateRegex, fullNumericDateRegex, namedDateRegex, dayOnlyDateRegex} {
		index := pattern.FindStringSubmatchIndex(message)
		if index == nil {
			continue
		}
		groups := pattern.FindStringSubmatch(message)
		date, ok := resolveCalendarDate(groups[1:], now)
		if !ok {
			return entryDate{unclear: true}
		}
		return entryDate{date: date, start: index[0], end: index[1]}
	}
	return entryDate{}
}

// resolveCalendarDate turns day[, month[, year]] into the most recent matching
// date that is not in the future.
func resolveCalendarDate(parts []string, now time.Time) (string, bool) {
	part := func(i int) string {
		if i < len(parts) {
			return strings.ToLower(parts[i])
		}
		return ""
	}

	day, err := strconv.Atoi(part(0))
	if err != nil {
		return "", false
	}

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, datetime.Location())
	valid := func(year int, month time.Month) (time.Time, bool) {
		d := time.Date(year, month, day, 0, 0, 0, 0, datetime.Location())
		return d, d.Day() == day && d.Month() == month && !d.After(today)
	}

	if part(1) == "" {
		firstOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, datetime.Location())
		if day > now.Day() {
			firstOfMonth = firstOfMonth.AddDate(0, -1, 0)
		}
		d, ok := valid(firstOfMonth.Year(), firstOfMonth.Month())
		return d.Format(time.DateOnly), ok
	}

	month, err := strconv.Atoi(part(1))
	if err != nil {
		for i, prefix := range monthPrefixes {
			if strings.HasPrefix(part(1), prefix) {
				month = i + 1
				break
			}
		}
	}
	if month < 1 || month > 12 {
		return "", false
	}

	if part(2) != "" {
		year, err := strconv.Atoi(part(2))
		if err != nil {
			return "", false
		}
		if year < 100 {
			year += 2000
		}
		d, ok := valid(year, time.Month(month))
		return d.Format(time.DateOnly), ok
	}

	if d, ok := valid(now.Year(), time.Month(month)); ok {
		return d.Format(time.DateOnly), true
	}
	d, ok := valid(now.Year()-1, time.Month(month))
	return d.Format(time.DateOnly), ok
}
