package transaction

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"sync"

	"github.com/disintegration/imaging"

	"github.com/mthidayat/dompet-cerdas-go/internal/domain"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/antigravity"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/datetime"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/gemini"
)

// MaxReceiptBytes caps the decoded upload, matching the legacy scanReceipt
// callable. Anything larger is rejected before it reaches the decoder.
const MaxReceiptBytes = 5 * 1024 * 1024

// receiptMaxWidth and receiptJPEGQuality control the downscale applied before
// upload. ADR-003 replaced the Tesseract pipeline with Gemini Vision, so the
// preprocessing that existed to help OCR (grayscale, contrast normalisation) is
// gone; all that remains is making the image cheap to send.
const (
	receiptMaxWidth    = 1200
	receiptJPEGQuality = 80
)

// ErrReceiptTooLarge is returned for an oversized upload.
var ErrReceiptTooLarge = errors.New("receipt image exceeds the size limit")

// ErrQuotaExceeded is returned when Gemini quota / spending cap is exhausted.
var ErrQuotaExceeded = errors.New("gemini quota exceeded")

// ReceiptAnalyzer is the vision leg of receipt scanning, kept as an interface so
// the resize path can be tested without calling the model.
type ReceiptAnalyzer interface {
	AnalyzeReceiptVision(ctx context.Context, imageBytes []byte, mimeType string) (string, error)
}

// maxDecodedBytes bounds the memory one photo may take once decoded; the service
// runs with a 200 MB limit and a small file can unpack to a huge image.
const maxDecodedBytes = 96 << 20

// decoding lets one photo at a time be unpacked, for the same reason.
var decoding sync.Mutex

// CompressReceiptImage downscales an image to at most receiptMaxWidth, turns it
// upright, and re-encodes it as JPEG.
//
// An image that cannot be decoded, or is too large to, is returned unchanged so
// an exotic but valid format still reaches the model.
func CompressReceiptImage(raw []byte) ([]byte, string) {
	original := http.DetectContentType(raw)

	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return raw, original
	}
	bytesPerPixel := 4
	if format == "jpeg" {
		bytesPerPixel = 3
	}
	if config.Width*config.Height > maxDecodedBytes/bytesPerPixel {
		return raw, original
	}

	decoding.Lock()
	defer decoding.Unlock()

	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return raw, original
	}

	orientation := 1
	if format == "jpeg" {
		orientation = jpegOrientation(raw)
	}
	// Resized before it is turned, because turning copies the whole image. From 5
	// up the picture lies on its side, so its final width is the current height.
	if orientation >= 5 {
		if img.Bounds().Dy() > receiptMaxWidth {
			img = imaging.Resize(img, 0, receiptMaxWidth, imaging.Lanczos)
		}
	} else if img.Bounds().Dx() > receiptMaxWidth {
		img = imaging.Resize(img, receiptMaxWidth, 0, imaging.Lanczos)
	}
	img = upright(img, orientation)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: receiptJPEGQuality}); err != nil {
		return raw, original
	}
	return buf.Bytes(), "image/jpeg"
}

// upright undoes the rotation an EXIF orientation value describes.
func upright(img image.Image, orientation int) image.Image {
	switch orientation {
	case 2:
		return imaging.FlipH(img)
	case 3:
		return imaging.Rotate180(img)
	case 4:
		return imaging.FlipV(img)
	case 5:
		return imaging.Transpose(img)
	case 6:
		return imaging.Rotate270(img)
	case 7:
		return imaging.Transverse(img)
	case 8:
		return imaging.Rotate90(img)
	}
	return img
}

// jpegOrientation reads the EXIF orientation tag (1-8), or 1 when there is none.
// Phones store photos sideways plus this tag, and re-encoding drops the tag.
func jpegOrientation(raw []byte) int {
	for pos := 2; pos+4 <= len(raw) && raw[pos] == 0xFF; {
		marker, size := raw[pos+1], int(binary.BigEndian.Uint16(raw[pos+2:]))
		end := pos + 2 + size
		if marker == 0xDA || size < 2 || end > len(raw) {
			break
		}
		if tiff, ok := bytes.CutPrefix(raw[pos+4:end], []byte("Exif\x00\x00")); ok && marker == 0xE1 && len(tiff) >= 8 {
			var order binary.ByteOrder = binary.LittleEndian
			if tiff[0] == 'M' {
				order = binary.BigEndian
			}
			directory := int64(order.Uint32(tiff[4:]))
			if directory+2 > int64(len(tiff)) {
				return 1
			}
			entries := tiff[directory+2:]
			for range order.Uint16(tiff[directory:]) {
				if len(entries) < 12 {
					return 1
				}
				if order.Uint16(entries) == 0x0112 {
					return int(order.Uint16(entries[8:]))
				}
				entries = entries[12:]
			}
			return 1
		}
		pos = end
	}
	return 1
}

// AnalyzeReceipt extracts structured data from a receipt photo, porting
// analyzeReceipt (geminiService.ts) onto the Gemini Vision path chosen in
// ADR-003.
//
// Defaults are filled in after parsing rather than trusted from the model: an
// empty date or currency would otherwise be written straight onto a transaction.
func AnalyzeReceipt(ctx context.Context, analyzer ReceiptAnalyzer, raw []byte) (domain.ReceiptData, error) {
	if len(raw) == 0 {
		return domain.ReceiptData{}, errors.New("empty image")
	}
	if len(raw) > MaxReceiptBytes {
		return domain.ReceiptData{}, ErrReceiptTooLarge
	}
	if analyzer == nil {
		return domain.ReceiptData{}, errors.New("receipt analysis is unavailable")
	}

	compressed, mimeType := CompressReceiptImage(raw)

	rawJSON, err := analyzer.AnalyzeReceiptVision(ctx, compressed, mimeType)
	if err != nil {
		if gemini.IsQuotaExceeded(err) || antigravity.IsQuotaExceeded(err) {
			return domain.ReceiptData{}, fmt.Errorf("%w: %w", ErrQuotaExceeded, err)
		}
		return domain.ReceiptData{}, fmt.Errorf("analyze receipt: %w", err)
	}

	data, err := gemini.ParseJSONResult[domain.ReceiptData](rawJSON)
	if err != nil {
		return domain.ReceiptData{}, fmt.Errorf("analyze receipt: parse response: %w", err)
	}

	return NormalizeReceiptData(data), nil
}

// NormalizeReceiptData fills in the defaults the legacy handler relied on.
// Date is always normalized to today's date in Asia/Jakarta because dates extracted
// from receipts by vision models often misread expiry dates, registration dates,
// or tax years. Client form can still override manually if needed.
func NormalizeReceiptData(data domain.ReceiptData) domain.ReceiptData {
	data.Date = datetime.TodayString()
	if data.Currency == "" {
		data.Currency = "IDR"
	}
	if data.CategorySuggestion == "" {
		data.CategorySuggestion = "Lainnya"
	}
	if data.Confidence == "" {
		data.Confidence = domain.Confidence(gemini.ConfidenceLow)
	}
	// A zero total cannot be a usable receipt, whatever the model claimed, and
	// the caller has to be able to tell the user that plainly. The score is
	// zeroed too so an unusable receipt can never open the auto-save gate.
	if data.TotalAmount <= 0 {
		data.IsReceipt = false
		data.ConfidenceScore = 0
	}
	return data
}
