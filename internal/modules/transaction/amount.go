package transaction

import (
	"regexp"
	"strings"

	"github.com/mthidayat/dompet-cerdas-go/internal/shared/money"
)

// Batas nominal yang dianggap wajar untuk disimpan tanpa konfirmasi.
const (
	// minBareAmount: angka polos di bawah ini ("jam 12", "top 5", "kopi 15")
	// bukan nominal rupiah.
	minBareAmount = 100
	// minTrustedBareAmount: angka polos di bawah ini ("permen 500") mungkin
	// nominal, mungkin juga bukan.
	minTrustedBareAmount = 1_000
	// maxTrustedAmount: mulai angka ini salah baca (nomor rekening, "5m" untuk
	// 5 meter) lebih mungkin daripada transaksi harian.
	maxTrustedAmount = 100_000_000
	// maxParsableAmount: di atas ini pasti bukan nominal.
	maxParsableAmount = 10_000_000_000_000
	// minAccountNumberDigits: panjang minimum nomor telepon/rekening.
	minAccountNumberDigits = 9
)

const unitWords = `kg|kilo|gr|gram|g|ons|pcs|pc|buah|biji|bungkus|porsi|botol|gelas|orang|org|pax|hari|jam|menit|minggu|bulan|bln|tahun|thn|malam|lembar|pasang|lusin|pack|pak|dus|box|cup|km|cm|mm|meter|gb|mb|kali|ekor|ikat|slice|item|tiket`

var (
	amountShapeRegex = regexp.MustCompile(`(?i)^(rp\s*|idr\s*)?(\d[\d.,]*)\s*([a-z]*)$`)
	// wellFormedNumberRegex menerima angka polos, pemisah ribuan yang benar, dan
	// ekor desimal ("50.000,00").
	wellFormedNumberRegex = regexp.MustCompile(`^(?:\d+|\d{1,3}(?:\.\d{3})+(?:,\d{1,2})?|\d{1,3}(?:,\d{3})+(?:\.\d{1,2})?|\d{4,}[.,]\d{1,2})$`)
	groupedNumberRegex    = regexp.MustCompile(`^\d{1,3}(?:[.,]\d{3})+$`)
	unitSuffixRegex       = regexp.MustCompile(`(?i)^\d*(?:[.,]\d+)?\s*(?:(?:` + unitWords + `)\b|%)`)
	clockPrefixRegex      = regexp.MustCompile(`(?i)\b(?:jam|pukul|pkl)\s*(?:\d{1,2}:)?$`)
	clockValueRegex       = regexp.MustCompile(`^\d{1,2}(?:[.]\d{2})?$`)
	referencePrefixRegex  = regexp.MustCompile(`(?i)\b(?:no|nomor|rek|rekening|va)\b[.:]?\s*$`)
	recipientPrefixRegex  = regexp.MustCompile(`(?i)\bke\s*$`)
	multiplierBefore      = regexp.MustCompile(`(?i)\b(\d{1,3})\s*(?:[x×*]|(?:[a-z]+\s*)?@)\s*$`)
	multiplierAfter       = regexp.MustCompile(`(?i)^\s*[x×*]\s*(\d{1,3})\b`)
)

// amountHit is one nominal found in a message.
type amountHit struct {
	start, end int
	value      int64
	// ambiguous marks a reading that could be wrong, so it must not be saved
	// without the user confirming it.
	ambiguous bool
}

// findAmounts returns the rupiah nominals in a message, leaving out numbers that
// are clearly something else: clock times, quantities, volumes, account numbers.
//
// strayNumber reports a leftover number that is neither a nominal nor a
// recognised quantity ("kopi 15 roti 20rb"), which makes the reading uncertain.
func findAmounts(message string) (hits []amountHit, strayNumber bool) {
	for _, index := range AmountRegex.FindAllStringIndex(message, -1) {
		before, token, after := message[:index[0]], message[index[0]:index[1]], message[index[1]:]
		if ProductVolumeSuffixRegex.MatchString(after) {
			continue
		}

		shape := amountShapeRegex.FindStringSubmatch(strings.TrimSpace(token))
		if shape == nil {
			continue
		}
		number := strings.TrimRight(shape[2], ".,")
		bare := shape[1] == "" && shape[3] == ""

		if bare && isNonMonetaryNumber(before, number) {
			continue
		}

		value, ok := money.ParseAmount(strings.TrimSpace(token))
		if !ok || value <= 0 || value > maxParsableAmount {
			continue
		}
		if bare && value < minTrustedBareAmount && unitSuffixRegex.MatchString(after) {
			continue
		}

		multiplier, multiplied := quantityMultiplier(before, after)
		if bare && value < minBareAmount && !multiplied {
			if value >= 10 {
				strayNumber = true
			}
			continue
		}

		hit := amountHit{start: index[0], end: index[1], value: value * multiplier}
		switch {
		case multiplied,
			bare && value < minTrustedBareAmount,
			value < minBareAmount,
			hit.value >= maxTrustedAmount,
			strings.EqualFold(shape[3], "m"),
			shape[3] == "" && !wellFormedNumberRegex.MatchString(number),
			shape[3] != "" && groupedNumberRegex.MatchString(number):
			hit.ambiguous = true
		}
		hits = append(hits, hit)
	}
	return hits, strayNumber
}

func isNonMonetaryNumber(before, number string) bool {
	if clockPrefixRegex.MatchString(before) && clockValueRegex.MatchString(number) {
		return true
	}
	if referencePrefixRegex.MatchString(before) {
		return true
	}
	isLongNumber := len(number) >= minAccountNumberDigits && !strings.ContainsAny(number, ".,")
	return isLongNumber && (strings.HasPrefix(number, "0") || recipientPrefixRegex.MatchString(before))
}

// quantityMultiplier reads "2x15rb", "2 pcs @15rb" and "15rb x 2".
func quantityMultiplier(before, after string) (int64, bool) {
	m := multiplierBefore.FindStringSubmatch(before)
	if m == nil {
		m = multiplierAfter.FindStringSubmatch(after)
	}
	if m == nil {
		return 1, false
	}
	quantity, ok := money.ParseAmount(m[1])
	if !ok || quantity <= 0 {
		return 1, false
	}
	return quantity, true
}
