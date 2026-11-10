package main

// Read-only list of the operational switches this service can see in its own configuration: tên, bật/tắt, mô tả.
// Nothing sensitive leaves the process (only booleans derived from "is it configured"). Changing a switch still needs an
// env change and a restart: there is no runtime mechanism for them, so this route deliberately has no write.
// The audit row reuses the existing 'authoring-settings' route name (settings family) to avoid a CHECK-constraint migration.

import "net/http"

const systemFlagsRoute = "system-flags"

type systemFlag struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

type systemFlagsResponse struct {
	Flags    []systemFlag `json:"flags"`
	Editable bool         `json:"editable"`
}

func (c adminConfig) systemFlags(ttsEnabled bool) []systemFlag {
	return []systemFlag{
		{"production", "Chế độ vận hành thật", "Bật khi dịch vụ quản trị chạy ở môi trường thật (siết kiểm tra địa chỉ nội bộ).", c.Production},
		{"login", "Đăng nhập quản trị", "Có cấu hình tài khoản đăng nhập vận hành.", c.LoginEmail != ""},
		{"authoring_settings", "Chỉnh chính sách kịch bản", "Có kết nối riêng để xem và sửa chính sách tạo kịch bản.", c.SettingsDSN != ""},
		{"manual_grants", "Cấp lượt thủ công", "Cho phép cấp lượt dùng thủ công cho không gian làm việc.", c.CreditEnabled},
		{"plans", "Quản lý gói", "Cho phép xem và chỉnh các gói bán.", c.PlansEnabled},
		{"avatars", "Quản lý avatar", "Cho phép quản trị danh mục avatar.", c.AvatarEnabled},
		{"avatar_lookup", "Tra cứu avatar tự động", "Có khóa để đọc tên và ảnh avatar theo mã.", c.LemonSliceAPIKey != ""},
		{"analytics", "Số liệu phân tích", "Đã nối dịch vụ phân tích để hiện báo cáo web, studio, thời gian thực.", c.AnalyticsBaseURL != "" && c.AnalyticsInternalSecret != ""},
		{"live_sessions", "Điều khiển phiên live", "Đã nối dịch vụ phiên live để xem và kết thúc phiên đang chạy.", c.StreamBaseURL != "" && c.StreamSecret != ""},
		{"tts_endpoint", "Đổi địa chỉ giọng đọc", "Có thể đổi địa chỉ máy chủ giọng đọc từ trang quản trị.", ttsEnabled},
		{"password_change", "Đổi mật khẩu quản trị", "Có kết nối riêng để đổi mật khẩu ngay trong trang.", c.CredentialDSN != ""},
		{"customer_actions", "Thao tác khách hàng", "Đã nối dịch vụ khách hàng và xác thực để sửa hồ sơ, khóa hoặc mở tài khoản.", c.CustomerBaseURL != "" && c.AuthBaseURL != "" && c.InternalServiceSecret != ""},
		{"contact_reveal", "Xem đầy đủ thông tin liên hệ", "Có ít nhất một người vận hành được phép xem liên hệ chưa che.", len(c.ContactRevealSubjects) > 0},
		{"media_orders", "Đơn ảnh và video", "Có nhóm người vận hành xử lý đơn ảnh, video thủ công.", len(c.MediaOrderSubjects) > 0},
		{"exchange_rate", "Tỷ giá", "Có nguồn tỷ giá để quy đổi chi phí.", c.FXProviderURL != ""},
	}
}

func (h *handler) systemFlagsAPI(w http.ResponseWriter, r *http.Request, subject string) {
	if r.Method != http.MethodGet || r.URL.RawQuery != "" {
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "authoring-settings", Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, systemFlagsResponse{Flags: h.cfg.systemFlags(h.ttsEndpointEnabled()), Editable: false})
}
