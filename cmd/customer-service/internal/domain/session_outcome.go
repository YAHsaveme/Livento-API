package domain

func SessionOutcomeTitle(outcome string) string {
	switch outcome {
	case "completed":
		return "Phiên live đã hoàn thành"
	case "failed_to_start":
		return "Chưa thể bắt đầu phiên live"
	case "stopped":
		return "Đã dừng phiên live"
	case "canceled":
		return "Đã hủy phiên"
	case "credit_exhausted":
		return "Phiên live đã dừng vì hết phút live"
	case "interrupted":
		return "Phiên live bị gián đoạn"
	default:
		return "Trạng thái phiên đã cập nhật"
	}
}
