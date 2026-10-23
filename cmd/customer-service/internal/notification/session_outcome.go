package notification

func sessionOutcome(status string, live bool, reason *string) string {
	r := ""
	if reason != nil {
		r = *reason
	}
	if !live {
		if status == "canceled" || r == "pre_live_cancel" {
			return "canceled"
		}
		return "failed_to_start"
	}
	if r == "entitlement_exhausted" {
		return "credit_exhausted"
	}
	if r == "merchant_emergency_end" {
		return "stopped"
	}
	if status == "failed" || r == "execution_failed" {
		return "interrupted"
	}
	if status == "ended" && r == "normal_end" {
		return "completed"
	}
	return "terminal_unknown"
}
func publicFailure(failure *string) string {
	if failure != nil {
		switch *failure {
		case "platform_failed":
			return "Kết nối với nền tảng phát chưa sẵn sàng."
		case "media_failed":
			return "Luồng hình hoặc tiếng chưa sẵn sàng."
		case "control_lost":
			return "Đã mất kết nối điều khiển phiên."
		case "safety_failed":
			return "Nội dung cần được kiểm tra trước khi phát."
		case "runtime_lost", "runtime_error":
			return "Hệ thống chưa thể duy trì phiên phát."
		case "cleanup_failed":
			return "Hệ thống gặp sự cố khi xử lý phiên."
		}
	}
	return "Chưa xác định được nguyên nhân. Vui lòng kiểm tra phiên trong Studio."
}
