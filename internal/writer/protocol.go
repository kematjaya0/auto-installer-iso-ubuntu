package writer

// message adalah satu baris stdout helper.
type message struct {
	Stage  string `json:"stage"`
	Done   int64  `json:"done"`
	Total  int64  `json:"total"`
	Code   string `json:"code,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Kode protokol. Nilainya stabil.
const (
	codeCancelled     = "cancelled"
	codeTargetChanged = "target_changed"
	codeTooSmall      = "too_small"
	codeVerify        = "verify"
	codeIncomplete    = "incomplete"
	codeRequest       = "bad_request"
	codeUID           = "bad_uid"
	codeISO           = "iso_invalid"
	codeISOOwner      = "iso_owner"
	codeISOOnTarget   = "iso_on_target"
	codeList          = "device_list"
	codeUnmount       = "unmount_busy"
	codeBusy          = "device_busy"
	codeDevice        = "device_error"
	codeReread        = "reread_failed" // peringatan pada baris done
)
