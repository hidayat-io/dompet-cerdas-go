package transaction

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/mthidayat/dompet-cerdas-go/internal/domain"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/datetime"
)

// nowFunc is replaced in tests that need a fixed date.
var nowFunc = datetime.Now

// TextParser is the AI fallback for free-form transaction messages.
type TextParser interface {
	ParseTransaction(ctx context.Context, message string) (*domain.HybridTransactionParseResult, error)
}

// ParseWithFallback tries the deterministic parser first, then asks the AI
// parser only when the message looks like a transaction but local parsing fails.
// AI text results are marked as AI-generated and carry no confidence score, so
// they never pass the auto-save gate.
func ParseWithFallback(ctx context.Context, message string, parser TextParser) (*domain.HybridTransactionParseResult, error) {
	if IsCorrectionRequest(message) {
		return nil, nil
	}
	if !ShouldAttemptTransactionParsing(message) && !ShouldAttemptAITransactionParsing(message) {
		return nil, nil
	}

	if parsed := ParseLocally(message); parsed != nil && len(parsed.Items) > 0 {
		return parsed, nil
	}
	if parser == nil {
		return nil, nil
	}

	parsed, err := parser.ParseTransaction(ctx, message)
	if err != nil {
		return nil, err
	}
	if parsed == nil || len(parsed.Items) == 0 {
		return nil, errors.New("AI returned no transaction items")
	}

	normalized := NormalizeParsedTransactionDrafts(parsed.Items)
	if len(normalized) != len(parsed.Items) {
		return nil, errors.New("AI returned an incomplete transaction")
	}
	if len(normalized) > MaxParsedTransactionItems {
		return nil, errors.New("AI returned too many transaction items")
	}

	// The AI parser does not report dates, so the message itself decides.
	when := findEntryDate(message, nowFunc())
	for i := range normalized {
		if normalized[i].Date == "" {
			normalized[i].Date = when.date
		}
	}

	parsed.Items = normalized
	parsed.UsedAI = true
	return parsed, nil
}

var (
	queryKeywords = []string{
		"berapa", "total", "pengeluaran", "pemasukan", "saldo", "balance",
		"transaksi", "detail", "rincian", "kategori", "breakdown", "boros", "gimana",
		"bagaimana", "tips", "saran", "analisa", "analisis", "history", "riwayat", "daftar", "list",
	}

	QueryPrefixRegex          = regexp.MustCompile(`(?i)^(tampilkan|tampilin|tunjukkan|lihat(?:kan)?|liat(?:in)?|show|cek)\b`)
	TransactionQueryWordRegex = regexp.MustCompile(`(?i)\b(trans(?:aksi)?s?|transs|transaski|transaksi|transsaksi|tranaksi|transactions?|txs?)\b`)
	QueryTargetRegex          = regexp.MustCompile(`(?i)\b(trans(?:aksi)?s?|transs|transaski|transaksi|transsaksi|tranaksi|transactions?|txs?)\b|\b(riwayat|detail|rincian|pengeluaran|pemasukan|saldo|kategori|breakdown)\b`)
	QueryOrderOrTimeRegex     = regexp.MustCompile(`(?i)\b(terakhir|sekarang|hari\s+ini|minggu\s+ini|bulan\s+ini|bln\s+ini|bulan\s+ni|kemarin|hari\s+terakhir|last|latest)\b`)
	QueryRankingRegex         = regexp.MustCompile(`(?i)\b(top|biggest|highest|largest|tertinggi|terbesar|terbanyak)\b`)
	EntryPrefixRegex          = regexp.MustCompile(`(?i)^(tambah(?:in)?|catat(?:kan)?|input|masukin|masukan|record|log)\s+`)
	ExplicitEntryVerb         = regexp.MustCompile(`(?i)^(tambah(?:in)?|catat(?:kan)?|input|masukin|masukan)\b`)
	AITransactionActionRegex  = regexp.MustCompile(`(?i)\b(?:beli|bayar|makan|minum|kopi|parkir|belanja|transfer|top\s*up|isi\s+ulang|gaji|bonus|terima)\b`)
	AINominalWordRegex        = regexp.MustCompile(`(?i)\b(?:ribu|rebu|rbu|juta|rupiah|rb|jt|milyar|miliar|seribu|sejuta)\b`)
	AmountRegex               = regexp.MustCompile(`(?i)(?:rp\s*|idr\s*)?\d[\d.,]*\s*(?:k|rb|ribu|rebu|rbu|jt|juta|m|milyar|miliar)?\b`)
	ProductVolumeSuffixRegex  = regexp.MustCompile(`(?i)^\d*(?:[.,]\d+)?\s*(?:ml|l|liter|litre)\b`)
	CorrectionRequestRegex    = regexp.MustCompile(`(?i)^(?:tolong\s+)?(?:(?:hapus(?:in|kan)?|batalkan|batalin|undo|delete|cancel|edit|ubah|koreksi|revisi)\b|ganti\b.*\bjadi\b)`)
	listMarkerRegex           = regexp.MustCompile(`^\s*(?:\d{1,2}[.)]\s+|[-•*]\s+)`)
	LocalMultiEntrySeparator  = regexp.MustCompile(`(?i)\s+(?:dan|lalu|terus|trus|&)\s+`)
)

// IsCorrectionRequest reports a request to delete or change a transaction. The
// bot cannot do that yet, and "hapus 25rb kopi" must never become a new expense.
func IsCorrectionRequest(message string) bool {
	return CorrectionRequestRegex.MatchString(strings.TrimSpace(message))
}

func ShouldAttemptAITransactionParsing(message string) bool {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.ContainsAny(trimmed, "?？") {
		return false
	}
	if containsQueryKeywords(trimmed) && !ExplicitEntryVerb.MatchString(trimmed) {
		return false
	}
	return (ExplicitEntryVerb.MatchString(trimmed) || AITransactionActionRegex.MatchString(trimmed)) &&
		AINominalWordRegex.MatchString(trimmed)
}

func containsQueryKeywords(message string) bool {
	lower := strings.ToLower(message)
	for _, kw := range queryKeywords {
		// INHERITED BEHAVIOR: Substring matching is used instead of word boundaries.
		// "bayar listrik 350rb" gets rejected because "listrik" contains "list".
		// See ADR-013. We preserve this for exact bug-for-bug parity.
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func looksLikeQueryMessage(message string) bool {
	lower := strings.TrimSpace(strings.ToLower(message))
	if containsQueryKeywords(lower) {
		return true
	}
	if QueryPrefixRegex.MatchString(lower) && (QueryTargetRegex.MatchString(lower) || QueryOrderOrTimeRegex.MatchString(lower)) {
		return true
	}

	// Dynamic regex: \b\d+\s* + TRANSACTION_QUERY_WORD body + \s+terakhir\b
	if regexp.MustCompile(`(?i)\b\d+\s*(trans(?:aksi)?s?|transs|transaski|transaksi|transsaksi|tranaksi|transactions?|txs?)\s+terakhir\b`).MatchString(lower) {
		return true
	}

	if regexp.MustCompile(`(?i)\b(?:(?:last|latest)\s+\d+|\d+\s+(?:last|latest))\s*(trans(?:aksi)?s?|transs|transaski|transaksi|transsaksi|tranaksi|transactions?|txs?)\b`).MatchString(lower) {
		return true
	}

	if regexp.MustCompile(`(?i)\btop\s+\d+\b`).MatchString(lower) && TransactionQueryWordRegex.MatchString(lower) {
		return true
	}

	if QueryRankingRegex.MatchString(lower) && regexp.MustCompile(`\b\d+\b`).MatchString(lower) && TransactionQueryWordRegex.MatchString(lower) {
		return true
	}
	return false
}

// ShouldAttemptTransactionParsing guards the parser. False positives here
// lead to silent erroneous financial records.
func ShouldAttemptTransactionParsing(message string) bool {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "/") {
		return false
	}
	if strings.Contains(trimmed, "?") || strings.Contains(trimmed, "？") {
		return false
	}

	lower := strings.ToLower(trimmed)
	hasExplicitEntryVerb := ExplicitEntryVerb.MatchString(lower)

	if !hasExplicitEntryVerb && looksLikeQueryMessage(trimmed) {
		return false
	}

	if IsCorrectionRequest(trimmed) {
		return false
	}

	if hits, _ := findAmounts(trimmed); len(hits) == 0 {
		return false
	}

	if containsQueryKeywords(trimmed) && !hasExplicitEntryVerb {
		return false
	}

	return true
}

// MaxParsedTransactionItems caps how many drafts a single message may produce,
// matching MAX_PARSED_TRANSACTION_ITEMS in transactionParsingService.ts.
//
// The legacy local parser does not apply this cap; only the LLM path slices to
// it. It is applied here as a defensive bound, which is safe because the local
// parser requires exactly one amount per segment and 20 segments is far beyond
// any real message.
const MaxParsedTransactionItems = 20

// ParseLocally parses a message using only regex, with no LLM call.
//
// It returns nil when any segment fails to yield a draft, which is how the
// caller learns to fall back to the LLM. Partial results are never returned: the
// legacy parser requires every segment to parse, otherwise a message like
// "makan 25rb, ngobrol" would silently save only the first half.
func ParseLocally(message string) *domain.HybridTransactionParseResult {
	segments := splitCandidateSegments(message)
	if len(segments) == 0 {
		return nil
	}

	needsReview := false
	items := make([]domain.ParsedTransactionDraft, 0, len(segments))
	for _, segment := range segments {
		item, review := extractManualTransactionLocal(segment)
		if item == nil {
			return nil
		}
		items = append(items, *item)
		needsReview = needsReview || review
	}

	// "kemarin makan 25rb, parkir 5rb": a leading date covers the whole message.
	if when := findEntryDate(segments[0], nowFunc()); when.date != "" && strings.TrimSpace(segments[0][:when.start]) == "" {
		for i := range items {
			if items[i].Date == "" {
				items[i].Date = when.date
			}
		}
	}

	if len(items) == 0 {
		return nil
	}
	if len(items) > MaxParsedTransactionItems {
		items = items[:MaxParsedTransactionItems]
	}

	// Confidence gates auto-save: only a single-item parse is confident enough to
	// skip user confirmation (transactionParsingService.ts:271).
	confidence := domain.Confidence("medium")
	if len(items) == 1 && !needsReview {
		confidence = domain.Confidence("high")
	}

	return &domain.HybridTransactionParseResult{
		Items:       items,
		UsedAI:      false,
		Confidence:  confidence,
		NeedsReview: needsReview,
	}
}

// splitCandidateSegments divides a message into per-transaction segments.
//
// Separator precedence is newline, then semicolon, then comma, then conjunction.
// Comma and conjunction only split when the message contains more than one
// amount, so "beli kopi, gula 25rb" stays a single transaction.
func splitCandidateSegments(message string) []string {
	normalized := strings.TrimSpace(message)
	if normalized == "" {
		return nil
	}

	hits, _ := findAmounts(normalized)
	amountCount := len(hits)

	var raw []string
	switch {
	case strings.Contains(normalized, "\n"):
		raw = strings.Split(normalized, "\n")
	case strings.Contains(normalized, ";"):
		raw = strings.Split(normalized, ";")
	case amountCount > 1 && strings.Contains(normalized, ","):
		raw = splitAtCommas(normalized)
	case amountCount > 1 && LocalMultiEntrySeparator.MatchString(normalized):
		raw = LocalMultiEntrySeparator.Split(normalized, -1)
	default:
		raw = []string{normalized}
	}

	segments := make([]string, 0, len(raw))
	for _, s := range raw {
		s = listMarkerRegex.ReplaceAllString(s, "")
		s = strings.TrimSpace(EntryPrefixRegex.ReplaceAllString(s, ""))
		if s != "" {
			segments = append(segments, s)
		}
	}
	return segments
}

// splitAtCommas splits on commas except those inside a number, so "1,5jt kos"
// is not torn into "1" and "5jt kos".
func splitAtCommas(message string) []string {
	isDigit := func(i int) bool { return i >= 0 && i < len(message) && message[i] >= '0' && message[i] <= '9' }

	var parts []string
	start := 0
	for i := range len(message) {
		if message[i] != ',' || (isDigit(i-1) && isDigit(i+1)) {
			continue
		}
		parts = append(parts, message[start:i])
		start = i + 1
	}
	return append(parts, message[start:])
}

// extractManualTransactionLocal reads one segment. needsReview is true when the
// draft is plausible but must not be saved without confirmation.
func extractManualTransactionLocal(segment string) (draft *domain.ParsedTransactionDraft, needsReview bool) {
	catKeywordRegex := regexp.MustCompile(`(?i)\b(cat|categ|category|kategori|kat|ktg|ktgr|kate)\b\s*[:\-]?\s*([a-zA-ZÀ-ÿ0-9]+(?:\s+[a-zA-ZÀ-ÿ0-9]+){0,2})`)
	var categoryHint string
	cleanedMessage := segment

	if m := catKeywordRegex.FindStringSubmatch(segment); len(m) > 0 {
		categoryHint = strings.TrimSpace(m[2])
		cleanedMessage = strings.Replace(cleanedMessage, m[0], " ", 1)
		cleanedMessage = regexp.MustCompile(`\s{2,}`).ReplaceAllString(cleanedMessage, " ")
		cleanedMessage = strings.TrimSpace(cleanedMessage)
	}

	when := findEntryDate(cleanedMessage, nowFunc())
	if when.date != "" {
		cleanedMessage = strings.TrimSpace(strings.TrimSpace(cleanedMessage[:when.start]) + " " + strings.TrimSpace(cleanedMessage[when.end:]))
	}

	hits, strayNumber := findAmounts(cleanedMessage)
	if len(hits) != 1 {
		return nil, false
	}
	hit := hits[0]

	description := cleanedMessage[:hit.start] + " " + cleanedMessage[hit.end:]
	description = regexp.MustCompile(`[\s:;\-–—]+$`).ReplaceAllString(description, "")
	description = strings.TrimSpace(description)

	if description == "" {
		return nil, false
	}

	if categoryHint == "" {
		categoryHint = categoryHintFor(description)
	}

	return &domain.ParsedTransactionDraft{
		Amount:       hit.value,
		Description:  description,
		CategoryHint: categoryHint,
		SourceText:   strings.TrimSpace(segment),
		Date:         when.date,
	}, hit.ambiguous || strayNumber || when.date != "" || when.unclear
}

// NormalizeParsedTransactionDrafts sanitizes the results.
func NormalizeParsedTransactionDrafts(items []domain.ParsedTransactionDraft) []domain.ParsedTransactionDraft {
	var valid []domain.ParsedTransactionDraft
	for _, it := range items {
		if it.Amount > 0 && strings.TrimSpace(it.Description) != "" {

			valid = append(valid, it)
		}
	}
	return valid
}

// ReceiptAutoSaveConfidenceThreshold is the minimum numeric confidence a
// receipt extraction must strictly exceed to skip the confirmation step.
const ReceiptAutoSaveConfidenceThreshold = 90

// ShouldAutoSave is the auto-save gate.
// CRITICAL: This is the most dangerous path. False positives silently write wrong financial records.
// SEE ADR-011: Audit logging is required in Go. ADR-016 adds one exception: a
// single-item AI result may auto-save when its ConfidenceScore strictly exceeds
// ReceiptAutoSaveConfidenceThreshold, which only the receipt-photo path ever
// sets; text and voice results carry a zero score and stay blocked. ADR-018
// relaxes the category leg: categoryUntrusted is only true when resolution
// confidence was below "high", so a high-confidence classifier pick no longer
// blocks a deterministic single-item parse.
func ShouldAutoSave(result *domain.HybridTransactionParseResult, categoryUntrusted bool) bool {
	if result == nil || result.NeedsReview {
		return false
	}
	if len(result.Items) != 1 || categoryUntrusted {
		return false
	}
	if !result.UsedAI {
		return true
	}
	return result.ConfidenceScore > ReceiptAutoSaveConfidenceThreshold
}
