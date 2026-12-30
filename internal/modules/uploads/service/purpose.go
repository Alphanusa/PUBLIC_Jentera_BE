package service

import (
	"fmt"
	"mime"
	"strings"
)

const (
	mb int64 = 1 << 20
	gb int64 = 1 << 30
)

// PurposeRule adalah aturan upload untuk satu keperluan (purpose).
type PurposeRule struct {
	// MaxSize adalah ukuran maksimal satu file, dalam byte.
	MaxSize int64
	// ContentTypes berisi tipe persis ("application/pdf") atau prefix yang diakhiri
	// "/" atau "." ("image/", "application/vnd.oasis.opendocument.").
	ContentTypes []string
}

// Purposes adalah daftar keperluan upload yang diizinkan. Tambah atau ubah aturan di
// sini; purpose yang tidak terdaftar ditolak dengan 400.
//
// Jangan izinkan tipe yang bisa menjalankan script saat dibuka di browser, seperti
// text/html atau image/svg+xml: file itu disajikan apa adanya lewat presigned URL.
var Purposes = map[string]PurposeRule{
	"document": {
		MaxSize: 100 * mb,
		ContentTypes: []string{
			"application/pdf",
			"application/msword",
			"application/vnd.ms-excel",
			"application/vnd.ms-powerpoint",
			"application/vnd.openxmlformats-officedocument.", // docx, xlsx, pptx
			"application/vnd.oasis.opendocument.",            // odt, ods, odp
			"text/plain",
			"text/csv",
		},
	},
	"image": {
		MaxSize:      10 * mb,
		ContentTypes: []string{"image/jpeg", "image/png", "image/gif", "image/webp", "image/heic", "image/heif"},
	},
	"video": {MaxSize: 5 * gb, ContentTypes: []string{"video/"}},
}

// checkPurpose memvalidasi purpose, content type, dan ukuran sebuah upload.
func checkPurpose(purpose, contentType string, size int64) error {
	rule, ok := Purposes[purpose]
	if !ok {
		return invalid("unknown purpose %q", purpose)
	}
	if !contentTypeAllowed(rule.ContentTypes, contentType) {
		return invalid("content type %q is not allowed for purpose %q", contentType, purpose)
	}
	if size > rule.MaxSize {
		return invalid("file size %d bytes exceeds the %s limit for purpose %q", size, formatSize(rule.MaxSize), purpose)
	}
	return nil
}

func contentTypeAllowed(allowed []string, contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	for _, a := range allowed {
		if mediaType == a || ((strings.HasSuffix(a, "/") || strings.HasSuffix(a, ".")) && strings.HasPrefix(mediaType, a)) {
			return true
		}
	}
	return false
}

func formatSize(bytes int64) string {
	if bytes%gb == 0 {
		return fmt.Sprintf("%d GB", bytes/gb)
	}
	return fmt.Sprintf("%d MB", bytes/mb)
}
